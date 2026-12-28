package fs

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func repoWithFile(t *testing.T, b storage.Backend, name string, data []byte) Options {
	t.Helper()
	opts := Options{ArchiveDir: t.TempDir(), Storage: b, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	dir := t.TempDir()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	sb, err := GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	if n, failures, err := sb.Merge(dir); err != nil || failures != 0 || n != 1 {
		t.Fatalf("merge fixture: %d, %d, %v", n, failures, err)
	}
	if err := sb.Write(); err != nil {
		t.Fatal(err)
	}
	return opts
}

func checkMergedRepo(t *testing.T, opts Options) {
	t.Helper()
	report, err := CheckArchive(&opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) > 0 {
		t.Fatalf("fsck after merge: %+v", report.Issues)
	}
}

func TestMergeRepoVersionsAndSharedBlocks(t *testing.T) {
	src, opts := removalArchive(t, storage.NewMemoryBackend())
	common := bytes.Repeat([]byte("a"), BlockSize)
	dst := repoWithFile(t, storage.NewMemoryBackend(), "literal*.txt", append(common, "destination"...))
	before, err := readRawObject(dst.Storage, "superblock.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	preview := dst
	preview.DryRun = true
	if r, err := MergeRepositories(preview, *opts, true, nil); err != nil || r.Entries != 4 || r.Blobs != 2 ||
		r.Blocks != 2 || r.Bytes != uint64(len("samedifferent")) || r.StoredBytes == 0 || r.TransferBytes != r.StoredBytes {
		t.Fatalf("dry run: %+v %v", r, err)
	}
	checkMergedRepo(t, dst)
	var events []string
	seen := make(map[string]bool)
	report, err := MergeRepositories(dst, *opts, false, func(p MergeRepoProgress) {
		if p.Entry == nil {
			events = append(events, "<block>")
			return
		}
		name := p.Entry.GetPath()
		if seen[p.VersionID] || src.Entries[name][p.VersionID] == nil {
			t.Fatalf("unexpected version progress: %q %s", name, p.VersionID)
		}
		seen[p.VersionID] = true
		events = append(events, name)
	})
	if err != nil || report.Entries != 4 || report.Blobs != 2 || report.Blocks != 2 || report.Bytes != uint64(len("samedifferent")) {
		t.Fatalf("merge: %+v %v", report, err)
	}
	want := []string{"literal*.txt", "<block>", "literal*.txt", "literal-other.txt", "partial.txt", "<block>"}
	if !slices.Equal(events, want) {
		t.Fatalf("progress order: got %v, want %v", events, want)
	}
	backup, err := readRawObject(dst.Storage, "superblock.json.gz.bak")
	if err != nil || !bytes.Equal(before, backup) {
		t.Fatal("did not back up the destination index")
	}
	merged, err := GetSuperblock(&dst)
	if err != nil || len(merged.Entries["literal*.txt"]) != 3 || len(merged.Blocks) != 4 || len(merged.Blobs) != 3 {
		t.Fatalf("unexpected merged index: %+v, %v", merged, err)
	}
	for name, versions := range src.Entries {
		for id, entry := range versions {
			if !sameEntry(merged.Entries[name][id], entry) {
				t.Fatal("lost version", name, id)
			}
		}
	}
	for _, source := range []Options{*opts, dst} {
		if report, err := MergeRepositories(dst, source, true, nil); err != nil || report != (MergeRepoReport{}) {
			t.Fatalf("repeat: %+v %v", report, err)
		}
	}
	checkMergedRepo(t, dst)
	checkMergedRepo(t, *opts)
}

func TestMergeRepoConflictAndRollback(t *testing.T) {
	store := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	dst := repoWithFile(t, store, "identical-stats", []byte("one"))
	src := repoWithFile(t, storage.NewMemoryBackend(), "identical-stats", []byte("two"))
	before, err := readRawObject(store, "superblock.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MergeRepositories(dst, src, false, nil); err == nil || !strings.Contains(err.Error(), "conflicting entry") {
		t.Fatalf("accepted collision: %v", err)
	}
	preview := dst
	preview.DryRun = true
	if _, err := MergeRepositories(preview, src, false, nil); err == nil || !strings.Contains(err.Error(), "conflicting entry") {
		t.Fatalf("accepted collision in dry run: %v", err)
	}
	ro := dst
	ro.ReadOnly = true
	if _, err := MergeRepositories(ro, src, false, nil); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	_, source := removalArchive(t, storage.NewMemoryBackend())
	store.writeErr = errors.New("failed index save")
	if _, err := MergeRepositories(dst, *source, false, nil); !errors.Is(err, store.writeErr) || store.deletes == 0 {
		t.Fatalf("failed to roll back: %v", err)
	}
	after, err := readRawObject(store, "superblock.json.gz")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed merge rewrote active index")
	}
	checkMergedRepo(t, dst)
	checkMergedRepo(t, *source)
}

func TestMergeRepoVersionPrecision(t *testing.T) {
	a := &RegularFile{Path: "file", BlobID: "same", FileStats: FileStats{MTime: time.Unix(100, 10)}}
	b := *a
	b.MTime = time.Unix(100, 20)
	if a.hash() != b.hash() || !sameRepoVersion(a, &b) {
		t.Fatal("identical content within the same timestamp second should reuse the destination version")
	}
	b.BlobID = "different"
	if sameRepoVersion(a, &b) {
		t.Fatal("matching metadata must not hide different content")
	}
}

func TestMergeRepoReusesUnindexedBlock(t *testing.T) {
	source := repoWithFile(t, storage.NewMemoryBackend(), "file", []byte("orphan"))
	dst := Options{ArchiveDir: t.TempDir(), Storage: storage.NewMemoryBackend()}
	sb, err := GetSuperblock(&source)
	if err != nil {
		t.Fatal(err)
	}
	for id := range sb.Blocks {
		key := blobKey("blocks", id)
		data, err := readRawObject(source.Storage, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Storage.DeleteBlob(key); err != nil {
			t.Fatal(err)
		}
		if _, err := MergeRepositories(dst, source, false, nil); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing source block: %v", err)
		}
		if err := dst.Storage.PutBlob(key, data); err != nil {
			t.Fatal(err)
		}
	}
	preview := dst
	preview.DryRun = true
	if r, err := MergeRepositories(preview, source, true, nil); err != nil || r.Entries != 1 || r.Blobs != 1 ||
		r.Blocks != 0 || r.Bytes != 0 || r.TransferBytes != 0 || r.StoredBytes != 0 {
		t.Fatalf("dry run did not reuse unindexed block: %+v %v", r, err)
	}
	result, err := MergeRepositories(dst, source, false, nil)
	if err != nil || result.Blocks != 0 || result.Entries != 1 {
		t.Fatalf("orphan reuse: %+v %v", result, err)
	}
	checkMergedRepo(t, dst)
}

func TestMergeRepoS3Transfers(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	t.Setenv("AWS_SESSION_TOKEN", "")
	server := s3test.New(t)
	remote := func(s *s3test.Server, prefix string) storage.Backend {
		b, err := storage.NewS3Backend("s3://bucket/"+prefix, s.URL, "test-region-1")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	src := repoWithFile(t, remote(server, "source%20%2B%23"), "file", []byte("some contents"))
	original := server.Snapshot()
	for _, mode := range []string{"native", "denied", "different-endpoint"} {
		t.Run(mode, func(t *testing.T) {
			target := server
			if mode == "different-endpoint" {
				target = s3test.New(t)
			}
			dest := Options{ArchiveDir: t.TempDir(), Storage: remote(target, mode)}
			var stored uint64
			for key := range original {
				if strings.Contains(key, "/blocks/") {
					stored += uint64(len(original[key]))
				}
				if mode == "denied" && strings.Contains(key, "/blocks/") {
					server.Fail("COPY", strings.Replace(key, "source +#", mode, 1), "AccessDenied", 403)
				}
			}
			startSource, startTarget := len(server.Requests()), len(target.Requests())
			preview := dest
			preview.DryRun = true
			estimate, err := MergeRepositories(preview, src, true, nil)
			wantTransfer := uint64(0)
			if mode == "different-endpoint" {
				wantTransfer = stored
			}
			if err != nil || estimate.StoredBytes != stored || estimate.TransferBytes != wantTransfer ||
				estimate.Bytes != uint64(len("some contents")) || estimate.Blocks != 1 ||
				(estimate.ServerCopied == 1) != (mode != "different-endpoint") {
				t.Fatalf("S3 dry run: %+v %v", estimate, err)
			}
			for _, r := range append(server.Requests()[startSource:], target.Requests()[startTarget:]...) {
				if r.Method != "HEAD" && (r.Method != "GET" || !strings.HasSuffix(r.Path, "/superblock.json.gz")) {
					t.Fatalf("dry run wrote or fetched object data: %s %s", r.Method, r.Path)
				}
			}
			start := len(server.Requests())
			result, err := MergeRepositories(dest, src, true, nil)
			if err != nil || result.Blocks != 1 || (result.ServerCopied == 1) != (mode == "native") {
				t.Fatalf("S3 transfer: %+v %v", result, err)
			}
			if mode == "native" {
				// The server-side copy and both descriptors share one page.
				pages := 0
				for _, r := range target.Requests()[start:] {
					if r.Method == "PUT" && strings.Contains(r.Path, "/.erwtensoep-transactions/") {
						pages++
					}
					if r.CopySource != "" && pages != 1 {
						t.Fatal("copy started before journaling")
					}
				}
				if pages != 1 {
					t.Fatalf("expected one journal batch, got %d", pages)
				}
			}
			var copies, reads int
			for _, r := range server.Requests()[start:] {
				if r.CopySource != "" {
					copies++
					if !strings.HasPrefix(r.CopySource, "bucket/source%20%2B%23/blocks/") {
						t.Fatal("incorrectly encoded source", r.CopySource)
					}
				}
				if r.Method == "GET" && strings.Contains(r.Path, "/blocks/") {
					reads++
				}
			}
			if (reads == 1) != (mode != "native") || (copies == 1) != (mode != "different-endpoint") {
				t.Fatalf("%d GETs, %d CopyObjects", reads, copies)
			}
			checkMergedRepo(t, dest)
			again := len(target.Requests())
			if r, err := MergeRepositories(dest, src, false, nil); err != nil || r != (MergeRepoReport{}) {
				t.Fatalf("repeat: %+v %v", r, err)
			}
			for _, r := range target.Requests()[again:] {
				if r.Method == "HEAD" && r.Path == "/bucket/"+mode+"/"+storage.JournalKey {
					continue
				}
				if r.Method != "GET" || !strings.HasSuffix(r.Path, "/superblock.json.gz") {
					t.Fatalf("repeat should only read indexes and check the destination journal: %+v", r)
				}
			}
		})
	}
	after := server.Snapshot()
	for key, value := range original {
		if !bytes.Equal(value, after[key]) {
			t.Fatal("changed source object", key)
		}
	}
}
