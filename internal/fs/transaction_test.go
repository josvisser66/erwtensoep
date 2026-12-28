package fs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func openTransactionTest(t *testing.T, opts *Options) *Superblock {
	t.Helper()
	sb, err := GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

// The child has its own file descriptors. Exit without running any deferred
// cleanup to model a process stopped after installation but before commit.
func TestTransactionProcess(t *testing.T) {
	const key = "ERWTENSOEP_TEST_TRANSACTION_ROOT"
	if root := os.Getenv(key); root != "" {
		sb := openTransactionTest(t, &Options{ArchiveDir: root})
		tx, err := sb.beginTransaction(context.Background())
		if os.Getenv("ERWTENSOEP_TEST_BUSY") == "yes" {
			if !errors.Is(err, storage.ErrWriterBusy) {
				t.Fatalf("second writer got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		data := []byte("in flight")
		if _, err := tx.work.storeBlock(checkHash(data), data); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	root := t.TempDir()
	opts := repoWithFile(t, storage.NewLocalBackend(root), "original", []byte("keep"))
	before := snapshotObjects(t, opts.Storage)
	child := func(busy string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestTransactionProcess$")
		cmd.Env = append(os.Environ(), key+"="+root, "ERWTENSOEP_TEST_BUSY="+busy)
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child: %v\n%s", err, data)
		}
	}
	lock, err := opts.Storage.LockWriter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	child("yes")
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	child("no")
	sb := openTransactionTest(t, &opts)
	if sb.Entries["original"] == nil {
		t.Fatal("lost the active index")
	}
	if _, err := sb.Remove([]string{"original"}); !errors.Is(err, ErrRecovery) {
		t.Fatalf("remove: %v", err)
	}
	if err := RebuildSuperblock(&opts); !errors.Is(err, ErrRecovery) {
		t.Fatalf("rebuild: %v", err)
	}
	r, err := CheckArchive(&opts, nil)
	if err != nil || !errors.Is(r.Repair(), ErrRecovery) {
		t.Fatalf("fsck allowed repair with pending journal: %v", err)
	}
	if n, err := Recover(&opts, ""); n != 1 || err != nil {
		t.Fatalf("recover: %d %v", n, err)
	}
	if n, err := Recover(&opts, ""); n != 0 || err != nil {
		t.Fatalf("second recover: %d %v", n, err)
	}
	if !reflect.DeepEqual(before, snapshotObjects(t, opts.Storage)) {
		t.Fatal("recovery did not restore the original repository")
	}
	checkMergedRepo(t, opts)
}

func TestTransactionExclusionAndStaleSnapshots(t *testing.T) {
	for _, store := range []storage.Backend{storage.NewMemoryBackend(), storage.NewLocalBackend(t.TempDir())} {
		opts := repoWithFile(t, store, "name", []byte("old"))
		sb := openTransactionTest(t, &opts)
		stale := openTransactionTest(t, &opts)
		source := repoWithFile(t, storage.NewMemoryBackend(), "other", []byte("another"))
		writes := []func() error{
			stale.Write,
			func() error { _, _, err := stale.Merge(t.TempDir()); return err },
			func() error { return stale.MovePath("name", "renamed", false) },
			func() error { _, err := stale.RemovePaths([]string{"name"}); return err },
		}
		lock, err := store.LockWriter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, write := range writes {
			if err := write(); !errors.Is(err, storage.ErrWriterBusy) {
				t.Fatalf("write while locked: %v", err)
			}
		}
		if _, err := MergeRepositories(opts, source, false, nil); !errors.Is(err, storage.ErrWriterBusy) {
			t.Fatalf("merge_repo: %v", err)
		}
		preview := opts
		preview.DryRun = true
		if r, err := MergeRepositories(preview, source, false, nil); err != nil || r.Entries != 1 {
			t.Fatalf("preview: %+v %v", r, err)
		}
		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
		if err := sb.MovePath("name", "actual", false); err != nil {
			t.Fatal(err)
		}
		before := snapshotObjects(t, store)
		for _, write := range writes {
			if err := write(); !errors.Is(err, ErrChanged) {
				t.Fatalf("stale write: %v", err)
			}
		}
		if !reflect.DeepEqual(before, snapshotObjects(t, store)) {
			t.Fatal("stale writer modified the repository")
		}
		checkMergedRepo(t, opts)
	}
}

func TestTransactionRejectsChangedIndexDuringBackup(t *testing.T) {
	b := storage.NewMemoryBackend()
	opts := repoWithFile(t, b, "file", []byte("payload"))
	sb := openTransactionTest(t, &opts)
	// Same generation and timestamp, different stored bytes.
	alternate, err := readRawObject(b, sb.sbFile)
	if err != nil {
		t.Fatal(err)
	}
	alternate[9] ^= 1 // gzip OS field
	sb.storage = &tarWriteBackend{Backend: b, beforeWrite: func(key string) error {
		if key == sb.sbFile+".bak" {
			return b.PutBlob(sb.sbFile, alternate)
		}
		return nil
	}}
	if _, err := sb.RemovePaths([]string{"file"}); !errors.Is(err, ErrChanged) {
		t.Fatalf("concurrent replacement: %v", err)
	}
	current, err := readRawObject(b, sb.sbFile)
	if err != nil || !bytes.Equal(current, alternate) {
		t.Fatalf("overwrote newer index: %v", err)
	}
	checkMergedRepo(t, opts)
}

func TestTransactionFileFailuresAndCheckpoints(t *testing.T) {
	for _, threshold := range []int64{1, math.MaxInt64} {
		sb, opts := newTarArchive(t)
		dir := t.TempDir()
		for _, name := range []string{"a", "b", "c"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		opts.SuperblockWriteThreshold = threshold
		var entries int
		sb.storage = &tarWriteBackend{Backend: opts.Storage, beforeWrite: func(key string) error {
			if strings.HasPrefix(key, "entries/") {
				entries++
				if entries == 2 {
					return errors.New("disk full")
				}
			}
			return nil
		}}
		if n, failures, err := sb.Merge(dir); n != 2 || failures != 1 || err != nil {
			t.Fatalf("partial merge: %d %d %v", n, failures, err)
		}
		fresh := openTransactionTest(t, opts)
		if fresh.Entries["a"] == nil || fresh.Entries["c"] == nil || len(fresh.Entries) != 2 || len(fresh.Blocks) != 2 || len(fresh.Blobs) != 2 {
			t.Fatal("partial file leaked into a checkpoint")
		}
		checkMergedRepo(t, *opts)
	}
}

func TestTransactionRecoveryRejectsUnsafeJournal(t *testing.T) {
	root := t.TempDir()
	b := storage.NewLocalBackend(root)
	opts := repoWithFile(t, b, "name", []byte("original"))
	sb := openTransactionTest(t, &opts)
	var indexed string
	for id := range sb.Blocks {
		indexed = "blocks/" + id
	}
	outside := t.TempDir()
	id := "abcdef9876543210"
	if err := storage.NewLocalBackend(outside).PutBlob("blocks/"+id, []byte("outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "blocks", "abcd"), filepath.Join(root, "blocks", "abcd")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"blocks/../../keep", indexed, "superblock.json.gz", "blocks/" + id} {
		plan := journal{ID: strings.Repeat("1", 32), Base: sb.indexID, Created: []string{key}}
		data, _ := json.Marshal(plan)
		if err := b.PutBlob(storage.JournalKey, append(data, '\n')); err != nil {
			t.Fatal(err)
		}
		if _, err := Recover(&opts, ""); err == nil {
			t.Fatalf("accepted unsafe journal key %q", key)
		}
		if err := checkPending(b); !errors.Is(err, ErrRecovery) {
			t.Fatalf("lost unsafe journal: %v", err)
		}
	}
	if _, err := b.BlobSize(indexed); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.NewLocalBackend(outside).BlobSize("blocks/" + id); err != nil {
		t.Fatal(err)
	}
}

func transactionS3(t *testing.T) (*s3test.Server, *storage.S3Backend) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	t.Setenv("AWS_SESSION_TOKEN", "")
	server := s3test.New(t)
	b, err := storage.NewS3Backend("s3://bucket/test", server.URL, "test-region-1")
	if err != nil {
		t.Fatal(err)
	}
	return server, b
}

func TestS3WriterReceiptExcludedFromMerge(t *testing.T) {
	_, b := transactionS3(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if err := os.WriteFile(filepath.Join(home, "backup"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Options{ArchiveDir: t.TempDir(), Storage: b, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	sb := openTransactionTest(t, &opts)
	if n, failed, err := sb.Merge(home); err != nil || n != 1 || failed != 0 || len(sb.Entries) != 1 || sb.Entries["backup"] == nil {
		t.Fatalf("merge of home included temporary writer state: %d %d %v %+v", n, failed, err, sb.Entries)
	}
}

func TestTransactionS3ClaimRecovery(t *testing.T) {
	server, b := transactionS3(t)
	opts := repoWithFile(t, b, "original", []byte("keep"))
	before := server.Snapshot()
	tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("staged")
	if _, err := tx.work.storeBlock(checkHash(data), data); err != nil {
		t.Fatal(err)
	}
	if err := tx.flushPending(); err != nil {
		t.Fatal(err)
	}
	var token string
	for key := range server.Snapshot() {
		if strings.HasPrefix(key, "test/.erwtensoep-writers/") {
			token = strings.TrimPrefix(key, "test/.erwtensoep-writers/")
		}
	}
	other, err := storage.NewS3Backend("s3://bucket/test", server.URL, "test-region-1")
	if err != nil {
		t.Fatal(err)
	}
	opts.Storage = other
	if _, err := Recover(&opts, ""); !errors.Is(err, storage.ErrWriterBusy) || token == "" || !strings.Contains(err.Error(), token) {
		t.Fatalf("busy writer: %v", err)
	}
	if _, err := Recover(&opts, "../wrong"); err == nil {
		t.Fatal("accepted malformed claim")
	}
	if _, err := Recover(&opts, strings.Repeat("0", 32)); err == nil {
		t.Fatal("released different claim")
	}
	if _, err := Recover(&opts, token); !errors.Is(err, storage.ErrWriterBusy) {
		t.Fatalf("manual release bypassed a live local writer: %v", err)
	}
	// Leave the journal behind and simulate a stopped legacy writer. Its
	// token-only claim must still require and accept the exact release ID.
	if err := tx.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob(".erwtensoep-writers/"+token, []byte(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := Recover(&opts, ""); !errors.Is(err, storage.ErrWriterBusy) {
		t.Fatalf("released legacy claim automatically: %v", err)
	}
	if n, err := Recover(&opts, token); err != nil || n != 1 {
		t.Fatalf("recover interrupted S3 staging: %d %v", n, err)
	}
	if err := tx.lock.Check(); err == nil {
		t.Fatal("old writer still owns lock")
	}
	if !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatal("S3 recovery changed existing data or leaked a claim")
	}
}

func TestTransactionS3Publication(t *testing.T) {
	const key = "test/superblock.json.gz"
	for _, mode := range []string{"backup failed", "condition failed", "unsupported", "lost response", "unverifiable response", "delete failed"} {
		t.Run(mode, func(t *testing.T) {
			server, b := transactionS3(t)
			opts := repoWithFile(t, b, "original", []byte("original data"))
			sb := openTransactionTest(t, &opts)
			before := server.Snapshot()
			var oldEntry string
			for k := range before {
				if strings.Contains(k, "/entries/") {
					oldEntry = k
				}
			}
			gen := sb.Generation
			switch mode {
			case "backup failed":
				server.Fail("PUT", key+".bak", "AccessDenied", 403)
			case "condition failed":
				server.Fail("CONDITIONAL", key, "PreconditionFailed", 412)
			case "unsupported":
				server.Fail("CONDITIONAL", key, "NotImplemented", 501)
			case "lost response", "unverifiable response":
				server.Fail("AFTER", key, "RequestFailed", 400)
				if mode == "unverifiable response" {
					server.Fail("READBACK", key, "AccessDenied", 403)
				}
			case "delete failed":
				server.Fail("DELETE", oldEntry, "AccessDenied", 403)
			}
			err := sb.MovePath("original", "new", false)
			after := server.Snapshot()
			first, matched, unconditional := false, false, false
			for _, r := range server.Requests() {
				if r.Method != "PUT" || r.Path != "/bucket/"+key {
					continue
				}
				if r.IfNoneMatch == "*" {
					first = true
				} else if r.IfMatch != "" {
					matched = true
				} else {
					unconditional = true
				}
			}
			if !first || !matched || unconditional != (mode == "unsupported") {
				t.Fatalf("index conditions: create=%t update=%t unconditional=%t", first, matched, unconditional)
			}
			switch mode {
			case "backup failed", "condition failed":
				if err == nil || sb.Generation != gen || sb.Entries["original"] == nil {
					t.Fatalf("failed move changed live state: %v", err)
				}
				if mode == "condition failed" {
					before[key+".bak"] = before[key]
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("failed move changed original repository or leaked staging data")
				}
			case "lost response", "unsupported":
				if err != nil || sb.Generation != gen+1 || sb.Entries["new"] == nil || after[oldEntry] != nil {
					t.Fatalf("move: %v", err)
				}
			default:
				if err == nil || after[oldEntry] == nil || after["test/"+storage.JournalKey] == nil {
					t.Fatalf("lost pending cleanup: %v", err)
				}
				if mode == "unverifiable response" {
					if sb.Generation != gen || sb.Entries["original"] == nil {
						t.Fatal("ambiguous commit advanced live state")
					}
					server.Fail("GET", key, "", 0)
				} else {
					if sb.Generation != gen+1 || sb.Entries["new"] == nil {
						t.Fatal("cleanup failure reverted committed index")
					}
					server.Fail("DELETE", oldEntry, "", 0)
				}
				if err := sb.Write(); !errors.Is(err, ErrRecovery) {
					t.Fatalf("unresolved journal allowed writes: %v", err)
				}
				if n, err := Recover(&opts, ""); err != nil || n != 1 {
					t.Fatalf("recover committed move: %d %v", n, err)
				}
				if server.Snapshot()[oldEntry] != nil || openTransactionTest(t, &opts).Entries["new"] == nil {
					t.Fatal("recovery reverted the move")
				}
			}
			checkMergedRepo(t, opts)
		})
	}
}

func TestTransactionCancelledBeforePublication(t *testing.T) {
	b := storage.NewLocalBackend(t.TempDir())
	opts := repoWithFile(t, b, "keep", []byte("contents"))
	before := snapshotObjects(t, b)
	sb := openTransactionTest(t, &opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := sb.beginTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx.detach()
	data := []byte("partial")
	if _, err := tx.work.storeBlock(checkHash(data), data); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := tx.finish(tx.commit()); !errors.Is(err, context.Canceled) {
		t.Fatalf("commit: %v", err)
	}
	if !reflect.DeepEqual(before, snapshotObjects(t, b)) || len(sb.Blocks) != 1 {
		t.Fatal("cancellation leaked data")
	}
	if err := sb.Write(); err != nil {
		t.Fatalf("writer lock not released: %v", err)
	}
}

func TestTransactionFailedCheckpointRetainsEarlierGeneration(t *testing.T) {
	sb, opts := newTarArchive(t)
	opts.SuperblockWriteThreshold = 1
	source := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writes := 0
	failure := errors.New("second publication failed")
	sb.storage = &tarWriteBackend{Backend: opts.Storage, beforeWrite: func(key string) error {
		if key == sb.sbFile {
			writes++
			if writes == 2 {
				return failure
			}
		}
		return nil
	}}
	if _, _, err := sb.Merge(source); !errors.Is(err, ErrCommit) || !errors.Is(err, failure) {
		t.Fatalf("failed checkpoint: %v", err)
	}
	fresh := openTransactionTest(t, opts)
	if writes != 2 || fresh.Generation != 1 || len(fresh.Entries) != 1 || fresh.Entries["a"] == nil || !reflect.DeepEqual(sb.Entries, fresh.Entries) {
		t.Fatalf("checkpoint lost or retried: writes=%d, generation=%d entries=%v", writes, fresh.Generation, fresh.Entries)
	}
	checkMergedRepo(t, *opts)
}

func TestTransactionInterruptedRepairOfIndexedEntry(t *testing.T) {
	b := storage.NewLocalBackend(t.TempDir())
	opts := repoWithFile(t, b, "file", []byte("payload"))
	sb := openTransactionTest(t, &opts)
	id, entry := sb.Entries["file"].Latest()
	if err := b.DeleteBlob("entries/" + id); err != nil {
		t.Fatal(err)
	}
	tx, err := sb.beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx.plan.Repair = true
	if err := tx.work.jsonWrite("entries", id, entry); err != nil {
		t.Fatal(err)
	}
	if err := tx.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if n, err := Recover(&opts, ""); err != nil || n != 0 {
		t.Fatalf("recover repaired descriptor: %d %v", n, err)
	}
	checkMergedRepo(t, opts)
}

func TestTransactionRefusesStaleRepairInventory(t *testing.T) {
	b := storage.NewMemoryBackend()
	fixture := newCheckFixture(t, b)
	fixture.write()
	orphan := fixture.block("already rolled back")
	report := fixture.check()
	if err := b.DeleteBlob("blocks/" + orphan); err != nil {
		t.Fatal(err)
	}
	before := snapshotObjects(t, b)
	if err := report.Repair(); err == nil || !strings.Contains(err.Error(), "inventory changed") {
		t.Fatalf("repair accepted stale inventory: %v", err)
	}
	if !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatal("stale repair modified storage")
	}
}
