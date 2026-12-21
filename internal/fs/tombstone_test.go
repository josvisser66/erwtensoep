package fs

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestTombstoneAllViews(t *testing.T) {
	for _, kind := range []string{"memory", "encrypted-s3"} {
		t.Run(kind, func(t *testing.T) {
			var backend storage.Backend = storage.NewMemoryBackend()
			if kind == "encrypted-s3" {
				_, backend = transactionS3(t)
			}
			sb, opts := snapshotFixture(t, backend, kind == "encrypted-s3")
			if err := sb.CreateSnapshot("both"); err != nil {
				t.Fatal(err)
			}
			if _, err := sb.RemovePaths([]string{"team/notes"}); err != nil {
				t.Fatal(err)
			}
			if err := sb.CreateSnapshot("later"); err != nil {
				t.Fatal(err)
			}
			// Only a snapshot holds the deleted path, and another path still needs one blob.
			r, err := sb.ChangeTombstones([]string{"team/", "team", "alias"}, false)
			if err != nil || r != (TombstoneReport{Markers: 2, Versions: 3, Snapshots: 2}) {
				t.Fatalf("%+v %v", r, err)
			}
			sb = openTransactionTest(t, &opts)
			if !slices.Equal(sb.Tombstones(), []string{"alias", "team"}) {
				t.Fatal(sb.Tombstones())
			}
			for _, name := range []string{"", "both", "later"} {
				view := sb
				if name != "" {
					view, err = sb.snapshotView(name)
					if err != nil {
						t.Fatal(err)
					}
				}
				if len(view.Entries) != 1 || len(view.Entries["other"]) != 1 || len(view.Blobs) != 1 || len(view.Blocks) != 1 {
					t.Fatalf("wrong retained graph in %q: %#v", name, view.Entries)
				}
			}
			if err := sb.Verify(false); err != nil {
				t.Fatal(err)
			}
			checkMergedRepo(t, opts)
			if err := sb.MovePath("other", "team", false); err == nil {
				t.Fatal("moved onto tombstone")
			}
			if err := sb.CreateSnapshot("after"); err != nil {
				t.Fatal(err)
			}
			if _, err := sb.ChangeTombstones([]string{"team"}, true); err != nil {
				t.Fatal(err)
			}
			sb = openTransactionTest(t, &opts)
			if !slices.Equal(sb.Tombstones(), []string{"alias"}) || sb.Entries["team/notes"] != nil {
				t.Fatal("removing marker resurrected data or lost another marker")
			}
		})
	}
}

