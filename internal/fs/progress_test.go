package fs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

func TestProgressCancelStagedMerge(t *testing.T) {
	for _, kind := range []string{"directory", "tar", "single_pass", "s3"} {
		t.Run(kind, func(t *testing.T) {
			var backend storage.Backend = storage.NewLocalBackend(t.TempDir())
			if kind == "s3" {
				_, backend = transactionS3(t)
			}
			opts := repoWithFile(t, backend, "existing", []byte("keep"))
			before := snapshotObjects(t, backend)
			dir := t.TempDir()
			content := strings.Repeat("x", BlockSize+42)
			if kind == "tar" || kind == "single_pass" {
				opts.SinglePass = kind == "single_pass"
				dir = writeTestTar(t, ".tar.gz", []tarTestEntry{tarFile("large", content)})
			} else if err := os.WriteFile(filepath.Join(dir, "large"), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opts.Context = ctx
			var blocks []progress.Event
			opts.Progress = func(e progress.Event) {
				if e.Phase == "read" {
					blocks = append(blocks, e)
					cancel()
				}
			}
			sb := openTransactionTest(t, &opts)
			if _, _, err := sb.Merge(dir); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRecovery) {
				t.Fatalf("cancel: %v", err)
			}
			if len(blocks) != 1 || blocks[0].Operation != "merge" || blocks[0].Bytes != BlockSize || blocks[0].Blocks != 1 || blocks[0].Path != "large" || blocks[0].Total != int64(len(content)) {
				t.Fatalf("unexpected progress: %+v", blocks)
			}
			if !reflect.DeepEqual(before, snapshotObjects(t, backend)) || len(sb.Entries) != 1 {
				t.Fatal("canceled merge changed repository or leaked a writer claim")
			}
			lock, err := backend.LockWriter(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := lock.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProgressCancelAfterCheckpoint(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := Options{ArchiveDir: root, MaxSize: math.MaxInt64, SuperblockWriteThreshold: 1, Context: ctx}
	opts.Progress = func(e progress.Event) {
		if e.Phase == "published" {
			cancel()
		}
	}
	sb := openTransactionTest(t, &opts)
	if _, _, err := sb.Merge(dir); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	reopened := Options{ArchiveDir: root}
	current := openTransactionTest(t, &reopened)
	if current.Generation != 1 || len(current.Entries) != 1 || current.Entries["a"] == nil {
		t.Fatal("cancellation lost a checkpoint or published more data")
	}
	checkMergedRepo(t, reopened)
}

func TestProgressRestoreCancelKeepsOriginal(t *testing.T) {
	opts := repoWithFile(t, storage.NewMemoryBackend(), "file", bytes.Repeat([]byte("a"), BlockSize+1))
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts.Context = ctx
	opts.Progress = func(e progress.Event) {
		if e.Phase == "restore_block" && e.Blocks == 1 && e.Bytes == BlockSize {
			cancel()
		}
	}
	sb := openTransactionTest(t, &opts)
	if n, err := sb.Restore([]string{"file"}, dir); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("restore: %d %v", n, err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "original" {
		t.Fatalf("existing output: %q, %v", data, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("temporary file leaked: %v %v", files, err)
	}
}

func TestProgressCancelRepositoryOperations(t *testing.T) {
	opts := repoWithFile(t, storage.NewMemoryBackend(), "file", []byte("body"))
	before := snapshotObjects(t, opts.Storage)
	for _, phase := range []string{"check", "verify_scan", "stored_size", "blobs", "version", "transfer", "move", "scan"} {
		t.Run(phase, func(t *testing.T) {
			o := opts
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o.Context = ctx
			o.Progress = func(e progress.Event) {
				if e.Phase == phase {
					cancel()
				}
			}
			sb := openTransactionTest(t, &o)
			var err error
			switch phase {
			case "check":
				_, err = CheckArchive(&o, nil)
			case "verify_scan":
				err = sb.Verify(false)
			case "stored_size":
				_, err = sb.Stats()
			case "blobs":
				err = RebuildSuperblock(&o)
			case "version", "transfer":
				src := repoWithFile(t, storage.NewMemoryBackend(), "other", []byte("another"))
				_, err = MergeRepositories(o, src, true, nil)
			case "move":
				err = sb.MovePath("file", "other", false)
			case "scan":
				_, err = CompareArchives(t.TempDir(), t.TempDir(), CompareOptions{Context: ctx, Events: o.Progress})
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrVerification) {
				t.Fatalf("%s: %v", phase, err)
			}
			if !reflect.DeepEqual(before, snapshotObjects(t, opts.Storage)) {
				t.Fatal("changed repository while canceling")
			}
		})
	}
}

func TestProgressInterruptDuringCleanupIsRecoverable(t *testing.T) {
	root := t.TempDir()
	opts := repoWithFile(t, storage.NewLocalBackend(root), "file", []byte("body"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts.Context = ctx
	opts.Progress = func(e progress.Event) {
		if e.Phase == "retire" {
			cancel()
		}
	}
	sb := openTransactionTest(t, &opts)
	if n, err := sb.RemovePaths([]string{"file"}); n != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRecovery) {
		t.Fatalf("remove: %d %v", n, err)
	}
	fresh := Options{ArchiveDir: root}
	if n, err := Recover(&fresh, ""); n != 3 || err != nil {
		t.Fatalf("recover: %d %v", n, err)
	}
	checkMergedRepo(t, fresh)
}

func TestProgressDryRunAndActualCounts(t *testing.T) {
	sb, opts := newTarArchive(t)
	dir := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("shared"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var complete []progress.Event
	opts.Progress = func(e progress.Event) {
		if e.Phase == "complete" {
			complete = append(complete, e)
		}
	}
	for _, dry := range []bool{true, false, false} {
		opts.DryRun = dry
		if _, failures, err := sb.Merge(dir); err != nil || failures != 0 {
			t.Fatalf("merge: %d %v", failures, err)
		}
	}
	if len(complete) != 3 || !complete[0].DryRun || complete[1].DryRun || complete[1].Entries != 2 ||
		complete[1].Blobs != 1 || complete[1].Blocks != 1 || complete[0].Bytes != complete[1].Bytes ||
		complete[2].Entries != 0 || complete[2].Bytes != 0 {
		t.Fatalf("counts: %+v", complete)
	}
}

func TestSuperblockProgress(t *testing.T) {
	for format, section := range []string{"records", "segments"} {
		t.Run(section, func(t *testing.T) {
			sb, opts := newTarArchive(t)
			if err := sb.SelectVersion(format); err != nil {
				t.Fatal(err)
			}
			src := writeTestTar(t, ".tar", []tarTestEntry{tarFile("one", "body")})
			if _, failed, err := sb.Merge(src); err != nil || failed != 0 {
				t.Fatalf("fixture: %d failures, %v", failed, err)
			}
			if format == 1 {
				if err := sb.CreateSnapshot("saved"); err != nil {
					t.Fatal(err)
				}
			}
			var events []progress.Event
			opts.Progress = func(e progress.Event) {
				if e.Phase == "load_index" {
					events = append(events, e)
				}
			}
			check := func(want []int64) {
				t.Helper()
				if len(events) != len(want)+2 || events[0].Section != "read" || events[0].Total != -1 || events[len(events)-1].Section != "end" {
					t.Fatalf("load boundaries: %+v", events)
				}
				for i, count := range want {
					e := events[i+1]
					// One file, one blob and one block. The catalog is separate.
					if e.Operation != "index" || e.Section != section || e.Count != count || e.Total != 3 {
						t.Fatalf("event %d: %+v", i, e)
					}
				}
				events = nil
			}
			want := []int64{0, 3}
			if format == 1 {
				want = []int64{0, 1, 2, 3}
			}
			openTransactionTest(t, opts)
			check(want)
			if format == 1 {
				opts.Snapshot = "saved"
				openTransactionTest(t, opts)
				check(want)
				// Opening a lazy version 1 view reads the root only.
				want = nil
			}
			if _, err := OpenIndex(opts); err != nil {
				t.Fatal(err)
			}
			check(want)
		})
	}
}

func TestSuperblockProgressCancelAndFailure(t *testing.T) {
	opts := repoWithFile(t, storage.NewMemoryBackend(), "one", []byte("a"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts.Context = ctx
	var sections []string
	opts.Progress = func(e progress.Event) {
		if e.Phase == "load_index" {
			sections = append(sections, e.Section)
			if e.Section == "records" {
				cancel()
			}
		}
	}
	if _, err := GetSuperblock(&opts); !errors.Is(err, context.Canceled) ||
		!reflect.DeepEqual(sections, []string{"read", "records", "end"}) {
		t.Fatalf("cancellation: %v, %v", err, sections)
	}
	sections = nil
	b := storage.NewMemoryBackend()
	if err := b.PutBlob("superblock.json.gz", []byte("bad data")); err != nil {
		t.Fatal(err)
	}
	opts.Storage, opts.Context = b, nil
	if _, err := GetSuperblock(&opts); err == nil || !reflect.DeepEqual(sections, []string{"read", "end"}) {
		t.Fatalf("bad index: %v, %v", err, sections)
	}
}

func TestSuperblockProgressReadBytes(t *testing.T) {
	b := storage.NewMemoryBackend()
	opts := repoWithFile(t, b, "one", []byte("data"))
	// Use the read-only plain JSON fallback with enough whitespace to cross
	// two reporting intervals, without materializing a large archive.
	sb := openTransactionTest(t, &opts)
	data, err := json.Marshal(sb)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob("superblock.json", append(bytes.Repeat([]byte(" "), 2<<20), data...)); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBlob("superblock.json.gz"); err != nil {
		t.Fatal(err)
	}
	opts.ReadOnly = true
	var reads []uint64
	opts.Progress = func(e progress.Event) {
		if e.Phase == "load_index" && e.Section == "read" && e.Bytes > 0 {
			reads = append(reads, e.Bytes)
		}
	}
	openTransactionTest(t, &opts)
	if len(reads) != 2 || reads[0] < 1<<20 || reads[1] < 2<<20 {
		t.Fatalf("read progress: %v", reads)
	}
}
