package fs

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
)

// Restore extracts the newest versions matching patterns into outDir, without
// prompting. Use RestoreVersions to restore explicitly selected older versions.
func (sb *Superblock) Restore(patterns []string, outDir string) (int, error) {
	paths, err := sb.RestoreTargets(patterns)
	if err != nil {
		return 0, err
	}
	return sb.RestoreVersions(sb.LatestVersions(paths), outDir)
}

// LatestVersions selects one version ID for each exact index path.
func (sb *Superblock) LatestVersions(paths []string) map[string]string {
	selected := make(map[string]string, len(paths))
	for _, name := range paths {
		selected[name], _ = sb.Entries[name].Latest()
	}
	return selected
}

// RestoreTargets returns matching index paths in sorted order.
func (sb *Superblock) RestoreTargets(patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, errors.New("no restore patterns specified")
	}
	paths := sb.matchingPaths(patterns)
	return paths, validateRestorePaths(paths)
}

// A regular file or symlink cannot also be a parent directory in one restore.
// Check every ancestor (not just adjacent sorted names) before any output write.
func validateRestorePaths(paths []string) error {
	selected := make(map[string]bool, len(paths))
	for _, name := range paths {
		if !archiveformat.ValidPath(name) {
			return fmt.Errorf("invalid restore path %q", name)
		}
		selected[name] = true
	}
	for _, name := range paths {
		for parent := filepath.Dir(name); parent != "." && parent != string(filepath.Separator); parent = filepath.Dir(parent) {
			if selected[parent] {
				return fmt.Errorf("restore path conflict: %q is selected as a file or symlink and as a directory containing %q; select %q for the file or %q for the directory, narrow broad patterns, or restore them separately into different output directories", parent, name, parent, filepath.ToSlash(parent)+"/")
			}
		}
	}
	return nil
}

