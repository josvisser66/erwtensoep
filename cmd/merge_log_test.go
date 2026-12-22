package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/progress"
)

// Only clean up the log reported by this particular test process.
func readMergeLog(t *testing.T, path string) string {
	t.Helper()
	if !regexp.MustCompile("^/tmp/erwtensoep-merge-[[:alnum:]]+\\.log$").MatchString(path) {
		t.Fatalf("unexpected merge log path %q", path)
	}
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	})
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("expected a private log, got %v, %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		t.Fatalf("reading merge error log: %q, %v", data, err)
	}
	return string(data)
}

func reportedMergeLog(t *testing.T, output string) string {
	t.Helper()
	_, path, found := strings.Cut(strings.TrimSuffix(output, "\n"), "Merge error log: ")
	if !found {
		t.Fatalf("missing log announcement in %q", output)
	}
	return readMergeLog(t, path)
}

func TestMergeLogMultipleSources(t *testing.T) {
	l := startLifecycle(t)
	repo, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	for dir, name := range map[string]string{first: "one", second: "two\nlines"} {
		if err := os.MkdirAll(filepath.Join(dir, name, ".erwtensoep"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	l.write(filepath.Join(first, "good"), "ok")
	out := l.run(repo, 2, "merge", first, second)
	l.contains(out, "Overall result: 1 changes, 2 errors")
	l.contains(out, "Error: operation incomplete: 2 merge errors")
	log := reportedMergeLog(t, out)
	l.contains(log, "one/.erwtensoep")
	l.contains(log, "two\\nlines/.erwtensoep")
	if strings.Count(log, "Skipping ") != 2 || strings.Contains(log, "good") {
		t.Fatalf("wrong log contents: %s", log)
	}

	// Earlier errors must survive a later fatal source error in a preview.
	out = l.run(repo, 1, "merge", "--dry-run", first, filepath.Join(l.home, "missing"))
	preview := reportedMergeLog(t, out)
	l.contains(preview, "one/.erwtensoep")
	l.contains(preview, "missing")
	if strings.Contains(preview, "two\\nlines") {
		t.Fatalf("previous run leaked into preview: %s", preview)
	}
}

func TestMergeLogWarningsAndCancellation(t *testing.T) {
	var log mergeErrorLog
	report := log.reporter(nil)
	report(progress.Event{Phase: "add", Path: "saved"})
	report(progress.Event{Phase: "tar_source", Level: "warning", Path: "file.tar"})
	if err := log.finish("merge", context.Canceled); err != context.Canceled || log.file != nil || log.err != nil {
		t.Fatalf("unexpected log on cancellation: %+v, %v", log, err)
	}
}

func TestMergeLogWriteFailure(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	log := mergeErrorLog{file: file}
	err = log.finish("merge", errPartial)
	if !errors.Is(err, errPartial) || !strings.Contains(err.Error(), "WARNING:") || strings.Contains(err.Error(), "Merge error log: ") {
		t.Fatalf("failed log write hid the merge error or advertised a complete log: %v", err)
	}
}
