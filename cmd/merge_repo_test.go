package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestMergeRepoCommand(t *testing.T) {
	bin, home, src, dst := repositoryTestBinary(t), t.TempDir(), repositoryTestFixture(t), t.TempDir()
	config := fmt.Sprintf(`{
		"repositories": {
			"input":{"url":%q,"read-only":true},
			"output":{"url":%q}
		},
		"merge_repo":{"archive-dir":"@output"}
	}`, "file://"+src, dst)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(fail bool, want string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home}
		if len(args) > 2 && args[2] == "rm" {
			cmd.Stdin = strings.NewReader("yes\n")
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if (err != nil) != fail || !strings.Contains(stdout.String()+stderr.String(), want) {
			t.Fatalf("%v: %v\n%s\n%s", args, err, stdout.String(), stderr.String())
		}
		return stderr.String()
	}
	index := func(dir string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "superblock.json.gz"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := index(src)
	run(false, "@output", "config", "merge_repo")
	run(true, "arg", "merge_repo")
	run(true, "arg", "merge_repo", src, dst)
	run(true, "read-only", "-a", "@input", "merge_repo", "@output")
	run(true, "read-only", "--read-only", "merge_repo", "@input")
	run(true, "unknown repository", "merge_repo", "@missing")
	if log := reportedMergeLog(t, run(true, "no superblock", "merge_repo", "missing-input")); !strings.Contains(log, "no superblock") {
		t.Fatal(log)
	}
	if _, err := os.Stat(filepath.Join(home, "missing-input")); !os.IsNotExist(err) {
		t.Fatal("created the missing source")
	}
	run(false, "Dry run: would add 2 entries, 1 blob, 1 block.", "merge_repo", "--dry-run", "@input")
	run(false, "0 bytes.\nExpected methods: 1 hard link", "merge_repo", "--dry-run", "@input")
	blocks, err := filepath.Glob(filepath.Join(src, "blocks", "*", "*", "*", "*"))
	if err != nil || len(blocks) != 1 {
		t.Fatalf("source block: %v, %v", blocks, err)
	}
	info, err := os.Stat(blocks[0])
	if err != nil {
		t.Fatal(err)
	}
	wantTransfer := fmt.Sprintf("Estimated block transfer through this client: %d bytes", info.Size())
	run(false, wantTransfer, "-a", "new/destination", "merge_repo", "--dry-run", "--copy_blocks", "@input")
	if _, err := os.Stat(filepath.Join(home, "new")); !os.IsNotExist(err) {
		t.Fatalf("dry run created a destination directory: %v", err)
	}
	if files, err := os.ReadDir(dst); err != nil || len(files) != 0 {
		t.Fatalf("dry run or failed command wrote destination files: %v %v", files, err)
	}

	run(false, "Hard-linked: 1", "merge_repo", "@input")
	merged := index(dst)
	run(false, "would add 0 entries, 0 blobs, 0 blocks.", "merge_repo", "--dry-run", "@input")
	run(false, "Estimated block transfer through this client: 0 bytes", "merge_repo", "--dry-run", "@input")
	run(false, "Added 0 versions", "-a", dst, "merge_repo", src)
	if !bytes.Equal(merged, index(dst)) || !bytes.Equal(before, index(src)) {
		t.Fatal("repeated merge rewrote an index")
	}
	if _, err := os.Stat(filepath.Join(dst, "superblock.json.gz.bak")); !os.IsNotExist(err) {
		t.Fatal("no-op merge created a backup")
	}

	independent := t.TempDir()
	run(false, "Hard-linked: 0", "-a", independent, "merge_repo", "--copy_blocks", src)
	config = strings.Replace(config, `"archive-dir":"@output"`, `"archive-dir":"@output","copy_blocks":true`, 1)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, `"copy_blocks": true`, "config", "merge_repo")
	run(false, "Hard-linked: 0", "-a", t.TempDir(), "merge_repo", "@input")
	run(false, "Hard-linked: 1", "-a", t.TempDir(), "merge_repo", "--copy_blocks=false", "@input")
	for _, section := range []string{"blocks", "blobs", "entries"} {
		files, err := filepath.Glob(filepath.Join(src, section, "*", "*", "*", "*"))
		if err != nil || len(files) == 0 {
			t.Fatal("missing objects", section, err)
		}
		for _, file := range files {
			original, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{dst, independent} {
				got, err := os.Stat(target + strings.TrimPrefix(file, src))
				if err != nil || os.SameFile(original, got) != (section == "blocks" && target == dst) {
					t.Fatalf("unexpected inode for %q in %q: %v", file, target, err)
				}
			}
		}
	}

	tar := packRepositoryTestFixture(t, src, "archive/", true)
	run(true, "read-only", "-a", tar, "merge_repo", src)
	fromTar := t.TempDir()
	preview := run(false, wantTransfer, "-a", fromTar, "--tar-prefix", "archive", "merge_repo", "--dry-run", tar)
	mergedFiles := run(false, "copied: 1", "-a", fromTar, "--tar-prefix", "archive", "merge_repo", tar)
	for action, progress := range map[string]string{"Dry run: would merge": preview, "Merging": mergedFiles} {
		if strings.Count(progress, action+` "file.txt" [21 bytes, version `) != 1 ||
			strings.Count(progress, action+` "link" -> "file.txt" [version `) != 1 {
			t.Fatalf("missing or repeated tar repository progress: %s", progress)
		}
	}
	if strings.Index(mergedFiles, "Transferred 1 block") < strings.Index(mergedFiles, `Merging "file.txt"`) {
		t.Fatalf("missing file name before transfer: %s", mergedFiles)
	}
	if again := run(false, "Added 0 versions", "-a", fromTar, "--tar-prefix", "archive", "merge_repo", tar); strings.Contains(again, `Merging "`) {
		t.Fatalf("reported unchanged entries: %s", again)
	}

	config = strings.Replace(config, `"copy_blocks":true`, `"copy_blocks":true,"dry-run":true`, 1)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, `"dry-run": true`, "config", "merge_repo")
	configured := t.TempDir()
	run(false, wantTransfer, "-a", configured, "merge_repo", "@input")
	run(false, "Added 2 versions", "-a", configured, "merge_repo", "--dry-run=false", "@input")
	for _, target := range []string{dst, independent, fromTar, src} {
		run(false, "Archive is consistent", "-a", target, "fsck", "-n")
		run(false, "file.txt", "-a", target, "ls")
	}
	// Unlinking source objects must leave hard-linked destination data usable.
	run(false, "", "-a", src, "rm", "file.txt")
	output := t.TempDir()
	run(false, "", "-a", dst, "restore", "-o", output, "file.txt", "link")
	if data, err := os.ReadFile(filepath.Join(output, "file.txt")); err != nil || string(data) != "hello from repository" {
		t.Fatalf("restored file: %q %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(output, "link")); err != nil || target != "file.txt" {
		t.Fatalf("restored link: %q %v", target, err)
	}
}

