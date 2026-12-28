package fs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

// Lock management lists the writer prefix. Recovery must not enumerate
// the data sections or inspect each object's transaction metadata.
func checkJournalRequests(t *testing.T, requests []s3test.Request, pages int) {
	t.Helper()
	var reads int
	for _, r := range requests {
		query, err := url.ParseQuery(r.Query)
		if err != nil {
			t.Fatal(err)
		}
		for _, section := range []string{"blocks/", "blobs/", "entries/", "index/"} {
			if r.Method == "HEAD" && strings.HasPrefix(r.Path, "/bucket/test/"+section) ||
				query.Get("prefix") == "test/"+section {
				t.Fatalf("scanned repository during recovery: %s %s %s", r.Method, r.Path, r.Query)
			}
		}
		if r.Method == "GET" && strings.HasPrefix(r.Path, "/bucket/test/.erwtensoep-transactions/") {
			reads++
		}
	}
	if reads != pages {
		t.Fatalf("read %d journal pages, want %d", reads, pages)
	}
}

func TestS3JournalBatches(t *testing.T) {
	for _, v := range []int{0, 1} {
		t.Run(fmt.Sprintf("version%d", v), func(t *testing.T) {
			server, b := transactionS3(t)
			var sb *Superblock
			var opts Options
			if v == 0 {
				opts = repoWithFile(t, b, "original", []byte("keep"))
				opts.Workers = 4
				sb = openTransactionTest(t, &opts)
			} else {
				sb, opts = snapshotFixture(t, b, false)
			}
			before := server.Snapshot()
			tx, err := sb.beginTransaction(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			start := len(server.Requests())
			queue := newWorkQueue(sb.options)
			defer queue.wait()
			for i := range journalBatchSize + 2 {
				data := []byte(fmt.Sprintf("new block %d", i))
				err := queue.submit(func() error {
					_, err := tx.work.storeBlock(archiveformat.BlockID(sb.Version, data), data)
					return err
				}, func() error { return nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := queue.flush(); err != nil {
				t.Fatal(err)
			}
			if err := tx.flushPending(); err != nil {
				t.Fatal(err)
			}
			plan, err := readJournal(b)
			if err != nil || plan.Batches == nil || plan.Batches.Count != 2 || len(plan.Created) != 0 || plan.Target != "" {
				t.Fatalf("staging header: %+v %v", plan, err)
			}
			var pages, published, writes int
			for _, r := range server.Requests()[start:] {
				if r.Method != "PUT" {
					continue
				}
				switch {
				case r.Path == "/bucket/test/"+plan.batchKey(pages+1):
					pages++
				case r.Path == "/bucket/test/"+storage.JournalKey:
					published = pages
				case strings.HasPrefix(r.Path, "/bucket/test/blocks/"):
					if published != 1+writes/journalBatchSize {
						t.Fatalf("block %d written with %d recorded batches", writes, published)
					}
					writes++
				}
			}
			if pages != 2 || writes != journalBatchSize+2 {
				t.Fatalf("staged %d blocks in %d pages", writes, pages)
			}

			// Simulate a crash before preparing the target index.
			if err := tx.lock.Release(); err != nil {
				t.Fatal(err)
			}
			start = len(server.Requests())
			if n, err := Recover(&opts, ""); err != nil || n != writes {
				t.Fatalf("recover: %d %v", n, err)
			}
			checkJournalRequests(t, server.Requests()[start:], 2)
			if !reflect.DeepEqual(before, server.Snapshot()) {
				t.Fatal("recovery left staging data or changed existing objects")
			}
		})
	}
}

func TestS3JournalInterruptedWrite(t *testing.T) {
	for _, mode := range []string{"page", "header", "lost header response", "data", "lost data response"} {
		t.Run(mode, func(t *testing.T) {
			server, b := transactionS3(t)
			opts := repoWithFile(t, b, "original", []byte("keep"))
			before := server.Snapshot()
			tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.startJournal(); err != nil {
				t.Fatal(err)
			}
			start := len(server.Requests())
			for _, d := range [][]byte{[]byte("new data"), []byte("never reached")} {
				if _, err := tx.work.storeBlock(checkHash(d), d); err != nil {
					t.Fatal(err)
				}
			}
			method, key := "PUT", "test/"+tx.plan.batchKey(1)
			pages, intents, wantWrites := 0, 0, 0
			switch mode {
			case "header":
				key = "test/" + storage.JournalKey
			case "lost header response":
				method, key = "AFTER", "test/"+storage.JournalKey
				pages, intents = 1, 2
			case "data", "lost data response":
				// Fail the first block PUT at the key just checked for absence.
				key = strings.TrimPrefix(server.Requests()[start].Path, "/bucket/")
				pages, intents, wantWrites = 1, 2, 1
				if mode == "lost data response" {
					method = "AFTER"
				}
			}
			server.Fail(method, key, "RequestFailed", 400)
			if err := tx.flushPending(); !errors.Is(err, ErrCommit) {
				t.Fatalf("expected batch failure: %v", err)
			}
			if err := tx.commit(); !errors.Is(err, ErrCommit) {
				t.Fatalf("commit after failed batch: %v", err)
			}
			var writes int
			for _, r := range server.Requests()[start:] {
				if r.Method == "PUT" && strings.Contains(r.Path, "/blocks/") {
					writes++
				}
			}
			if writes != wantWrites {
				t.Fatalf("attempted %d object writes, want %d", writes, wantWrites)
			}
			server.Fail(method, key, "", 0)
			if err := tx.lock.Release(); err != nil {
				t.Fatal(err)
			}
			start = len(server.Requests())
			if n, err := Recover(&opts, ""); err != nil || n != intents {
				t.Fatalf("recover: %d %v", n, err)
			}
			checkJournalRequests(t, server.Requests()[start:], pages)
			if !reflect.DeepEqual(before, server.Snapshot()) {
				t.Fatal("incomplete batch leaked objects")
			}
		})
	}
}

func TestS3JournalCheckpoint(t *testing.T) {
	server, b := transactionS3(t)
	opts := repoWithFile(t, b, "original", []byte("keep"))
	opts.SuperblockWriteThreshold = 1
	tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx.detach()
	first := tx.plan.ID
	tx.work.srcDir = t.TempDir()
	name := filepath.Join(tx.work.srcDir, "checkpoint")
	if err := os.WriteFile(name, []byte("published"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := tx.work.merge(name, info); err != nil || n != 1 {
		t.Fatalf("checkpoint: %d %v", n, err)
	}
	if tx.plan.ID == first || tx.plan.Batches.Count != 0 || tx.plan.Base != tx.live.indexID {
		t.Fatal("checkpoint failed to start a fresh journal")
	}
	for key := range server.Snapshot() {
		if strings.Contains(key, first) || key == "test/"+storage.JournalKey {
			t.Fatalf("checkpoint leaked %s", key)
		}
	}
	data := []byte("unpublished")
	if _, err := tx.work.storeBlock(checkHash(data), data); err != nil {
		t.Fatal(err)
	}
	if err := tx.flushPending(); err != nil {
		t.Fatal(err)
	}
	if err := tx.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if n, err := Recover(&opts, ""); err != nil || n != 1 {
		t.Fatalf("recover after checkpoint: %d %v", n, err)
	}
	if openTransactionTest(t, &opts).Entries["checkpoint"] == nil {
		t.Fatal("recovery lost a committed checkpoint")
	}
	checkMergedRepo(t, opts)
}

func TestS3JournalBulkRollback(t *testing.T) {
	server, b := transactionS3(t)
	opts := repoWithFile(t, b, "original", []byte("keep"))
	before := server.Snapshot()
	tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A prepared journal is self-contained. Only a few uploads need to
	// exist since recovery must also tolerate keys already rolled back.
	const count = 2002
	for i := range count {
		key := fmt.Sprintf("entries/%016x", i)
		tx.plan.Created = append(tx.plan.Created, key)
		if i == 0 || i == 1001 || i == count-1 {
			if err := b.PutBlob(key, []byte("staged")); err != nil {
				t.Fatal(err)
			}
		}
	}
	tx.plan.Target = strings.Repeat("f", 64)
	if err := tx.writeJournal(); err != nil {
		t.Fatal(err)
	}
	const denied = "test/entries/0000/0000/0000/03e9"
	server.Fail("DELETE", denied, "AccessDenied", 403)
	start := len(server.Requests())
	err = tx.finish(ErrCommit)
	if !errors.Is(err, ErrRecovery) || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("partial rollback ignored: %v", err)
	}
	assertDeletes := func(want int) {
		t.Helper()
		var batches int
		for _, r := range server.Requests()[start:] {
			if r.Method == "POST" && strings.Contains(r.Query, "delete") {
				batches++
			}
			if r.Method == "DELETE" && strings.Contains(r.Path, "/entries/") {
				t.Fatal("unexpected individual entry deletion")
			}
		}
		if batches != want {
			t.Fatalf("got %d deletion requests, want %d", batches, want)
		}
	}
	assertDeletes(2)
	partial := server.Snapshot()
	if partial["test/"+storage.JournalKey] == nil || partial[denied] == nil || partial["test/entries/0000/0000/0000/0000"] != nil {
		t.Fatal("unexpected partial rollback state")
	}
	server.Fail("DELETE", denied, "", 0)
	start = len(server.Requests())
	if n, err := Recover(&opts, ""); err != nil || n != count {
		t.Fatalf("recover: %d %v", n, err)
	}
	assertDeletes(3)
	if !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatal("recovery changed the original archive or left staged objects")
	}
}

func TestS3JournalBulkFallback(t *testing.T) {
	server, b := transactionS3(t)
	keys := []string{"entries/0123456789abcdef", "blocks/a5256832daa33ea7"}
	for code, status := range map[string]int{"NotImplemented": 501, "MissingContentMD5": 400} {
		for _, key := range keys {
			if err := b.PutBlob(key, []byte("staged")); err != nil {
				t.Fatal(err)
			}
		}
		server.Fail("POST", "", code, status)
		if err := deleteJournalObjects(context.Background(), b, keys, nil, ""); err != nil || len(server.Snapshot()) > 0 {
			t.Fatalf("individual deletion fallback for %s: %v", code, err)
		}
	}
}

func TestS3MergeAutoRecover(t *testing.T) {
	server, b := transactionS3(t)
	sb, opts := snapshotFixture(t, b, true)
	tx, err := sb.beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("unpublished")
	id := archiveformat.BlockID(sb.Version, data)
	if _, err := tx.work.storeBlock(id, data); err != nil {
		t.Fatal(err)
	}
	if err := tx.flushPending(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("merged"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := openTransactionTest(t, &opts)
	before := server.Snapshot()
	if _, _, err := dst.Merge(dir); !errors.Is(err, storage.ErrWriterBusy) || !strings.Contains(err.Error(), "recover --release-lock") {
		t.Fatalf("expected writer conflict: %v", err)
	}
	if err := tx.lock.Check(); err != nil || !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatalf("auto-recovery disturbed another writer: %v", err)
	}
	if err := tx.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := dst.Write(); !errors.Is(err, ErrRecovery) {
		t.Fatalf("non-merge operation attempted automatic recovery: %v", err)
	}
	start := len(server.Requests())
	if n, failed, err := dst.Merge(dir); err != nil || n != 1 || failed != 0 {
		t.Fatalf("merge: %d %d %v", n, failed, err)
	}
	var claims int
	for _, r := range server.Requests()[start:] {
		if r.Method == "PUT" && strings.Contains(r.Path, "/.erwtensoep-writers/") {
			claims++
		}
	}
	if claims != 1 {
		t.Fatalf("recovery and merge used %d claims", claims)
	}
	for _, key := range []string{"blocks/" + id, storage.JournalKey, tx.plan.batchKey(1)} {
		if exists, err := storage.BlobExists(b, key); err != nil || exists {
			t.Fatalf("%s survived recovery: %v", key, err)
		}
	}
	checkMergedRepo(t, opts)
}

func TestS3JournalRetry(t *testing.T) {
	server, b := transactionS3(t)
	opts := repoWithFile(t, b, "original", []byte("keep"))
	// Stale pages belonging to a different transaction must stay untouched.
	other := journal{ID: strings.Repeat("c", 32)}
	server.Put("test/"+other.batchKey(1), []byte("unrelated"))
	before := server.Snapshot()
	tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range [][]byte{[]byte("one"), []byte("two")} {
		if _, err := tx.work.storeBlock(checkHash(d), d); err != nil {
			t.Fatal(err)
		}
		if err := tx.flushPending(); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.lock.Release(); err != nil {
		t.Fatal(err)
	}
	second := tx.plan.batchKey(2)
	good, err := readRawObject(b, second)
	if err != nil {
		t.Fatal(err)
	}
	// A missing page and a syntactically valid but altered page must
	// both stop recovery before it deletes even the first batch.
	for _, altered := range [][]byte{nil, []byte(`["blocks/1234567890abcdef"]`)} {
		if altered == nil {
			err = b.DeleteBlob(second)
		} else {
			err = b.PutBlob(second, altered)
		}
		if err != nil {
			t.Fatal(err)
		}
		damaged := server.Snapshot()
		if _, err := Recover(&opts, ""); err == nil || !reflect.DeepEqual(damaged, server.Snapshot()) {
			t.Fatalf("recovery accepted or modified damaged journal: %v", err)
		}
	}
	if err := b.PutBlob(second, good); err != nil {
		t.Fatal(err)
	}
	// Data rollback and first page deletion succeed. The retry should
	// only finish clearing the remaining journal objects.
	server.Fail("DELETE", "test/"+second, "AccessDenied", 403)
	if _, err := Recover(&opts, ""); err == nil {
		t.Fatal("ignored page cleanup failure")
	}
	plan, err := readJournal(b)
	if err != nil || plan.Batches == nil || !plan.Batches.Cleaning || server.Snapshot()["test/"+plan.batchKey(1)] != nil {
		t.Fatalf("lost cleanup state: %+v %v", plan, err)
	}
	server.Fail("DELETE", "test/"+second, "", 0)
	start := len(server.Requests())
	if n, err := Recover(&opts, ""); err != nil || n != 0 || !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatalf("cleanup retry: %d %v", n, err)
	}
	checkJournalRequests(t, server.Requests()[start:], 0)
}

func TestS3JournalLegacy(t *testing.T) {
	for _, mode := range []string{"staging", "prepared", "published"} {
		t.Run(mode, func(t *testing.T) {
			server, b := transactionS3(t)
			opts := repoWithFile(t, b, "original", []byte("keep"))
			sb := openTransactionTest(t, &opts)
			const id = "11223344556677889900aabbccddeeff"
			other := "blocks/" + checkHash([]byte("unrelated"))
			if err := b.ForTransaction(strings.Repeat("b", 32)).PutBlob(other, []byte("unrelated")); err != nil {
				t.Fatal(err)
			}
			before := server.Snapshot()
			key := "blocks/" + checkHash([]byte("staged"))
			if err := b.ForTransaction(id).PutBlob(key, []byte("staged")); err != nil {
				t.Fatal(err)
			}
			// Write the original wire format without using the new writer.
			header := map[string]any{"id": id, "base": sb.indexID}
			switch mode {
			case "prepared":
				header["target"], header["created"] = strings.Repeat("a", 64), []string{key}
			case "published":
				header["base"], header["target"], header["retire"] = strings.Repeat("a", 64), sb.indexID, []string{key}
			}
			data, err := json.Marshal(header)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.PutBlob(storage.JournalKey, append(data, '\n')); err != nil {
				t.Fatal(err)
			}
			start := len(server.Requests())
			if n, err := Recover(&opts, ""); n != 1 || err != nil || !reflect.DeepEqual(before, server.Snapshot()) {
				t.Fatalf("legacy recovery: %d %v", n, err)
			}
			if mode != "staging" {
				checkJournalRequests(t, server.Requests()[start:], 0)
				return
			}
			for _, r := range server.Requests()[start:] {
				if r.Method == "HEAD" && strings.Contains(r.Path, "/blocks/") {
					return
				}
			}
			t.Fatal("legacy staging journal did not check object ownership")
		})
	}
}

func TestS3JournalBufferLimit(t *testing.T) {
	server, b := transactionS3(t)
	opts := repoWithFile(t, b, "original", []byte("keep"))
	before := server.Snapshot()
	tx, err := openTransactionTest(t, &opts).beginTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		d := bytes.Repeat([]byte{byte(i)}, journalBufferSize/2+1)
		if err := tx.work.stagePut("index/"+indexDigest(d), d); err != nil {
			t.Fatal(err)
		}
	}
	if tx.plan.Batches.Count != 1 || len(tx.plan.Created) != 1 || len(tx.pending) != 1 {
		t.Fatal("expected a full batch and one pending write")
	}
	if err := tx.finish(nil); err != nil || !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatalf("rollback with buffered data: %v", err)
	}
}
