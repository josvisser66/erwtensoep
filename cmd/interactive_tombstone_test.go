package main

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/gdamore/tcell/v2"

	"josvisser.nl/erwtensoep/internal/fs"
)

// One path has two file versions, descendants and a snapshot-only child.
// Use real descriptors so every assertion can be repeated after reopening.
func interactiveTombstoneFixture(t *testing.T) (*fs.Superblock, *fs.Options, string) {
	t.Helper()
	opts := &fs.Options{ArchiveDir: t.TempDir(), MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SelectVersion(1); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	merge := func() {
		t.Helper()
		if _, failures, err := sb.Merge(src); err != nil || failures != 0 {
			t.Fatalf("merge: %d %v", failures, err)
		}
	}
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "first")
	merge()
	write("a", "second")
	merge()
	src = t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "a"), 0700); err != nil {
		t.Fatal(err)
	}
	write("a/child", "shared")
	write("a/.hidden", "snapshot only")
	write("ab", "shared")
	if err := os.Symlink("a", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	merge()
	if err := sb.CreateSnapshot("before"); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.RemovePaths([]string{"a/.hidden"}); err != nil {
		t.Fatal(err)
	}
	return sb, opts, src
}

func checkInteractiveTombstone(t *testing.T, opts *fs.Options, src string) {
	t.Helper()
	for _, snapshot := range []string{"", "before"} {
		o := *opts
		o.Snapshot = snapshot
		sb, err := fs.GetSuperblock(&o)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(sb.Tombstones(), []string{"a"}) || len(sb.Entries) != 2 || sb.Entries["ab"] == nil || sb.Entries["link"] == nil {
			t.Fatalf("view %q: markers %v, entries %v", snapshot, sb.Tombstones(), sb.Entries)
		}
		if snapshot == "" {
			if n, f, err := sb.Merge(src); err != nil || n != 0 || f != 0 {
				t.Fatalf("reimport: %d/%d %v", n, f, err)
			}
			if err := sb.Verify(false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestShellTombstone(t *testing.T) {
	sb, opts, src := interactiveTombstoneFixture(t)
	var out, warnings bytes.Buffer
	s := newArchiveShell(sb, strings.NewReader("cd a\ntombstone add --dry-run /a/\ntombstone /a\nno\ncat child\ntombstone add ../a\nyes\npwd\ntombstone list\nexit\n"), &out, &warnings)
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"would delete 4 versions (1 snapshot affected)", "ALL snapshots", "shared", "deleted 4 versions", "erwtensoep:/ a\n"} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("missing %q in %q, errors %q", expected, out.String(), warnings.String())
		}
	}
	if strings.Count(warnings.String(), "\n") != 1 || !strings.Contains(warnings.String(), "canceled") || s.cwd != "/" {
		t.Fatalf("cwd %q, errors %q", s.cwd, warnings.String())
	}
	if names := s.completePath("a", false, false); !slices.Equal(names, []string{"ab"}) {
		t.Fatal(names)
	}
	checkInteractiveTombstone(t, opts, src)
}

func TestShellTombstonePathsAndSafety(t *testing.T) {
	s, out := testArchiveShell(t)
	for _, line := range []string{"tombstone", "tombstone add -y /", "tombstone -y alpha.txt .", "tombstone -y dir/..", "tombstone add -y alpha.txt/sub", "tombstone remove alpha.txt", `help "tombstone -y -- alpha.txt"`} {
		if err := s.execute(line); err == nil || len(s.sb.Tombstones()) != 0 {
			t.Fatalf("unsafe command %q: %v", line, err)
		}
	}
	shellOutput(t, s, out, "cd link")
	shellOutput(t, s, out, `tombstone add -y 'sub/long.txt' '../space dir/a b.txt'`)
	shellOutput(t, s, out, `tombstone -y add /link/ /missing/sub /alpha.*`)
	if got := s.sb.Tombstones(); !slices.Equal(got, []string{"alpha.txt", "dir/sub/long.txt", "link", "missing/sub", "space dir/a b.txt"}) {
		t.Fatalf("markers %v", got)
	}
	if s.cwd != "/" || s.sb.Entries["dir/note.txt"] == nil {
		t.Fatal("followed final link or kept invalid cwd")
	}

	// A file called -y returned by globbing must never opt into deletion.
	s.sb.Entries["-y"] = s.sb.Entries["empty"]
	s.nodes = archiveTree(s.sb)
	if err := s.execute("tombstone add *"); err == nil || !strings.Contains(err.Error(), "canceled") || s.sb.Entries["empty"] == nil {
		t.Fatalf("expanded filename bypassed confirmation: %v", err)
	}
}

func TestMCTombstone(t *testing.T) {
	sb, opts, src := interactiveTombstoneFixture(t)
	m := newMC(sb, opts)
	key := mcTestScreen(t, m)
	var display string
	m.app.SetAfterDrawFunc(func(screen tcell.Screen) {
		w, h := screen.Size()
		var text strings.Builder
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				ch, _, _, _ := screen.GetContent(x, y)
				// Read wrapped text independently of the modal's side borders.
				if unicode.IsPrint(ch) && ch != '║' {
					text.WriteRune(ch)
				}
			}
			text.WriteByte(' ')
		}
		display = strings.Join(strings.Fields(text.String()), " ")
	})
	m.panes[1].open(m.nodes.lookup("/a/"), 0)
	key(tcell.KeyTab, 0)
	key(tcell.KeyF7, 0) // The parent row is never a target.
	if m.app.GetFocus() != m.panes[1].table {
		t.Fatal("offered to mark parent row")
	}
	key(tcell.KeyTab, 0)
	key(tcell.KeyF7, 0) // File row.
	for _, text := range []string{"Tombstone /a?", "ALL snapshots", "4 versions", "1 snapshot", "Cancel"} {
		if !strings.Contains(display, text) {
			t.Fatalf("missing %q in confirmation: %s", text, display)
		}
	}
	key(tcell.KeyEnter, 0) // Cancel is the default.
	if len(sb.Tombstones()) != 0 || len(sb.Entries["a"]) != 2 {
		t.Fatal("cancel wrote changes")
	}
	key(tcell.KeyDown, 0) // Directory row with the same name.
	key(tcell.KeyRune, 't')
	key(tcell.KeyTab, 0)
	key(tcell.KeyEnter, 0)
	if m.fatal != nil || !strings.Contains(m.status.GetText(false), "Tombstone complete") {
		t.Fatal(m.fatal, m.status.GetText(false))
	}
	for _, pane := range m.panes {
		if pane.listing.dir.path != "/" || pane.listing.GetRowCount() != 2 || pane.listing.node(0).path != "/ab" {
			t.Fatal("stale pane")
		}
	}
	checkInteractiveTombstone(t, opts, src)
}

func TestMCTombstoneSymlink(t *testing.T) {
	opts := &fs.Options{ArchiveDir: repositoryTestFixture(t)}
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	m := newMC(sb, opts)
	key := mcTestScreen(t, m)
	key(tcell.KeyDown, 0)
	key(tcell.KeyF7, 0)
	key(tcell.KeyTab, 0)
	key(tcell.KeyEnter, 0)
	if !slices.Equal(sb.Tombstones(), []string{"link"}) || sb.Entries["file.txt"] == nil || sb.Entries["link"] != nil {
		t.Fatal("wrong symlink behavior")
	}
}
