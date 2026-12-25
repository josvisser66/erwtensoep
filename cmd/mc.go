package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dustin/go-humanize"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() { rootCmd.AddCommand(mcCmd) }

var mcCmd = &cobra.Command{
	Use:   "mc",
	Short: "Browse and manage an archive in a two-panel terminal file manager",
	Long: "Browse two directories of the same archive. Tab switches panels.\n" +
		"F2 shows information, F3 views text and F5 restores a file or directory\n" +
		"to a host directory. F6 moves or renames, F8 deletes live\n" +
		"versions and F10 quits. F7 places a tombstone, deleting all versions from\n" +
		"the live archive and all snapshots and blocking future imports.\n" +
		"Edits require confirmation. Read-only repositories support browsing and restore.",
	Args: func(cmd *cobra.Command, args []string) error {
		if err := cobra.NoArgs(cmd, args); err != nil {
			return err
		}
		if !isTerminalFile(cmd.InOrStdin()) || !isTerminalFile(cmd.OutOrStdout()) {
			return errors.New("mc requires an interactive terminal")
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := options
		sb, err := fs.GetSuperblock(&opts)
		if err != nil {
			return err
		}
		// Once tview owns the screen, only its status line may draw updates.
		opts.Progress = nil
		m := newMC(sb, &opts)
		if normalProgress() {
			opts.Progress = m.operationProgress
		}
		defer m.closeViewer()
		stop := context.AfterFunc(cmd.Context(), m.app.Stop)
		defer stop()
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		err = m.app.Run()
		return errors.Join(err, m.fatal)
	},
}

func isTerminalFile(v any) bool {
	file, ok := v.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// Render archive names on a single line, preserving unusual names visibly.
func mcName(name string) string {
	if strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(name)
	}
	return name
}

type mcListing struct {
	tview.TableContentReadOnly
	dir  *archiveNode
	rows []*archiveNode
}

func (l mcListing) GetColumnCount() int { return 2 }
func (l mcListing) GetRowCount() int {
	if l.dir.path == "/" {
		return len(l.rows)
	}
	return len(l.rows) + 1
}

func (l mcListing) node(row int) *archiveNode {
	if l.dir.path != "/" {
		row--
	}
	if row < 0 || row >= len(l.rows) {
		return nil
	}
	return l.rows[row]
}

func (l mcListing) GetCell(row, col int) *tview.TableCell {
	if row < 0 || row >= l.GetRowCount() || col < 0 || col > 1 {
		return nil
	}
	name, size, color := "..", "", tcell.ColorAqua
	if n := l.node(row); n != nil {
		name = tview.Escape(mcName(path.Base(n.path)))
		switch n.entry.(type) {
		case nil:
			name += "/"
		case *fs.Symlink:
			name += "@"
			color = tcell.ColorLightGreen
		default:
			color = tcell.ColorWhite
			size = humanize.IBytes(uint64(nodeSize(n)))
		}
	}
	if col == 1 {
		return tview.NewTableCell(size).SetAlign(tview.AlignRight)
	}
	return tview.NewTableCell(name).SetExpansion(1).SetTextColor(color)
}

type mcPane struct {
	table   *tview.Table
	listing mcListing
}

func (p *mcPane) open(dir *archiveNode, row int) {
	p.listing.dir = dir
	p.listing.rows = dir.children()
	p.table.SetContent(&p.listing).SetOffset(0, 0).Select(max(0, min(row, p.listing.GetRowCount()-1)), 0)
	p.table.SetTitle(" " + tview.Escape(mcName(dir.path)) + " ")
}

type mcBrowser struct {
	lastProgress time.Time
	app          *tview.Application
	sb           *fs.Superblock
	options      *fs.Options
	nodes        *archiveIndex
	browser      *tview.Flex
	status       *tview.TextView
	panes        [2]mcPane
	active       int
	viewer       io.Closer
	fatal        error
}

func newMC(sb *fs.Superblock, opts *fs.Options) *mcBrowser {
	m := &mcBrowser{app: tview.NewApplication(), sb: sb, options: opts, nodes: archiveTree(sb), status: tview.NewTextView()}
	row := tview.NewFlex()
	for i := range m.panes {
		p := &m.panes[i]
		p.table = tview.NewTable().SetSelectable(true, false)
		p.table.SetBorder(true)
		p.table.SetInputCapture(m.browserKey)
		p.open(m.nodes.lookup("/"), 0)
		row.AddItem(p.table, 0, 1, i == 0)
	}
	keys := " F1 Help F2 Info F3 View F5 Restore F6 Move F7 Tombstone F8 Delete F10 Quit"
	if sb.ReadOnly() {
		keys = " READ ONLY   F1 Help  F2 Info  F3 View  F5 Restore  F10 Quit"
	}
	footer := tview.NewTextView().SetText(keys)
	footer.SetBackgroundColor(tcell.ColorDarkBlue)
	m.browser = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(row, 0, 1, true).AddItem(m.status, 1, 0, false).AddItem(footer, 1, 0, false)
	m.status.SetText(" Tab switches panels   Enter opens   Backspace goes up")
	m.showBrowser()
	return m
}

func (m *mcBrowser) showBrowser() {
	m.app.SetRoot(m.browser, true)
	for i := range m.panes {
		p := &m.panes[i]
		if i == m.active {
			p.table.SetBorderColor(tcell.ColorAqua)
			p.table.SetSelectedStyle(tcell.StyleDefault.Background(tcell.ColorTeal).Foreground(tcell.ColorWhite))
			m.app.SetFocus(p.table)
		} else {
			p.table.SetBorderColor(tcell.ColorGray)
			p.table.SetSelectedStyle(tcell.StyleDefault.Background(tcell.ColorDarkSlateGray).Foreground(tcell.ColorWhite))
		}
	}
}

func (m *mcBrowser) browserKey(ev *tcell.EventKey) *tcell.EventKey {
	p := &m.panes[m.active]
	row, _ := p.table.GetSelection()
	n := p.listing.node(row)
	key := ev.Key()
	if key == tcell.KeyRune {
		switch ev.Rune() {
		case '?':
			key = tcell.KeyF1
		case 'i':
			key = tcell.KeyF2
		case 'v':
			key = tcell.KeyF3
		case 'r':
			key = tcell.KeyF5
		case 'm':
			key = tcell.KeyF6
		case 't':
			key = tcell.KeyF7
		case 'd':
			key = tcell.KeyF8
		case 'q':
			key = tcell.KeyF10
		}
	}
	switch key {
	case tcell.KeyTab, tcell.KeyBacktab:
		m.active = 1 - m.active
		m.showBrowser()
	case tcell.KeyF10:
		m.app.Stop()
	case tcell.KeyF1:
		m.showText("Help", mcHelp)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		m.parent()
	case tcell.KeyEnter:
		if n == nil {
			m.parent()
		} else {
			m.open(n, true)
		}
	case tcell.KeyF2:
		if n != nil {
			m.info(n)
		}
	case tcell.KeyF3:
		if n != nil {
			m.open(n, false)
		}
	case tcell.KeyF5:
		if n != nil {
			m.restore(n)
		}
	case tcell.KeyF6, tcell.KeyF7, tcell.KeyF8, tcell.KeyDelete:
		if m.sb.ReadOnly() {
			m.status.SetText(" Read-only repository. Move, Tombstone and Delete require write access.")
		} else if n != nil {
			if key == tcell.KeyF7 {
				m.tombstone(n)
			} else {
				m.edit(n, key == tcell.KeyF6)
			}
		}
	default:
		return ev
	}
	return nil
}

func (m *mcBrowser) parent() {
	p := &m.panes[m.active]
	dir := p.listing.dir
	if dir.path == "/" {
		return
	}
	parent := m.nodes.lookup(directoryKey(path.Dir(dir.path)))
	p.open(parent, 0)
	for row := 0; row < p.listing.GetRowCount(); row++ {
		if n := p.listing.node(row); n != nil && n.isDir() && n.path == dir.path {
			p.table.Select(row, 0)
			break
		}
	}
}

func (m *mcBrowser) open(n *archiveNode, enter bool) {
	if _, link := n.entry.(*fs.Symlink); link {
		s := archiveShell{nodes: m.nodes, cwd: "/"}
		target, err := s.resolve(n.path, true)
		if err != nil {
			m.status.SetText(" " + mcName(err.Error()))
			return
		}
		n = target
	}
	if n.isDir() {
		if enter {
			m.panes[m.active].open(n, 0)
		} else {
			m.status.SetText(" Select a text file to view.")
		}
		return
	}
	m.viewFile(n.entry.(*fs.RegularFile))
}

func (m *mcBrowser) showText(title, body string) *tview.TextView {
	view := tview.NewTextView().SetText(body).SetWrap(true)
	view.SetBorder(true).SetTitle(" " + tview.Escape(mcName(title)) + " ")
	view.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEscape || ev.Key() == tcell.KeyF10 || (ev.Key() == tcell.KeyRune && ev.Rune() == 'q') {
			m.closeViewer()
			m.showBrowser()
			return nil
		}
		return ev
	})
	frame := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(view, 0, 1, true).
		AddItem(tview.NewTextView().SetText(" ↑↓ / PgUp / PgDn scroll   Esc closes"), 1, 0, false)
	m.app.SetRoot(frame, true).SetFocus(view)
	view.ScrollToBeginning()
	return view
}

