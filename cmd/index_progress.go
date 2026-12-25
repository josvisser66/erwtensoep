package main

import (
	"fmt"
	"io"
	"time"

	"github.com/dustin/go-humanize"

	"josvisser.nl/erwtensoep/internal/progress"
)

// A backend read or a large JSON decode can block between progress events.
// Only the terminal renderer needs a clock. Waiting for it to clear the line
// keeps the next prompt, error message or full-screen view from racing it.
func startIndexIndicator(out io.Writer) progress.Reporter {
	updates := make(chan progress.Event)
	done := make(chan struct{})
	go func() {
		defer close(done)
		start := time.Now()
		tick := time.NewTicker(150 * time.Millisecond)
		defer tick.Stop()
		var latest progress.Event
		frame := 0
		for {
			select {
			case e := <-updates:
				if e.Section == "end" {
					if frame > 0 {
						fmt.Fprint(out, "\r\x1b[K")
					}
					return
				}
				latest = e
			case now := <-tick.C:
				// Quick loads finish before the first tick without flashing.
				const spinner = "|/-\\"
				line := fmt.Sprintf("%c Loading superblock  %s", spinner[frame%len(spinner)], now.Sub(start).Round(100*time.Millisecond))
				if latest.Total > 0 {
					line += fmt.Sprintf("  %s/%s %s (%d%%)", humanize.Comma(latest.Count), humanize.Comma(latest.Total), latest.Section, 100*latest.Count/latest.Total)
				} else if latest.Bytes > 0 {
					line += "  " + humanize.IBytes(latest.Bytes) + " read"
				}
				fmt.Fprintf(out, "\r%s\x1b[K", line)
				frame++
			}
		}
	}()
	return func(e progress.Event) {
		updates <- e
		if e.Section == "end" {
			<-done
		}
	}
}
