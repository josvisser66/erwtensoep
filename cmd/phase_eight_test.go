package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestPhaseEightRepositoryCommands(t *testing.T) {
	bin, home := repositoryTestBinary(t), t.TempDir()
	legacy, dst := repositoryTestFixture(t), t.TempDir()
	password, other := filepath.Join(home, "pass"), filepath.Join(home, "other")
	for path, secret := range map[string]string{password: "correct-password\r\n", other: "another-password\n"} {
		if err := os.WriteFile(path, []byte(secret), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(root, file, input, wantErr string, args ...string) string {
		t.Helper()
		flags := []string{"-a", root}
		if file != "" {
			flags = append(flags, "--password-file", file)
		}
		cmd := exec.Command(bin, append(flags, args...)...)
		cmd.Dir, cmd.Env, cmd.Stdin = home, []string{"HOME=" + home}, strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		s := string(out)
		if strings.Contains(s, "correct-password") || strings.Contains(s, "another-password") {
			t.Fatal("repository password in command output")
		}
		if (wantErr == "") != (err == nil) || !strings.Contains(s, wantErr) {
			t.Fatalf("%v: wanted %q, got %v\n%s", args, wantErr, err, s)
		}
		return s
	}

	run(legacy, filepath.Join(home, "absent"), "", "", "ls")
	run(legacy, "", "", "version 1", "snapshot", "create", "old")
	reportedMergeLog(t, run(legacy, "", "", "empty", "merge_repo", "--encrypt", "--dry-run", legacy))
	reportedMergeLog(t, run(legacy, "", "", "empty", "merge", "--encrypt", home))
	if out := run(dst, "", "", "", "merge_repo", "--encrypt", "--dry-run", legacy); !strings.Contains(out, "1 direct copy") {
		t.Fatal(out)
	}
	run(dst, "", "", "", "migrate", "--encrypt", "--dry-run", legacy)
	if files, err := os.ReadDir(dst); err != nil || len(files) != 0 {
		t.Fatalf("preview wrote to destination: %v %v", files, err)
	}
	run(dst, password, "", "", "migrate", "--encrypt", legacy)
	run(dst, "", "correct-password\n", "stdin is not a terminal", "ls")
	run(dst, other, "", "wrong password", "ls")
	run(dst, "", "", "requires write access", "--read-only", "snapshot", "create", "early")
	run(dst, "", "", "requires write access", "--read-only", "snapshot", "delete", "early", "--yes")
	run(dst, password, "", "", "snapshot", "create", "before")
	if out := run(dst, password, "", "", "snapshot", "list"); !strings.Contains(out, "before\tgeneration 1\t") {
		t.Fatal(out)
	}
	run(dst, "", "", "read-only snapshot", "--snapshot", "before", "--read-only=false", "rm", "*")
	run(dst, "", "", "snapshot name", "--snapshot=", "rm", "*")
	run(dst, password, "yes\n", "", "rm", "--all-versions", "*")
	if out := run(dst, password, "", "", "ls"); strings.Contains(out, "file.txt") {
		t.Fatalf("live files reappeared: %s", out)
	}
	run(dst, password, "", "", "verify")
	run(dst, password, "", "", "fsck", "-n")
	run(dst, password, "", "", "rebuild")
	tarPath := packRepositoryTestFixture(t, dst, "wrapped/", false)
	run(dst, "", "", "", "compare", tarPath)
	run(tarPath, password, "", "", "--snapshot", "before", "stats")
	if out := run(tarPath, password, "", "", "--snapshot", "before", "ls"); !strings.Contains(out, "file.txt") {
		t.Fatal(out)
	}
	run(tarPath, "", "", "requires write access", "snapshot", "delete", "before", "--yes")
	outDir := t.TempDir()
	run(tarPath, password, "", "", "--snapshot", "before", "restore", "--latest", "-o", outDir, "*")
	if data, err := os.ReadFile(filepath.Join(outDir, "file.txt")); err != nil || string(data) != "hello from repository" {
		t.Fatalf("snapshot file: %q %v", data, err)
	}
	if link, err := os.Readlink(filepath.Join(outDir, "link")); err != nil || link != "file.txt" {
		t.Fatalf("snapshot link: %q %v", link, err)
	}
	if out := run(dst, password, "rm file.txt\ncat file.txt\nexit\n", "", "--snapshot", "before", "cli"); !strings.Contains(out, "read-only") || !strings.Contains(out, "hello from repository") {
		t.Fatal(out)
	}
	run(dst, password, "n\n", "canceled", "snapshot", "delete", "before")
	run(dst, password, "", "", "--snapshot", "before", "verify")
	run(dst, password, "", "", "snapshot", "delete", "before", "--yes")
	run(dst, password, "", "does not exist", "--snapshot", "before", "ls")

	fresh, copyRoot := t.TempDir(), t.TempDir()
	run(fresh, password, "", "", "merge", "--encrypt", "--workers", "3", outDir)
	run(fresh, password, "", "", "snapshot", "create", "test")
	run(copyRoot, other, "", "", "merge_repo", "--encrypt", "--source-password-file", password, fresh)
	run(copyRoot, other, "", "", "verify")
	if out := run(copyRoot, other, "", "", "snapshot", "list"); !strings.Contains(out, "No snapshots") {
		t.Fatal(out)
	}
	if err := os.Remove(filepath.Join(copyRoot, storage.EncryptionHeader)); err != nil {
		t.Fatal(err)
	}
	run(copyRoot, "", "", "repository password required", "fsck", "--yes")
}
