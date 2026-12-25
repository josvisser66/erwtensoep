package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func progressLines(t *testing.T, output, operation string) []progress.Event {
	t.Helper()
	var events []progress.Event
	for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		var e progress.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Phase == "" || e.Operation != operation {
			t.Fatalf("invalid %s event %q: %v", operation, line, err)
		}
		events = append(events, e)
	}
	return events
}

func TestProgressCommandOutput(t *testing.T) {
	t.Parallel()
	bin, home, src, repo := repositoryTestBinary(t), t.TempDir(), t.TempDir(), t.TempDir()
	filename := "unusual \"name\"\nsecond line"
	if err := os.WriteFile(filepath.Join(src, filename), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(status int, args ...string) (string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		cmd := exec.Command(bin, append([]string{"-a", repo}, args...)...)
		cmd.Env = []string{"HOME=" + home}
		cmd.Stdout, cmd.Stderr = &out, &diag
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%s: %v\n%s\n%s", args, err, out.String(), diag.String())
		}
		return out.String(), diag.String()
	}
	out, diag := run(0, "merge", "--progress=json", src)
	if !strings.Contains(out, "1 changes, 0 errors") || strings.Contains(out, "took") || strings.Contains(out, filename) {
		t.Fatalf("polluted summary: %s", out)
	}
	phases := make(map[string]progress.Event)
	for _, e := range progressLines(t, diag, "merge") {
		phases[e.Phase] = e
	}
	if e := phases["complete"]; e.Entries != 1 || e.Blocks != 1 || e.Blobs != 1 || e.Bytes < 7 {
		t.Fatalf("merge counts: %+v", e)
	}
	if e := phases["read"]; e.Bytes != 7 || e.Path != filename || e.Blocks != 1 || phases["published"].Count != 1 {
		t.Fatalf("events: %+v", phases)
	}
	out, diag = run(0, "-q", "merge", src)
	if diag != "" || strings.Contains(out, "bytes") || strings.Contains(out, "took") || !strings.Contains(out, "0 changes, 0 errors") {
		t.Fatalf("quiet merge: %q %q", out, diag)
	}
	out, diag = run(0, "--progress=quiet", "fsck", "-nv")
	if diag != "" || !strings.Contains(out, "Archive is consistent") {
		t.Fatalf("quiet fsck: %q %q", out, diag)
	}
	_, diag = run(0, "--progress=json", "fsck", "-nv")
	progressLines(t, diag, "fsck")
	_, diag = run(0, "--progress=json", "verify")
	load := progressLines(t, diag, "verify")
	if len(load) < 4 || load[0].Phase != "load_index" || load[0].Section != "read" {
		t.Fatalf("no initial load event: %s", diag)
	}
	var counted, ended bool
	for _, event := range load {
		if event.Phase == "load_index" && event.Total > 0 && event.Count == event.Total {
			counted = true
		}
		if event.Phase == "load_index" && event.Section == "end" {
			ended = counted
		}
	}
	if !ended {
		t.Fatalf("missing superblock progress or end: %s", diag)
	}
	_, diag = run(0, "--progress=json", "compare", "-v", repo)
	progressLines(t, diag, "compare")
	_, diag = run(1, "--progress=json", "merge", filepath.Join(home, "missing"))
	events := progressLines(t, diag, "merge")
	if last := events[len(events)-1]; last.Phase != "error" || last.Level != "error" || last.Detail == "" {
		t.Fatalf("missing diagnostic: %+v", events)
	}
	if len(events) < 2 || events[len(events)-2].Phase != "error_log" {
		t.Fatalf("missing merge error log event: %+v", events)
	}
	if log := readMergeLog(t, events[len(events)-2].Path); !strings.Contains(log, events[len(events)-1].Detail) {
		t.Fatalf("missing source error in log: %s", log)
	}
	run(1, "--progress=invalid", "verify")
	run(1, "--progress=json", "--quiet", "verify")
	if err := os.RemoveAll(filepath.Join(repo, "blocks")); err != nil {
		t.Fatal(err)
	}
	_, diag = run(3, "verify", "--quiet")
	if !strings.Contains(diag, "Missing blocks:") || strings.Contains(diag, "Verify scan") {
		t.Fatalf("quiet verification diagnostics: %q", diag)
	}
}

