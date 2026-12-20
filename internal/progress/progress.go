// Package progress describes repository work without assuming a terminal.
// Events are delivered synchronously on the operation's goroutine. A reporter
// can cancel the operation's context. It need not synchronize access to a UI.
package progress

import "time"

// Event is a snapshot. Counters refer to the operation or phase shown.
// Bytes are exact, unformatted byte counts. Total is -1 during discovery.
type Event struct {
	Operation string        `json:"operation"`
	Phase     string        `json:"phase"`
	Path      string        `json:"path,omitempty"`
	Section   string        `json:"section,omitempty"`
	Target    string        `json:"target,omitempty"`
	Version   string        `json:"version,omitempty"`
	Entries   uint64        `json:"entries,omitempty"`
	Blobs     uint64        `json:"blobs,omitempty"`
	Blocks    uint64        `json:"blocks,omitempty"`
	Bytes     uint64        `json:"bytes,omitempty"`
	Count     int64         `json:"count,omitempty"`
	Total     int64         `json:"total,omitempty"`
	Elapsed   time.Duration `json:"elapsed_ns,omitempty"`
	DryRun    bool          `json:"dry_run,omitempty"`
	Level     string        `json:"level,omitempty"` // warning or error for diagnostics
	Detail    string        `json:"detail,omitempty"`
	Related   []string      `json:"related,omitempty"`
}

type Reporter func(Event)

// Emit is a no-op for callers that do not request progress.
func (r Reporter) Emit(e Event) {
	if r != nil {
		r(e)
	}
}

// Measure returns a deferred timing event. Elapsed time does not imply success.
func (r Reporter) Measure(operation, phase, path string) func() {
	if r == nil {
		return func() {}
	}
	start := time.Now()
	return func() { r(Event{Operation: operation, Phase: phase, Path: path, Elapsed: time.Since(start)}) }
}
