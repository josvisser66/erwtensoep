package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// BlockTransfer describes how a missing, immutable block reached its destination.
type BlockTransfer int

// NativeCopy is optional. Encrypted views intentionally do not expose
// this capability because destination keys can differ.
type NativeCopy interface {
	CanCopyFrom(Backend) bool
	CopyFrom(Backend, string) error
}

func (s *S3Backend) CanCopyFrom(b Backend) bool {
	src, ok := b.(*S3Backend)
	return ok && s.endpoint == src.endpoint
}
func (s *S3Backend) CopyFrom(b Backend, key string) error {
	if !s.CanCopyFrom(b) {
		return errors.ErrUnsupported
	}
	return s.copyFrom(b.(*S3Backend), key)
}

const (
	BlockCopied BlockTransfer = iota
	BlockLinked
	BlockServerCopied
)

// BlockCopier transfers immutable compressed blocks between a fixed pair of
// repositories. Concurrent copies share the route decision, never a live buffer.
type BlockCopier struct {
	dst, src       Backend
	noLinks        bool
	skipServerCopy atomic.Bool
	buffers        sync.Pool
}

func NewBlockCopier(dst, src Backend, copyBlocks bool) *BlockCopier {
	// Only the source may be unwrapped, so read-only destinations stay protected.
	if view, ok := src.(*readOnlyBackend); ok {
		src = view.Backend
	}
	return &BlockCopier{dst: dst, src: src, noLinks: copyBlocks}
}

func (b *LocalBackend) sourceBlock(key string) (string, os.FileInfo, error) {
	source, err := b.keyPath(key)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, pathInvalid("copy", key)
	}
	return source, info, nil
}

// Predict the link without creating a probe file. A new fan-out directory
// will live on the filesystem of its closest existing ancestor.
func (b *LocalBackend) sameDevice(key string, source os.FileInfo) (bool, error) {
	target, err := b.keyPath(key)
	if err != nil {
		return false, err
	}
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) && dir != filepath.Dir(dir) {
			continue
		}
		if err != nil {
			return false, err
		}
		from, fromOK := source.Sys().(*syscall.Stat_t)
		to, toOK := info.Sys().(*syscall.Stat_t)
		return fromOK && toOK && from.Dev == to.Dev, nil
	}
}

// Estimate returns the likely transfer method and compressed object length.
// Only a real merge can tell whether link or server-side copy permissions
// will require a fallback to an ordinary copy.
func (c *BlockCopier) Estimate(key string) (BlockTransfer, int64, error) {
	method := BlockCopied
	switch from := c.src.(type) {
	case *LocalBackend:
		_, info, err := from.sourceBlock(key)
		if err != nil {
			return 0, 0, err
		}
		if to, ok := c.dst.(*LocalBackend); ok && !c.noLinks {
			same, err := to.sameDevice(key, info)
			if err != nil {
				return 0, 0, err
			}
			if same {
				method = BlockLinked
			}
		}
		return method, info.Size(), nil
	}
	if to, ok := c.dst.(NativeCopy); ok && to.CanCopyFrom(c.src) {
		method = BlockServerCopied
	}
	size, err := BlobSize(c.src, key)
	return method, size, err
}

// Copy installs a missing block under the same logical key. The caller owns
// the destination exclusively and has already checked for reuse.
func (c *BlockCopier) Copy(key string) (BlockTransfer, error) {
	return c.CopyValidated(key, nil)
}

// CopyValidated checks a client-side transfer in its existing buffer. Native
// transfers can be checked separately at the destination without a source GET.
func (c *BlockCopier) CopyValidated(key string, validate func([]byte) error) (BlockTransfer, error) {
	dst, src := c.dst, c.src
	if IsReadOnly(dst) {
		return 0, ErrReadOnly
	}
	switch from := src.(type) {
	case *LocalBackend:
		source, _, err := from.sourceBlock(key)
		if err != nil {
			return 0, err
		}
		if to, ok := dst.(*LocalBackend); ok && !c.noLinks {
			target, err := to.keyPath(key)
			if err != nil {
				return 0, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return 0, err
			}
			// Link itself tests filesystem boundaries, including nested mounts.
			// A filesystem or its permissions may forbid links but allow a copy.
			if err := os.Link(source, target); err == nil {
				return BlockLinked, nil
			} else if errors.Is(err, os.ErrExist) {
				return 0, err
			}
		}
	case *MemoryBackend:
		if to, ok := dst.(*MemoryBackend); ok && !c.noLinks && validate == nil {
			// PutBlob replaces entries, so their immutable data can be shared.
			from.mu.RLock()
			entry := from.files[key]
			from.mu.RUnlock()
			if entry == nil {
				return 0, pathNotExist("get", key)
			}
			to.mu.Lock()
			to.files[key] = entry
			to.mu.Unlock()
			return BlockCopied, nil
		}
	}

	if to, ok := dst.(NativeCopy); ok && to.CanCopyFrom(src) && !c.skipServerCopy.Load() {
		// CopyObject uses the destination's identity. If the provider lacks
		// copy support or that identity cannot read the source, use each
		// client's own credentials for the ordinary GET and PUT below.
		if err := to.CopyFrom(src, key); err == nil {
			return BlockServerCopied, nil
		} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		} else if s3OperationUnavailable(err) {
			c.skipServerCopy.Store(true)
		}
	}

	r, err := src.GetBlob(key)
	if err != nil {
		return 0, err
	}
	// Repository blocks contain at most 1 MiB before gzip compression.
	// Leave ample room for gzip overhead while bounding malformed inputs.
	const maxStored = 2 << 20
	buf, _ := c.buffers.Get().(*bytes.Buffer)
	if buf == nil {
		buf = new(bytes.Buffer)
	}
	defer c.buffers.Put(buf)
	buf.Reset()
	n, err := buf.ReadFrom(io.LimitReader(r, maxStored+1))
	if err := errors.Join(err, r.Close()); err != nil {
		return 0, err
	}
	if n == 0 || n > maxStored {
		return 0, fmt.Errorf("invalid stored block length for %s", key)
	}
	if validate != nil {
		if err := validate(buf.Bytes()); err != nil {
			return 0, err
		}
	}
	return BlockCopied, dst.PutBlob(key, buf.Bytes())
}

func (dst *S3Backend) copyFrom(src *S3Backend, key string) error {
	source, err := src.objectKey(key)
	if err != nil {
		return err
	}
	target, err := dst.objectKey(key)
	if err != nil {
		return err
	}
	// Encode '+' and spaces distinctly while retaining the key's slash separators.
	header := src.bucket + "/" + strings.ReplaceAll(url.PathEscape(source), "%2F", "/")
	header = strings.ReplaceAll(header, "+", "%2B")
	input := &s3.CopyObjectInput{Bucket: &dst.bucket, Key: &target, CopySource: &header}
	if metadata := dst.metadataFor(key); metadata != nil {
		input.MetadataDirective = types.MetadataDirectiveReplace
		input.Metadata = metadata
	}
	result, err := dst.client.CopyObject(dst.ctx, input)
	if err != nil {
		return err
	}
	if result.CopyObjectResult == nil || result.CopyObjectResult.ETag == nil {
		return fmt.Errorf("S3 did not confirm copying %s", key)
	}
	return nil
}
