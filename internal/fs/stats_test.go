package fs

import (
	"bytes"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func statsFixture(t *testing.T, backend storage.Backend) *Superblock {
	t.Helper()
	sb := newSuperblock(&Options{Storage: backend})
	for id, data := range map[string]string{"a": "aaaa", "b": "bbbb", "c": "cc", "d": "dddd", "e": "e", "unused": "unused"} {
		sb.Blocks[id] = &Block{ID: id, Size: uint32(len(data))}
		if err := sb.dataWrite(sb.blocksDir, id, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	sb.Blobs = map[string]*Blob{
		"ab":     {ID: "ab", Size: "8", Blocks: []string{"a", "b"}},
		"ac":     {ID: "ac", Size: "6", Blocks: []string{"a", "c"}},
		"dd":     {ID: "dd", Size: "8", Blocks: []string{"d", "d"}},
		"de":     {ID: "de", Size: "5", Blocks: []string{"d", "e"}},
		"empty":  {ID: "empty", Size: "0"},
		"unused": {ID: "unused", Size: "6", Blocks: []string{"unused"}},
	}
	file := func(path, blobID string) *RegularFile {
		return &RegularFile{Path: path, BlobID: blobID, FileStats: FileStats{Size: sb.Blobs[blobID].Size}}
	}
	sb.Entries = map[string]Versions{
		"same-a":  {"v1": file("same-a", "ab"), "v2": file("same-a", "ab")},
		"same-b":  {"v1": file("same-b", "ab")},
		"partial": {"v1": file("partial", "ac")},
		"repeat":  {"v1": file("repeat", "dd"), "v2": file("repeat", "de")},
		"empty":   {"v1": file("empty", "empty")},
		"link":    {"v1": &Symlink{Path: "link", Target: "same-a", FileStats: FileStats{Size: "6"}}},
	}
	return sb
}

func TestStatsSharingAndStoredSizes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"memory", "local"} {
		t.Run(name, func(t *testing.T) {
			var backend storage.Backend = storage.NewMemoryBackend()
			if name == "local" {
				backend = storage.NewLocalBackend(t.TempDir())
			}
			sb := statsFixture(t, backend)
			var stored int64
			for _, id := range []string{"a", "b", "c", "d", "e"} {
				r, err := backend.GetBlob("blocks/" + id)
				if err != nil {
					t.Fatal(err)
				}
				n, err := io.Copy(io.Discard, r)
				closeErr := r.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("read stored bytes: %v, close: %v", err, closeErr)
				}
				stored += n
			}
			got, err := sb.Stats()
			if err != nil {
				t.Fatal(err)
			}
			want := &ArchiveStats{
				Paths: 6, Versions: 8, RegularVersions: 7, SymlinkVersions: 1,
				MaxVersions: 2, Blobs: 5, Blocks: 5,
				UnreferencedBlobs: 1, UnreferencedBlocks: 1,
				BlockReferences: 12, ReusedBlocks: 3, CrossFileBlocks: 2, MaxBlockReferences: 4,
				LogicalBytes: 43, BlobBytes: 27, BlockBytes: 15, StoredBytes: stored,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stats = %+v; want %+v", got, want)
			}
			if got.StoredBytes <= got.BlockBytes {
				t.Fatal("expected gzip overhead to expand these tiny blocks")
			}
		})
	}
}

func TestStatsEmpty(t *testing.T) {
	t.Parallel()
	sb := newSuperblock(&Options{Storage: storage.NewMemoryBackend()})
	got, err := sb.Stats()
	if err != nil || *got != (ArchiveStats{}) {
		t.Fatalf("empty stats = %+v, %v", got, err)
	}
}

func TestStatsRejectsMissingOrInconsistentData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		modify func(*Superblock)
		want   string
	}{
		{"missing blob", func(sb *Superblock) { delete(sb.Blobs, "ac") }, "missing blob ac"},
		{"missing block metadata", func(sb *Superblock) { delete(sb.Blocks, "c") }, "missing block c"},
		{"missing stored block", func(sb *Superblock) { _ = sb.storage.DeleteBlob("blocks/c") }, "measuring stored block c"},
		{"invalid file size", func(sb *Superblock) { sb.Entries["partial"]["v1"].(*RegularFile).Size = "invalid" }, "invalid file size"},
		{"negative file size", func(sb *Superblock) { sb.Entries["partial"]["v1"].(*RegularFile).Size = "-6" }, "invalid file size"},
		{"mismatched file size", func(sb *Superblock) { sb.Entries["partial"]["v1"].(*RegularFile).Size = "7" }, "does not match blob"},
		{"mismatched block sizes", func(sb *Superblock) { sb.Blocks["c"].Size++ }, "does not match its blocks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := statsFixture(t, storage.NewMemoryBackend())
			tt.modify(sb)
			_, err := sb.Stats()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Stats error = %v, want %q", err, tt.want)
			}
			if tt.name == "missing stored block" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("missing-block error lost its cause: %v", err)
			}
		})
	}
}

