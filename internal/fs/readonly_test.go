package fs

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestReadOnlyRepositoryBlocksMutationsAndAllowsReads(t *testing.T) {
	b := storage.NewMemoryBackend()
	f := newCheckFixture(t, b)
	blob := f.blob(f.block("payload"))
	id := f.entry("file", blob, 100)
	f.write()
	before, err := readRawObject(b, "superblock.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	opts := &Options{ArchiveDir: t.TempDir(), Storage: b, ReadOnly: true}
	sb, err := GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !sb.ReadOnly() {
		t.Fatal("flag not reflected by repository")
	}
	if err := sb.Write(); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	if _, _, err := sb.Merge("nonexistent"); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	if _, err := sb.RemoveVersions(map[string][]string{"file": {id}}); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	if _, err := sb.RemovePaths([]string{"file"}); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	if err := RebuildSuperblock(opts); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	if len(sb.Entries["file"]) != 1 {
		t.Fatal("read-only removal changed live index")
	}
	r, err := sb.OpenRegularFile(sb.Entries["file"][id].(*RegularFile))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || string(data) != "payload" {
		t.Fatalf("%q %v", data, err)
	}
	if _, err := sb.Stats(); err != nil {
		t.Fatal(err)
	}
	if n, err := sb.Restore([]string{"file"}, t.TempDir()); err != nil || n != 1 {
		t.Fatalf("restore %d %v", n, err)
	}
	report, err := CheckArchive(opts, nil)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	if err := report.Repair(); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatal(err)
	}
	after, err := readRawObject(b, "superblock.json.gz")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only operation changed index")
	}
	missing := &Options{ArchiveDir: filepath.Join(t.TempDir(), "missing"), ReadOnly: true}
	if _, err := GetSuperblock(missing); err == nil {
		t.Fatal("created an empty read-only repository")
	}
}

func TestReadOnlyLegacySuperblockFallback(t *testing.T) {
	b := storage.NewMemoryBackend()
	f := newCheckFixture(t, b)
	f.entry("file", f.blob(f.block("data")), 100)
	f.write()
	compressed, err := readRawObject(b, "superblock.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(gz)
	_ = gz.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob("superblock.json", plain); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBlob("superblock.json.gz"); err != nil {
		t.Fatal(err)
	}
	if sb, err := GetSuperblock(f.opts); err == nil || sb != nil {
		t.Fatal("writable open shadowed legacy index")
	}
	if report, err := CheckArchive(f.opts, nil); err == nil || report != nil {
		t.Fatal("offered to replace a legacy index during repair")
	}
	opts := &Options{ArchiveDir: t.TempDir(), Storage: b, ReadOnly: true}
	sb, err := GetSuperblock(opts)
	if err != nil || len(sb.Entries["file"]) != 1 {
		t.Fatalf("legacy read: %v", err)
	}
	report, err := CheckArchive(opts, nil)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("legacy fsck: %+v %v", report, err)
	}
	if err := b.PutBlob("superblock.json.gz", []byte("corrupt")); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSuperblock(opts); err == nil {
		t.Fatal("silently fell back from a corrupt modern index")
	}
	report, err = CheckArchive(opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, issue := range report.Issues {
		found = found || (issue.Kind == "corrupt" && issue.Key == "superblock.json.gz")
	}
	if !found {
		t.Fatal("fsck hid corrupt modern index")
	}
}
