package fs

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

// The normal index loader and link transaction need only metadata, even
// when the source spans multiple blocks.
type linkMetadataStore struct{ storage.Backend }

func (b linkMetadataStore) GetBlob(key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, "blocks/") || strings.HasPrefix(key, "blobs/") {
		return nil, fmt.Errorf("unexpected read of %s", key)
	}
	return b.Backend.GetBlob(key)
}

func (b linkMetadataStore) PutBlob(key string, data []byte) error {
	if strings.HasPrefix(key, "blocks/") || strings.HasPrefix(key, "blobs/") {
		return fmt.Errorf("unexpected write of %s", key)
	}
	return b.Backend.PutBlob(key, data)
}

func TestLinkVersionSharesData(t *testing.T) {
	for _, format := range []int{0, 1} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			sb, opts := newTarArchive(t)
			if err := sb.SelectVersion(format); err != nil {
				t.Fatal(err)
			}
			const source, dest = "notes*.txt", "saved/sub/notes[1].txt"
			want := strings.Repeat("a", BlockSize) + "old"
			file := writeTestTar(t, ".tar", []tarTestEntry{
				tarFile(source, want), tarFile(source, "current"),
			})
			if n, failed, err := sb.Merge(file); err != nil || failed != 0 || n != 2 {
				t.Fatalf("merge: %d/%d %v", n, failed, err)
			}
			guarded := *opts
			guarded.Storage = linkMetadataStore{opts.Storage}
			sb, err := GetSuperblock(&guarded)
			if err != nil {
				t.Fatal(err)
			}
			latestID, _ := sb.Entries[source].Latest()
			var oldID string
			for id := range sb.Entries[source] {
				if id != latestID {
					oldID = id
				}
			}
			original := sb.Entries[source][oldID].(*RegularFile)
			expected := *original
			expected.Path = dest
			before, generation := sb.segments, sb.Generation
			if err := sb.LinkVersion(source, dest, oldID); err != nil {
				t.Fatal(err)
			}
			if original.Path != source || sb.Generation != generation+1 || len(sb.Entries[source]) != 2 {
				t.Fatal("link changed the source or failed to publish one generation")
			}
			for name, digest := range before {
				if name != slot("entries", dest) && sb.segments[name] != digest {
					t.Fatalf("changed unrelated index segment %s", name)
				}
			}
			sb, err = GetSuperblock(opts)
			if err != nil {
				t.Fatal(err)
			}
			id, linked := sb.Entries[dest].Latest()
			if len(sb.Entries[dest]) != 1 || id == oldID || id != entryID(format, &expected) ||
				!sameEntry(linked, &expected) || len(sb.Blobs) != 2 || len(sb.Blocks) != 3 {
				t.Fatalf("wrong link or duplicated content: %s %+v", id, linked)
			}
			checkMergedRepo(t, *opts)
			if _, err := sb.RemovePaths([]string{source}); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			if _, err := sb.RestoreVersions(map[string]string{dest: id}, out); err != nil {
				t.Fatal(err)
			}
			assertRestoredText(t, out, dest, want)
			if _, err := sb.RemovePaths([]string{dest}); err != nil || len(sb.Blocks)+len(sb.Blobs) != 0 {
				t.Fatalf("last link removal: %v, %d blocks, %d blobs", err, len(sb.Blocks), len(sb.Blobs))
			}
		})
	}
}

func TestLinkVersionRejectsConflicts(t *testing.T) {
	b := storage.NewMemoryBackend()
	sb, opts := snapshotFixture(t, b, false)
	if _, err := sb.ChangeTombstones([]string{"blocked"}, false); err != nil {
		t.Fatal(err)
	}
	before := snapshotObjects(t, b)
	otherID, _ := sb.Entries["other"].Latest()
	for _, tc := range []struct{ source, dest, id string }{
		{"missing", "new", ""}, {"team", "new", ""}, {"alias", "new", ""},
		{"team/notes", "new", otherID}, {"other", "other", ""}, {"other", "team", ""},
		{"other", "team/notes", ""}, {"other", "alias", ""}, {"other", "alias/sub", ""},
		{"other", "team/notes/sub", ""}, {"other", "blocked/sub", ""}, {"other", "blocked", ""},
		{"/other", "new", ""}, {"other", "a/../new", ""}, {"other", "new/", ""},
	} {
		if err := sb.LinkVersion(tc.source, tc.dest, tc.id); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
	opts.ReadOnly = true
	ro, err := GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.LinkVersion("other", "new", ""); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatalf("read-only link: %v", err)
	}
	if !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatal("rejected link changed the repository")
	}
}

func TestLinkVersionRollbackAndSnapshot(t *testing.T) {
	b := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	sb, opts := snapshotFixture(t, b, false)
	stale, err := GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	gen := sb.Generation
	b.writeErr = errors.New("failed publication")
	if err := sb.LinkVersion("team/notes", "copy", ""); !errors.Is(err, b.writeErr) {
		t.Fatalf("expected publication error, got %v", err)
	}
	b.writeErr = nil
	if sb.Generation != gen || sb.Entries["copy"] != nil {
		t.Fatal("failed link changed the live index")
	}
	checkMergedRepo(t, opts)
	if err := sb.LinkVersion("team/notes", "copy", ""); err != nil {
		t.Fatal(err)
	}
	if err := stale.LinkVersion("other", "stale", ""); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale link: %v", err)
	}
	if err := sb.CreateSnapshot("keep"); err != nil {
		t.Fatal(err)
	}
	pinnedID, _ := sb.Entries["copy"].Latest()
	if _, err := sb.RemovePaths([]string{"copy"}); err != nil {
		t.Fatal(err)
	}
	if err := sb.LinkVersion("copy", "from-snapshot", pinnedID); err == nil {
		t.Fatal("linked a version retained only by a snapshot")
	}
	// The snapshot pins the original destination descriptor.
	if err := sb.LinkVersion("team/notes", "copy", ""); err != nil {
		t.Fatal(err)
	}
	if err := sb.DeleteSnapshot("keep"); err != nil {
		t.Fatal(err)
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
}
