package storage

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Transaction capabilities are forwarded without exposing the unencrypted
// storage to the block copier, which must re-encrypt across repositories.
func physical(b Backend) Backend {
	if e, ok := b.(*encryptedBackend); ok {
		return e.Backend
	}
	return b
}

type JournalBackend interface{ DurableJournal() bool }

// BatchedJournal is independent of the provider's writer locking protocol.
type BatchedJournal interface{ BatchedJournal() bool }

func UsesBatches(b Backend) bool {
	j, ok := physical(b).(BatchedJournal)
	return ok && j.BatchedJournal()
}

type TransactionBackend interface{ TransactionView(string) Backend }
type IntentAppender interface {
	Backend
	AppendIntent(string) error
}
type ConditionalPublisher interface {
	PublishIndex(string, []byte, bool, string) error
}
type ClaimBackend interface {
	CreatedBy(string) ([]string, error)
	ReleaseAbandonedWriter(string) error
}
type BatchDeleter interface{ DeleteBatch([]string) error }

func (*AzureBackend) BatchedJournal() bool             { return true }
func (*S3Backend) BatchedJournal() bool                { return true }
func (*AzureBackend) DurableJournal() bool             { return true }
func (*LocalBackend) DurableJournal() bool             { return true }
func (*S3Backend) DurableJournal() bool                { return true }
func (s *S3Backend) TransactionView(id string) Backend { return s.ForTransaction(id) }
func Durable(b Backend) bool {
	x, ok := physical(b).(JournalBackend)
	return ok && x.DurableJournal()
}
func Claims(b Backend) (ClaimBackend, bool) { s, ok := physical(b).(ClaimBackend); return s, ok }
func Conditional(b Backend) bool            { _, ok := physical(b).(ConditionalPublisher); return ok }
func ForTransaction(b Backend, id string) Backend {
	if e, ok := b.(*encryptedBackend); ok {
		w := *e
		w.Backend = ForTransaction(e.Backend, id)
		return &w
	}
	if s, ok := b.(TransactionBackend); ok {
		return s.TransactionView(id)
	}
	return b
}
func AppendIntent(b Backend, key string, seq int) error {
	l, ok := physical(b).(IntentAppender)
	if !ok {
		return nil
	}
	if e, ok := b.(*encryptedBackend); ok {
		r, err := l.GetBlob(JournalKey)
		if err != nil {
			return err
		}
		line, err := io.ReadAll(io.LimitReader(r, 4096))
		if err = errors.Join(err, r.Close()); err != nil {
			return err
		}
		first, _, ok := bytes.Cut(line, []byte{'\n'})
		if !ok || !bytes.HasPrefix(first, []byte(CipherMagic)) {
			return ErrAuthentication
		}
		sealed, err := e.seal(intentKey(first[len(CipherMagic):], seq), []byte(key))
		if err != nil {
			return err
		}
		key = base64.RawStdEncoding.EncodeToString(sealed)
	}
	return l.AppendIntent(key)
}
func PublishConditional(b Backend, key string, data []byte, exists bool, etag string) error {
	s, ok := physical(b).(ConditionalPublisher)
	if !ok {
		return ErrConditionsUnsupported
	}
	if e, ok := b.(*encryptedBackend); ok {
		var err error
		data, err = e.encode(key, data)
		if err != nil {
			return err
		}
	}
	return s.PublishIndex(key, data, exists, etag)
}

// Streaming avoids materializing a sorted list of remote keys before the
// first verify worker can start. Backends can retain ListBlobs ordering
// for operations which explicitly require it.
type KeyStreamer interface {
	StreamKeys(string, func(string) error) error
}

func (s *S3Backend) StreamKeys(prefix string, fn func(string) error) error {
	return listRemoteObjects(s, prefix, func(key string, _ *int64) error { return fn(key) })
}
func StreamKeys(b Backend, prefix string, fn func(string) error) error {
	switch x := b.(type) {
	case *readOnlyBackend:
		return StreamKeys(x.Backend, prefix, fn)
	case *encryptedBackend:
		return StreamKeys(x.Backend, prefix, fn)
	case KeyStreamer:
		return x.StreamKeys(prefix, fn)
	}
	return b.ListBlobs(prefix, fn)
}

// DeleteBatch is used only for a prevalidated set of unreachable objects.
// A provider can return HTTP success with individual deletion errors.
func (b *S3Backend) DeleteBatch(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > 1000 {
		return errors.New("S3 delete batch is larger than 1000 objects")
	}
	objects := make([]types.ObjectIdentifier, 0, len(keys))
	for _, key := range keys {
		name, err := b.objectKey(key)
		if err != nil {
			return err
		}
		objects = append(objects, types.ObjectIdentifier{Key: &name})
	}
	result, err := b.client.DeleteObjects(b.ctx, &s3.DeleteObjectsInput{Bucket: &b.bucket, Delete: &types.Delete{Objects: objects, Quiet: aws.Bool(true)}})
	if err != nil {
		// Older gateways may refuse the SDK's multi-delete checksum.
		// They still support deleting the validated objects one at a time.
		var api smithy.APIError
		if s3OperationUnavailable(err) || (errors.As(err, &api) && api.ErrorCode() == "MissingContentMD5") {
			return errors.ErrUnsupported
		}
		return err
	}
	if len(result.Errors) > 0 {
		first := result.Errors[0]
		return fmt.Errorf("%d S3 deletions failed, first key %q: %s", len(result.Errors), aws.ToString(first.Key), aws.ToString(first.Code))
	}
	return nil
}

func BatchDeletion(b Backend) (BatchDeleter, bool) {
	if IsReadOnly(b) {
		return nil, false
	}
	batch, ok := physical(b).(BatchDeleter)
	return batch, ok
}
