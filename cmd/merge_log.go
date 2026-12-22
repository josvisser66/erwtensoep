package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"josvisser.nl/erwtensoep/internal/progress"
)

// One log spans all sources. Progress callbacks run synchronously, so errors
// can go straight to disk without buffering a potentially large list of paths.
type mergeErrorLog struct {
	file *os.File
	err  error
}

func (l *mergeErrorLog) record(message string) {
	if l.err != nil {
		return
	}
	if l.file == nil {
		l.file, l.err = os.CreateTemp("/tmp", "erwtensoep-merge-*.log")
		if l.err != nil {
			return
		}
	}
	// Escape embedded newlines and control characters in names and errors.
	quoted := strconv.Quote(message)
	_, l.err = fmt.Fprintln(l.file, quoted[1:len(quoted)-1])
}

func (l *mergeErrorLog) reporter(next progress.Reporter) progress.Reporter {
	return func(e progress.Event) {
		if e.Level == "error" {
			l.record(mergeDiagnostic(e))
		}
		next.Emit(e)
	}
}

// Fatal errors (including failed commits) come back from the command instead
// of the progress reporter. Keep the original error and its exit status.
func (l *mergeErrorLog) finish(operation string, result error) error {
	if result != nil && !errors.Is(result, context.Canceled) {
		l.record("Error: " + result.Error())
	}
	if l.file == nil && l.err == nil {
		return result
	}
	event := progress.Event{Operation: operation, Phase: "error_log"}
	if l.file != nil {
		event.Path = l.file.Name()
		l.err = errors.Join(l.err, l.file.Close())
	}
	message := "Merge error log: " + event.Path
	if l.err != nil {
		event.Level = "warning"
		event.Detail = "Could not save the complete merge error log: " + l.err.Error()
		message = "WARNING: " + event.Detail
	}
	if progressMode == "json" {
		options.Progress.Emit(event)
		return result
	}
	return fmt.Errorf("%w\n%s", result, message)
}
