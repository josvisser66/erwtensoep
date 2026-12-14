package fs

import (
	"fmt"
	"path/filepath"
	"strings"

	"josvisser.nl/erwtensoep/internal/storage"
)

func ensureStorage(options *Options) (err error) {
	defer func() {
		if err == nil && options.ReadOnly {
			options.Storage = storage.AsReadOnly(options.Storage)
		}
	}()
	if storage.IsS3Archive(options.ArchiveDir) {
		if _, _, err := storage.ParseS3Archive(options.ArchiveDir); err != nil {
			return err
		}
		if options.Storage == nil {
			backend, err := storage.NewS3Backend(options.ArchiveDir, options.EndpointURL, options.Region)
			if err != nil {
				return err
			}
			options.Storage = backend
		}
		return nil
	}
	if strings.Contains(options.ArchiveDir, "://") {
		return fmt.Errorf("unsupported archive URL scheme")
	}
	options.ArchiveDir, err = filepath.Abs(options.ArchiveDir)
	if err != nil {
		return err
	}
	if options.Storage == nil {
		if storage.IsTarArchive(options.ArchiveDir) {
			options.Storage, err = storage.NewTarBackend(options.ArchiveDir, storage.TarOptions{Prefix: options.TarPrefix})
			if err != nil {
				return err
			}
		} else {
			options.Storage = storage.NewLocalBackend(options.ArchiveDir)
		}
	}
	return nil
}

// ReadOnly is a property of the active repository, not just the command flags.
func (sb *Superblock) ReadOnly() bool { return storage.IsReadOnly(sb.storage) }

func (sb *Superblock) requireWritable() error {
	if sb.ReadOnly() {
		return storage.ErrReadOnly
	}
	return nil
}
