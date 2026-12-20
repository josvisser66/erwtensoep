package storage

import (
	"context"
	"errors"
	"io"
	"os"
)

// BlobReader is sufficient for decoding and validating an immutable object.
// A caller supplying a single in-memory payload need not implement mutations.
type BlobReader interface {
	GetBlob(key string) (io.ReadCloser, error)
}
type ObjectReader interface {
	BlobReader
	ListBlobs(prefix string, fn func(string) error) error
}
type ObjectWriter interface {
	LockWriter(context.Context) (*WriterLock, error)
	PutBlob(key string, data []byte) error
	DeleteBlob(key string) error
}

// Backend keys are relative to the selected repository. Read-only wrappers
// implement ObjectWriter by refusing mutations.
type Backend interface {
	ObjectReader
	ObjectWriter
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
