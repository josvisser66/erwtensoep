package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

var progressMode string
var quiet bool

func init() {
	f := rootCmd.PersistentFlags()
	f.StringVar(&progressMode, "progress", "auto", "Progress output: auto, quiet, or json (one event per line on stderr)")
	f.BoolVarP(&quiet, "quiet", "q", false, "Hide progress and timings, retaining results, warnings and errors")
	rootCmd.MarkFlagsMutuallyExclusive("progress", "quiet")
}

func normalProgress() bool { return !quiet && progressMode == "auto" }

func prepareOperation(cmd *cobra.Command) error {
	if quiet && cmd.Flags().Changed("progress") {
		return fmt.Errorf("choose either --quiet or --progress")
	}
	options.Context = storage.WriterContext(cmd.Context(), cmd.Name(), false)
	switch progressMode {
	case "auto", "quiet", "json":
	default:
		return fmt.Errorf("invalid --progress %q (use auto, quiet or json)", progressMode)
	}
	verbose, _ := cmd.Flags().GetBool("verbose")
	printer := terminalProgress{out: cmd.OutOrStdout(), err: cmd.ErrOrStderr(), verbose: verbose, updates: make(map[string]time.Time)}
	jsonOut := json.NewEncoder(cmd.ErrOrStderr())
	// File metadata owns stdout, and the file manager will take over the
	// terminal. Both can show a transient indicator before returning results.
	hideIndexTiming := cmd.Name() == "file" || cmd.Name() == "mc"
	options.Progress = func(e progress.Event) {
		// A shared index operation is part of the selected command.
		if e.Operation == "index" {
			e.Operation = cmd.Name()
		}
		if progressMode == "json" {
			e.DryRun = e.DryRun || options.DryRun
			_ = jsonOut.Encode(e)
			return
		}
		if hideIndexTiming && (e.Phase == "read_index" || e.Phase == "new_index") {
			return
		}
		if normalProgress() || e.Level != "" {
			printer.show(e)
		}
	}
	return nil
}

type terminalProgress struct {
	out, err io.Writer
	verbose  bool
	updates  map[string]time.Time
	loading  progress.Reporter
}

func (p *terminalProgress) due(key string, force bool) bool {
	if !force && time.Since(p.updates[key]) < 2*time.Second {
		return false
	}
	p.updates[key] = time.Now()
	return true
}

func mergeDiagnostic(e progress.Event) string {
	switch e.Phase {
	case "skip_directory":
		return fmt.Sprintf("Skipping %s: %s", e.Path, e.Detail)
	case "stat_failed":
		return fmt.Sprintf("Error reading file info for %s: %s", e.Path, e.Detail)
	case "file_failed":
		return fmt.Sprintf("Error processing file %s: %s", e.Path, e.Detail)
	default:
		return fmt.Sprintf("%s %s: %s", e.Phase, e.Path, e.Detail)
	}
}

