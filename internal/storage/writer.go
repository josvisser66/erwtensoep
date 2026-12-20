package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var ErrWriterBusy = errors.New("repository already has a writer")

// WriterLock is scoped to one repository, including when opened via another
// path, client or process. Release is called once, after all cleanup.
type WriterLock struct {
	Check   func() error
	Release func() error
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

const writerPrefix = ".erwtensoep-writers/"

// Each client publishes its own unique claim, then requires a strongly
// consistent listing containing only itself. Simultaneous claimants can both
// back off, but cannot both win. We never overwrite or expire another claim.
// This also coordinates S3 servers without conditional object creation.
func (b *S3Backend) LockWriter(ctx context.Context) (*WriterLock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scoped := *b
	scoped.ctx = ctx
	b = &scoped
	// A canceled request must still be able to check and release its own claim.
	cleanup := func(fn func(*S3Backend) error) error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		clone := *b
		clone.ctx = c
		return fn(&clone)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(nonce[:])
	key := writerPrefix + token
	unlock := func() error {
		if err := cleanup(func(client *S3Backend) error { return client.DeleteBlob(key) }); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("release S3 writer %s: %w", token, err)
		}
		return nil
	}
	if err := b.PutBlob(key, []byte(token)); err != nil {
		return nil, errors.Join(err, unlock())
	}
	found := false
	err := b.listPhysical(writerPrefix, func(name string, _ *int64) error {
		if name != key {
			return fmt.Errorf("%w (S3 claim %q)", ErrWriterBusy, strings.TrimPrefix(name, writerPrefix))
		}
		found = true
		return nil
	})
	if err == nil && !found {
		err = errors.New("S3 listing did not confirm writer ownership")
	}
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	return &WriterLock{Check: func() error {
		if ctx.Err() != nil {
			return cleanup(func(client *S3Backend) error { return client.checkWriter(token) })
		}
		return b.checkWriter(token)
	}, Release: unlock}, nil
}

func (b *S3Backend) checkWriter(token string) error {
	r, err := b.GetBlob(writerPrefix + token)
	if err != nil {
		return fmt.Errorf("check S3 writer %s: %w", token, err)
	}
	data, err := io.ReadAll(io.LimitReader(r, 33))
	if err = errors.Join(err, r.Close()); err != nil {
		return err
	}
	if string(data) != token {
		return errors.New("S3 writer ownership changed")
	}
	return nil
}

// ReleaseAbandonedWriter requires the exact unique claim from a stopped
// process. It can never remove a later writer's claim for the same prefix.
func (b *S3Backend) ReleaseAbandonedWriter(token string) error {
	if raw, err := hex.DecodeString(token); err != nil || len(raw) != 16 || token != strings.ToLower(token) {
		return errors.New("invalid S3 writer claim")
	}
	if err := b.checkWriter(token); err != nil {
		return err
	}
	return b.DeleteBlob(writerPrefix + token)
}
