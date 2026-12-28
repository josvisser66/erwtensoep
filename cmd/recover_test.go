package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestMergeAutoRecover(t *testing.T) {
	t.Parallel()
	l := startLifecycle(t)
	root, src := t.TempDir(), t.TempDir()
	l.write(filepath.Join(src, "example.txt"), "merged")
	b := storage.NewLocalBackend(root)
	key := "blocks/0123456789abcdef"
	journal := filepath.Join(root, storage.JournalKey)
	header := `{"id":"0123456789abcdef0123456789abcdef","base":""}` + "\n" + key + "\n"
	l.write(journal, header)
	if err := b.PutBlob(key, []byte("staged")); err != nil {
		t.Fatal(err)
	}
	refused := func(args ...string) {
		t.Helper()
		out := l.run(root, 1, args...)
		l.contains(reportedMergeLog(t, out), "unfinished repository transaction")
	}
	refused("merge", "--no-auto-recover", src)
	config := filepath.Join(l.home, ".erwtensoep.json")
	l.write(config, `{"merge":{"auto-recover":true}}`)
	refused("merge", "--no-auto-recover", src)
	refused("merge", "--auto-recover=false", src)
	l.contains(l.run(root, 1, "merge", "--no-auto-recover", "--auto-recover", src), "no-auto-recover")
	l.run(root, 0, "merge", "--dry-run", src)
	if l.read(journal) != header {
		t.Fatal("dry run changed the journal")
	}
	if _, err := b.BlobSize(key); err != nil {
		t.Fatal(err)
	}

	l.write(config, `{"merge":{"auto-recover":false}}`)
	refused("merge", src)
	l.write(journal, "broken\n")
	out := l.run(root, 1, "merge", "--auto-recover", src)
	l.contains(reportedMergeLog(t, out), "invalid transaction journal header")
	if l.read(journal) != "broken\n" {
		t.Fatal("failed recovery replaced the journal")
	}
	if _, err := os.Stat(filepath.Join(root, "superblock.json.gz")); !os.IsNotExist(err) {
		t.Fatalf("merge published despite recovery failure: %v", err)
	}

	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	l.write(journal, header)
	cmd := exec.Command(l.bin, "-a", root, "merge", "--progress=json", src)
	cmd.Env = []string{"HOME=" + l.home}
	var diag bytes.Buffer
	cmd.Stderr = &diag
	if err := cmd.Run(); err != nil {
		t.Fatalf("default recovery: %v\n%s", err, diag.String())
	}
	recovered := false
	for _, e := range progressLines(t, diag.String(), "merge") {
		if e.Phase == "recovered" && e.Count == 1 {
			recovered = true
		}
		if e.Phase == "source" && !recovered {
			t.Fatal("merge began before recovery finished")
		}
	}
	if _, err := b.BlobSize(key); !recovered || !os.IsNotExist(err) {
		t.Fatalf("staged object survived or no recovery event: %v\n%s", err, diag.String())
	}
	l.restore(root, "merged")
	l.run(root, 0, "merge", "--auto-recover", src)
}

func TestMergeRepoAutoRecover(t *testing.T) {
	t.Parallel()
	l := startLifecycle(t)
	src, dst, dir := t.TempDir(), t.TempDir(), t.TempDir()
	l.write(filepath.Join(dir, "example.txt"), "same")
	l.run(src, 0, "merge", dir)
	l.run(dst, 0, "merge_repo", src)
	// Recovery of a published transaction must also run on a no-op import.
	index := filepath.Join(dst, "superblock.json.gz")
	before := l.read(index)
	key := "blocks/0123456789abcdef"
	b := storage.NewLocalBackend(dst)
	if err := b.PutBlob(key, []byte("retired")); err != nil {
		t.Fatal(err)
	}
	header := fmt.Sprintf(`{"id":"0123456789abcdef0123456789abcdef","base":"","target":"%x","retire":[%q]}`, sha256.Sum256([]byte(before)), key)
	l.write(filepath.Join(dst, storage.JournalKey), header+"\n")
	sourceJournal := filepath.Join(src, storage.JournalKey)
	l.write(sourceJournal, "source must stay untouched\n")
	l.run(dst, 0, "merge_repo", "--dry-run", src)
	out := l.run(dst, 1, "merge_repo", "--no-auto-recover", src)
	l.contains(reportedMergeLog(t, out), "unfinished repository transaction")
	if _, err := b.BlobSize(key); err != nil {
		t.Fatal(err)
	}
	l.run(dst, 0, "merge_repo", src)
	for _, k := range []string{key, storage.JournalKey} {
		if _, err := b.BlobSize(k); !os.IsNotExist(err) {
			t.Fatalf("%s survived recovery: %v", k, err)
		}
	}
	if l.read(sourceJournal) != "source must stay untouched\n" || l.read(index) != before {
		t.Fatal("no-op recovery changed the source or republished the destination index")
	}
}

func TestRecoverCommand(t *testing.T) {
	t.Parallel()
	bin, root := repositoryTestBinary(t), t.TempDir()
	b := storage.NewLocalBackend(root)
	key := "blocks/0123456789abcdef"
	if err := b.PutBlob(storage.JournalKey, []byte(`{"id":"0123456789abcdef0123456789abcdef","base":""}`+"\n"+key+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob(key, []byte("staged")); err != nil {
		t.Fatal(err)
	}
	run := func(ok bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-a", root}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if ok != (err == nil) || !bytes.Contains(bytes.ToLower(out), []byte(strings.ToLower(want))) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	run(false, "read-only", "--read-only", "recover")
	run(false, "only applies to S3", "recover", "--release-lock", "123")
	run(false, "recover", "rebuild")
	run(true, "objects processed: 1", "recover")
	run(true, "objects processed: 0", "recover")
	if _, err := b.BlobSize(key); !os.IsNotExist(err) {
		t.Fatalf("staged object survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, storage.JournalKey)); !os.IsNotExist(err) {
		t.Fatalf("journal survived: %v", err)
	}
}
