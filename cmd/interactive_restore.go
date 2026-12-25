package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/fs"
)

// Restore the selected name under the host directory, omitting its archive
// ancestors. Interactive restores never replace an existing host file.
func restoreToHost(sb *fs.Superblock, n *archiveNode, selected map[string]string, dest string) (string, error) {
	if dest == "~" || strings.HasPrefix(dest, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dest = filepath.Join(home, dest[1:])
	}
	parent := strings.TrimPrefix(path.Dir(n.path), "/")
	written, err := sb.RestoreVersionsFrom(selected, parent, dest, "skip")
	if err != nil {
		if written > 0 {
			return "", fmt.Errorf("restored %s before failure: %w", mergeCount(written, "entry"), err)
		}
		return "", err
	}
	result := fmt.Sprintf("Restored %s", mergeCount(written, "entry"))
	if skipped := len(selected) - written; skipped != 0 {
		result += ", skipped " + mergeCount(skipped, "existing path")
	}
	return fmt.Sprintf("%s in %q", result, dest), nil
}

func (s *archiveShell) restore(args []string) error {
	f := pflag.NewFlagSet("restore", pflag.ContinueOnError)
	latest := f.Bool("latest", false, "Use the newest version of each file without asking")
	const usage = "restore [--latest] PATH"
	if err := s.parseFlags(f, args, usage+" (enter a host directory when prompted, existing paths are skipped)"); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("usage: %s", usage)
	}
	v := newVersionSelector(s.sb.Entries, s.in, s.out, *latest)
	n, err := v.resolve(s, f.Arg(0), false)
	if errors.Is(err, errVersionSkipped) {
		return nil
	}
	if err != nil {
		return err
	}
	selected, err := v.restoreSelection(n.entryPaths())
	if err != nil || len(selected) == 0 {
		return err
	}
	if _, err := fmt.Fprint(s.out, "Host directory (skip existing paths, Enter cancels): "); err != nil {
		return err
	}
	line, err := s.in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	dest := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(dest) == "" {
		_, err = fmt.Fprintln(s.out, "Restore canceled.")
		return err
	}
	result, err := restoreToHost(s.sb, n, selected, dest)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(s.out, result)
	return err
}

func (m *mcBrowser) restore(n *archiveNode) {
	label := n.path
	if n.isDir() {
		label += "/"
	}
	input := tview.NewInputField().SetLabel(" Host directory  ")
	form := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(tview.NewTextView().SetText(" Restore "+mcName(label)), 2, 0, false).
		AddItem(input, 1, 0, true).
		AddItem(tview.NewTextView().SetText(" Use the latest versions and skip existing paths. Enter restores, Esc cancels."), 0, 1, false)
	form.SetBorder(true).SetTitle(" Restore to Host ")
	input.SetDoneFunc(func(key tcell.Key) {
		switch key {
		case tcell.KeyEscape:
			m.showBrowser()
		case tcell.KeyEnter:
			m.showBrowser()
			dest := input.GetText()
			if strings.TrimSpace(dest) == "" {
				m.status.SetText(" Restore canceled.")
				return
			}
			m.status.SetText(" Restoring…")
			m.app.ForceDraw()
			selected := m.sb.LatestVersions(n.entryPaths())
			result, err := restoreToHost(m.sb, n, selected, dest)
			if err != nil {
				m.status.SetText(" Restore failed.")
				m.showText("Restore error", mcName(err.Error()))
				return
			}
			m.status.SetText(" " + result)
		}
	})
	m.app.SetRoot(form, true).SetFocus(input)
}
