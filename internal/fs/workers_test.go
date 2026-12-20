package fs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// Hold the first block operation until a second actually starts. No timing
// assumption about local I/O or compression speed is needed to prove overlap.
type overlapBackend struct {
	storage.Backend
	reads               bool
	mu                  sync.Mutex
	active, peak, calls int
	ready               chan struct{}
}

func (b *overlapBackend) enter() error {
	b.mu.Lock()
	b.calls++
	b.active++
	b.peak = max(b.peak, b.active)
	if b.calls == 2 {
		close(b.ready)
	}
	b.mu.Unlock()
	select {
	case <-b.ready:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("no overlapping block requests")
	}
}

func (b *overlapBackend) leave() {
	b.mu.Lock()
	b.active--
	b.mu.Unlock()
}

func (b *overlapBackend) GetBlob(key string) (io.ReadCloser, error) {
	if b.reads && strings.HasPrefix(key, "blocks/") {
		defer b.leave()
		if err := b.enter(); err != nil {
			return nil, err
		}
	}
	return b.Backend.GetBlob(key)
}

func (b *overlapBackend) PutBlob(key string, data []byte) error {
	if !b.reads && strings.HasPrefix(key, "blocks/") {
		defer b.leave()
		if err := b.enter(); err != nil {
			return err
		}
	}
	return b.Backend.PutBlob(key, data)
}

func (b *overlapBackend) check(t *testing.T, want int) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.peak != 2 || b.active != 0 || b.calls != want {
		t.Fatalf("peak=%d active=%d calls=%d, want 2, 0, %d", b.peak, b.active, b.calls, want)
	}
}

func TestParallelMergeAndVerify(t *testing.T) {
	t.Parallel()
	var data []byte
	for _, c := range []byte("abccda") {
		data = append(data, bytes.Repeat([]byte{c}, BlockSize)...)
	}
	data = append(data, "tail"...)
	for _, mode := range []string{"directory", "tar", "single-pass-gzip"} {
		t.Run(mode, func(t *testing.T) {
			sb, opts := newTarArchive(t)
			opts.Workers = 2
			writes := &overlapBackend{Backend: opts.Storage, ready: make(chan struct{})}
			sb.storage = writes
			var source string
			switch mode {
			case "directory":
				source = t.TempDir()
				if err := os.WriteFile(filepath.Join(source, "file"), data, 0600); err != nil {
					t.Fatal(err)
				}
			case "tar":
				source = writeTestTar(t, ".tar", []tarTestEntry{tarFile("file", string(data))})
			default:
				opts.SinglePass = true
				source = writeTestTar(t, ".tar.gz", []tarTestEntry{tarFile("file", string(data))})
			}
			var reads []uint64
			opts.Progress = func(e progress.Event) {
				if e.Phase == "read" && e.Operation == "merge" {
					reads = append(reads, e.Bytes)
				}
			}
			if n, f, err := sb.Merge(source); err != nil || n != 1 || f != 0 {
				t.Fatalf("merge: %d, %d, %v", n, f, err)
			}
			writes.check(t, 5)
			if len(sb.Blocks) != 5 || len(reads) != 7 {
				t.Fatalf("blocks=%d read progress=%v", len(sb.Blocks), reads)
			}
			for i, n := range reads {
				if n != uint64(min((i+1)*BlockSize, len(data))) {
					t.Fatalf("unordered read progress %v", reads)
				}
			}
			file := getSingleRegularFile(t, sb, "file")
			got, err := restoreFromBlob(sb, file.BlobID)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("round trip: %d bytes, %v", len(got), err)
			}
			checkMergedRepo(t, *opts)
			probe := &overlapBackend{Backend: opts.Storage, reads: true, ready: make(chan struct{})}
			sb.storage = probe
			if err := sb.Verify(true); err != nil || probe.calls != 0 {
				t.Fatalf("shallow check made %d reads, %v", probe.calls, err)
			}
			if err := sb.Verify(false); err != nil {
				t.Fatal(err)
			}
			probe.check(t, 5)
		})
	}
}

