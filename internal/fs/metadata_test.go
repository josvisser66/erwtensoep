package fs

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/storage"
)

func metadataGzip(t *testing.T, data, extra []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Extra = extra
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStrictIndexAndRecoverableMetadata(t *testing.T) {
	t.Parallel()
	// Use valid disk objects with a damaged index so fsck has a recovery source.
	f := newCheckFixture(t, storage.NewMemoryBackend())
	block := f.block("data")
	blob := f.blob(block)
	entry := f.entry("note", blob, 100)
	f.write()
	data, err := json.Marshal(f.sb)
	if err != nil {
		t.Fatal(err)
	}
	good := repoWithFile(t, storage.NewMemoryBackend(), "other", []byte("other"))
	original := snapshotObjects(t, good.Storage)
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"missing version", `"version":0,`, "", "version"},
		{"null version", `"version":0`, `"version":null`, "version"},
		{"negative generation", `"generation":1`, `"generation":-1`, "generation"},
		{"null generation", `"generation":1`, `"generation":null`, "generation"},
		{"missing section", `"entries":`, `"unknown":`, "entries"},
		{"wrong section", `"blocks":{`, `"blocks":null,"ignored":{`, "blocks"},
		{"null group", `"note":{`, `"note":null,"ignored":{`, "entry"},
		{"path mismatch", `"note":{`, `"elsewhere":{`, "record path"},
		{"bad entry ID", entry, "123456789abcdef0", "entry hash"},
		{"missing owner", `"owner":"user",`, "", "owner"},
		{"wrong owner type", `"owner":"user"`, `"owner":5`, "owner"},
		{"invalid timestamp", `"mtime":`, `"mtime":"bad","ignored":`, "note"},
		{"null mode", `"mode":384`, `"mode":null`, "mode"},
		{"negative size", `"size":"4"`, `"size":"-1"`, "invalid size"},
		{"ambiguous entry", `"blob_id":`, `"target":"a","blob_id":`, "either"},
		{"null revision", `"blob_id":`, `"revision":null,"blob_id":`, "revision"},
		{"fractional revision", `"blob_id":`, `"revision":1.5,"blob_id":`, "revision"},
		{"overflowed revision", `"blob_id":`, `"revision":4294967296,"blob_id":`, "revision"},
		{"unsafe path", `"path":"note"`, `"path":".."`, "invalid archive path"},
		{"dangling blob", blob, "0000000000000000", "missing blob"},
		{"wrong block length", `"size":4`, `"size":5`, "block data size"},
		{"zero block", `"size":4`, `"size":0`, "invalid block"},
		{"huge block", `"size":4`, `"size":1048577`, "invalid block"},
		{"wrong block ID", `"id":"` + block + `"`, `"id":"123456789abcdef0"`, "block ID"},
		{"wrong blob ID", `"id":"` + blob + `"`, `"id":"123456789abcdef0"`, "blob ID"},
		{"wrong block list", `["` + block + `"]`, `[]`, "block-list hash"},
		{"trailing document", string(data), string(data) + " {}", "multiple JSON"},
		{"null index", string(data), "null", "null superblock"},
		{"bad gzip checksum", "", "", "checksum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(string(data), tc.old, tc.replacement, 1)
			raw := metadataGzip(t, []byte(changed), nil)
			if tc.old == "" {
				raw[len(raw)-8] ^= 1
			} else if changed == string(data) {
				t.Fatal("fixture did not change")
			}
			if err := f.sb.storage.PutBlob(f.sb.sbFile, raw); err != nil {
				t.Fatal(err)
			}
			before := snapshotObjects(t, f.sb.storage)
			sb, err := GetSuperblock(f.opts)
			if sb != nil || err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), f.sb.sbFile) {
				t.Fatalf("load error = %v, want %q and index name", err, tc.want)
			}
			for _, pair := range [][2]Options{{good, *f.opts}, {*f.opts, good}} {
				if _, err := MergeRepositories(pair[0], pair[1], false, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("merge_repo error = %v, want %q", err, tc.want)
				}
			}
			report := f.check()
			if len(report.Issues) == 0 {
				t.Fatal("fsck reported a clean archive")
			}
			if !reflect.DeepEqual(before, snapshotObjects(t, f.sb.storage)) || !reflect.DeepEqual(original, snapshotObjects(t, good.Storage)) {
				t.Fatal("failed open, merge or inspection changed storage")
			}
			if err := report.Repair(); err != nil {
				t.Fatal(err)
			}
			backup, err := readRawObject(f.sb.storage, "superblock.json.gz.fsck.bak")
			if err != nil || !bytes.Equal(backup, raw) {
				t.Fatalf("damaged index was not preserved: %v", err)
			}
			if sb, err := GetSuperblock(f.opts); err != nil || sb.Entries["note"][entry] == nil {
				t.Fatalf("could not load repaired record: %v", err)
			}
			f.requireClean()
		})
	}
}

