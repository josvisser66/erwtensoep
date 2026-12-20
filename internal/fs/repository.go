package fs

import (
	"errors"
	"fmt"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

// OpenMode expresses the caller's intent, independently of write permission.
type OpenMode uint8

const (
	OpenOrCreate OpenMode = iota // compatibility for direct merge callers
	OpenExisting
	CreateNew
	OpenForRecovery
)

// Repository owns a context-scoped backend and its opening policy. Published
// views are independent of transactions and can be reopened after a write.
type Repository struct{ options Options }

func OpenRepository(o Options, mode OpenMode) (*Repository, error) {
	o.Mode = mode
	if o.ArchiveDir == "" {
		return nil, errors.New("archive-dir is required")
	}
	if err := ensureStorage(&o); err != nil {
		return nil, err
	}
	if mode == CreateNew {
		if storage.IsReadOnly(o.Storage) {
			return nil, storage.ErrReadOnly
		}
		if err := storage.RequireEmptyDestination(o.Storage); err != nil {
			return nil, err
		}
	}
	return &Repository{options: o}, nil
}
func (r *Repository) View() (*Superblock, error) {
	if r.options.Mode == OpenForRecovery {
		return nil, errors.New("recovery requires explicit index selection")
	}
	return loadSuperblock(&r.options)
}

func Initialize(o Options, version int) error {
	if err := archiveformat.CheckVersion(version); err != nil {
		return err
	}
	r, err := OpenRepository(o, CreateNew)
	if err != nil {
		return err
	}
	sb, err := r.View()
	if err != nil {
		return err
	}
	sb.Version = version
	if sb.readFromDisk {
		return fmt.Errorf("repository already initialized")
	}
	return sb.Write()
}
