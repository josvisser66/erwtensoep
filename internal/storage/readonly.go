package storage

import "errors"

var ErrReadOnly = errors.New("repository is read-only")

// IsReadOnly reports a backend capability, including an explicit read-only view.
func IsReadOnly(b Backend) bool {
	r, ok := b.(interface{ ReadOnly() bool })
	return ok && r.ReadOnly()
}

// AsReadOnly preserves reads, size queries and inspection while denying every
// mutation, including optional repair operations. Wrapping is idempotent.
func AsReadOnly(b Backend) Backend {
	if IsReadOnly(b) {
		return b
	}
	return &readOnlyBackend{Backend: b}
}

type readOnlyBackend struct{ Backend }

func (*readOnlyBackend) ReadOnly() bool                        { return true }
func (*readOnlyBackend) PutBlob(string, []byte) error          { return ErrReadOnly }
func (*readOnlyBackend) DeleteBlob(string) error               { return ErrReadOnly }
func (*readOnlyBackend) RemoveInvalidArchivePath(string) error { return ErrReadOnly }
func (*readOnlyBackend) PruneEmptyArchiveDirs() (int, error)   { return 0, ErrReadOnly }
func (b *readOnlyBackend) BlobSize(key string) (int64, error)  { return BlobSize(b.Backend, key) }
func (b *readOnlyBackend) InspectArchive() (*Inventory, error) { return InspectArchive(b.Backend) }

var _ Backend = (*readOnlyBackend)(nil)
var _ ArchiveInspector = (*readOnlyBackend)(nil)