func TestStatsCompression(t *testing.T) {
	t.Parallel()
	sb := newSuperblock(&Options{Storage: storage.NewMemoryBackend()})
	data := bytes.Repeat([]byte("a"), 4096)
	sb.Blocks["a"] = &Block{ID: "a", Size: uint32(len(data))}
	sb.Blobs["a"] = &Blob{ID: "a", Size: "4096", Blocks: []string{"a"}}
	sb.Entries["file"] = Versions{
		"v1": &RegularFile{Path: "file", BlobID: "a", FileStats: FileStats{Size: "4096"}},
	}
	if err := sb.dataWrite(sb.blocksDir, "a", data); err != nil {
		t.Fatal(err)
	}
	got, err := sb.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if got.LogicalBytes != 4096 || got.BlobBytes != 4096 || got.BlockBytes != 4096 || got.StoredBytes <= 0 || got.StoredBytes >= 4096 {
		t.Fatalf("expected only compression savings: %+v", got)
	}
}

func TestLoadRejectsMissingBlockMetadata(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	block := f.block("missing")
	f.entry("file", f.blob(block), 100)
	delete(f.sb.Blocks, block)
	f.write()
	_, err := GetSuperblock(f.opts)
	if err == nil || !strings.Contains(err.Error(), "missing block "+block) {
		t.Fatalf("GetSuperblock error = %v, want missing block %s", err, block)
	}
}

func TestStatsS3PagedSizes(t *testing.T) {
	server, b := transactionS3(t)
	f := newCheckFixture(t, b)
	var ids []string
	for _, name := range []string{"a", "bb", "ccc", "dddd", "eeeee"} {
		id := f.block(name)
		ids = append(ids, id)
		f.entry(name, f.blob(id), 10)
	}
	f.entry("duplicate", f.blob(ids[0]), 11)
	var stored int64
	for key, data := range server.Snapshot() {
		if strings.HasPrefix(key, "test/blocks/") {
			stored += int64(len(data))
		}
	}
	f.block("unreferenced")
	server.Put("test/blocks/not-a-block", []byte("invalid"))
	server.Put("test-old/blocks/aaaa/bbbb/cccc/dddd", []byte("other repository"))
	f.sb.storage = storage.AsReadOnly(b)
	start := len(server.Requests())
	got, err := f.sb.Stats()
	if err != nil || got.StoredBytes != stored || got.Blocks != 5 || got.BlockReferences != 6 || got.UnreferencedBlocks != 1 {
		t.Fatalf("stats: %+v, %v, want %d stored bytes", got, err, stored)
	}
	requests := server.Requests()[start:]
	// The fixture pages every two objects, including the invalid path.
	if len(requests) != 4 {
		t.Fatalf("want four listing pages, got %d requests", len(requests))
	}
	for _, r := range requests {
		if r.Method != "GET" || !strings.Contains(r.Query, "list-type=2") || !strings.Contains(r.Query, "prefix=test%2Fblocks%2F") {
			t.Fatalf("unexpected request %s %s?%s", r.Method, r.Path, r.Query)
		}
	}
	server.Fail("GET", "", "AccessDenied", 403)
	start = len(server.Requests())
	got, err = f.sb.Stats()
	if err != nil || got.StoredBytes != stored {
		t.Fatalf("HEAD fallback: %+v, %v", got, err)
	}
	var heads int
	for _, r := range server.Requests()[start:] {
		if r.Method == "HEAD" {
			heads++
		}
	}
	if heads != 5 {
		t.Fatalf("expected one fallback HEAD per referenced block, got %d", heads)
	}
	server.Fail("GET", "", "InvalidRequest", 400)
	if _, err := f.sb.Stats(); err == nil || !strings.Contains(err.Error(), "InvalidRequest") {
		t.Fatalf("listing failure hidden: %v", err)
	}
	server.Fail("GET", "", "", 0)
	if err := b.DeleteBlob("blocks/" + ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sb.Stats(); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), ids[1]) {
		t.Fatalf("missing listed block: %v", err)
	}
}