func TestTombstoneSharedSnapshotsAndNestedMarkers(t *testing.T) {
	sb, opts := snapshotFixture(t, storage.NewMemoryBackend(), false)
	for _, name := range []string{"first", "second"} {
		if err := sb.CreateSnapshot(name); err != nil {
			t.Fatal(err)
		}
	}
	// Removing the same object in two identical snapshots must not count
	// or retire it twice. The other blob is still reachable in snapshots only.
	if _, err := sb.RemovePaths([]string{"other"}); err != nil {
		t.Fatal(err)
	}
	r, err := sb.ChangeTombstones([]string{"team/notes", "team"}, false)
	if err != nil || r.Versions != 2 || r.Snapshots != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := sb.ChangeTombstones([]string{"team"}, true); err != nil {
		t.Fatal(err)
	}
	sb = openTransactionTest(t, &opts)
	if !slices.Equal(sb.Tombstones(), []string{"team/notes"}) {
		t.Fatal(sb.Tombstones())
	}
	for _, name := range []string{"first", "second"} {
		view, err := sb.snapshotView(name)
		if err != nil || len(view.Entries["team/notes"]) != 0 || len(view.Entries["other"]) != 1 {
			t.Fatalf("snapshot %s: %v", name, err)
		}
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	checkMergedRepo(t, opts)
}

func TestTombstoneAtomicity(t *testing.T) {
	b := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	sb, opts := snapshotFixture(t, b, false)
	if err := sb.CreateSnapshot("before"); err != nil {
		t.Fatal(err)
	}
	before := snapshotObjects(t, b)
	for _, bad := range []string{"", ".", "/", "a/..", "../x", "/x", "a//b", "a//", "bad\x00name"} {
		if _, err := sb.ChangeTombstones([]string{"other", bad}, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	sb.options.DryRun = true
	r, err := sb.ChangeTombstones([]string{"team"}, false)
	if err != nil || r.Versions != 2 || r.Snapshots != 1 || !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatalf("preview changed storage or wrong report: %+v %v", r, err)
	}
	sb.options.DryRun = false
	before[sb.sbFile+".bak"] = before[sb.sbFile]
	b.writeErr = errors.New("publication failed")
	if _, err := sb.ChangeTombstones([]string{"team"}, false); !errors.Is(err, b.writeErr) {
		t.Fatal(err)
	}
	if len(sb.Tombstones()) != 0 || len(sb.Entries["team/notes"]) != 2 || !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatal("failed publication changed archive")
	}
	b.writeErr = nil
	if _, err := sb.ChangeTombstones([]string{"team"}, false); err != nil {
		t.Fatal(err)
	}
	checkMergedRepo(t, opts)
}

func TestTombstoneTarImports(t *testing.T) {
	testTarModes(t, func(t *testing.T, single bool) {
		for _, suffix := range []string{".tar", ".tar.gz"} {
			sb, opts := newTarArchive(t)
			opts.SinglePass = single
			if _, err := sb.ChangeTombstones([]string{"cache", "private/x"}, false); err != nil {
				t.Fatal(err)
			}
			sb = openTransactionTest(t, opts)
			archive := writeTestTar(t, suffix, []tarTestEntry{
				tarFile("cache", "blocked"), tarFile("cache/target", "shared"), tarFile("cache2", "keep"),
				tarLink("private/x", "elsewhere", tar.TypeSymlink), tarLink("cache/link", "cache/target", tar.TypeLink),
				tarLink("allowed", "cache/target", tar.TypeLink), tarFile("private/xy", "keep"),
				tarFile("project/tmp/file", "ignore"), tarFile("other/project/tmp/file", "keep"),
				tarFile("project/.erwtensoep", "/tmp\n"), tarFile(".erwtensoep", ".erwtensoep\n"),
			})
			if n, f, err := sb.Merge(archive); n != 4 || f != 0 || err != nil {
				t.Fatalf("merge: %d/%d %v %v", n, f, err, sb.Entries)
			}
			sb = openTransactionTest(t, opts)
			for _, name := range []string{"allowed", "cache2", "private/xy", "other/project/tmp/file"} {
				if len(sb.Entries[name]) != 1 {
					t.Fatal(name, sb.Entries)
				}
			}
			if len(sb.Blobs) != 2 || len(sb.Blocks) != 2 {
				t.Fatal("retained excluded payload")
			}
			checkMergedRepo(t, *opts)
		}
	})
}

func TestTombstoneExport(t *testing.T) {
	sb, opts := newTarArchive(t)
	names := []string{"projects/cache", "a[b]*?", "line\nbreak", `literal\n`, " spaces "}
	if _, err := sb.ChangeTombstones(names, false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rules := filepath.Join(dir, ".erwtensoep")
	original := "*.tmp\n.erwtensoep\n/projects/cache"
	if err := os.WriteFile(rules, []byte(original), 0640); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{4, 0} {
		n, err := sb.ExportTombstones(dir)
		if n != want || err != nil {
			t.Fatal(n, err)
		}
	}
	data, err := os.ReadFile(rules)
	if err != nil || !strings.HasPrefix(string(data), original+"\n") || strings.Count(string(data), "\n") != 7 {
		t.Fatal(string(data), err)
	}
	if st, err := os.Stat(rules); err != nil || st.Mode().Perm() != 0640 {
		t.Fatal(st, err)
	}
	for _, name := range append(names, "other/projects/cache", "projects/cache2", "abXy", "other/test.tmp") {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	other, _ := newTarArchive(t)
	if n, f, err := other.Merge(dir); n != 3 || f != 0 || err != nil {
		t.Fatal(n, f, err, other.Entries)
	}
	for _, name := range []string{"other/projects/cache", "projects/cache2", "abXy"} {
		if other.Entries[name] == nil {
			t.Fatal(name, other.Entries)
		}
	}
	if _, err := sb.ExportTombstones(opts.ArchiveDir); err == nil {
		t.Fatal("wrote into archive")
	}
	unsafe := t.TempDir()
	if err := os.Symlink(rules, filepath.Join(unsafe, ".erwtensoep")); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.ExportTombstones(unsafe); err == nil {
		t.Fatal("followed .erwtensoep symlink")
	}
}
