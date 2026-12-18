package main

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
)

func TestRepositoryURLCommands(t *testing.T) {
	bin, root := repositoryTestBinary(t), repositoryTestFixture(t)
	work, config := t.TempDir(), t.TempDir()
	dir := filepath.Join(work, "work # %20.tar")
	if err := os.Rename(root, dir); err != nil {
		t.Fatal(err)
	}
	fileURL := (&url.URL{Scheme: "file", Path: dir}).String()
	tarFile := packRepositoryTestFixture(t, dir, "saved/", false)
	other := filepath.Join(work, "packed # archive.backup")
	if err := os.Rename(tarFile, other); err != nil {
		t.Fatal(err)
	}
	tarURL := (&url.URL{Scheme: "tar", Path: other}).String()

	run := func(wantError bool, input string, args ...string) string {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Env = append(os.Environ(), "HOME="+config)
		c.Dir, c.Stdin = work, strings.NewReader(input)
		out, err := c.CombinedOutput()
		if (err != nil) != wantError {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	for _, addr := range []string{fileURL, tarURL} {
		out := run(false, "", "-a", addr, "ls")
		if !strings.Contains(out, "file.txt") {
			t.Fatal(out)
		}
		opts := &fs.Options{ArchiveDir: addr}
		sb, err := fs.GetSuperblock(opts)
		if err != nil {
			t.Fatal(err)
		}
		if opts.ArchiveDir != addr || sb.ReadOnly() != (addr == tarURL) || len(sb.Entries["file.txt"]) == 0 {
			t.Fatalf("wrong direct storage for %s", addr)
		}
	}
	for _, pair := range [][2]string{{fileURL, tarURL}, {tarURL, fileURL}} {
		out := run(false, "", "compare", pair[0], pair[1])
		if !strings.Contains(out, "Archives match") {
			t.Fatal(out)
		}
	}
	asFile := (&url.URL{Scheme: "file", Path: other}).String()
	for _, args := range [][]string{{"-a", asFile, "ls"}, {"compare", asFile, tarURL}} {
		if out := run(true, "", args...); !strings.Contains(out, "not a directory") {
			t.Fatal(out)
		}
	}
	for _, args := range [][]string{{"rm", "file.txt"}, {"fsck", "-y"}} {
		out := run(true, "yes\n", append([]string{"-a", tarURL}, args...)...)
		if !strings.Contains(out, "read-only") || strings.Contains(out, "Indexing tar") || strings.Contains(out, "[y/N]") {
			t.Fatal(out)
		}
	}
	cfg, err := json.Marshal(map[string]any{"archive-dir": fileURL, "cli": map[string]string{"archive-dir": tarURL}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, ".erwtensoep.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	if out := run(false, "cat --latest file.txt\nrm file.txt\nexit\n", "cli"); !strings.Contains(out, "hello from repository") || !strings.Contains(out, "read-only") {
		t.Fatal(out)
	}
	if out := run(false, "", "compare", tarURL); !strings.Contains(out, "Archives match") {
		t.Fatal(out)
	}

	// A missing bare path with a tar suffix is a directory. Memory never
	// prompts to create a directory and a subsequent command has a fresh store.
	source := filepath.Join(work, "src")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "saved.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "yes\n", "-a", "new.tar", "merge", source)
	if out := run(false, "", "-a", "new.tar", "ls"); !strings.Contains(out, "saved.txt") {
		t.Fatal(out)
	}
	if out := run(false, "", "-a", "memory://", "merge", source); strings.Contains(out, "[y/N]") || !strings.Contains(out, "saved.txt") {
		t.Fatal(out)
	}
	if out := run(false, "", "-a", "memory://", "ls"); strings.Contains(out, "saved.txt") {
		t.Fatal(out)
	}
	if out := run(true, "", "compare", "memory://", dir); !strings.Contains(out, "memory repositories") {
		t.Fatal(out)
	}
}

func TestFileURLMergeExcludesOnlyItsRepository(t *testing.T) {
	src := t.TempDir()
	dest := filepath.Join(src, "repo #")
	sibling := dest + " files"
	for _, d := range []string{dest, sibling} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "test"), []byte("entry"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	opts := &fs.Options{ArchiveDir: (&url.URL{Scheme: "file", Path: dest}).String(), MaxSize: 1000, SuperblockWriteThreshold: 100000}
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sb.Merge(src); err != nil {
		t.Fatal(err)
	}
	if len(sb.Entries) != 1 || len(sb.Entries["repo # files/test"]) != 1 {
		t.Fatalf("unexpected paths: %v", sb.Entries)
	}
}
