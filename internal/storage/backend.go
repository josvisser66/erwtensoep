package storage

import (
	"context"
	"errors"
	"io"
	"os"
)

// Backend defines the minimal operations needed to store and retrieve archive data.
// All keys are backend-relative and opaque to callers.
type Backend interface {
	// LockWriter excludes cooperating writers until Release. Readers never lock.
	LockWriter(context.Context) (*WriterLock, error)
	// GetBlob returns a reader for an existing blob by key.
	GetBlob(key string) (io.ReadCloser, error)
	// PutBlob stores a blob by key, replacing any existing blob.
	PutBlob(key string, data []byte) error
	// DeleteBlob removes a blob by key.
	DeleteBlob(key string) error
	// ListBlobs enumerates all blob keys with the given prefix.
	ListBlobs(prefix string, fn func(key string) error) error
}

// BlobSize returns the stored byte length of an object. Backends may implement
// BlobSize(string) (int64, error) to avoid reading the object's contents.
func BlobSize(b Backend, key string) (int64, error) {
	if sizer, ok := b.(interface{ BlobSize(string) (int64, error) }); ok {
		return sizer.BlobSize(key)
	}
	r, err := b.GetBlob(key)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(io.Discard, r)
	return n, errors.Join(err, r.Close())
}

// BlobExists probes metadata where possible. Only a missing object is a
// negative result. A failed probe must never authorize an overwrite.
func BlobExists(b Backend, key string) (bool, error) {
	if view, ok := b.(*readOnlyBackend); ok {
		b = view.Backend
	}
	var err error
	switch v := b.(type) {
	case interface{ BlobExists(string) (bool, error) }:
		return v.BlobExists(key)
	case interface{ BlobSize(string) (int64, error) }:
		_, err = v.BlobSize(key)
	default:
		var r io.ReadCloser
		r, err = b.GetBlob(key)
		if err == nil {
			return true, r.Close()
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// SizeLister streams logical keys and stored lengths together, without a
// second request per object. Results need not be sorted.
type SizeLister interface {
	ListBlobSizes(prefix string, fn func(string, int64) error) error
}

// ListBlobSizes returns errors.ErrUnsupported when individual probes are needed.
func ListBlobSizes(b Backend, prefix string, fn func(string, int64) error) error {
	if view, ok := b.(*readOnlyBackend); ok {
		b = view.Backend
	}
	if l, ok := b.(SizeLister); ok {
		return l.ListBlobSizes(prefix, fn)
	}
	return errors.ErrUnsupported
}
