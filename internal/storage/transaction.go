package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"golang.org/x/sys/unix"
)

// JournalKey exists only between the first mutation and confirmed cleanup.
const JournalKey = ".erwtensoep.transaction"

// AppendIntent records the name before installing a new object. The complete
// header and the final publication plan use the normal atomic replacement path.
func (b *LocalBackend) AppendIntent(key string) error {
	f, err := os.OpenFile(filepath.Join(b.root, JournalKey), os.O_WRONLY|os.O_APPEND|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, key+"\n")
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Tag new S3 objects in their original PUT or CopyObject request. This avoids
// a separate remote journal append per block. A crash during staging is the
// only time recovery needs to look up individual ownership tags.
const ownerMetadata = "erwtensoep-transaction"

func (b *S3Backend) ForTransaction(id string) *S3Backend {
	writer := *b
	writer.transactionID = id
	return &writer
}

func (b *S3Backend) CreatedBy(id string) ([]string, error) {
	var keys []string
	for _, prefix := range []string{"blocks/", "blobs/", "entries/"} {
		err := b.ListBlobs(prefix, func(key string) error {
			object, err := b.objectKey(key)
			if err != nil {
				return err
			}
			out, err := b.client.HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: &b.bucket, Key: &object})
			if err != nil {
				return s3ObjectError("inspect staged object", key, err)
			}
			if out.Metadata[ownerMetadata] == id {
				keys = append(keys, key)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return keys, nil
}

type versionedReader struct {
	io.ReadCloser
	etag string
}

// ETag belongs to the same GET as the bytes being compared by the writer.
func ETag(r io.ReadCloser) string {
	if v, ok := r.(*versionedReader); ok {
		return v.etag
	}
	return ""
}

// PublishIndex adds a provider-side precondition to the exclusive writer
// protocol. Only an explicit "not implemented" permits a coordinated retry.
// A rejected condition, authorization error or lost response never does.
func (b *S3Backend) PublishIndex(key string, data []byte, exists bool, etag string) error {
	object, err := b.objectKey(key)
	if err != nil {
		return err
	}
	in := &s3.PutObjectInput{Bucket: &b.bucket, Key: &object, Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data)))}
	if !exists {
		in.IfNoneMatch = aws.String("*")
	} else if etag != "" {
		in.IfMatch = &etag
	}
	_, err = b.client.PutObject(context.Background(), in)
	var response *smithyhttp.ResponseError
	if errors.As(err, &response) {
		switch response.HTTPStatusCode() {
		case http.StatusPreconditionFailed, http.StatusConflict:
			return fmt.Errorf("repository index changed during publication: %w", err)
		case http.StatusNotImplemented:
			if in.IfNoneMatch != nil || in.IfMatch != nil {
				return ErrConditionsUnsupported
			}
		}
	}
	return s3ObjectError("publish", key, err)
}

var ErrConditionsUnsupported = errors.New("provider does not support conditional index updates")

func (b *S3Backend) metadataFor(key string) map[string]string {
	section, _, _ := strings.Cut(key, "/")
	if b.transactionID == "" || !archiveSection(section) {
		return nil
	}
	return map[string]string{ownerMetadata: b.transactionID}
}
