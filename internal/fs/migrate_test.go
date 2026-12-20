package fs

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func migrationSource(t *testing.T) *checkFixture {
	t.Helper()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	b := f.block("ab")
	repeated := f.blob(b, b)
	f.entry("a/one", repeated, 1)
	f.entry("a/two", repeated, 2)
	f.entry("a/one", f.blob(f.block("more")), 3)
	f.write()
	return f
}

func migrationDestination(t *testing.T) Options {
	t.Helper()
	return Options{ArchiveDir: t.TempDir(), Storage: storage.NewMemoryBackend(), Workers: 3, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
}

func TestMigratePreservesVersionsAndSharing(t *testing.T) {
	t.Parallel()
	src, dst := migrationSource(t), migrationDestination(t)
	report, err := MigrateRepository(dst, *src.opts)
	if err != nil || report.Entries != 3 || report.Blocks != 2 || report.Blobs != 2 || report.Bytes != 6 {
		t.Fatalf("%+v, %v", report, err)
	}
	for _, opts := range []*Options{src.opts, &dst} {
		index, err := OpenIndex(opts)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := index.Lookup("absent"); err != nil || v != nil {
			t.Fatalf("absent: %v %v", v, err)
		}
		var names []string
		if err := index.List("a/t", func(name string, v Versions) error { names = append(names, name); return nil }); err != nil || !slices.Equal(names, []string{"a/two"}) {
			t.Fatalf("list: %v, %v", names, err)
		}
		v, err := index.Lookup("a/one")
		if err != nil || len(v) != 2 {
			t.Fatalf("versions: %v, %v", v, err)
		}
		_, latest := v.Latest()
		if latest.GetFileStats().MTime.Unix() != 3 {
			t.Fatal("wrong latest version")
		}
		sb, err := GetSuperblock(opts)
		if err != nil {
			t.Fatal(err)
		}
		wantVersion := 0
		if opts == &dst {
			wantVersion = 1
		}
		if sb.Version != wantVersion {
			t.Fatalf("version %d", sb.Version)
		}
		for id, e := range v {
			file := e.(*RegularFile)
			blob, err := index.GetBlob(file.BlobID)
			if err != nil || blob == nil {
				t.Fatalf("blob: %v %v", blob, err)
			}
			block, err := index.GetBlock(blob.Blocks[0])
			if err != nil || block == nil {
				t.Fatalf("block: %v %v", block, err)
			}
			for _, key := range []string{id, blob.ID, block.ID} {
				if !archiveformat.ValidIDFor(wantVersion, key) {
					t.Fatalf("bad ID %q", key)
				}
			}
			want := "more"
			if file.MTime.Unix() == 1 {
				want = "abab"
				if len(blob.Blocks) != 2 || blob.Blocks[0] != blob.Blocks[1] {
					t.Fatal("lost repeated blocks")
				}
				if sb.Version == 1 && block.ID != fmt.Sprintf("%x", sha256.Sum256([]byte("ab"))) {
					t.Fatal("wrong SHA-256 object name")
				}
			}
			r, err := sb.OpenRegularFile(file)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(r)
			if err = errors.Join(err, r.Close()); err != nil || string(data) != want {
				t.Fatalf("%q: %v", data, err)
			}
		}
	}
	sb, err := GetSuperblock(&dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.MovePath("a/two", "a/renamed", false); err != nil {
		t.Fatal(err)
	}
	if n, err := sb.RemovePaths([]string{"a/one"}); err != nil || n != 1 || len(sb.Blocks) != 1 {
		t.Fatalf("remove: %d %v", n, err)
	}
	for _, single := range []bool{true, false} {
		dst.SinglePass = single
		data := writeTestTar(t, ".tar.gz", []tarTestEntry{tarFile("other", "ab"), tarLink("alias", "other", tar.TypeLink), tarLink("sym", "other", tar.TypeSymlink), tarFile("blank", "")})
		n, failed, err := sb.Merge(data)
		if err != nil || failed != 0 || single && n != 4 || !single && n != 0 {
			t.Fatalf("single=%t: %d changes %d failed, %v", single, n, failed, err)
		}
		sb, err = GetSuperblock(&dst)
		if err != nil {
			t.Fatal(err)
		}
		if err := sb.Verify(false); err != nil {
			t.Fatal(err)
		}
	}
	if len(sb.Blocks) != 1 || len(sb.Blobs) != 3 {
		t.Fatalf("deduplication: %d blocks and %d blobs", len(sb.Blocks), len(sb.Blobs))
	}
	if err := RebuildSuperblock(&dst); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := readRawObject(sb.storage, "rebuilt_superblock.json")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := archiveformat.DecodeIndex(bytes.NewReader(rebuilt), true)
	if err != nil || idx.Version != 1 || len(idx.Segments) == 0 {
		t.Fatalf("bad candidate: %+v %v", idx, err)
	}
	if err := dst.Storage.DeleteBlob(sb.sbFile); err != nil {
		t.Fatal(err)
	}
	check, err := CheckArchive(&dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := check.Repair(); err != nil {
		t.Fatal(err)
	}
	sb, err = GetSuperblock(&dst)
	if err != nil || sb.Version != 1 || len(sb.Entries) != 5 {
		t.Fatalf("lost records during repair: %v", err)
	}
}

type migrationFailure struct {
	storage.Backend
	fail string
}

func (m *migrationFailure) PutBlob(key string, data []byte) error {
	if strings.HasPrefix(key, m.fail) {
		return errors.New("injected failure")
	}
	return m.Backend.PutBlob(key, data)
}

func TestMigrationRollback(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"blocks/", "blobs/", "entries/", "index/", "superblock.json.gz", "cancel", "corrupt", "descriptor", "changed"} {
		t.Run(stage, func(t *testing.T) {
			src, dst := migrationSource(t), migrationDestination(t)
			switch stage {
			case "cancel":
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				dst.Context = ctx
				dst.Progress = func(e progress.Event) {
					if e.Phase == "transfer" {
						cancel()
					}
				}
			case "changed":
				dst.Progress = func(e progress.Event) {
					if e.Phase == "transfer" && e.Blocks == 1 {
						src.write()
					}
				}
			case "corrupt":
				if err := src.sb.dataWrite("blocks", checkHash([]byte("ab")), []byte("XX")); err != nil {
					t.Fatal(err)
				}
			case "descriptor":
				for id := range src.sb.Entries["a/two"] {
					src.delete("entries/" + id)
				}
			default:
				dst.Storage = &migrationFailure{dst.Storage, stage}
			}
			_, err := MigrateRepository(dst, *src.opts)
			if err == nil || stage == "changed" && !errors.Is(err, ErrChanged) || stage == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected result: %v", err)
			}
			if err := storage.RequireEmptyDestination(dst.Storage); err != nil {
				t.Fatalf("rollback left objects: %v", err)
			}
		})
	}
}

func TestSegmentDamageAndRepair(t *testing.T) {
	t.Parallel()
	src, dst := migrationSource(t), migrationDestination(t)
	if _, err := MigrateRepository(dst, *src.opts); err != nil {
		t.Fatal(err)
	}
	sb, err := GetSuperblock(&dst)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	for name, id := range sb.segments {
		if strings.HasPrefix(name, "blocks/") {
			key = "index/" + id
			break
		}
	}
	for _, missing := range []bool{false, true} {
		if missing {
			err = dst.Storage.DeleteBlob(key)
		} else {
			err = dst.Storage.PutBlob(key, []byte("tampered"))
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := GetSuperblock(&dst); err == nil {
			t.Fatal("accepted damaged segment")
		}
		q, err := OpenIndex(&dst)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := q.Lookup("a/one"); err != nil || len(v) != 2 {
			t.Fatalf("unrelated entries unavailable: %v", err)
		}
		check, err := CheckArchive(&dst, nil)
		if err != nil || len(check.Issues) == 0 {
			t.Fatalf("check: %+v %v", check, err)
		}
		if err := check.Repair(); err != nil {
			t.Fatal(err)
		}
		sb, err = GetSuperblock(&dst)
		if err != nil {
			t.Fatal(err)
		}
		if err := sb.Verify(false); err != nil {
			t.Fatal(err)
		}
	}
	// A valid gzip stream with a different same-size payload must still fail.
	id := fmt.Sprintf("%x", sha256.Sum256([]byte("ab")))
	if err := sb.dataWrite("blocks", id, []byte("XX")); err != nil {
		t.Fatal(err)
	}
	if err := sb.Verify(false); !errors.Is(err, ErrVerification) {
		t.Fatalf("verify: %v", err)
	}
	_, e := sb.Entries["a/two"].Latest()
	reader, err := sb.OpenRegularFile(e.(*RegularFile))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if n, err := reader.Read(make([]byte, 1)); err == nil || n != 0 {
		t.Fatalf("read %d corrupt bytes, %v", n, err)
	}
	out := t.TempDir()
	if _, err := sb.Restore([]string{"a/two"}, out); err == nil {
		t.Fatal("restored corrupt data")
	}
	if _, err := os.Stat(filepath.Join(out, "a", "two")); !os.IsNotExist(err) {
		t.Fatal("published corrupt file")
	}
}

func TestSegmentedS3QueriesAndReuse(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	t.Setenv("AWS_SESSION_TOKEN", "")
	server := s3test.New(t)
	src := migrationSource(t)
	opts := Options{ArchiveDir: "s3://bucket/v1", S3: storage.S3Options{EndpointURL: server.URL, Region: "test-region-1"}, Workers: 2, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	if _, err := MigrateRepository(opts, *src.opts); err != nil {
		t.Fatal(err)
	}
	mark := len(server.Requests())
	count := func(method string) int {
		n := 0
		for _, r := range server.Requests()[mark:] {
			if r.Method == method && strings.Contains(r.Path, "/index/") {
				n++
			}
		}
		return n
	}
	q, err := OpenIndex(&opts)
	if err != nil || count("GET") != 0 {
		t.Fatalf("opening manifest %v, segments %d", err, count("GET"))
	}
	if v, err := q.Lookup("a/one"); err != nil || len(v) != 2 || count("GET") != 1 {
		t.Fatalf("lookup %v, segments %d", err, count("GET"))
	}
	sb, err := GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	mark = len(server.Requests())
	if err := sb.Write(); err != nil || count("PUT") != 0 {
		t.Fatalf("unchanged publication %v, segments %d", err, count("PUT"))
	}
	input := t.TempDir()
	if err := os.Symlink("a/one", filepath.Join(input, "new-link")); err != nil {
		t.Fatal(err)
	}
	if n, failed, err := sb.Merge(input); err != nil || failed != 0 || n != 1 || count("PUT") != 1 {
		t.Fatalf("one change: %d %d %v, segments %d", n, failed, err, count("PUT"))
	}
	check, err := CheckArchive(&opts, nil)
	if err != nil || len(check.Issues) > 0 {
		t.Fatalf("check: %+v, %v", check, err)
	}
}

func TestVersionOneEntryIdentity(t *testing.T) {
	file := &RegularFile{Path: "file", BlobID: strings.Repeat("a", 64), FileStats: FileStats{Owner: "abc", Group: "d", Mode: 0600, Size: "1", MTime: time.Unix(1, 2)}}
	old, id := entryID(0, file), entryID(1, file)
	for _, change := range []func(*RegularFile){
		func(f *RegularFile) { f.Owner, f.Group = "ab", "cd" },
		func(f *RegularFile) { f.BlobID = strings.Repeat("b", 64) },
		func(f *RegularFile) { f.MTime = f.MTime.Add(time.Nanosecond) },
	} {
		other := *file
		change(&other)
		if entryID(0, &other) != old || entryID(1, &other) == id {
			t.Fatal("entry identity did not bind its fields independently")
		}
	}
}

func TestSegmentRecovery(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dst := Options{ArchiveDir: root, Storage: storage.NewLocalBackend(root)}
	src := migrationSource(t)
	if _, err := MigrateRepository(dst, *src.opts); err != nil {
		t.Fatal(err)
	}
	sb, err := GetSuperblock(&dst)
	if err != nil {
		t.Fatal(err)
	}
	var active string
	for _, id := range sb.segments {
		active = "index/" + id
		break
	}
	b := dst.Storage
	journalFor := func(name string) {
		t.Helper()
		data, err := json.Marshal(journal{ID: strings.Repeat("1", 32), Base: sb.indexID, Created: []string{name}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.PutBlob(storage.JournalKey, append(data, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	journalFor(active)
	if _, err := Recover(&dst, ""); err == nil {
		t.Fatal("deleted live segment")
	}
	unused := "index/" + strings.Repeat("f", 64)
	if err := b.PutBlob(unused, []byte("staged")); err != nil {
		t.Fatal(err)
	}
	journalFor(unused)
	if n, err := Recover(&dst, ""); err != nil || n != 1 {
		t.Fatalf("recover staged segment: %d, %v", n, err)
	}
	if _, err := readRawObject(b, unused); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged segment retained: %v", err)
	}
	if _, err := GetSuperblock(&dst); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBlob(sb.sbFile); err != nil {
		t.Fatal(err)
	}
	blank, err := GetSuperblock(&dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := blank.Write(); err == nil {
		t.Fatal("replaced lost manifest with version 0")
	}
}

func TestSegmentFormatIsolation(t *testing.T) {
	t.Parallel()
	f := migrationSource(t)
	// A structurally valid version 0 index cannot absorb version 1 objects.
	if err := f.sb.dataWrite("blocks", strings.Repeat("0", 64), []byte("unrelated")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckArchive(f.opts, nil); err == nil || !strings.Contains(err.Error(), "mixed archive versions") {
		t.Fatalf("mixed repair: %v", err)
	}
	for _, name := range []string{"blocks/../outside", "entries/X", "wrong/3", "blobs/00"} {
		if err := validateManifest(map[string]string{name: strings.Repeat("0", 64)}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}
