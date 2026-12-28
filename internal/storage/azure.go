package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

// AzureBackend stores an archive in one container, sharing the client and
// current lease across the context-scoped views used for work and cleanup.
type AzureBackend struct {
	ctx                        context.Context
	account, container, prefix string
	tier                       *blob.AccessTier
	client                     func() (*container.Client, error)
	writer                     *atomic.Pointer[azureLease]
}

func NewAzureBackend(location string, opts AzureOptions) (*AzureBackend, error) {
	account, name, prefix, err := ParseAzureArchive(location)
	if err != nil {
		return nil, err
	}
	a := opts.Accounts[account]
	if err := a.Validate(account); err != nil {
		return nil, err
	}
	if prefix != "" {
		prefix += "/"
	}
	return &AzureBackend{
		ctx:       context.Background(),
		account:   account,
		container: name,
		prefix:    prefix,
		tier:      a.dataTier(),
		client:    sync.OnceValues(func() (*container.Client, error) { return a.client(account, name) }),
		writer:    new(atomic.Pointer[azureLease]),
	}, nil
}

// The SDK's raw errors may include a signed request URL, headers or response
// body. Expose just the operation, HTTP status and service error code.
var azureCode = regexp.MustCompile(`^[a-zA-Z0-9]{1,80}$`)

func azureError(op string, err error) error {
	if err == nil {
		return nil
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return fmt.Errorf("Azure %s: %w", op, cause)
		}
	}
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return fmt.Errorf("Azure %s: %w", op, os.ErrNotExist)
	}
	var r *azcore.ResponseError
	if errors.As(err, &r) {
		code := r.ErrorCode
		if !azureCode.MatchString(code) {
			code = "service error"
		}
		return fmt.Errorf("Azure %s: HTTP %d (%s)", op, r.StatusCode, code)
	}
	return fmt.Errorf("Azure %s failed (%T), check the endpoint and credentials", op, err)
}

type azureBody struct{ io.ReadCloser }

func (r azureBody) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err == io.EOF {
		return n, err
	}
	return n, azureError("download", err)
}

func (r azureBody) Close() error { return azureError("close download", r.ReadCloser.Close()) }

func (b *AzureBackend) objectKey(key string) (string, error) {
	if key == azureLockKey {
		return "", pathInvalid("key", key)
	}
	return remoteObjectKey(b.prefix, key)
}

func (b *AzureBackend) getPhysical(name string) (io.ReadCloser, error) {
	client, err := b.client()
	if err != nil {
		return nil, err
	}
	out, err := client.NewBlobClient(name).DownloadStream(b.ctx, nil)
	if err != nil {
		return nil, azureError("download", err)
	}
	if out.ETag == nil || *out.ETag == "" {
		out.Body.Close()
		return nil, errors.New("Azure download missing ETag")
	}
	return &versionedReader{azureBody{out.Body}, string(*out.ETag)}, nil
}

func (b *AzureBackend) GetBlob(key string) (io.ReadCloser, error) {
	name, err := b.objectKey(key)
	if err != nil {
		return nil, err
	}
	return b.getPhysical(name)
}

func (b *AzureBackend) BlobSize(key string) (int64, error) {
	name, err := b.objectKey(key)
	if err != nil {
		return 0, err
	}
	client, err := b.client()
	if err != nil {
		return 0, err
	}
	out, err := client.NewBlobClient(name).GetProperties(b.ctx, nil)
	if err != nil {
		return 0, azureError("stat", err)
	}
	if out.ContentLength == nil || *out.ContentLength < 0 {
		return 0, errors.New("Azure blob missing length")
	}
	return *out.ContentLength, nil
}

func (b *AzureBackend) PutBlob(key string, data []byte) error {
	return b.put(key, data, nil)
}

func (b *AzureBackend) PublishIndex(key string, data []byte, exists bool, etag string) error {
	tag := azcore.ETag(etag)
	cond := &blob.ModifiedAccessConditions{}
	if exists {
		if tag == "" || tag == "*" {
			return errors.New("Azure index update requires a specific ETag")
		}
		cond.IfMatch = &tag
	} else {
		tag = "*"
		cond.IfNoneMatch = &tag
	}
	return b.put(key, data, cond)
}

func (b *AzureBackend) put(key string, data []byte, modified *blob.ModifiedAccessConditions) error {
	name, err := b.objectKey(key)
	if err != nil {
		return err
	}
	client, err := b.client()
	if err != nil {
		return err
	}
	ctx, finish, err := b.writeContext()
	if err != nil {
		return err
	}
	defer finish()
	conditions := &blob.AccessConditions{ModifiedAccessConditions: modified}
	if w := b.writer.Load(); w != nil && key == azureIndexKey && w.index != nil {
		conditions.LeaseAccessConditions = &blob.LeaseAccessConditions{LeaseID: w.index.LeaseID()}
	}
	opts := &blockblob.UploadOptions{AccessConditions: conditions}
	if strings.HasPrefix(key, "blocks/") {
		opts.Tier = b.tier
	}
	_, err = client.NewBlockBlobClient(name).Upload(ctx, streaming.NopCloser(bytes.NewReader(data)), opts)
	return azureError("upload "+key, err)
}