func TestParallelVerifyCollectsCorruption(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	f.opts.Workers = 3
	var want, got []string
	for _, s := range []string{"one", "two", "three", "four"} {
		id := f.block(s)
		f.entry(s, f.blob(id), 100)
		if s != "two" {
			key := "blocks/" + id
			want = append(want, key)
			if err := f.sb.storage.PutBlob(key, []byte("corrupt")); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.opts.Progress = func(e progress.Event) {
		if e.Phase == "corrupt" {
			got = append(got, e.Path)
		}
	}
	slices.Sort(want)
	if err := f.sb.Verify(false); !errors.Is(err, ErrVerification) || !slices.Equal(got, want) {
		t.Fatalf("corrupt %v, want %v: %v", got, want, err)
	}
}

func TestParallelMergeRepoAcrossFiles(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		f.entry(name, f.blob(f.block(name)), 100)
	}
	f.entry("copy", f.blob(f.block("a")), 100)
	f.write()
	writes := &overlapBackend{Backend: storage.NewMemoryBackend(), ready: make(chan struct{})}
	dst := Options{ArchiveDir: t.TempDir(), Storage: writes, Workers: 2, DryRun: true}
	dry, err := MergeRepositories(dst, *f.opts, true, nil)
	if err != nil || dry.Entries != 6 || dry.Blobs != 5 || dry.Blocks != 5 || dry.StoredBytes == 0 || dry.TransferBytes != dry.StoredBytes || len(snapshotObjects(t, writes)) != 0 {
		t.Fatalf("dry run: %+v, %v", dry, err)
	}
	dst.DryRun = false
	var counts []int
	got, err := MergeRepositories(dst, *f.opts, true, func(p MergeRepoProgress) {
		if p.Entry == nil {
			counts = append(counts, p.Blocks)
		}
	})
	writes.check(t, 5)
	dry.StoredBytes, dry.TransferBytes = 0, 0
	if err != nil || got != dry || !slices.Equal(counts, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("merge: %+v, %v, progress %v", got, err, counts)
	}
	checkMergedRepo(t, dst)
}

func TestParallelMergeRepoRollback(t *testing.T) {
	for _, mode := range []string{"write failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			server, b := transactionS3(t)
			dst := repoWithFile(t, b, "original", []byte("original"))
			dst.Workers = 3
			before := server.Snapshot()
			var payload []byte
			for _, c := range []byte("abcd") {
				payload = append(payload, bytes.Repeat([]byte{c}, BlockSize)...)
			}
			src := repoWithFile(t, storage.NewMemoryBackend(), "large", payload)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dst.Context = ctx
			id := checkHash(payload[:BlockSize])
			if mode == "write failure" {
				server.Fail("PUT", "test/blocks/"+id[:4]+"/"+id[4:8]+"/"+id[8:12]+"/"+id[12:], "AccessDenied", 403)
			} else {
				dst.Progress = func(e progress.Event) {
					if e.Phase == "transfer" {
						cancel()
					}
				}
			}
			_, err := MergeRepositories(dst, src, true, nil)
			if mode == "cancel" && !errors.Is(err, context.Canceled) || mode == "write failure" && (err == nil || !strings.Contains(err.Error(), id)) {
				t.Fatalf("unexpected result: %v", err)
			}
			if !reflect.DeepEqual(before, server.Snapshot()) {
				t.Fatal("failed transfer left staged objects or changed destination")
			}
			checkMergedRepo(t, src)
		})
	}
}

func TestParallelMergeDiscardsOnlyFailedFile(t *testing.T) {
	t.Parallel()
	sb, opts := newTarArchive(t)
	opts.Workers = 3
	opts.SuperblockWriteThreshold = 1
	source := t.TempDir()
	failed := bytes.Repeat([]byte("a"), BlockSize)
	good := bytes.Repeat([]byte("b"), BlockSize)
	badFile := bytes.Join([][]byte{failed, good, []byte("unused")}, nil)
	for name, data := range map[string][]byte{"1-bad": badFile, "2-good": good} {
		if err := os.WriteFile(filepath.Join(source, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	failedKey := "blocks/" + checkHash(failed)
	sb.storage = &tarWriteBackend{Backend: opts.Storage, beforeWrite: func(key string) error {
		if key == failedKey {
			return errors.New("injected PUT failure")
		}
		return nil
	}}
	if n, failures, err := sb.Merge(source); err != nil || n != 1 || failures != 1 {
		t.Fatalf("merge: %d, %d, %v", n, failures, err)
	}
	if len(sb.Entries) != 1 || sb.Entries["2-good"] == nil || len(sb.Blocks) != 1 || sb.Blocks[checkHash(good)] == nil {
		t.Fatal("unexpected index after a partial merge")
	}
	checkMergedRepo(t, *opts)
}
