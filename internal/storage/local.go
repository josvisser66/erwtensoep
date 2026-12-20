package storage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type LocalBackend struct {
	ctx  context.Context
	root string
}

// NewLocalBackend returns a filesystem-backed storage implementation.
func NewLocalBackend(root string) *LocalBackend {
	return &LocalBackend{ctx: context.Background(), root: filepath.Clean(root)}
}

func (b *LocalBackend) GetBlob(key string) (io.ReadCloser, error) {
	full, err := b.keyPath(key)
	if err != nil {
		return nil, err
	}
	if key == JournalKey || key == EncryptionHeader {
		return os.OpenFile(full, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	}
	return os.Open(full)
}

func (b *LocalBackend) BlobSize(key string) (int64, error) {
	full, err := b.keyPath(key)
	if err != nil {
		return 0, err
	}
	stat := os.Stat
	if key == JournalKey || key == EncryptionHeader {
		stat = os.Lstat
	}
	info, err := stat(full)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, pathInvalid("stat", key)
	}
	return info.Size(), nil
}

func (b *LocalBackend) PutBlob(key string, data []byte) error {
	full, err := b.keyPath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		return err
	}
	// Replace objects atomically, including the superblock. A failed write must
	// not truncate the existing index before a repair or removal can roll back.
	f, err := os.CreateTemp(filepath.Dir(full), ".erwtensoep-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), full); err != nil {
		return err
	}
	// Persist control-file replacements before the next transaction phase.
	if filepath.Dir(full) == b.root {
		return b.syncRoot()
	}
	return nil
}

func (b *LocalBackend) syncRoot() error {
	dir, err := os.Open(b.root)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (b *LocalBackend) DeleteBlob(key string) error {
	full, err := b.keyPath(key)
	if err != nil {
		return err
	}
	if prefix, id, ok := splitFanoutKey(key); ok {
		return b.deleteObject(fanoutPath(prefix, id))
	}
	if id, ok := strings.CutPrefix(key, "index/"); ok {
		id = strings.TrimPrefix(id, "snapshots/")
		if len(id) == 64 && !strings.Contains(id, "/") {
			return b.deleteObject(filepath.FromSlash(key))
		}
	}
	if err := os.Remove(full); err != nil {
		return err
	}
	if key == JournalKey || key == EncryptionHeader {
		return b.syncRoot()
	}
	return b.pruneParents(full)
}

// Transaction recovery can be replaying names from an untrusted archive.
// Resolve each component relative to a pinned directory and never follow a
// symlink into another tree, even when pruning newly empty fanout directories.
func (b *LocalBackend) deleteObject(rel string) error {
	root, err := os.Open(b.root)
	if err != nil {
		return err
	}
	defer root.Close()
	dirs := []int{int(root.Fd())}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, name := range parts[:len(parts)-1] {
		fd, err := unix.Openat(dirs[len(dirs)-1], name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
		if err != nil {
			return &os.PathError{Op: "openat", Path: rel, Err: err}
		}
		defer unix.Close(fd)
		dirs = append(dirs, fd)
	}
	for i := len(parts) - 1; i >= 0; i-- {
		flags := 0
		if i < len(parts)-1 {
			flags = unix.AT_REMOVEDIR
		}
		if err := unix.Unlinkat(dirs[i], parts[i], flags); err != nil {
			if flags != 0 && (errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST)) {
				break
			}
			return &os.PathError{Op: "unlinkat", Path: rel, Err: err}
		}
	}
	return nil
}

func (b *LocalBackend) pruneParents(full string) error {
	rel, err := filepath.Rel(b.root, full)
	if err != nil || !archiveSection(strings.Split(filepath.ToSlash(rel), "/")[0]) {
		return err
	}
	for dir := filepath.Dir(full); dir != b.root; dir = filepath.Dir(dir) {
		err := syscall.Rmdir(dir) // Only directories; never unlink a replacement file.
		if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
			break
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return &os.PathError{Op: "prune", Path: dir, Err: err}
		}
	}
	return nil
}

func (b *LocalBackend) ListBlobs(prefix string, fn func(key string) error) error {
	relPrefix, err := cleanRelPath(prefix)
	if err != nil {
		return pathInvalid("list", prefix)
	}
	normalizedPrefix := relPrefix
	if normalizedPrefix == "." {
		normalizedPrefix = ""
	}
	if normalizedPrefix != "" && !strings.HasSuffix(normalizedPrefix, "/") {
		normalizedPrefix += "/"
	}

	fullPrefix := filepath.Join(b.root, relPrefix)
	if _, err := os.Stat(fullPrefix); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	if isFanoutPrefix(normalizedPrefix) {
		var keys []string
		err := filepath.WalkDir(fullPrefix, func(path string, d os.DirEntry, err error) error {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(fullPrefix, path)
			if err != nil {
				return err
			}
			hash, ok := hashFromFanout(rel)
			if !ok {
				return nil
			}
			keys = append(keys, normalizedPrefix+hash)
			return nil
		})
		if err != nil {
			return err
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			if err := fn(key); err != nil {
				return err
			}
		}
		return nil
	}

	var keys []string
	err = filepath.WalkDir(fullPrefix, func(path string, d os.DirEntry, err error) error {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(b.root, path)
		if err != nil {
			return err
		}
		keys = append(keys, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if strings.HasPrefix(key, normalizedPrefix) {
			if err := fn(key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *LocalBackend) keyPath(key string) (string, error) {
	rel, err := cleanRelPath(key)
	if err != nil {
		return "", pathInvalid("key", key)
	}
	prefix, hash, ok := splitFanoutKey(rel)
	if ok {
		return filepath.Join(b.root, fanoutPath(prefix, hash)), nil
	}
	return filepath.Join(b.root, rel), nil
}

func splitFanoutKey(key string) (prefix string, hash string, ok bool) {
	key = filepath.ToSlash(key)
	if strings.HasPrefix(key, "blocks/") || strings.HasPrefix(key, "entries/") || strings.HasPrefix(key, "blobs/") {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) != 2 {
			return "", "", false
		}
		prefix = parts[0]
		hash = parts[1]
		if strings.Contains(hash, "/") || (len(hash) != 16 && len(hash) != 64) {
			return "", "", false
		}
		return prefix, hash, true
	}
	return "", "", false
}

func isFanoutPrefix(prefix string) bool {
	return prefix == "blocks/" || prefix == "entries/" || prefix == "blobs/"
}

func fanoutPath(prefix, hash string) string {
	return filepath.Join(prefix, hash[0:4], hash[4:8], hash[8:12], hash[12:])
}

func hashFromFanout(rel string) (string, bool) {
	rel = filepath.ToSlash(rel)
	parts := strings.Split(rel, "/")
	if len(parts) != 4 {
		return "", false
	}
	for i, p := range parts {
		if len(p) != 4 && !(i == 3 && len(p) == 52) {
			return "", false
		}
	}
	return parts[0] + parts[1] + parts[2] + parts[3], true
}
