package storage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// All clients for an endpoint, bucket and prefix share a local directory
// lock. A separate receipt for each token survives a crash. Missing receipts
// (including after cache eviction) cannot authorize automatic recovery.
func (b *S3Backend) writerDirectory() (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	scope := sha256.Sum256([]byte(b.endpoint + "\x00" + b.bucket + "\x00" + b.prefix))
	return filepath.Join(root, "erwtensoep", "writers", fmt.Sprintf("%x", scope)), nil
}

func (b *S3Backend) localWriterLock(inspect bool) (*os.File, error) {
	path, err := b.writerDirectory()
	if err != nil {
		return nil, err
	}
	mode := unix.LOCK_SH
	if !inspect {
		mode = unix.LOCK_EX
		if err := os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), path)
	if err := unix.Flock(fd, mode|unix.LOCK_NB); err != nil {
		dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrWriterBusy
		}
		return nil, err
	}
	return dir, nil
}

type writerReceipt struct {
	mu        sync.Mutex
	file      *os.File
	pending   int
	uncertain bool
}

func newReceipt(dir *os.File, claim WriterClaim) (*writerReceipt, error) {
	fd, err := unix.Openat(int(dir.Fd()), claim.ID, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), claim.ID)
	if _, err := f.WriteString("?" + claim.fingerprint()); err != nil {
		f.Close()
		_ = unix.Unlinkat(int(dir.Fd()), claim.ID, 0)
		return nil, err
	}
	return &writerReceipt{file: f}, nil
}

// Only trust regular files in the directory whose lock we hold.
func readReceipt(dir *os.File, claim WriterClaim) (byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), claim.ID, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), claim.ID)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 1+2*sha256.Size {
		return 0, errors.New("invalid S3 writer receipt")
	}
	var data [1 + 2*sha256.Size]byte
	if _, err := io.ReadFull(f, data[:]); err != nil || string(data[1:]) != claim.fingerprint() {
		return 0, errors.New("S3 writer receipt does not match claim")
	}
	return data[0], nil
}

// Persist the busy marker BEFORE sending a mutation. A crash during a
// request or an ambiguous transport failure leaves it in place. Only the
// last overlapping request can mark the writer idle.
func (r *writerReceipt) begin() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == 0 && !r.uncertain {
		if _, err := r.file.WriteAt([]byte("?"), 0); err != nil {
			return err
		}
		if err := r.file.Sync(); err != nil {
			return err
		}
	}
	r.pending++
	return nil
}

func (r *writerReceipt) end(confirmed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending--
	r.uncertain = r.uncertain || !confirmed
	if r.pending == 0 && !r.uncertain {
		// Losing this last write on reboot conservatively requires a
		// manual release. The next begin always syncs the busy marker.
		_, err := r.file.WriteAt([]byte("+"), 0)
		r.uncertain = err != nil
	}
}

// Track each HTTP attempt, including SDK retries and server-side copies.
// Context-scoped and encrypted views share this client.
type writerHTTP struct {
	*http.Client
	receipt atomic.Pointer[writerReceipt]
}

func (client *writerHTTP) Do(req *http.Request) (*http.Response, error) {
	r := client.receipt.Load()
	if r == nil || req.Method == http.MethodGet || req.Method == http.MethodHead {
		return client.Client.Do(req)
	}
	if err := r.begin(); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, fmt.Errorf("record pending S3 request: %w", err)
	}
	resp, err := client.Client.Do(req)
	if err != nil {
		r.end(false)
	} else if resp.ContentLength == 0 || resp.Body == http.NoBody {
		r.end(resp.StatusCode < 500 || resp.StatusCode == http.StatusNotImplemented)
	} else {
		// CopyObject can return headers while the operation is in progress.
		resp.Body = &writerResponse{ReadCloser: resp.Body, receipt: r, status: resp.StatusCode}
	}
	return resp, err
}

type writerResponse struct {
	io.ReadCloser
	receipt *writerReceipt
	status  int
	eof     bool
	once    sync.Once
}

func (body *writerResponse) Read(p []byte) (int, error) {
	n, err := body.ReadCloser.Read(p)
	if err == io.EOF {
		body.eof = true
	}
	return n, err
}

func (body *writerResponse) Close() error {
	err := body.ReadCloser.Close()
	body.once.Do(func() {
		body.receipt.end(err == nil && body.eof && (body.status < 500 || body.status == http.StatusNotImplemented))
	})
	return err
}