// matchingPaths is shared by restore and removal. Bare file names select only
// that entry; directories select descendants. Results are sorted and unique.
func (sb *Superblock) matchingPaths(patterns []string) []string {
	matched := make(map[string]bool)
	for _, pattern := range patterns {
		p := normalizePattern(pattern)
		// Exact file operands take precedence over same-named directories.
		// Slash-suffixed operands select descendants only; globs remain broad.
		if !strings.ContainsAny(p, "*?[") && !strings.HasSuffix(p, "/") && len(sb.Entries[p]) > 0 {
			matched[p] = true
			continue
		}
		for name := range sb.Entries {
			if matchesPattern(filepath.ToSlash(name), p) {
				matched[name] = true
			}
		}
	}
	paths := make([]string, 0, len(matched))
	for name := range matched {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	return paths
}

// RestoreVersions restores one selected version ID per exact index path.
// Validate the entire selection before writing any output. Selection and
// cancellation belong to the caller; library operations never prompt.
func (sb *Superblock) RestoreVersions(selected map[string]string, outDir string) (int, error) {
	return sb.RestoreVersionsFrom(selected, "", outDir, sb.options.Overwrite)
}

// RestoreVersionsFrom writes paths relative to an archive directory (empty
// for the root). Keep the full index paths for version lookup and use the
// relative paths for every destination check and for publication.
func (sb *Superblock) RestoreVersionsFrom(selected map[string]string, archiveDir, outDir, overwrite string) (int, error) {
	if err := sb.options.ctx().Err(); err != nil {
		return 0, err
	}
	prefix := ""
	if archiveDir != "" {
		if !archiveformat.ValidPath(archiveDir) {
			return 0, fmt.Errorf("invalid restore base %q", archiveDir)
		}
		prefix = archiveDir + "/"
	}
	if outDir == "" {
		return 0, errors.New("output directory not specified")
	}

	outDir, err := filepath.Abs(outDir)
	if err != nil {
		return 0, err
	}

	paths := make([]string, 0, len(selected))
	entries := make(map[string]Entry, len(selected))
	for p, id := range selected {
		if err := sb.options.ctx().Err(); err != nil {
			return 0, err
		}
		entry := sb.Entries[p][id]
		if entry == nil || entry.GetPath() != p {
			return 0, fmt.Errorf("%s: invalid saved version %s", p, id)
		}
		switch entry.(type) {
		case *RegularFile, *Symlink:
		default:
			return 0, fmt.Errorf("%s: unknown entry type", p)
		}
		target, ok := strings.CutPrefix(p, prefix)
		if !ok {
			return 0, fmt.Errorf("restore path %q is outside %q", p, archiveDir)
		}
		entries[target] = entry
		paths = append(paths, target)
	}
	sort.Strings(paths)

	if err := validateRestorePaths(paths); err != nil {
		return 0, err
	}
	if err := ValidateOverwrite(overwrite); err != nil || len(paths) == 0 {
		return 0, err
	}
	if err := sb.CheckOutput(outDir); err != nil {
		return 0, err
	}
	// Check existing descendants without following a final symlink that
	// replace would unlink. Parent symlinks are rejected by restoreParent.
	checked := map[string]bool{outDir: true}
	for _, p := range paths {
		target := filepath.Join(outDir, p)
		if dir := filepath.Dir(target); !checked[dir] {
			if err := sb.CheckOutput(dir); err != nil {
				return 0, err
			}
			checked[dir] = true
		}
		if sb.options.repositoryFile != "" {
			if err := rejectOverlap(target, sb.options.repositoryFile); err != nil {
				return 0, err
			}
		}
		if sb.options.localArchiveDir != "" {
			if info, err := os.Lstat(target); err == nil && info.IsDir() {
				if err := sb.CheckOutput(target); err != nil {
					return 0, err
				}
			}
		}
	}
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return 0, err
	}
	if err := checkNames(outDir, paths); err != nil {
		return 0, err
	}
	root, err := unix.Open(outDir, restoreDirFlags, 0)
	if err != nil {
		return 0, fmt.Errorf("open restore directory %q: %w", outDir, err)
	}
	defer unix.Close(root)
	restored := 0
	for i, p := range paths {
		sb.options.Progress.Emit(progress.Event{Operation: "restore", Phase: "restore_entry", Path: entries[p].GetPath(), Count: int64(i + 1), Entries: uint64(restored), Total: int64(len(paths))})
		if err := sb.options.ctx().Err(); err != nil {
			return restored, err
		}
		written, err := sb.restoreEntry(root, p, entries[p], overwrite)
		if written {
			restored++
		}
		if err != nil {
			return restored, fmt.Errorf("restore %q: %w", p, err)
		}
	}
	sb.options.Progress.Emit(progress.Event{Operation: "restore", Phase: "complete", Entries: uint64(restored), Total: int64(len(paths))})
	return restored, nil
}

func normalizePattern(pattern string) string {
	if pattern == "" {
		return pattern
	}
	// Preserve a trailing slash to indicate directory prefix matches.
	trailing := strings.HasSuffix(pattern, "/")
	p := filepath.ToSlash(filepath.Clean(pattern))
	if trailing && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func matchesPattern(path string, pattern string) bool {
	if pattern == "" {
		return false
	}
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(path, pattern)
	}
	if strings.ContainsAny(pattern, "*?[") {
		if ok, _ := filepath.Match(pattern, path); ok {
			return true
		}
		return false
	}
	if path == pattern {
		return true
	}
	if strings.HasPrefix(path, pattern+"/") {
		return true
	}
	return false
}

const restoreDirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// Walk one component at a time relative to an open directory. Neither a
// pre-existing symlink nor a replaced parent can redirect a subsequent open.
func restoreParent(root int, name string) (int, string, error) {
	dir := root
	for {
		part, rest, more := strings.Cut(name, "/")
		if !more {
			return dir, part, nil
		}
		next, err := unix.Openat(dir, part, restoreDirFlags, 0)
		if errors.Is(err, unix.ENOENT) {
			err = unix.Mkdirat(dir, part, 0700)
			if err == nil || errors.Is(err, unix.EEXIST) {
				next, err = unix.Openat(dir, part, restoreDirFlags, 0)
			}
		}
		if dir != root {
			unix.Close(dir)
		}
		if err != nil {
			return -1, "", fmt.Errorf("open parent %q: %w", part, err)
		}
		dir, name = next, rest
	}
}