func (m *mcBrowser) info(n *archiveNode) {
	var info strings.Builder
	fmt.Fprintf(&info, "Path      %s\n", mcName(n.path))
	names, counts := m.selection(n)
	if n.isDir() {
		fmt.Fprintf(&info, "Type      Directory\nChildren  %s\n", humanize.Comma(int64(len(n.children()))))
		var size int64
		for _, name := range names {
			_, latest := m.sb.Entries[name].Latest()
			if file, ok := latest.(*fs.RegularFile); ok {
				size += file.SizeBytes()
			}
		}
		fmt.Fprintf(&info, "Size      %s (%s bytes)\n", humanize.IBytes(uint64(size)), humanize.Comma(size))
	} else {
		switch e := n.entry.(type) {
		case *fs.RegularFile:
			fmt.Fprintf(&info, "Type      Regular file\nBlob ID   %s\n", mcName(e.BlobID))
		case *fs.Symlink:
			fmt.Fprintf(&info, "Type      Symbolic link\nTarget    %s\n", mcName(e.Target))
		}
		st := n.stats()
		fmt.Fprintf(&info, "Size      %s bytes\nMode      %s\nOwner     %s\nGroup     %s\nModified  %s\n",
			humanize.Comma(nodeSize(n)), st.Mode, mcName(st.Owner), mcName(st.Group), st.MTime.Format("2006-01-02 15:04:05 MST"))
	}
	fmt.Fprintf(&info, "Saved     %s", counts)
	if file, ok := n.entry.(*fs.RegularFile); ok {
		info.WriteString("\n\nMetadata\n")
		metadata, err := readFileMetadata(m.sb, file)
		if err != nil {
			fmt.Fprintf(&info, "Could not read first block: %s\n", mcName(err.Error()))
		} else {
			fmt.Fprintf(&info, "Format: %s (%s)\n", metadata.Format, metadata.MIMEType)
			appendFileMetadata(&info, metadata)
		}
		m.appendBlobLinks(&info, file)
	}
	m.showText("Get Information", info.String())
}

