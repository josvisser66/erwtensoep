package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Keep migration writes outside the source, even through a read-only view
// or a second client pointing at the same bucket or container.
func CheckMigrationRoots(dst, src Backend) error {
	src = physical(src)
	if ro, ok := src.(*readOnlyBackend); ok {
		src = ro.Backend
	}
	dst, src = physical(dst), physical(src)
	overlap := errors.New("migration requires a separate destination outside the source repository")
	switch d := dst.(type) {
	case *LocalBackend:
		if s, ok := src.(*LocalBackend); ok {
			root, err := filepath.EvalSymlinks(s.root)
			if err != nil {
				return err
			}
			target, err := filepath.EvalSymlinks(d.root)
			if errors.Is(err, os.ErrNotExist) {
				// A preview may point at a directory which does not exist yet.
				target = d.root
			} else if err != nil {
				return err
			}
			root, err = filepath.Abs(root)
			if err != nil {
				return err
			}
			target, err = filepath.Abs(target)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, target)
			if err != nil {
				return err
			}
			if filepath.IsLocal(rel) {
				return overlap
			}
		}
	case *AzureBackend:
		if s, ok := src.(*AzureBackend); ok && s.account == d.account && s.container == d.container &&
			(strings.HasPrefix(d.prefix, s.prefix) || strings.HasPrefix(s.prefix, d.prefix)) {
			return overlap
		}
	case *S3Backend:
		if s, ok := src.(*S3Backend); ok && s.endpoint == d.endpoint && s.bucket == d.bucket &&
			(strings.HasPrefix(d.prefix, s.prefix) || strings.HasPrefix(s.prefix, d.prefix)) {
			return overlap
		}
	}
	return nil
}

// Check under the writer lock, excluding the provider's own lock objects.
func RequireEmptyDestination(dst Backend) error {
	reject := func(name string) error {
		if name == EncryptionHeader && IsEncrypted(dst) {
			return nil
		}
		return fmt.Errorf("destination must be empty (found %q)", name)
	}
	if a, ok := physical(dst).(*AzureBackend); ok {
		return a.listPhysical("", func(name string, _ *int64) error { return reject(name) })
	}
	if s, ok := physical(dst).(*S3Backend); ok {
		return s.listPhysical("", func(name string, _ *int64) error {
			if strings.HasPrefix(name, writerPrefix) {
				return nil
			}
			return reject(name)
		})
	}
	return dst.ListBlobs(".", reject)
}