func (sb *Superblock) restoreEntry(root int, target string, entry Entry, policy string) (written bool, err error) {
	dir, name, err := restoreParent(root, target)
	if err != nil {
		return false, err
	}
	if dir != root {
		defer unix.Close(dir)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		switch policy {
		case "skip":
			return false, nil
		case "error":
			return false, os.ErrExist
		}
		if kind := st.Mode & unix.S_IFMT; kind != unix.S_IFREG && kind != unix.S_IFLNK {
			return false, errors.New("refusing to replace a directory or special file")
		}
	} else if !errors.Is(err, unix.ENOENT) {
		return false, err
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false, err
	}
	temp := fmt.Sprintf(".erwtensoep-restore-%x", nonce)
	switch e := entry.(type) {
	case *RegularFile:
		fd, err := unix.Openat(dir, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
		if err != nil {
			return false, err
		}
		file := os.NewFile(uintptr(fd), temp)
		writeErr := sb.writeRestoredFile(file, dir, e)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return false, errors.Join(err, unix.Unlinkat(dir, temp, 0))
		}
	case *Symlink:
		if err := unix.Symlinkat(e.Target, dir, temp); err != nil {
			return false, err
		}
	default:
		return false, errors.New("unknown entry type")
	}

	if err := sb.options.ctx().Err(); err != nil {
		return false, errors.Join(err, unix.Unlinkat(dir, temp, 0))
	}
	// Rename replaces a file or the link itself atomically. Linkat publishes
	// without clobbering an entry created after the existence check.
	if policy == "skip" || policy == "error" {
		err = unix.Linkat(dir, temp, dir, name, 0)
		cleanupErr := unix.Unlinkat(dir, temp, 0)
		if policy == "skip" && errors.Is(err, unix.EEXIST) {
			return false, cleanupErr
		}
		return err == nil, errors.Join(err, cleanupErr)
	}
	if err := unix.Renameat(dir, temp, dir, name); err != nil {
		return false, errors.Join(err, unix.Unlinkat(dir, temp, 0))
	}
	return true, nil
}

func (sb *Superblock) writeRestoredFile(file *os.File, dir int, rf *RegularFile) error {
	blob := sb.Blobs[rf.BlobID]
	if blob == nil {
		return fmt.Errorf("missing blob %s", rf.BlobID)
	}
	if blob.ID != rf.BlobID || blob.size != rf.size {
		return fmt.Errorf("inconsistent metadata for blob %s", rf.BlobID)
	}
	if err := archiveformat.CheckBlockList(rf.BlobID, blob.Blocks); err != nil {
		return err
	}
	var written int64
	for i, id := range blob.Blocks {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		expected := sb.Blocks[id]
		if expected == nil || expected.ID != id || archiveformat.CheckBlock(id, expected.Size) != nil {
			return fmt.Errorf("invalid or missing block %s", id)
		}
		block, err := copyCheckedBlock(sb.storage, blobKey(sb.blocksDir, id), id, file)
		if err != nil {
			return fmt.Errorf("block %s: %w", id, err)
		}
		if block.Size != expected.Size {
			return fmt.Errorf("block %s size mismatch", id)
		}
		written += int64(block.Size)
		sb.options.Progress.Emit(progress.Event{Operation: "restore", Phase: "restore_block", Path: rf.Path, Blocks: uint64(i + 1), Bytes: uint64(written), Total: rf.size})
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
	}
	if written != rf.size {
		return fmt.Errorf("file size mismatch: wrote %d bytes, expected %d", written, rf.size)
	}
	if err := file.Chmod(rf.Mode.Perm()); err != nil {
		return err
	}
	stamp := unix.Timespec{Sec: rf.MTime.Unix(), Nsec: int64(rf.MTime.Nanosecond())}
	if err := unix.UtimesNanoAt(dir, file.Name(), []unix.Timespec{stamp, stamp}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	return file.Sync()
}