// The selected row is the latest version at its path. Other versions of
// that same path can share its blob, just like files in other directories.
func (m *mcBrowser) appendBlobLinks(info *strings.Builder, selected *fs.RegularFile) {
	type link struct {
		id      string
		file    *fs.RegularFile
		current bool
	}
	var links []link
	for name, versions := range m.sb.Entries {
		var latest string
		for id, entry := range versions {
			file, ok := entry.(*fs.RegularFile)
			if !ok || file.BlobID != selected.BlobID {
				continue
			}
			if latest == "" {
				latest, _ = versions.Latest()
			}
			if name == selected.Path && id == latest {
				continue
			}
			links = append(links, link{id, file, id == latest})
		}
	}
	slices.SortFunc(links, func(a, b link) int {
		if order := strings.Compare(a.file.Path, b.file.Path); order != 0 {
			return order
		}
		return fs.CompareVersions(b.file, b.id, a.file, a.id)
	})
	fmt.Fprintf(info, "\nOther links to this blob (%s)\n", humanize.Comma(int64(len(links))))
	for _, l := range links {
		status := "older"
		if l.current {
			status = "current"
		}
		fmt.Fprintf(info, "  %s  (%s, %s)\n    Version  %s\n",
			mcName("/"+l.file.Path), status, l.file.MTime.Format("2006-01-02 15:04:05 MST"), l.id)
	}
}

const mcHelp = `Tab           Switch panels
↑ ↓           Select an entry
PgUp / PgDn   Page through a listing or text
Home / End    Jump to the first or last row
Enter         Enter a directory or show the newest file
Backspace     Go to the parent directory

F2 / i        Show file metadata and links, or recursive directory size
F3 / v        View UTF-8 text. In large files, n/p changes section.
F5 / r        Restore the latest versions to a host directory.
F6 / m        Move or rename all versions
F7 / t        Tombstone the path and block future imports
F8 / d        Delete all live versions
F10 / q       Quit
Esc           Close a dialog or cancel an operation

Tombstone permanently removes every version of the path and its descendants from the live archive and ALL snapshots. It covers both the file and directory when they share a name.

Restore places the selected name in the host directory and skips existing paths. Directory operations include descendants. Restore and edits act on a selected symbolic link itself. Opening a link follows its target inside the archive.`
