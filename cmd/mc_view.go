package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"josvisser.nl/erwtensoep/internal/fs"
)

const mcSectionSize = 64 * 1024

// Consume a bounded section ending on a rune boundary. Reject binary data and
// terminal control sequences before handing text to the widget.
func readTextSection(r *bufio.Reader) (text string, consumed int64, last bool, err error) {
	var out strings.Builder
	for consumed < mcSectionSize {
		ch, size, err := r.ReadRune()
		if err == io.EOF {
			return out.String(), consumed, true, nil
		}
		if err != nil {
			return "", 0, false, err
		}
		if (ch == utf8.RuneError && size == 1) || (unicode.IsControl(ch) && ch != '\n' && ch != '\r' && ch != '\t') {
			return "", 0, false, errors.New("cannot display this file as UTF-8 text")
		}
		consumed += int64(size)
		if ch == '\r' {
			// Keep CRLF together even across a section boundary. Treat a
			// classic Mac line ending as a newline as well.
			if peek, _ := r.Peek(1); len(peek) == 1 && peek[0] == '\n' {
				_, _ = r.Discard(1)
				consumed++
			}
			ch = '\n'
		}
		out.WriteRune(ch)
	}
	_, err = r.Peek(1)
	if err == io.EOF {
		return out.String(), consumed, true, nil
	}
	return out.String(), consumed, false, err
}

func (m *mcBrowser) closeViewer() {
	if m.viewer != nil {
		_ = m.viewer.Close()
		m.viewer = nil
	}
}

func (m *mcBrowser) viewFile(file *fs.RegularFile) {
	var reader *bufio.Reader
	var view *tview.TextView
	offsets := []int64{0}
	section, last := 0, false
	show := func(index int) {
		if reader == nil || index < section {
			m.closeViewer()
			stream, err := m.sb.OpenRegularFileAt(file, offsets[index])
			if err != nil {
				m.showText("View error", mcName(err.Error()))
				return
			}
			m.viewer = stream
			reader = bufio.NewReader(stream)
		}
		body, size, eof, err := readTextSection(reader)
		if err != nil {
			m.closeViewer()
			m.showText("View error", mcName(err.Error()))
			return
		}
		if !eof && len(offsets) == index+1 {
			offsets = append(offsets, offsets[index]+size)
		}
		section, last = index, eof
		view.SetText(body).ScrollToBeginning()
		title := "/" + file.Path
		if section > 0 || !last {
			title += fmt.Sprintf("   Section %d   p previous / n next", section+1)
		}
		view.SetTitle(" " + tview.Escape(mcName(title)) + " ")
	}

	view = m.showText("/"+file.Path, "")
	closeKey := view.GetInputCapture()
	view.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyRune {
			switch ev.Rune() {
			case 'n':
				if !last {
					show(section + 1)
				}
				return nil
			case 'p':
				if section > 0 {
					show(section - 1)
				}
				return nil
			}
		}
		return closeKey(ev)
	})
	show(0)
}
