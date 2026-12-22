package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/fs"
)

func TestBackupSafetyCLI(t *testing.T) {
	bin, home := repositoryTestBinary(t), t.TempDir()
	run := func(status int, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: wanted status %d, got %v\n%s", args, status, err, out)
		}
		return string(out)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(path, want string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s: got %q, want %q: %v", path, data, want, err)
		}
	}
	t.Run("preview leaves missing repository absent", func(t *testing.T) {
		repo, src := filepath.Join(t.TempDir(), "new"), t.TempDir()
		write(filepath.Join(src, "file"), "preview")
		if output := run(0, "-a", repo, "merge", "--dry-run", src); !strings.Contains(output, "1 changes, 0 errors") {
			t.Fatal(output)
		}
		if _, err := os.Stat(repo); !os.IsNotExist(err) {
			t.Fatalf("dry run created repository: %v", err)
		}
	})
	t.Run("unreadable file reports partial success", func(t *testing.T) {
		repo, src, out := t.TempDir(), t.TempDir(), t.TempDir()
		bad := filepath.Join(src, "unreadable")
		write(bad, "inaccessible")
		if err := os.Chmod(bad, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(bad); err == nil {
			t.Skip("this account can read mode 000 files")
		}
		write(filepath.Join(src, "ok"), "saved")
		output := run(2, "-a", repo, "merge", src)
		if !strings.Contains(output, "1 changes, 1 errors") {
			t.Fatal(output)
		}
		if log := reportedMergeLog(t, output); !strings.Contains(log, "Error processing file") || !strings.Contains(log, "unreadable") {
			t.Fatal(log)
		}
		run(0, "-a", repo, "restore", "--latest", "-o", out, "ok")
		expect(filepath.Join(out, "ok"), "saved")
		run(0, "-a", repo, "fsck", "-n")
	})

	repo, src, out := t.TempDir(), t.TempDir(), t.TempDir()
	file := filepath.Join(src, "file")
	// A directory in place of a rules file reliably triggers a read error
	// even when tests run as a privileged user. Its subtree must be skipped.
	if err := os.MkdirAll(filepath.Join(src, "private", ".erwtensoep"), 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(src, "private", "secret"), "excluded")
	stamp := time.Unix(1700000000, 0)
	update := func(value string) {
		t.Helper()
		write(file, value)
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	update("alpha")
	if log := reportedMergeLog(t, run(2, "-a", repo, "merge", src)); !strings.Contains(log, "private/.erwtensoep") {
		t.Fatal(log)
	}
	if listing := run(0, "-a", repo, "ls"); !strings.Contains(listing, "file") || strings.Contains(listing, "secret") {
		t.Fatalf("unexpected partial result: %s", listing)
	}
	if err := os.Remove(filepath.Join(src, "private", ".erwtensoep")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(src, ".erwtensoep"), "private\n.erwtensoep\n")
	update("bravo")
	run(0, "-a", repo, "merge", src)
	target := filepath.Join(out, "file")
	run(0, "-a", repo, "restore", "--latest", "-o", out, "file")
	expect(target, "bravo")
	write(target, "local copy")
	run(0, "-a", repo, "restore", "--latest", "--overwrite=skip", "-o", out, "file")
	run(1, "-a", repo, "restore", "--latest", "--overwrite=error", "-o", out, "file")
	expect(target, "local copy")
	run(0, "-a", repo, "restore", "--latest", "--overwrite=replace", "-o", out, "file")
	expect(target, "bravo")
	run(1, "-a", repo, "restore", "--overwrite=typo", "-o", out, "file")
	run(1, "-a", repo, "merge", "--change-detection=typo", src)
	reportedMergeLog(t, run(1, "-a", repo, "merge", filepath.Join(home, "missing")))
	run(3, "compare", repo, t.TempDir())
	run(0, "compare", repo, repo)

	config := filepath.Join(home, ".erwtensoep.json")
	write(config, `{"merge":{"change-detection":"fast"},"restore":{"overwrite":"skip"}}`)
	if cfg := run(0, "config", "merge"); !strings.Contains(cfg, `"change-detection": "fast"`) {
		t.Fatal(cfg)
	}
	update("delta")
	run(0, "-a", repo, "merge", src)
	run(0, "-a", repo, "restore", "--latest", "--overwrite=replace", "-o", out, "file")
	expect(target, "bravo")
	run(0, "-a", repo, "merge", "--change-detection=content", src)
	run(0, "-a", repo, "restore", "--latest", "-o", out, "file")
	expect(target, "bravo")
	run(0, "-a", repo, "restore", "--latest", "--overwrite=replace", "-o", out, "file")
	expect(target, "delta")
	run(0, "-a", repo, "fsck", "-n")
	write(config, `{"merge":{"change-detection":"typo"}}`)
	run(1, "config", "--check")
	write(config, `{"restore":{"overwrite":"typo"}}`)
	run(1, "config", "--check")
	write(config, "{}")

	// Simulate unavailable block storage and ensure the original survives.
	if err := os.Rename(filepath.Join(repo, "blocks"), filepath.Join(repo, "offline")); err != nil {
		t.Fatal(err)
	}
	write(target, "local copy")
	run(1, "-a", repo, "restore", "--latest", "-o", out, "file")
	expect(target, "local copy")
	run(3, "-a", repo, "verify")
	run(3, "-a", repo, "fsck", "-n")
}

func TestExitCode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{nil, 0}, {os.ErrPermission, 1}, {errPartial, 2}, {errFSCKUnrepaired, 3},
		{errArchivesDiffer, 3}, {fs.ErrVerification, 3}, {fs.ErrInterrupted, 130},
		{errors.Join(errPartial, errSaveFailed), 1},
	} {
		err := tc.err
		if err != nil {
			err = fmt.Errorf("wrapped: %w", err)
		}
		if got := exitCode(err); got != tc.code {
			t.Errorf("%v: expected %d, got %d", tc.err, tc.code, got)
		}
	}
}
