package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTombstoneCommands(t *testing.T) {
	l := startLifecycle(t)
	repo, src := t.TempDir(), t.TempDir()
	l.run(repo, 0, "init")
	file := filepath.Join(src, "cache")
	l.write(file, "first")
	l.run(repo, 0, "merge", src)
	l.run(repo, 0, "snapshot", "create", "early")
	l.write(file, "later")
	l.run(repo, 0, "merge", src)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	l.write(filepath.Join(file, "nested"), "later")
	l.write(filepath.Join(src, "cache2"), "keep")
	l.run(repo, 0, "merge", src)
	l.run(repo, 0, "snapshot", "create", "late")
	l.contains(l.run(repo, 1, "tombstone", "add", "cache"), "canceled")
	l.contains(l.run(repo, 0, "tombstone", "add", "--dry-run", "cache/"), "3 versions")
	if got := l.run(repo, 0, "tombstone", "list"); got != "" {
		t.Fatal(got)
	}
	l.contains(l.run(repo, 0, "--snapshot", "early", "ls"), "cache")
	l.contains(l.run(repo, 0, "tombstone", "add", "-y", "cache/", "missing"), "2 snapshots")
	l.contains(l.run(repo, 0, "tombstone", "add", "-y", "cache"), "0 tombstones")
	if got := l.run(repo, 0, "--read-only", "tombstone", "ls"); got != "cache\nmissing\n" {
		t.Fatal(got)
	}
	l.run(repo, 1, "--read-only", "tombstone", "remove", "cache")
	l.run(repo, 1, "--snapshot", "early", "tombstone", "add", "-y", "cache2")
	l.contains(l.run("tar:///missing.tar", 1, "tombstone", "add", "-y", "cache2"), "requires write access")
	l.run(repo, 1, "tombstone", "add", "-y", "../outside")
	l.run(repo, 1, "history", "cache")
	l.run(repo, 1, "history", "cache/nested")
	if got := l.run(repo, 0, "--snapshot", "early", "ls"); got != "" {
		t.Fatal(got)
	}
	if got := l.run(repo, 0, "--snapshot", "late", "ls"); strings.Count(got, "cache") != 1 || !strings.Contains(got, "cache2") {
		t.Fatal(got)
	}
	l.write(filepath.Join(src, "missing"), "blocked")
	l.write(filepath.Join(file, "more"), "also blocked")
	l.run(repo, 0, "merge", src)
	if got := l.run(repo, 0, "ls"); strings.Count(got, "\n") != 1 || !strings.Contains(got, "cache2") {
		t.Fatal(got)
	}
	l.run(repo, 0, "verify")
	l.run(repo, 0, "fsck", "-n")
	l.run(repo, 0, "tombstone", "export", "--dry-run")
	rules := filepath.Join(l.home, ".erwtensoep")
	if _, err := os.Stat(rules); !os.IsNotExist(err) {
		t.Fatal("dry run wrote file")
	}
	l.run(repo, 0, "--read-only", "tombstone", "export")
	l.contains(l.run(repo, 0, "tombstone", "export", l.home), "0 rules")
	if got := l.read(rules); got != "/cache\n/missing\n" {
		t.Fatal(got)
	}
	l.run(repo, 0, "tombstone", "rm", "cache")
	l.run(repo, 1, "history", "cache/nested")
	l.run(repo, 0, "merge", src)
	l.contains(l.run(repo, 0, "ls"), "cache/nested")
	l.run(repo, 1, "history", "missing")
	l.write(filepath.Join(l.home, ".erwtensoep.json"), `{"tombstone":{"read-only":true}}`)
	l.contains(l.run(repo, 0, "config", "tombstone"), `"read-only": true`)
	l.run(repo, 1, "tombstone", "add", "-y", "cache")
}

func TestTombstoneRepositoryImports(t *testing.T) {
	l := startLifecycle(t)
	src, other, dst := t.TempDir(), t.TempDir(), t.TempDir()
	l.write(filepath.Join(src, "hide"), "exclude")
	l.write(filepath.Join(src, "show"), "include")
	l.run(other, 0, "init")
	l.run(other, 0, "merge", src)
	l.run(other, 0, "snapshot", "create", "original")
	l.run(dst, 0, "init")
	l.run(dst, 0, "tombstone", "add", "-y", "hide")
	l.contains(l.run(dst, 0, "merge_repo", "--dry-run", other), "1 entry, 1 blob, 1 block")
	l.contains(l.run(dst, 0, "merge_repo", other), "1 version, 1 blob, 1 block")
	l.contains(l.run(dst, 0, "replicate", "--dry-run", other), "0 entries, 0 blobs, 0 blocks")
	l.run(dst, 0, "replicate", other)
	l.run(dst, 0, "replicate", other)
	l.run(dst, 1, "history", "hide")
	l.contains(l.run(dst, 0, "--snapshot", "original", "ls"), "show")
	l.run(dst, 0, "verify")
	l.run(dst, 0, "fsck", "-n")
	l.run(other, 0, "history", "hide")
	// Copying into a new repository preserves its marker policy.
	copy := t.TempDir()
	l.run(copy, 0, "replicate", dst)
	l.contains(l.run(copy, 0, "tombstone", "list"), "hide")
	l.run(copy, 0, "verify")
	legacy, modern := t.TempDir(), t.TempDir()
	l.run(legacy, 0, "merge", src)
	l.run(legacy, 0, "tombstone", "add", "-y", "hide")
	l.run(legacy, 0, "merge", src)
	l.run(legacy, 1, "history", "hide")
	l.run(modern, 0, "migrate", legacy)
	l.contains(l.run(modern, 0, "tombstone", "list"), "hide")
	l.run(modern, 0, "verify")
}