func (b *AzureBackend) DeleteBlob(key string) error {
	name, err := b.objectKey(key)
	if err != nil {
		return err
	}
	return b.deletePhysical(name)
}

func (b *AzureBackend) deletePhysical(name string) error {
	client, err := b.client()
	if err != nil {
		return err
	}
	ctx, finish, err := b.writeContext()
	if err != nil {
		return err
	}
	defer finish()
	_, err = client.NewBlobClient(name).Delete(ctx, nil)
	return azureError("delete", err)
}

// Validate the entire list before sending any deletions. Azure batches
// are non-atomic, so a missing reply or failed item must keep the journal.
func (b *AzureBackend) DeleteBatch(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		name, err := b.objectKey(k)
		if err != nil {
			return err
		}
		names[i] = name
	}
	client, err := b.client()
	if err != nil {
		return err
	}
	for len(names) > 0 {
		n := min(256, len(names))
		batch, err := client.NewBatchBuilder()
		if err != nil {
			return azureError("prepare batch", err)
		}
		for _, name := range names[:n] {
			if err := batch.Delete(name, nil); err != nil {
				return azureError("prepare delete", err)
			}
		}
		ctx, finish, err := b.writeContext()
		if err != nil {
			return err
		}
		resp, err := client.SubmitBatch(ctx, batch, nil)
		finish()
		if err != nil {
			var r *azcore.ResponseError
			if errors.As(err, &r) && (r.StatusCode == http.StatusNotImplemented || r.StatusCode == http.StatusMethodNotAllowed ||
				r.ErrorCode == "UnsupportedQueryParameter" || r.ErrorCode == "AuthorizationPermissionMismatch") {
				return errors.ErrUnsupported
			}
			return azureError("batch delete", err)
		}
		if len(resp.Responses) != n {
			return errors.New("incomplete Azure batch delete response")
		}
		seen := make([]bool, n)
		for _, item := range resp.Responses {
			if item == nil || item.ContentID == nil || *item.ContentID < 0 || *item.ContentID >= n || seen[*item.ContentID] {
				return errors.New("invalid Azure batch delete result")
			}
			seen[*item.ContentID] = true
			if err := azureError("batch delete item", item.Error); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		names = names[n:]
	}
	return nil
}

func (b *AzureBackend) listPhysical(prefix string, fn func(string, *int64) error) error {
	client, err := b.client()
	if err != nil {
		return err
	}
	full := b.prefix + prefix
	pager := client.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &full})
	seen := make(map[string]bool)
	for pager.More() {
		page, err := pager.NextPage(b.ctx)
		if err != nil {
			if bloberror.HasCode(err, bloberror.AuthorizationPermissionMismatch) {
				return fmt.Errorf("Azure list permission denied: %w", errors.ErrUnsupported)
			}
			return azureError("list", err)
		}
		if page.Segment == nil {
			return errors.New("Azure listing missing segment")
		}
		if marker := page.NextMarker; marker != nil && *marker != "" {
			if seen[*marker] {
				return errors.New("repeated Azure continuation token")
			}
			seen[*marker] = true
		}
		for _, item := range page.Segment.BlobItems {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			if item == nil || item.Name == nil || !strings.HasPrefix(*item.Name, full) || item.Properties == nil ||
				item.Properties.ContentLength == nil || *item.Properties.ContentLength < 0 {
				return errors.New("invalid Azure listing or blob outside requested prefix")
			}
			name := strings.TrimPrefix(*item.Name, b.prefix)
			if name == azureLockKey && *item.Properties.ContentLength == 0 {
				continue
			}
			if err := fn(name, item.Properties.ContentLength); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *AzureBackend) ListBlobs(prefix string, fn func(string) error) error {
	return listRemoteKeys(b, prefix, fn)
}

func (b *AzureBackend) StreamKeys(prefix string, fn func(string) error) error {
	return listRemoteObjects(b, prefix, func(key string, _ *int64) error { return fn(key) })
}

func (b *AzureBackend) ListBlobSizes(prefix string, fn func(string, int64) error) error {
	return listRemoteObjects(b, prefix, func(key string, size *int64) error { return fn(key, *size) })
}

func (b *AzureBackend) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	return "", b.listPhysical("", func(name string, size *int64) error {
		return visit(ArchiveObject{Name: name, Type: ArchiveRegular, Size: *size, Open: func() (io.ReadCloser, error) {
			return b.getPhysical(b.prefix + name)
		}})
	})
}

func (b *AzureBackend) InspectArchive() (*Inventory, error) { return inspectRemoteArchive(b) }

func (b *AzureBackend) PruneEmptyArchiveDirs() (int, error) { return 0, nil }

func (b *AzureBackend) RemoveInvalidArchivePath(name string) error {
	section, _, _ := strings.Cut(name, "/")
	if _, valid := canonicalRemoteObject(name); valid || !archiveSection(section) || !strings.Contains(name, "/") {
		return pathInvalid("repair", name)
	}
	return b.deletePhysical(b.prefix + name)
}