func (p *terminalProgress) show(e progress.Event) {
	out, diag := p.out, p.err
	switch e.Phase {
	case "load_index":
		if p.loading == nil && e.Section == "read" && isTerminalFile(diag) {
			p.loading = startIndexIndicator(diag)
		}
		p.loading.Emit(e)
		if e.Section == "end" {
			p.loading = nil
		}
	case "read_index":
		fmt.Fprintf(out, "Reading the superblock took %s\n", e.Elapsed)
	case "write_index":
		fmt.Fprintf(out, "Writing the super block took %s\n", e.Elapsed)
	case "new_index":
		fmt.Fprintln(out, "Creating new super block in", e.Path)
	case "auto_recover":
		fmt.Fprintln(diag, "Recovering an interrupted transaction before merging...")
	case "reclaimed":
		fmt.Fprintf(diag, "Released stale local S3 writer claim %s\n", e.Path)
	case "recovered":
		fmt.Fprintf(diag, "Recovery complete. Objects processed: %d\n", e.Count)
	case "rebuild_time":
		fmt.Fprintf(out, "\nRebuilding the super block took %s\n", e.Elapsed)
	case "entries", "blobs":
		if e.Path == "" {
			fmt.Fprintf(out, "\nParsing %s\n", e.Phase)
		} else {
			fmt.Fprintf(out, "%s %7d\r", e.Path, e.Entries+e.Blobs)
		}
	case "source":
		fmt.Fprintln(out, e.Path)

	case "source_time":
		fmt.Fprintf(out, "Merging of %s took %s\n", e.Path, e.Elapsed)
	case "source_read":
		fmt.Fprintf(out, "Total bytes written: %s\n", humanize.Comma(int64(e.Bytes)))
	case "bad_pattern":
		fmt.Fprintln(diag, "Bad match pattern", e.Path)
	case "patterns":
		fmt.Fprintln(out, "Reading", e.Path)
		fmt.Fprintln(out, "Patterns", e.Related)
	case "skip_archive":
		fmt.Fprintln(diag, "WARNING: the archive directory is in the source directory (skipped)")
	case "skip_directory", "stat_failed", "file_failed":
		fmt.Fprintln(diag, mergeDiagnostic(e))
	case "tar_source":
		fmt.Fprintf(diag, "WARNING: merging files from tar archive %q; the tar file itself will not be archived.\n", e.Path)
		for _, phase := range []string{"Validating", "Reading", "Streaming"} {
			delete(p.updates, phase)
		}
	case "tar_scan":
		if p.due(e.Section, false) {
			fmt.Fprintf(diag, "%s tar: %q (%s scanned)\n", e.Section, e.Path, blockBytes(e.Bytes))
		}
	case "unsupported_member":
		fmt.Fprintf(diag, "WARNING: skipping unsupported tar member %q (type %q).\n", e.Path, e.Detail)
	case "hardlink":
		fmt.Fprintf(out, "%q -> %q (tar hard link)\n", e.Path, e.Target)
	case "symlink":
		fmt.Fprintf(out, "%s -> %s\n", e.Path, e.Target)
	case "stage":
		fmt.Fprint(out, "Staging ")
	case "add":
		fmt.Fprintf(out, "Adding %q [version %s]\n", e.Path, e.Version)
	case "reuse":
		fmt.Fprintf(out, "Block already exists on disk: %s\n", e.Path)
	case "file":
		fmt.Fprintf(out, "%s [%s bytes]\n", e.Path, humanize.Comma(e.Total))
	case "read":
		fmt.Fprintf(out, "%-12s\r", blockBytes(e.Bytes))
	case "file_done":
		rate := uint64(0)
		if e.Elapsed > 0 {
			rate = uint64(float64(e.Bytes) / e.Elapsed.Seconds())
		}
		fmt.Fprintf(out, "%d bytes took %s (%s/sec)\n", e.Bytes, e.Elapsed, blockBytes(rate))
	case "size_skip":
		fmt.Fprintf(out, "%s skipped: Size %d not in [%d, %d]\n", e.Path, e.Total, options.MinSize, options.MaxSize)
	case "tar_index", "scan":
		if e.Phase == "scan" && !p.verbose {
			return
		}
		if !p.due(e.Phase+e.Section, e.Count == 0) {
			return
		}
		size := strings.TrimSpace(strings.TrimSuffix(humanize.IBytes(e.Bytes), "B"))
		if e.Phase == "tar_index" {
			if e.Count == 0 {
				fmt.Fprintln(diag, "Indexing tar...")
			} else {
				fmt.Fprintf(diag, "Indexing tar: %s paths, %s file bytes\n", humanize.Comma(e.Count), size)
			}
		} else {
			fmt.Fprintf(diag, "Checking %s: %s paths, %s file bytes\n", e.Section, humanize.Comma(e.Count), size)
		}
	case "plan":
		fmt.Fprintln(diag, "Reading repository indexes and checking saved versions...")
		if e.DryRun {
			p.updates["transfer"] = time.Now()
		}
	case "version":
		action := "Merging"
		if e.DryRun {
			action = "Dry run: would merge"
		}
		if e.Target != "" {
			fmt.Fprintf(diag, "%s %q -> %q [version %s]\n", action, e.Path, e.Target, e.Version)
		} else {
			fmt.Fprintf(diag, "%s %q [%s, version %s]\n", action, e.Path, mergeBytes(uint64(e.Total)), e.Version)
		}
	case "transfer":
		if !p.due("transfer", false) {
			return
		}
		if e.DryRun {
			fmt.Fprintf(diag, "Dry run: checked %s so far\n", mergeCount(int(e.Blocks), "block"))
		} else {
			fmt.Fprintf(diag, "Transferred %s (%s)\n", mergeCount(int(e.Blocks), "block"), blockBytes(e.Bytes))
		}
	case "verify_scan", "references", "orphans":
		done := e.Count == e.Total
		if !p.due(e.Phase, e.Count == 0 || done) {
			return
		}
		if e.Phase == "verify_scan" {
			fmt.Fprintf(diag, "\rVerify scan (%s): %d", e.Section, e.Count)
		} else {
			percent := 100.0
			if e.Total > 0 {
				percent = 100 * float64(e.Count) / float64(e.Total)
			}
			fmt.Fprintf(diag, "\rVerify %s: %.1f%% (%d/%d)", e.Phase, percent, e.Count, e.Total)
		}
		if done {
			fmt.Fprintln(diag)
		}
	case "missing", "corrupt":
		if e.Phase == "missing" {
			fmt.Fprintf(diag, "Missing %s: %s\n", e.Section, e.Path)
		} else {
			fmt.Fprintf(diag, "Corrupt %s: %s (%s)\n", e.Section, e.Path, e.Detail)
		}
		if len(e.Related) > 0 {
			fmt.Fprintf(diag, "  Referenced by: %s\n", strings.Join(e.Related, ", "))
		}
	case "unreferenced":
		fmt.Fprintf(diag, "Unreferenced: %s\n", e.Path)
	}
}
