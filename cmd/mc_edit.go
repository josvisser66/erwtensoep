package main

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/progress"
)

func (m *mcBrowser) selection(n *archiveNode) ([]string, string) {
	names := n.entryPaths()
	var versions int64
	for _, name := range names {
		versions += int64(len(m.sb.Entries[name]))
	}
	count := func(n int64, noun string) string {
		if n != 1 {
			noun += "s"
		}
		return humanize.Comma(n) + " " + noun
	}
	return names, count(int64(len(names)), "path") + ", " + count(versions, "saved version")
}

func (m *mcBrowser) edit(n *archiveNode, move bool) {
	names, counts := m.selection(n)
	label := mcName(n.path)
	if n.isDir() {
		label += "/"
	}
	if !move {
		m.confirm("Delete", fmt.Sprintf("Permanently delete %s?\n\n%s", label, counts), func() error {
			_, err := m.sb.RemovePaths(names)
			return err
		})
		return
	}

	other := m.panes[1-m.active].listing.dir.path
	input := tview.NewInputField().SetLabel(" Destination  ").SetText(path.Join(other, path.Base(n.path)))
	feedback := tview.NewTextView().SetText(" Enter the full new archive path. Enter continues, Esc cancels.")
	form := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(tview.NewTextView().SetText(" Move "+label), 2, 0, false).
		AddItem(input, 1, 0, true).AddItem(feedback, 0, 1, false)
	form.SetBorder(true).SetTitle(" Move or Rename ")
	input.SetDoneFunc(func(key tcell.Key) {
		switch key {
		case tcell.KeyEscape:
			m.showBrowser()
		case tcell.KeyEnter:
			dest := input.GetText()
			if !path.IsAbs(dest) || dest == "/" || path.Clean(dest) != dest {
				feedback.SetText(" Enter an absolute archive path including the new name, e.g. /dir/file.")
				return
			}
			if m.nodes.lookup(dest) != nil {
				feedback.SetText(" That name already exists. Choose an unused name.")
				return
			}
			if n.isDir() && strings.HasPrefix(dest, n.path+"/") {
				feedback.SetText(" Choose a destination outside the selected directory.")
				return
			}
			if m.nodes.lookup(directoryKey(path.Dir(dest))) == nil {
				feedback.SetText(" The destination directory must already exist.")
				return
			}
			m.confirm("Move", fmt.Sprintf("Move %s to %s?\n\n%s", label, mcName(dest), counts), func() error {
				return m.sb.MovePath(n.path[1:], dest[1:], n.isDir())
			})
		}
	})
	m.app.SetRoot(form, true).SetFocus(input)
}

// A tombstone always covers the exact name and the whole subtree, even
// when the selected row is just one of two entries with the same name.
func (m *mcBrowser) tombstone(n *archiveNode) {
	names := []string{strings.TrimPrefix(n.path, "/")}
	m.status.SetText(" Checking live versions and snapshots…")
	m.app.ForceDraw()
	report, err := m.sb.PreviewTombstones(names)
	m.status.SetText("")
	if err != nil {
		m.showText("Tombstone error", mcName(err.Error()))
		return
	}
	message := fmt.Sprintf("Tombstone %s?\n\nPermanently delete this path and its descendants from the live archive and ALL snapshots. Future imports will skip them.\n\n%s, %s affected.",
		mcName(n.path), mergeCount(report.Versions, "version"), mergeCount(report.Snapshots, "snapshot"))
	m.confirm("Tombstone", message, func() error {
		_, err := m.sb.ChangeTombstones(names, false)
		return err
	})
}

func (m *mcBrowser) confirm(action, message string, apply func() error) {
	dialog := tview.NewModal().SetText(tview.Escape(message)).AddButtons([]string{"Cancel", action})
	dialog.SetDoneFunc(func(button int, _ string) {
		if button != 1 {
			m.showBrowser()
			return
		}
		m.showBrowser()
		m.status.SetText(" " + action + " in progress…")
		m.app.ForceDraw()
		result := apply()
		if result != nil {
			// A remote write may have committed even if the reply was lost.
			// Read the durable index before accepting another operation.
			sb, err := fs.GetSuperblock(m.options)
			if err != nil {
				m.fatal = fmt.Errorf("%s failed: %v; reloading the archive: %w", action, result, err)
				m.app.Stop()
				return
			}
			m.sb = sb
		}
		m.nodes = archiveTree(m.sb)
		for i := range m.panes {
			p := &m.panes[i]
			name := p.listing.dir.path
			for m.nodes.lookup(directoryKey(name)) == nil {
				name = path.Dir(name)
			}
			row, _ := p.table.GetSelection()
			p.open(m.nodes.lookup(directoryKey(name)), row)
		}
		if result != nil {
			m.showText(action+" error", mcName(result.Error()))
		} else {
			m.status.SetText(" " + action + " complete.")
		}
	})
	m.app.SetRoot(dialog, true)
}

// Operations run on the tview event loop, so no background UI access is needed.
func (m *mcBrowser) operationProgress(e progress.Event) {
	var verb string
	switch e.Phase {
	case "move":
		verb = "Moving"
	case "retire":
		verb = "Cleaning up"
	case "restore_entry":
		verb = "Restoring"
	default:
		return
	}
	if e.Count != 1 && e.Count != e.Total && time.Since(m.lastProgress) < 150*time.Millisecond {
		return
	}
	m.lastProgress = time.Now()
	m.status.SetText(fmt.Sprintf(" %s  %d / %d", verb, e.Count, e.Total))
	m.app.ForceDraw()
}