func TestUnsupportedVersionCannotBeRewritten(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	f.entry("note", f.blob(f.block("ok")), 100)
	f.write()
	f.sb.Version = 42
	f.sb.readFromDisk = true
	data, err := json.Marshal(f.sb)
	if err != nil {
		t.Fatal(err)
	}
	valid := repoWithFile(t, storage.NewMemoryBackend(), "other", []byte("other"))
	for _, trailing := range []string{"", " {}"} {
		if err := f.sb.storage.PutBlob(f.sb.sbFile, metadataGzip(t, append(data, trailing...), nil)); err != nil {
			t.Fatal(err)
		}
		before := snapshotObjects(t, f.sb.storage)
		check := func(err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), "unsupported archive version 42") {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		_, err := GetSuperblock(f.opts)
		check(err)
		_, err = CheckArchive(f.opts, nil)
		check(err)
		_, err = MergeRepositories(*f.opts, valid, false, nil)
		check(err)
		_, err = MergeRepositories(valid, *f.opts, false, nil)
		check(err)
		check(f.sb.Write())
		if !reflect.DeepEqual(before, snapshotObjects(t, f.sb.storage)) {
			t.Fatal("unsupported archive changed")
		}
	}
}

func TestTypedVersionsRoundTrip(t *testing.T) {
	t.Parallel()
	f := newCheckFixture(t, storage.NewMemoryBackend())
	id := f.block("same")
	blob := f.blob(id, id)
	empty := f.blob([]string{}...)
	f.entry("empty", empty, 100)
	stats := FileStats{Owner: "u", Group: "g", Size: "8", Mode: 0640, MTime: time.Unix(10, 123456789).UTC()}
	file := &RegularFile{Path: "note", BlobID: blob, FileStats: stats}
	revised := *file
	revised.Revision = 2
	link := &Symlink{Path: "alias", Target: "note", FileStats: FileStats{Size: "4", Mode: os.ModeSymlink | 0777, MTime: stats.MTime}}
	for _, e := range []Entry{file, &revised, link} {
		f.sb.addEntry(e.hash(), e)
		if err := f.sb.jsonWrite("entries", e.hash(), e); err != nil {
			t.Fatal(err)
		}
	}
	f.write()
	before, err := json.Marshal(f.sb)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := GetSuperblock(f.opts)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(sb)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("wire format changed: %v\n%s\n%s", err, before, after)
	}
	var versions Versions = sb.Entries["note"]
	latestID, latest := versions.Latest()
	rf, ok := latest.(*RegularFile)
	if !ok || latestID != revised.hash() || rf.Revision != 2 || rf.SizeBytes() != 8 || !rf.MTime.Equal(stats.MTime) {
		t.Fatalf("incorrect revised entry: %+v", latest)
	}
	sl, ok := sb.Entries["alias"][link.hash()].(*Symlink)
	if !ok || sl.Target != "note" || sl.SizeBytes() != 4 {
		t.Fatalf("incorrect symlink: %+v", sl)
	}
	refs := sb.Blocks[id].blobs
	if sb.Blobs[blob].size != 8 || len(refs) != 2 || refs[0] != sb.Blobs[blob] || refs[1] != refs[0] {
		t.Fatal("lost blob size or repeated block back-pointers")
	}
	f.requireClean()
}

func TestRebuildRejectsInvalidMetadataBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing extra", "short extra", "zero length", "too large", "wrong length", "bad blob", "bad entry", "bad entry checksum", "trailing JSON", "missing blob", "missing block", "wrong entry name", "entry size"} {
		t.Run(fault, func(t *testing.T) {
			f := newCheckFixture(t, storage.NewMemoryBackend())
			block := f.block("test")
			blob := f.blob(block)
			id := f.entry("note", blob, 100)
			f.write()
			put := func(key string, data []byte) {
				t.Helper()
				if err := f.sb.storage.PutBlob(key, data); err != nil {
					t.Fatal(err)
				}
			}
			put("rebuilt_superblock.json", []byte("previous candidate"))
			switch fault {
			case "missing extra", "short extra", "zero length", "too large", "wrong length":
				extra := map[string][]byte{"short extra": {4}, "zero length": {0, 0, 0, 0}, "too large": binary.LittleEndian.AppendUint32(nil, BlockSize+1), "wrong length": {3, 0, 0, 0}}[fault]
				put("blocks/"+block, metadataGzip(t, []byte("test"), extra))
			case "bad blob":
				if err := f.sb.dataWrite("blobs", blob, []byte(`{"id":42}`)); err != nil {
					t.Fatal(err)
				}
			case "bad entry":
				if err := f.sb.dataWrite("entries", id, []byte(`{"path":"x","owner":123}`)); err != nil {
					t.Fatal(err)
				}
			case "bad entry checksum":
				data, err := readRawObject(f.sb.storage, "entries/"+id)
				if err != nil {
					t.Fatal(err)
				}
				data[len(data)-8] ^= 1
				put("entries/"+id, data)
			case "trailing JSON":
				data, _ := json.Marshal(f.sb.Entries["note"][id])
				if err := f.sb.dataWrite("entries", id, append(data, " {}"...)); err != nil {
					t.Fatal(err)
				}
			case "missing blob":
				f.delete("blobs/" + blob)
			case "missing block":
				f.delete("blocks/" + block)
			case "wrong entry name":
				if err := f.sb.jsonWrite("entries", "0000000000000000", f.sb.Entries["note"][id]); err != nil {
					t.Fatal(err)
				}
			case "entry size":
				file := *f.sb.Entries["note"][id].(*RegularFile)
				file.Size = "5"
				if err := f.sb.jsonWrite("entries", file.hash(), &file); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotObjects(t, f.sb.storage)
			err := RebuildSuperblock(f.opts)
			if err == nil || !(strings.Contains(err.Error(), "entries/") || strings.Contains(err.Error(), "blobs/")) {
				t.Fatalf("expected error naming damaged descriptor, got %v", err)
			}
			if !reflect.DeepEqual(before, snapshotObjects(t, f.sb.storage)) {
				t.Fatal("rebuild changed storage on failure")
			}
		})
	}
}

func TestIndexReadFailureIsNotRepairable(t *testing.T) {
	f := newCheckFixture(t, storage.NewMemoryBackend())
	f.write()
	failure := errors.New("device read failed")
	f.opts.Storage = failingCheckBackend{Backend: f.sb.storage, key: f.sb.sbFile, err: failure}
	if sb, err := GetSuperblock(f.opts); sb != nil || !errors.Is(err, failure) {
		t.Fatalf("load: %v", err)
	}
	if report, err := CheckArchive(f.opts, nil); report != nil || !errors.Is(err, failure) {
		t.Fatalf("fsck: %v", err)
	}
}

func TestSymlinkMetadataValidation(t *testing.T) {
	t.Parallel()
	link := Symlink{Path: "link", Target: "../other", FileStats: FileStats{Mode: os.ModeSymlink | 0777, Size: "8", MTime: time.Unix(100, 0).UTC()}}
	for _, tc := range []struct {
		name   string
		change func(*Symlink)
		want   string
	}{
		{"relative target", func(*Symlink) {}, ""},
		{"empty target", func(sl *Symlink) { sl.Target = "" }, "target"},
		{"NUL target", func(sl *Symlink) { sl.Target = "a\x00b" }, "target"},
		{"file mode", func(sl *Symlink) { sl.Mode = 0640 }, "mode"},
		{"parent path", func(sl *Symlink) { sl.Path = ".." }, "path"},
		{"unclean path", func(sl *Symlink) { sl.Path = "dir/../link" }, "path"},
		{"absolute path", func(sl *Symlink) { sl.Path = "/link" }, "path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sl := link
			tc.change(&sl)
			data, err := json.Marshal(sl)
			if err != nil {
				t.Fatal(err)
			}
			// Use the matching hash so these failures test the metadata rules.
			entry, err := parseCheckedEntry(data, sl.hash())
			if tc.want == "" {
				if err != nil || !sameEntry(entry, &sl) {
					t.Fatalf("valid link: %v, %v", entry, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}
