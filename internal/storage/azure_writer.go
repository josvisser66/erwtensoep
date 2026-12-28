package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/lease"
)

const (
	azureLockKey     = ".erwtensoep-azure-lock"
	azureIndexKey    = "superblock.json.gz"
	azureLeasePeriod = 60 * time.Second
)

// The control blob survives release so a second writer can never acquire
// a different lock while a repository is being initialized. Also lease an
// existing index so the service itself rejects a stale publisher.
type azureLease struct {
	control, index *lease.BlobClient
	mu             sync.Mutex
	until          time.Time
	lost           error
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
}

func acquireAzureLease(ctx context.Context, c *blob.Client) (*lease.BlobClient, error) {
	client, err := lease.NewBlobClient(c, nil)
	if err != nil {
		return nil, azureError("create lease client", err)
	}
	_, err = client.AcquireLease(ctx, int32(azureLeasePeriod/time.Second), nil)
	if bloberror.HasCode(err, bloberror.LeaseAlreadyPresent, bloberror.LeaseIsBreakingAndCannotBeAcquired) {
		return nil, fmt.Errorf("%w (Azure blob lease)", ErrWriterBusy)
	}
	if err != nil {
		return nil, azureError("acquire lease", err)
	}
	return client, nil
}

func (b *AzureBackend) LockWriter(ctx context.Context) (*WriterLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.writer.Load() != nil {
		return nil, ErrWriterBusy
	}
	client, err := b.client()
	if err != nil {
		return nil, err
	}
	control := client.NewBlockBlobClient(b.prefix + azureLockKey)
	props, err := control.GetProperties(ctx, nil)
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		anyTag := azcore.ETag("*")
		_, err = control.Upload(ctx, streaming.NopCloser(bytes.NewReader(nil)), &blockblob.UploadOptions{
			AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &anyTag}},
		})
		if bloberror.HasCode(err, bloberror.BlobAlreadyExists, bloberror.ConditionNotMet) {
			return nil, ErrWriterBusy
		}
		if err != nil {
			return nil, azureError("create lock blob", err)
		}
	} else if err != nil {
		return nil, azureError("inspect lock blob", err)
	} else if props.ContentLength == nil || *props.ContentLength != 0 {
		return nil, errors.New("expected an empty Azure lock blob")
	}

	// Keep renewing through rollback, which may outlive the original context.
	w := &azureLease{until: time.Now().Add(azureLeasePeriod), done: make(chan struct{})}
	w.control, err = acquireAzureLease(ctx, client.NewBlobClient(b.prefix+azureLockKey))
	if err != nil {
		return nil, err
	}
	w.index, err = acquireAzureLease(ctx, client.NewBlobClient(b.prefix+azureIndexKey))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.Join(err, w.release())
	}
	w.ctx, w.cancel = context.WithCancel(context.WithoutCancel(ctx))
	if !time.Now().Before(w.until) || !b.writer.CompareAndSwap(nil, w) {
		w.cancel()
		return nil, errors.Join(ErrWriterBusy, w.release())
	}
	go w.renewLoop()
	return &WriterLock{Check: w.renew, Release: func() error {
		w.cancel()
		<-w.done
		err := w.release()
		b.writer.CompareAndSwap(w, nil)
		return err
	}}, nil
}

func (w *azureLease) renewLoop() {
	defer close(w.done)
	timer := time.NewTicker(azureLeasePeriod / 3)
	defer timer.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-timer.C:
			if w.renew() != nil {
				return
			}
		}
	}
}

func (w *azureLease) valid() error {
	if w.lost != nil {
		return w.lost
	}
	if w.ctx.Err() != nil || !time.Now().Before(w.until) {
		w.lost = errors.New("Azure writer lease expired or released")
		w.cancel()
	}
	return w.lost
}

// Fail closed on renewal errors. Never resume an old transaction after
// reacquiring a lease, even if the service would accept a late renewal.
func (w *azureLease) renew() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.valid(); err != nil {
		return err
	}
	start := time.Now()
	ctx, cancel := context.WithDeadline(w.ctx, minTime(w.until, start.Add(15*time.Second)))
	defer cancel()
	for _, client := range []*lease.BlobClient{w.control, w.index} {
		if client == nil {
			continue
		}
		if _, err := client.RenewLease(ctx, nil); err != nil {
			w.lost = azureError("renew writer lease", err)
			w.cancel()
			return w.lost
		}
	}
	if err := w.valid(); err != nil {
		return err
	}
	w.until = start.Add(azureLeasePeriod)
	return nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (w *azureLease) release() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var result error
	for _, client := range []*lease.BlobClient{w.index, w.control} {
		if client != nil {
			_, err := client.ReleaseLease(ctx, nil)
			result = errors.Join(result, azureError("release writer lease", err))
		}
	}
	return result
}

func (b *AzureBackend) writeContext() (context.Context, func(), error) {
	if err := b.ctx.Err(); err != nil {
		return nil, nil, err
	}
	w := b.writer.Load()
	if w == nil {
		return b.ctx, func() {}, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.valid(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(b.ctx)
	stop := context.AfterFunc(w.ctx, cancel)
	return ctx, func() { stop(); cancel() }, nil
}

func (b *AzureBackend) listLeases(ctx context.Context) ([]WriterClaim, error) {
	client, err := b.client()
	if err != nil {
		return nil, err
	}
	var active []WriterClaim
	for _, key := range []string{azureLockKey, azureIndexKey} {
		p, err := client.NewBlobClient(b.prefix+key).GetProperties(ctx, nil)
		if bloberror.HasCode(err, bloberror.BlobNotFound) {
			continue
		}
		if err != nil {
			return nil, azureError("inspect lease", err)
		}
		if p.LeaseStatus != nil && *p.LeaseStatus == "locked" {
			active = append(active, WriterClaim{ID: key, Status: "leased"})
		}
	}
	return active, nil
}
