package fs

import (
	"errors"
	"path/filepath"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Direct filesystem callers accept the same repository URLs and path shorthand
// as the CLI. An injected backend is reused, including a tar already indexed by
// the CLI or a memory repository opened earlier in this process.
func ensureStorage(options *Options) error {
	if options.CacheBytes < -1 {
		return errors.New("index-cache-bytes must be -1 or nonnegative")
	}
	if options.Workers != 0 {
		if err := ValidateWorkers(options.Workers); err != nil {
			return err
		}
	}
	if err := options.ctx().Err(); err != nil {
		return err
	}
	loc, err := storage.ParseRepositoryLocation(options.ArchiveDir, options.StorageBackend)
	if err != nil {
		return err
	}
	if options.Storage == nil {
		b, err := loc.Open(options.S3, options.Azure, storage.TarOptions{Prefix: options.TarPrefix, Context: options.ctx(), Events: options.Progress})
		if err != nil {
			return err
		}
		options.Storage = b
	}
	options.Storage = storage.WithContext(options.ctx(), options.Storage)
	if options.Snapshot != "" {
		options.ReadOnly = true
	}
	if options.ReadOnly {
		options.Storage = storage.AsReadOnly(options.Storage)
	}
	if options.Password != nil || options.Encrypt {
		b, err := storage.OpenEncryption(options.Storage, options.Encrypt && !options.DryRun, options.Password)
		if err != nil {
			return err
		}
		if options.Encrypt && options.DryRun && !storage.IsEncrypted(b) {
			if err := storage.RequireEmptyDestination(b); err != nil {
				return err
			}
		}
		options.Storage = b
	}
	options.localArchiveDir = ""
	if loc.Backend == "local" {
		options.localArchiveDir = loc.Path
		if resolved, err := filepath.EvalSymlinks(loc.Path); err == nil {
			options.localArchiveDir = resolved
		}
	} else if storage.Packed(loc.Backend) {
		options.repositoryFile = loc.Path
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