func TestMergeRepoS3Command(t *testing.T) {
	bin, home, local := repositoryTestBinary(t), t.TempDir(), repositoryTestFixture(t)
	left := s3test.NewForBucket(t, "first", "left-key")
	right := s3test.NewForBucket(t, "second", "right-key")
	cfg := fmt.Sprintf(`{
		"repositories":{"first":{"url":"s3://first/work"},"second":{"url":"s3://second/other"}},
		"s3-buckets":{
			"first":{"server":%q,"credentials":{"access-key":"left-key","secret-key":"test-secret"}},
			"second":{"server":%q,"credentials":{"access-key":"right-key","secret-key":"test-secret"}}
		}
	}`, left.URL, right.URL)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(destination, source string) {
		t.Helper()
		cmd := exec.Command(bin, "-a", destination, "merge_repo", source)
		cmd.Env = []string{"HOME=" + home}
		out, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("Added 2 versions")) {
			t.Fatalf("merge %s into %s: %v\n%s", source, destination, err, out)
		}
	}
	run("@first", local)
	run("@second", "@first")
	restored := t.TempDir()
	run(restored, "@second")
	cmd := exec.Command(bin, "-a", restored, "fsck", "-n")
	cmd.Env = []string{"HOME=" + home}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fsck after S3 round trip: %v\n%s", err, out)
	}
}
