package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
)

// ErrInterrupted remains an alias for callers checking interrupted merges.
var ErrInterrupted = context.Canceled

func (sb *Superblock) mergeEvent(e progress.Event) {
	e.Operation = "merge"
	e.DryRun = sb.options.DryRun
	sb.options.Progress.Emit(e)
}

func (sb *Superblock) merge(fullPath string, info os.FileInfo) (int, error) {
	if info == nil {
		return 0, errors.New("file info is nil")
	}
	if info.IsDir() {
		return 0, nil
	}
	relativePath, err := filepath.Rel(sb.srcDir, fullPath)
	if err != nil {
		return 0, err
	}
	// JSON replaces invalid UTF-8, changing the path after its ID was computed.
	if !archiveformat.ValidPath(relativePath) {
		return 0, fmt.Errorf("invalid archive path %q", relativePath)
	}
	mode := info.Mode()
	// Treat symlinks separately to preserve targets.
	if mode&os.ModeSymlink != 0 {
		return sb.mergeSymlink(fullPath, info, relativePath)
	}
	// Skip special files like sockets, pipes, and devices.
	if mode&(os.ModeNamedPipe|os.ModeSocket|os.ModeDevice) != 0 {
		return 0, nil
	}
	n, err := sb.mergeRegularfile(fullPath, info, relativePath)
	if err != nil {
		return n, err
	}
	return n, sb.maybeWrite()
}

type ignorePatterns struct {
	patterns []string
	prev     *ignorePatterns
}

func (ip *ignorePatterns) match(name string, sb *Superblock) bool {
	// Patterns are inherited from parent directories.
	for ip != nil {
		for _, pattern := range ip.patterns {
			if m, err := path.Match(pattern, name); err != nil {
				sb.mergeEvent(progress.Event{Phase: "bad_pattern", Level: "warning", Path: pattern})
				continue
			} else if m {
				return true
			}
		}

		ip = ip.prev
	}

	return false
}

func (sb *Superblock) readIgnorePatterns(fullPath string, prev *ignorePatterns) (*ignorePatterns, error) {
	ip := &ignorePatterns{prev: prev}
	filename := path.Join(fullPath, ".erwtensoep")
	data, err := os.ReadFile(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return ip, nil
		}
		return nil, err
	}

	ip.patterns = strings.Split(string(data), "\n")
	sb.mergeEvent(progress.Event{Phase: "patterns", Path: filename, Related: ip.patterns})
	return ip, nil
}

func (sb *Superblock) walkDir(fullPath string, ip *ignorePatterns) (changes int, errors int, err error) {
	// Skip the archive directory to avoid self-ingesting metadata.
	root := sb.options.localArchiveDir
	if root != "" && (fullPath == root || strings.HasPrefix(fullPath, strings.TrimSuffix(root, "/")+"/")) {
		sb.mergeEvent(progress.Event{Phase: "skip_archive", Path: fullPath, Level: "warning"})
		return
	}

	ip, err = sb.readIgnorePatterns(fullPath, ip)
	if err != nil {
		// An unreadable rules file must never cause excluded files to leak.
		sb.mergeEvent(progress.Event{Phase: "skip_directory", Level: "error", Path: fullPath, Detail: err.Error()})
		return 0, 1, nil
	}

	var de []os.DirEntry

	de, err = os.ReadDir(fullPath)
	if err != nil {
		if os.IsPermission(err) {
			sb.mergeEvent(progress.Event{Phase: "skip_directory", Level: "error", Path: fullPath, Detail: err.Error()})
			return 0, 1, nil
		}
		return
	}

	for _, e := range de {
		if sb.options.ctx().Err() != nil {
			return changes, errors, sb.options.ctx().Err()
		}
		if ip.match(e.Name(), sb) {
			continue
		}

		newFullPath := path.Join(fullPath, e.Name())

		if e.IsDir() {
			c, e, err := sb.walkDir(newFullPath, ip)
			changes += c
			errors += e
			if err != nil {
				return changes, errors, err
			}
			continue
		}

		info, err := e.Info()
		if err != nil {
			errors++
			sb.mergeEvent(progress.Event{Phase: "stat_failed", Level: "error", Path: newFullPath, Detail: err.Error()})
		} else {
			n, err := sb.merge(newFullPath, info)
			changes += n
			if err != nil {
				if sb.tx != nil && sb.tx.checkpointErr != nil {
					return changes, errors, sb.tx.checkpointErr
				}
				// Do not carry a failed file into the next checkpoint.
				if sb.options.ctx().Err() != nil {
					return changes, errors, sb.options.ctx().Err()
				}
				if sb.tx != nil && !sb.options.DryRun {
					if cleanupErr := sb.tx.discardIncomplete(); cleanupErr != nil {
						return changes, errors, fmt.Errorf("%w: cleaning up failed file %q: %w", ErrCommit, newFullPath, cleanupErr)
					}
				}
				errors++
				sb.mergeEvent(progress.Event{Phase: "file_failed", Level: "error", Path: newFullPath, Detail: err.Error()})
			}
		}
	}

	return
}

