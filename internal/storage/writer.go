package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

var ErrWriterBusy = errors.New("repository already has a writer")

// WriterLock is scoped to one repository, including when opened via another
// path, client or process. Release is called once, after all cleanup.
type WriterLock struct {
	Check         func() error
	Release       func() error
	Reclaimed     []string // Verified stale S3 claims removed while acquiring this lock.
	LocalStateDir string   // Keep the active receipt out of directory backups.
}

func (b *LocalBackend) LockWriter(ctx context.Context) (*WriterLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Lock the directory inode. Never unlink a lock file another writer might
	// already have open, and never leave lock files in an otherwise clean tar.
	dir, err := os.Open(b.root)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrWriterBusy
		}
		return nil, fmt.Errorf("lock repository directory: %w", err)
	}
	return &WriterLock{Check: func() error {
		locked, err := dir.Stat()
		if err != nil {
			return err
		}
		current, err := os.Stat(b.root)
		if err != nil {
			return err
		}
		if !os.SameFile(locked, current) {
			return errors.New("repository directory changed while locked")
		}
		return nil
	}, Release: dir.Close}, nil
}

func (b *MemoryBackend) LockWriter(ctx context.Context) (*WriterLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !b.writer.TryLock() {
		return nil, ErrWriterBusy
	}
	return &WriterLock{Check: func() error { return nil }, Release: func() error { b.writer.Unlock(); return nil }}, nil
}

func (*TarBackend) LockWriter(context.Context) (*WriterLock, error)      { return nil, ErrReadOnly }
func (*readOnlyBackend) LockWriter(context.Context) (*WriterLock, error) { return nil, ErrReadOnly }

// A local lock protects the proof of ownership across processes. The
// exclusive S3 claim is still required, including on hosts without a cache.
func (b *S3Backend) LockWriter(ctx context.Context) (*WriterLock, error) {
	return b.lockWriter(ctx, time.Now().UTC())
}

func (b *S3Backend) lockWriter(ctx context.Context, created time.Time) (*WriterLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scoped := *b
	scoped.ctx = ctx
	b = &scoped
	options, _ := ctx.Value(writerContextKey{}).(writerOptions)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	claim := newWriterClaim(hex.EncodeToString(nonce[:]), options.operation, created)
	key := writerPrefix + claim.ID
	dir, err := b.localWriterLock(false)
	if errors.Is(err, ErrWriterBusy) {
		tokens, _, listErr := b.writerTokens("")
		if listErr == nil && len(tokens) > 0 {
			return nil, writerBusy(tokens[0], "local lock held")
		}
		return nil, ErrWriterBusy
	}
	// A missing or unwritable cache disables automatic takeover. We can
	// still use the original S3 exclusion protocol in that environment.
	var receipt *writerReceipt
	if dir != nil && b.http != nil {
		receipt, err = newReceipt(dir, claim)
		if err != nil {
			dir.Close()
			return nil, fmt.Errorf("create S3 writer receipt: %w", err)
		}
		b.http.receipt.Store(receipt)
	}
	cleanup := func(fn func(*S3Backend) error) error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		clone := *b
		clone.ctx = c
		return fn(&clone)
	}
	unlock := func() error {
		err := cleanup(func(client *S3Backend) error { return client.DeleteBlob(key) })
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if receipt != nil {
			b.http.receipt.Store(nil)
			receipt.file.Close()
			if err == nil {
				_ = unix.Unlinkat(int(dir.Fd()), claim.ID, 0)
			}
		}
		if dir != nil {
			dir.Close()
		}
		if err != nil {
			return fmt.Errorf("release S3 writer %s: %w", claim.ID, err)
		}
		return nil
	}
	lock := &WriterLock{}
	if dir != nil {
		lock.LocalStateDir, _ = filepath.EvalSymlinks(dir.Name())
	}
	data, err := json.Marshal(claim)
	if err == nil {
		err = b.PutBlob(key, data)
	}
	if err == nil {
		lock.Reclaimed, err = b.confirmWriter(claim.ID, dir, options.recover)
	}
	if err != nil {
		return nil, errors.Join(err, unlock())
	}

	stop := b.startHeartbeat(claim, heartbeatInterval)
	lock.Check = func() error {
		if ctx.Err() != nil {
			return cleanup(func(client *S3Backend) error { return client.checkWriter(claim) })
		}
		return b.checkWriter(claim)
	}
	lock.Release = func() error {
		stop()
		return unlock()
	}
	return lock, nil
}

