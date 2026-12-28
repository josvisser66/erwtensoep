package storage

import (
	"context"
	"io"
)

// WithContext scopes requests to one operation. Shallow copies preserve
// concrete backend capabilities (including native copies and locking) and
// share the client, never a mutable request context, with the original.
func WithContext(ctx context.Context, backend Backend) Backend {
	if ctx == nil {
		ctx = context.Background()
	}
	switch b := backend.(type) {
	case *encryptedBackend:
		return b.withContext(ctx)
	case *AzureBackend:
		scoped := *b
		scoped.ctx = ctx
		return &scoped
	case *S3Backend:
		scoped := *b
		scoped.ctx = ctx
		return &scoped
	case *LocalBackend:
		scoped := *b
		scoped.ctx = ctx
		return &scoped
	case *TarBackend:
		scoped := *b
		scoped.ctx = ctx
		return &scoped
	case *readOnlyBackend:
		return AsReadOnly(WithContext(ctx, b.Backend))
	}
	return backend
}

// ContextReader checks between reads, including inside long decompressions.
type ContextReader struct {
	Context context.Context
	Reader  io.Reader
}

func (r ContextReader) Read(p []byte) (int, error) {
	if err := r.Context.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
