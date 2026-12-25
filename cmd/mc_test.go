package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"josvisser.nl/erwtensoep/internal/fs"
)

// Send keys through the focused widget and draw using tcell's terminal emulator.
func mcTestScreen(t *testing.T, m *mcBrowser) func(tcell.Key, rune) {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	m.app.SetScreen(screen)
	t.Cleanup(screen.Fini)
	m.app.ForceDraw()
	return func(key tcell.Key, ch rune) {
		t.Helper()
		m.app.GetFocus().InputHandler()(tcell.NewEventKey(key, ch, tcell.ModNone), func(p tview.Primitive) { m.app.SetFocus(p) })
		m.app.ForceDraw()
	}
}

func TestMCDirectoryInfo(t *testing.T) {
	// The archive also has a file named "a", a sibling "ab" and an older
	// six-byte version of a/child. None contributes to the directory total.
	sb, _, _ := interactiveTombstoneFixture(t)
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "a", "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a/child", "a/sub/.hidden"} {
		if err := os.WriteFile(filepath.Join(src, name), make([]byte, 768), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("child", filepath.Join(src, "a", "alias")); err != nil {
		t.Fatal(err)
	}
	if _, failed, err := sb.Merge(src); err != nil || failed != 0 {
		t.Fatalf("merge: %d failures, %v", failed, err)
	}
	m := newMC(sb, nil)
	key := mcTestScreen(t, m)
	key(tcell.KeyDown, 0) // Select a/ below the same-named file.
	key(tcell.KeyF2, 0)
	info := m.app.GetFocus().(*tview.TextView).GetText(false)
	for _, want := range []string{"Type      Directory", "Children  3", "Size      1.5 KiB (1,536 bytes)", "Saved     3 paths, 4 saved versions"} {
		if !strings.Contains(info, want) {
			t.Fatalf("missing %q in directory info:\n%s", want, info)
		}
	}
}

func TestMCBrowseInfoAndView(t *testing.T) {
	s, _ := collisionShell(t)
	m := newMC(s.sb, nil)
	key := mcTestScreen(t, m)
	p := &m.panes[0]
	for r := 0; r < p.listing.GetRowCount(); r++ {
		if n := p.listing.node(r); n != nil && n.path == "/a" && !n.isDir() {
			p.table.Select(r, 0)
			break
		}
	}
	key(tcell.KeyF2, 0)
	info := m.app.GetFocus().(*tview.TextView).GetText(false)
	if !strings.Contains(info, "Regular file") || !strings.Contains(info, "2 saved version") {
		t.Fatal(info)
	}
	key(tcell.KeyEscape, 0)
	key(tcell.KeyF3, 0)
	if got := m.app.GetFocus().(*tview.TextView).GetText(false); got != noteContents {
		t.Fatalf("viewer: %q", got)
	}
	key(tcell.KeyRune, 'q')
	if m.viewer != nil {
		t.Fatal("viewer still open")
	}
	key(tcell.KeyDown, 0) // Same name, inferred directory.
	key(tcell.KeyEnter, 0)
	if p.listing.dir.path != "/a" {
		t.Fatalf("opened %s", p.listing.dir.path)
	}
	key(tcell.KeyTab, 0)
	if m.active != 1 || m.panes[1].listing.dir.path != "/" {
		t.Fatal("panels lost independent locations")
	}
	key(tcell.KeyTab, 0)
	key(tcell.KeyBackspace2, 0)
	row, _ := p.table.GetSelection()
	if n := p.listing.node(row); n == nil || n.path != "/a" || !n.isDir() {
		t.Fatal("parent selection was lost")
	}
}

func TestMCMoveDeleteAndCancel(t *testing.T) {
	opts := &fs.Options{ArchiveDir: repositoryTestFixture(t)}
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	m := newMC(sb, opts)
	key := mcTestScreen(t, m)
	key(tcell.KeyF6, 0)
	input := m.app.GetFocus().(*tview.InputField)
	if input.GetText() != "/file.txt" {
		t.Fatal(input.GetText())
	}
	input.SetText("/renamed.txt")
	key(tcell.KeyEnter, 0)
	key(tcell.KeyEnter, 0) // Cancel is the default.
	if m.sb.Entries["file.txt"] == nil || m.sb.Entries["renamed.txt"] != nil {
		t.Fatal("canceled move wrote changes")
	}
	key(tcell.KeyRune, 'm')
	m.app.GetFocus().(*tview.InputField).SetText("/renamed.txt")
	key(tcell.KeyEnter, 0)
	key(tcell.KeyTab, 0)
	key(tcell.KeyEnter, 0)
	if m.sb.Entries["renamed.txt"] == nil || m.sb.Entries["file.txt"] != nil {
		t.Fatal("rename failed")
	}
	for _, p := range m.panes {
		if p.listing.node(1).path != "/renamed.txt" {
			t.Fatal("stale listing after move")
		}
	}
	key(tcell.KeyF3, 0) // The selected link now dangles.
	if !strings.Contains(m.status.GetText(false), "no such") {
		t.Fatal(m.status.GetText(false))
	}
	key(tcell.KeyF8, 0)
	key(tcell.KeyEscape, 0)
	if m.sb.Entries["link"] == nil {
		t.Fatal("canceled delete wrote changes")
	}
	key(tcell.KeyRune, 'd')
	key(tcell.KeyTab, 0)
	key(tcell.KeyEnter, 0)
	saved, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Entries["link"] != nil || len(saved.Entries["renamed.txt"]) != 1 {
		t.Fatal("wrong paths after deleting symlink")
	}
}

func TestMCReadOnly(t *testing.T) {
	root := repositoryTestFixture(t)
	tarFile := packRepositoryTestFixture(t, root, "archive/", false)
	for _, opts := range []*fs.Options{{ArchiveDir: root, ReadOnly: true}, {ArchiveDir: tarFile}} {
		sb, err := fs.GetSuperblock(opts)
		if err != nil {
			t.Fatal(err)
		}
		m := newMC(sb, opts)
		key := mcTestScreen(t, m)
		for _, k := range []tcell.Key{tcell.KeyF6, tcell.KeyF7, tcell.KeyF8, tcell.KeyDelete} {
			key(k, 0)
			if m.app.GetFocus() != m.panes[0].table || !strings.Contains(m.status.GetText(false), "Read-only") {
				t.Fatal("write command was not blocked")
			}
		}
		key(tcell.KeyDown, 0) // View the target through the archive symlink.
		key(tcell.KeyF3, 0)
		if got := m.app.GetFocus().(*tview.TextView).GetText(false); got != "hello from repository" {
			t.Fatalf("read-only viewer: %q", got)
		}
		key(tcell.KeyEscape, 0)
	}
}

func TestMCTextSections(t *testing.T) {
	prefix := strings.Repeat("x", mcSectionSize-1)
	for _, suffix := range []string{"é\n", "\r\nnext", "X", ""} {
		input := prefix + suffix
		r := bufio.NewReader(strings.NewReader(input))
		var body strings.Builder
		var n int64
		for {
			text, consumed, last, err := readTextSection(r)
			if err != nil {
				t.Fatal(err)
			}
			body.WriteString(text)
			n += consumed
			if last {
				break
			}
		}
		if n != int64(len(input)) || body.String() != strings.ReplaceAll(input, "\r\n", "\n") {
			t.Fatalf("incorrect section boundary for %q", suffix)
		}
	}
	for _, binary := range []string{"hello\x00", "\x1b[31m", "\xff"} {
		if _, _, _, err := readTextSection(bufio.NewReader(strings.NewReader(binary))); err == nil {
			t.Fatalf("displayed binary %q", binary)
		}
	}
}
