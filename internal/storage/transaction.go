package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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

// Keep tagging PUT and CopyObject requests for compatibility. Only older
// staging journals without intent batches require a scan of these tags.
const ownerMetadata = "erwtensoep-transaction"

func (b *S3Backend) ForTransaction(id string) *S3Backend {
	writer := *b
	writer.transactionID = id
	return &writer
}

func (b *S3Backend) CreatedBy(id string) ([]string, error) {
	var keys []string
	for _, prefix := range []string{"blocks/", "blobs/", "entries/", "index/"} {
		err := b.ListBlobs(prefix, func(key string) error {
			object, err := b.objectKey(key)
			if err != nil {
				return err
			}
			out, err := b.client.HeadObject(b.ctx, &s3.HeadObjectInput{Bucket: &b.bucket, Key: &object})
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

var quotedObjectTag = regexp.MustCompile(`^"[0-9a-fA-F]+(-[0-9]+)?"$`)

// Hetzner's Ceph gateway returns quoted ETags on GET but compares
// If-Match on PUT with the bare value. Preserve the exact tag and scope
// this wire-format adjustment to that service. Never turn a tag into "*".
func (b *S3Backend) putIfMatch(etag string) string {
	endpoint, err := url.Parse(b.endpoint)
	if err == nil && strings.HasSuffix(strings.ToLower(endpoint.Hostname()), ".your-objectstorage.com") && quotedObjectTag.MatchString(etag) {
		return etag[1 : len(etag)-1]
	}
	return etag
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
		in.IfMatch = aws.String(b.putIfMatch(etag))
	}
	_, err = b.client.PutObject(b.ctx, in)
	var response *smithyhttp.ResponseError
	if errors.As(err, &response) {
		switch response.HTTPStatusCode() {
		case http.StatusPreconditionFailed, http.StatusConflict:
			return fmt.Errorf("S3 rejected conditional update of %s: %w", key, err)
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
	if b.transactionID == "" || (!archiveSection(section) && section != "index") {
		return nil
	}
	return map[string]string{ownerMetadata: b.transactionID}
}
