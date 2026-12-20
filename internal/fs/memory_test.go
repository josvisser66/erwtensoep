package fs

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

func TestVerifyTracesOnlyAffectedPaths(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	block := f.block("repeat")
	blob := f.blob(block, block)
	entry := f.entry("b", blob, 1)
	f.entry("a", blob, 2)
	f.entry("b", blob, 3)
	f.entry("a", f.blob(block), 4)
	f.entry("unrelated", f.blob(f.block("elsewhere")), 5)
	f.delete("blocks/" + block)
	f.delete("entries/" + entry)
	if err := f.sb.storage.PutBlob("blobs/"+blob, []byte("broken")); err != nil {
		t.Fatal(err)
	}
	got := make(map[string][]string)
	f.opts.Progress = func(e progress.Event) {
		if e.Phase == "missing" || e.Phase == "corrupt" {
			got[e.Path] = e.Related
		}
	}
	if err := f.sb.Verify(false); !errors.Is(err, ErrVerification) {
		t.Fatal(err)
	}
	want := map[string][]string{"blocks/" + block: {"a", "b"}, "blobs/" + blob: {"a", "b"}, "entries/" + entry: {"b"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("affected paths %v, want %v", got, want)
	}
}

func TestStreamedIndexMatchesVersionZero(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	compare := func() {
		t.Helper()
		var old, new bytes.Buffer
		if err := json.NewEncoder(&old).Encode(f.sb); err != nil {
			t.Fatal(err)
		}
		if err := f.sb.writeIndex(&new); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(old.Bytes(), new.Bytes()) {
			t.Fatalf("version 0 changed:\n%s\n%s", old.String(), new.String())
		}
	}
	compare()
	blob := f.blob(f.block("data"))
	f.entry("z", blob, 1)
	f.entry("a/猫 & <quotes> \"test\"", blob, 1)
	f.entry("z", blob, 2)
	f.write()
	compare()
	if err := f.sb.writeIndex(io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestRemovalPublishesSparseReferenceChanges(t *testing.T) {
	t.Parallel()
	b := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	f := newCheckFixture(t, b)
	block := f.block("x")
	repeated := f.blob(block, block)
	other := f.blob(block)
	f.entry("one", repeated, 1)
	f.entry("two", repeated, 2)
	f.entry("three", other, 3)
	unused := f.blob(block, f.block("orphan"))
	f.write()
	sb, err := GetSuperblock(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	check := func(wantBlob, wantBlock int) {
		t.Helper()
		if !sb.refsValid || sb.Blocks[block].refs != wantBlock {
			t.Fatalf("block references %+v, want %d", sb.Blocks[block], wantBlock)
		}
		if wantBlob == 0 && sb.Blobs[repeated] != nil || wantBlob > 0 && sb.Blobs[repeated].refs != wantBlob {
			t.Fatalf("blob references %+v, want %d", sb.Blobs[repeated], wantBlob)
		}
	}
	check(2, 4)
	failure := errors.New("injected failure")
	b.writeErr = failure
	if n, err := sb.RemovePaths([]string{"one"}); n != 0 || !errors.Is(err, failure) {
		t.Fatalf("publication: %d, %v", n, err)
	}
	check(2, 4)
	b.writeErr = nil
	if _, err := sb.RemovePaths([]string{"one"}); err != nil {
		t.Fatal(err)
	}
	check(1, 3)
	if sb.Blobs[unused] != nil || len(sb.Blocks) != 1 {
		t.Fatal("previously unreferenced objects were retained")
	}
	b.deleteErr = failure
	if n, err := sb.RemovePaths([]string{"two"}); n != 1 || !errors.Is(err, failure) {
		t.Fatalf("cleanup: %d, %v", n, err)
	}
	check(0, 1)
	sb, err = GetSuperblock(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	check(0, 1)
	b.deleteErr = nil
	if _, err := sb.RemovePaths([]string{"three"}); err != nil || len(sb.Blocks) != 0 || len(sb.Blobs) != 0 {
		t.Fatalf("last removal: %v", err)
	}
}

func TestRemovalRechecksSharedBlobAfterEntryEdit(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	block := f.block("shared")
	blob := f.blob(block)
	f.entry("original", blob, 1)
	f.write()
	sb, err := GetSuperblock(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	// A new in-memory path shares a blob whose loaded count was one.
	f.sb = sb
	f.entry("alias", blob, 2)
	if n, err := sb.RemovePaths([]string{"original"}); n != 1 || err != nil {
		t.Fatalf("remove original: %d, %v", n, err)
	}
	if sb.Blobs[blob] == nil || sb.Blobs[blob].refs != 1 || sb.Blocks[block] == nil {
		t.Fatal("lost the surviving path's data")
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	if n, err := sb.RemovePaths([]string{"alias"}); n != 1 || err != nil || len(sb.Blobs)+len(sb.Blocks) != 0 {
		t.Fatalf("remove alias: %d, %v", n, err)
	}
}

func TestCompactTarHeadersValidatePAXChanges(t *testing.T) {
	t.Parallel()
	sb, _ := newTarArchive(t)
	scan := func(value, content string) [32]byte {
		t.Helper()
		entry := tarFile("member", content)
		entry.header.Format = tar.FormatPAX
		entry.header.PAXRecords = map[string]string{"vendor.note": value}
		raw := tarTestBytes(t, []tarTestEntry{entry}, true)
		members, err := sb.scanTar(bytes.NewReader(raw), true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return members[0].headerSum
	}
	if scan("first", "abc") == scan("other", "abc") {
		t.Fatal("extended header change was missed")
	}
	if scan("first", "abc") != scan("first", "def") {
		t.Fatal("header digest includes payload bytes")
	}
}

func TestCompareSpilledInventories(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	a := writeTestTar(t, ".tar.gz", []tarTestEntry{tarLink("alias", "mid", tar.TypeLink), tarFile("same", "first"), tarLink("mid", "target", tar.TypeLink), tarFile("left", "abc"), tarFile("target", "payload"), tarFile("./same", "second"), tarLink("link", "target\nline", tar.TypeSymlink)})
	b := writeTestTar(t, ".tar", []tarTestEntry{tarFile("right", "abc"), tarFile("same", "first"), tarFile("target", "payload"), tarFile("alias", "payload"), tarFile("mid", "payload"), tarLink("link", "target\nline", tar.TypeSymlink)})
	for _, shallow := range []bool{false, true} {
		var want *CompareReport
		var issues []CompareIssue
		opts := CompareOptions{Shallow: shallow, Issue: func(issue CompareIssue) error { issues = append(issues, issue); return nil }}
		want, err := CompareArchives(a, b, opts)
		if err != nil || want.Matched != 5 || want.InvalidMembers != 1 || want.LeftOnly != 1 || want.RightOnly != 1 {
			t.Fatalf("reference: %+v %v", want, err)
		}
		original := slices.Clone(issues)
		issues = nil
		got, err := compareArchives(a, b, opts, 1)
		if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(issues, original) {
			t.Fatalf("spilled: %+v, %+v, %v", got, issues, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := compareArchives(a, b, CompareOptions{Context: ctx, Issue: func(CompareIssue) error { cancel(); return nil }}, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	cyclic := writeTestTar(t, ".tar", []tarTestEntry{tarLink("a", "b", tar.TypeLink), tarLink("b", "a", tar.TypeLink)})
	if _, err := compareArchives(cyclic, b, CompareOptions{}, 1); err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatalf("cycle: %v", err)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatalf("leaked comparison metadata: %v %v", files, err)
	}
	t.Setenv("TMPDIR", filepath.Join(tmp, "absent"))
	if _, err := compareArchives(a, b, CompareOptions{}, 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch failure: %v", err)
	}
}

func TestCompareScratchRoundTripAndTruncation(t *testing.T) {
	t.Parallel()
	idx := compareIndex{ctx: context.Background(), limit: 1}
	defer idx.close()
	name := "non-UTF8-\xff\n"
	original := archiveFingerprint{kind: storage.ArchiveSymlink, link: "\xff\n" + strings.Repeat("x", 8192)}
	if err := idx.add(name, original); err != nil {
		t.Fatal(err)
	}
	if err := idx.finish(nil); err != nil {
		t.Fatal(err)
	}
	c, err := idx.cursor(nil)
	if err != nil {
		t.Fatal(err)
	}
	row, ok, err := c.next()
	if err != nil || !ok || row.name != name || row.archiveFingerprint != original {
		t.Fatalf("scratch record did not round trip: %v", err)
	}
	if _, err := idx.file.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.cursor(nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("impossible record length: %v", err)
	}
	if err := idx.file.Truncate(1); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.cursor(nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated scratch: %v", err)
	}
}
