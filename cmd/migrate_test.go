package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateCommand(t *testing.T) {
	bin, home, src, dst := repositoryTestBinary(t), t.TempDir(), repositoryTestFixture(t), t.TempDir()
	cfg := fmt.Sprintf(`{"repositories":{"old":{"url":%q,"read-only":true},"new":{"url":%q}}}`, src, dst)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(fail bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home}
		out, err := cmd.CombinedOutput()
		if (err != nil) != fail || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if fail && strings.Contains(string(out), "Merge error log: ") {
			reportedMergeLog(t, string(out))
		}
	}
	run(false, "workers", "config", "migrate")
	fresh := t.TempDir()
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "fresh"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	run(true, "unsupported archive version", "-a", fresh, "merge", "--archive-version", "9", data)
	run(false, "1 changes", "-a", fresh, "merge", "--archive-version", "1", data)
	run(false, "0 changes", "-a", fresh, "merge", data)
	run(true, "already uses archive version 1", "-a", fresh, "merge", "--archive-version", "0", data)
	run(false, "", "-a", fresh, "verify")
	run(true, "use migrate", "-a", src, "merge", "--archive-version", "1", data)
	before, err := os.ReadFile(filepath.Join(src, "superblock.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	preview := filepath.Join(home, "no-destination")
	run(false, "would migrate 2 versions, 1 blob, 1 block", "-a", preview, "migrate", "--dry-run", "@old")
	if _, err := os.Stat(preview); !os.IsNotExist(err) {
		t.Fatalf("preview created destination: %v", err)
	}
	run(true, "read-only", "-a", "@old", "migrate", "missing")
	run(true, "read-only", "-a", dst, "--read-only", "migrate", "missing")
	run(true, "separate destination", "-a", src, "migrate", src)
	run(false, "Migrated 2 versions, 1 blob, 1 block", "-a", "@new", "migrate", "--workers", "3", "@old")
	run(true, "must be empty", "-a", dst, "migrate", src)
	run(true, "already uses archive version 1", "-a", t.TempDir(), "migrate", dst)
	run(true, "migrate", "-a", dst, "merge_repo", src)
	run(true, "migrate", "-a", src, "merge_repo", dst)
	for _, repo := range []string{dst, packRepositoryTestFixture(t, dst, "wrapped/", false)} {
		run(false, "file.txt", "-a", repo, "ls")
		run(false, "", "-a", repo, "verify")
		run(false, "", "-a", repo, "fsck", "-n")
		out := t.TempDir()
		run(false, "", "-a", repo, "restore", "--latest", "-o", out, "*")
		data, err := os.ReadFile(filepath.Join(out, "file.txt"))
		if err != nil || string(data) != "hello from repository" {
			t.Fatalf("restored %q %v", data, err)
		}
		link, err := os.Readlink(filepath.Join(out, "link"))
		if err != nil || link != "file.txt" {
			t.Fatalf("link %q %v", link, err)
		}
	}
	// V0 tar with a legacy plain JSON superblock is also a read-only source.
	fromTar := t.TempDir()
	run(false, "Migrated", "-a", fromTar, "migrate", packRepositoryTestFixture(t, src, "old/", true))
	run(false, "", "-a", fromTar, "verify")
	run(false, "Added 0 versions", "-a", dst, "merge_repo", fromTar)
	cloned := t.TempDir()
	run(false, "Added 2 versions", "-a", cloned, "merge_repo", dst)
	run(false, "", "-a", cloned, "verify")
	if after, err := os.ReadFile(filepath.Join(src, "superblock.json.gz")); err != nil || !bytes.Equal(before, after) {
		t.Fatal("changed source index")
	}
}