// Drive the compiled CLI through a real interrupt while the server withholds
// a response. This covers both SDK cancellation and the process exit status.
func TestProgressSignalCancelsS3(t *testing.T) {
	t.Parallel()
	bin, home := repositoryTestBinary(t), t.TempDir()
	for _, tc := range []struct {
		op   string
		sig  os.Signal
		args []string
	}{
		{"verify", os.Interrupt, nil}, {"compare", syscall.SIGTERM, []string{t.TempDir()}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			started, disconnected, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					select {
					case disconnected <- struct{}{}:
					default:
					}
				case <-release:
				}
			}))
			defer srv.Close()
			defer close(release)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			args := []string{"--progress=json", "--endpoint-url", srv.URL, "-a", "s3://bucket/archive", tc.op}
			cmd := exec.CommandContext(ctx, bin, append(args, tc.args...)...)
			cmd.Env = []string{"HOME=" + home, "AWS_ACCESS_KEY_ID=" + s3test.AccessKey, "AWS_SECRET_ACCESS_KEY=" + s3test.SecretKey}
			var diag bytes.Buffer
			cmd.Stderr = &diag
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("exited before S3 request: %v %s", err, diag.String())
			case <-ctx.Done():
				t.Fatal("no request")
			}
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			err := <-done
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 130 {
				t.Fatalf("interruption: %v %s", err, diag.String())
			}
			select {
			case <-disconnected:
			case <-ctx.Done():
				t.Fatal("SDK request not canceled")
			}
			events := progressLines(t, diag.String(), tc.op)
			if events[len(events)-1].Phase != "error" {
				t.Fatalf("missing cancellation: %+v", events)
			}
		})
	}
}

func TestProgressInterruptAtCreationPrompt(t *testing.T) {
	t.Parallel()
	bin, home := repositoryTestBinary(t), t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root := filepath.Join(home, "missing")
	cmd := exec.CommandContext(ctx, bin, "--progress=json", "-a", root, "merge", t.TempDir())
	cmd.Env = []string{"HOME=" + home}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	diag, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(diag)
	var event progress.Event
	if err := decoder.Decode(&event); err != nil || event.Phase != "prompt" {
		t.Fatalf("prompt: %+v %v", event, err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(&event); err != nil || event.Phase != "error" {
		t.Fatalf("cancellation event: %+v %v", event, err)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 130 {
		t.Fatalf("waiting at prompt: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("created repository on interrupt: %v", err)
	}
}

type indicatorOutput chan string

func (out indicatorOutput) Write(p []byte) (int, error) {
	out <- string(p)
	return len(p), nil
}

func TestSuperblockIndicator(t *testing.T) {
	out := make(indicatorOutput, 10)
	show := startIndexIndicator(out)
	waitFor := func(want string) {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case line := <-out:
				if strings.Contains(line, want) {
					return
				}
			case <-timeout:
				t.Fatalf("indicator did not display %q", want)
			}
		}
	}
	show(progress.Event{Section: "read", Total: -1})
	waitFor("Loading superblock")
	// The indicator continues drawing while the backend is blocked.
	waitFor("Loading superblock")
	show(progress.Event{Section: "read", Total: -1, Bytes: 2 << 20})
	waitFor("MiB read")
	show(progress.Event{Section: "segments", Count: 12, Total: 48})
	waitFor("12/48 segments (25%)")
	show(progress.Event{Section: "records", Count: 4096, Total: 8192})
	waitFor("4,096/8,192 records (50%)")
	show(progress.Event{Section: "end"})
	// The final event must synchronously clear the display.
	var last string
	for len(out) > 0 {
		last = <-out
	}
	if last != "\r\x1b[K" {
		t.Fatalf("last update %q", last)
	}
}