// Merge publishes completed work for this source before releasing the writer.
// Each checkpoint is a durable boundary for rollback and interruption.
func (sb *Superblock) Merge(srcDir string) (int, int, error) {
	var summary progress.Event
	n, failures, err := sb.runMerge(func(work *Superblock) (int, int, error) {
		blobs, blocks, written := len(work.Blobs), len(work.Blocks), work.totalBytesWritten
		changes, failed, err := work.mergeSource(srcDir)
		summary = progress.Event{Phase: "complete", Path: srcDir, Entries: uint64(changes), Blobs: uint64(len(work.Blobs) - blobs), Blocks: uint64(len(work.Blocks) - blocks), Bytes: work.totalBytesWritten - written}
		return changes, failed, err
	})
	if err == nil && failures == 0 {
		sb.mergeEvent(summary)
	}
	return n, failures, err
}

func (sb *Superblock) runMerge(importSource func(*Superblock) (int, int, error)) (changes, failures int, err error) {
	base := sb
	if sb.options.DryRun && sb.preview != nil {
		base = sb.preview
	}
	tx, err := base.beginTransaction(base.options.ctx())
	if err != nil {
		return 0, 1, err
	}
	defer func() { err = tx.finish(err) }()
	tx.detach()
	changes, failures, err = importSource(tx.work)
	if canceled := tx.ctx.Err(); canceled != nil {
		if !errors.Is(err, canceled) {
			err = errors.Join(canceled, err)
		}
		return changes, failures, err
	}
	if sb.options.DryRun {
		// Successive sources in one preview deduplicate against the same view.
		tx.work.tx = nil
		sb.preview = tx.work
		return
	}
	if errors.Is(err, ErrCommit) {
		return
	}
	if changes > 0 && tx.dirty || (!sb.readFromDisk && err == nil && failures == 0 && (sb.options.Encrypt || sb.Version == archiveformat.SegmentedVersion)) {
		if failures > 0 || err != nil {
			if cleanupErr := tx.discardIncomplete(); cleanupErr != nil {
				return changes, failures, errors.Join(err, cleanupErr)
			}
		}
		if saveErr := tx.commit(); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("%w: %w", ErrCommit, saveErr))
		}
	}
	return
}

func (sb *Superblock) mergeSource(srcDir string) (changes int, errors int, err error) {
	if err := sb.requireWritable(); err != nil {
		return 0, 1, err
	}
	if err := ValidateChangeDetection(sb.options.ChangeDetection); err != nil {
		return 0, 1, err
	}
	defer sb.options.Progress.Measure("merge", "source_time", srcDir)()
	sb.mergeEvent(progress.Event{Phase: "source", Path: srcDir})
	if err := sb.options.ctx().Err(); err != nil {
		return 0, 0, err
	}
	sb.srcDir, err = filepath.Abs(srcDir)
	if err != nil {
		return 0, 1, err
	}
	info, err := os.Stat(sb.srcDir)
	if err != nil {
		return 0, 1, err
	}
	tarSource := !info.IsDir() && isTarSource(sb.srcDir)
	if !info.IsDir() && (!info.Mode().IsRegular() || !tarSource) {
		return 0, 1, fmt.Errorf("%s: source must be a directory or a .tar, .tar.gz, or .tgz file", srcDir)
	}
	if tarSource {
		sb.mergeEvent(progress.Event{Phase: "tar_source", Level: "warning", Path: srcDir})
	}

	defer func() {
		sb.mergeEvent(progress.Event{Phase: "source_read", Path: srcDir, Bytes: sb.totalBytesWritten, Entries: uint64(changes)})
	}()
	if tarSource {
		return sb.mergeTar(sb.srcDir)
	}
	sb.srcDir, err = filepath.EvalSymlinks(sb.srcDir)
	if err != nil {
		return 0, 1, err
	}
	if root := sb.options.localArchiveDir; root != "" {
		if err := rejectOverlap(sb.srcDir, root); err != nil {
			if !isOverlap(err) {
				return 0, 1, err
			}
			sb.mergeEvent(progress.Event{Phase: "skip_archive", Path: sb.srcDir, Level: "warning"})
			return 0, 0, nil
		}
	}
	return sb.walkDir(sb.srcDir, nil)
}
