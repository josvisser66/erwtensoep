package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"josvisser.nl/erwtensoep/internal/fs"
)

func checkHostFile(t *testing.T, dir, name, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(data) != want {
		t.Fatalf("restored %q: got %q, %v, want %q", name, data, err, want)
	}
}

func TestShellRestore(t *testing.T) {
	s, out := collisionShell(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dest := filepath.Join(home, "old [copy]")
	var warnings bytes.Buffer
	s.errOut = &warnings
	s.in = bufio.NewReader(strings.NewReader(strings.Join([]string{
		"cd nested",
		"restore a", "2", dest,
		"restore --latest a", dest, // keep the older copy
		"restore --latest a", "~/latest",
		"restore a/", "~/tree",
		"restore /link", "~/links",
		"restore /link/note.txt", "~/files",
		"pwd", "quit", "",
	}, "\n")))
	if err := s.run(); err != nil || warnings.Len() != 0 {
		t.Fatalf("run: %v, %s", err, warnings.String())
	}
	got := out.String()
	if strings.Count(got, "Host directory") != 6 || strings.Count(got, "Choose version") != 1 ||
		!strings.Contains(got, "skipped 1 existing path") || !strings.Contains(got, "erwtensoep:/nested/ /nested\n") {
		t.Fatal(got)
	}
	checkHostFile(t, dest, "a", "alpha\n")
	checkHostFile(t, home, "latest/a", noteContents)
	checkHostFile(t, home, "tree/a/child.txt", "alpha\n")
	checkHostFile(t, home, "files/note.txt", noteContents)
	if target, err := os.Readlink(filepath.Join(home, "links/link")); err != nil || target != "dir" {
		t.Fatalf("link: %q, %v", target, err)
	}
	if s.sb.Entries["nested/a"]["v2"].GetPath() != "nested/a" {
		t.Fatal("restore changed the archived path")
	}
}

func TestShellRestoreRootAndCancel(t *testing.T) {
	s, out := testArchiveShell(t)
	for _, command := range []string{"restore", "restore missing", "restore alpha.txt dir", "restore *"} {
		if err := s.execute(command); err == nil || out.Len() != 0 {
			t.Fatalf("%s: %v, unexpected prompt %q", command, err, out)
		}
	}
	if got := shellOutput(t, s, out, "help restore"); !strings.Contains(got, "restore [--latest] PATH") {
		t.Fatal(got)
	}
	for _, answer := range []string{"", "  \n", "\n"} {
		s.in = bufio.NewReader(strings.NewReader(answer))
		if got := shellOutput(t, s, out, "restore alpha.txt"); !strings.Contains(got, "Restore canceled") {
			t.Fatal(got)
		}
	}
	dir := t.TempDir()
	s.in = bufio.NewReader(strings.NewReader(dir + "\n"))
	shellOutput(t, s, out, "restore --latest /")
	checkHostFile(t, dir, ".hidden", "hidden\n")
	checkHostFile(t, dir, "dir/.secret", "secret\n")
	checkHostFile(t, dir, "dir/sub/long.txt", "one\ntwo\nthree\nfour\nfive\n")
	checkHostFile(t, dir, "space dir/a b.txt", "space\n")
}

func TestShellRestoreVersionCancellationAndConflicts(t *testing.T) {
	s, out := collisionShell(t)
	dir := filepath.Join(t.TempDir(), "absent")
	s.in = bufio.NewReader(strings.NewReader("q\n" + dir + "\n"))
	if err := s.execute("restore nested"); !errors.Is(err, errVersionSelectionCanceled) || strings.Contains(out.String(), "Host directory") {
		t.Fatalf("version cancellation: %v, %q", err, out)
	}
	if err := s.execute("restore --latest nested"); err == nil || !strings.Contains(err.Error(), "restore path conflict") {
		t.Fatalf("expected a collision: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("created output before validation: %v", err)
	}
	// Skipping the file leaves its same-named directory selected.
	s.in = bufio.NewReader(strings.NewReader("\n" + dir + "\n"))
	shellOutput(t, s, out, "restore nested")
	checkHostFile(t, dir, "nested/a/child.txt", "alpha\n")
}

func TestMCRestore(t *testing.T) {
	_, opts, _ := interactiveTombstoneFixture(t)
	opts.Snapshot = "before"
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !sb.ReadOnly() {
		t.Fatal("expected a read-only snapshot")
	}
	m := newMC(sb, opts)
	key := mcTestScreen(t, m)
	key(tcell.KeyTab, 0)
	restore := func(dir string) {
		t.Helper()
		key(tcell.KeyF5, 0)
		m.app.GetFocus().(*tview.InputField).SetText(dir)
		key(tcell.KeyEnter, 0)
		if m.app.GetFocus() != m.panes[1].table || m.active != 1 {
			t.Fatalf("did not return to the active pane: %s", m.status.GetText(false))
		}
	}
	dir := filepath.Join(t.TempDir(), "host directory")
	key(tcell.KeyRune, 'r')
	m.app.GetFocus().(*tview.InputField).SetText(dir)
	key(tcell.KeyEscape, 0)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Esc created destination: %v", err)
	}
	restore("")
	if !strings.Contains(m.status.GetText(false), "canceled") {
		t.Fatal(m.status.GetText(false))
	}
	restore(dir)
	checkHostFile(t, dir, "a", "second")
	restore(dir)
	if !strings.Contains(m.status.GetText(false), "skipped 1 existing path") {
		t.Fatal(m.status.GetText(false))
	}
	key(tcell.KeyDown, 0) // a/ instead of a
	tree := filepath.Join(dir, "tree")
	restore(tree)
	checkHostFile(t, tree, "a/child", "shared")
	checkHostFile(t, tree, "a/.hidden", "snapshot only")
	if !strings.Contains(m.status.GetText(false), "Restored 2 entries") {
		t.Fatal(m.status.GetText(false))
	}
	key(tcell.KeyEnter, 0)
	key(tcell.KeyF5, 0) // .. is not an entry
	if m.app.GetFocus() != m.panes[1].table {
		t.Fatal("restore offered on parent row")
	}
	key(tcell.KeyDown, 0)
	restore(dir)
	checkHostFile(t, dir, ".hidden", "snapshot only")
	key(tcell.KeyF5, 0)
	m.app.GetFocus().(*tview.InputField).SetText(filepath.Join(opts.ArchiveDir, "unsafe"))
	key(tcell.KeyEnter, 0)
	if got := m.app.GetFocus().(*tview.TextView).GetText(false); !strings.Contains(got, "overlaps") {
		t.Fatalf("repository overlap: %s", got)
	}
	key(tcell.KeyEscape, 0)
	if m.app.GetFocus() != m.panes[1].table || m.panes[1].listing.dir.path != "/a" {
		t.Fatal("restore error lost panel state")
	}
}
