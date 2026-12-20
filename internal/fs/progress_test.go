package fs

import (
	"bytes"
	"context"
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