func writerBusy(token, status string) error {
	return fmt.Errorf("%w (S3 claim %q, %s)", ErrWriterBusy, token, status)
}

// First publish our unique claim, then list. Only reclaim a competing
// claim with local proof, re-read it before deletion, and require another
// exclusive listing before touching any repository data.
func (b *S3Backend) confirmWriter(token string, dir *os.File, allowRecovery bool) ([]string, error) {
	tokens, found, err := b.writerTokens(token)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("S3 listing did not confirm writer ownership")
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	if !allowRecovery || dir == nil {
		return nil, writerBusy(tokens[0], "recovery disabled or local proof unavailable")
	}
	var stale []WriterClaim
	for _, other := range tokens {
		c, _, err := b.readWriter(other)
		if err != nil {
			return nil, err
		}
		if status := c.status(dir, time.Now()); status != "stale" {
			return nil, writerBusy(other, status)
		}
		stale = append(stale, c)
	}
	for _, old := range stale {
		current, _, err := b.readWriter(old.ID)
		if err != nil {
			return nil, err
		}
		if current != old || current.status(dir, time.Now()) != "stale" {
			return nil, writerBusy(old.ID, "claim changed")
		}
		if err := b.DeleteBlob(writerPrefix + old.ID); err != nil {
			return nil, fmt.Errorf("release stale S3 claim %s: %w", old.ID, err)
		}
		_ = unix.Unlinkat(int(dir.Fd()), old.ID, 0)
	}
	_, err = b.confirmWriter(token, dir, false)
	return tokens, err
}

func (b *S3Backend) checkWriter(owner WriterClaim) error {
	c, _, err := b.readWriter(owner.ID)
	if err != nil {
		return err
	}
	if c.Status != "" || c.fingerprint() != owner.fingerprint() {
		return errors.New("S3 writer ownership changed")
	}
	return nil
}

// Never re-create a deleted claim. If conditional PUT or an ETag is
// unavailable the timestamp stays unchanged. Age alone never grants access.
func (b *S3Backend) heartbeat(owner WriterClaim) error {
	c, etag, err := b.readWriter(owner.ID)
	if err != nil {
		return err
	}
	if c.Status != "" || c.fingerprint() != owner.fingerprint() || etag == "" {
		return errors.New("cannot safely refresh S3 writer claim")
	}
	c.Heartbeat = time.Now().UTC()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return b.PublishIndex(writerPrefix+c.ID, data, true, etag)
}

func (b *S3Backend) startHeartbeat(c WriterClaim, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(b.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				req, finish := context.WithTimeout(ctx, interval)
				copy := *b
				copy.ctx = req
				err := copy.heartbeat(c)
				finish()
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrConditionsUnsupported) {
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// ReleaseAbandonedWriter remains an explicit operator action for legacy,
// foreign or unverifiable claims. Never override a held local writer lock.
func (b *S3Backend) ReleaseAbandonedWriter(token string) error {
	if !validToken(token) {
		return errors.New("invalid S3 writer claim")
	}
	dir, err := b.localWriterLock(false)
	if errors.Is(err, ErrWriterBusy) {
		return writerBusy(token, "local lock held")
	}
	if dir != nil {
		defer dir.Close()
	}
	c, _, err := b.readWriter(token)
	if err != nil {
		return err
	}
	if c.Status == "invalid" {
		return errors.New("S3 writer ownership changed")
	}
	if c.status(dir, time.Now()) == "active" {
		return writerBusy(token, "active")
	}
	if err := b.DeleteBlob(writerPrefix + token); err != nil {
		return err
	}
	if dir != nil {
		_ = unix.Unlinkat(int(dir.Fd()), token, 0)
	}
	return nil
}
