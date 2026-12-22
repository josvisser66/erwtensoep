package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	archive "josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

type lifecycle struct {
	t         *testing.T
	home, bin string
}

func startLifecycle(t *testing.T) lifecycle {
	return lifecycle{t, t.TempDir(), repositoryTestBinary(t)}
}
func (l lifecycle) run(root string, status int, args ...string) string {
	l.t.Helper()
	c := exec.Command(l.bin, append([]string{"-q", "-a", root}, args...)...)
	c.Dir = l.home
	c.Env = []string{"HOME=" + l.home}
	b, err := c.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) || c.ProcessState.ExitCode() != status {
		l.t.Fatalf("%v expected %d, got %v: %s", args, status, err, b)
	}
	return string(b)
}
func (l lifecycle) write(file, s string) {
	l.t.Helper()
	if err := os.WriteFile(file, []byte(s), 0600); err != nil {
		l.t.Fatal(err)
	}
	fixed := time.Unix(1700000000, 123456000)
	if err := os.Chtimes(file, fixed, fixed); err != nil {
		l.t.Fatal(err)
	}
}
func (l lifecycle) read(f string) string {
	l.t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		l.t.Fatal(err)
	}
	return string(b)
}
func (l lifecycle) object(repo, section string) string {
	l.t.Helper()
	var file string
	err := filepath.WalkDir(filepath.Join(repo, section), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			file = path
			return fs.SkipAll
		}
		return nil
	})
	if err != nil || file == "" {
		l.t.Fatalf("find %s: %v", section, err)
	}
	return file
}
func (l lifecycle) contains(out, want string) {
	l.t.Helper()
	if !strings.Contains(out, want) {
		l.t.Fatalf("missing %q in %q", want, out)
	}
}
func (l lifecycle) restore(root, want string, opts ...string) {
	l.t.Helper()
	out := l.t.TempDir()
	l.run(root, 0, append(opts, "restore", "--latest", "-o", out, "example.txt")...)
	if got := l.read(filepath.Join(out, "example.txt")); got != want {
		l.t.Fatalf("got %q, want %q", got, want)
	}
}

func TestOpeningAndPublicationGuards(t *testing.T) {
	l := startLifecycle(t)
	src, repo, empty := t.TempDir(), t.TempDir(), t.TempDir()
	l.run(repo, 1, "verify")
	l.run(empty, 0, "init")
	l.run(empty, 1, "init")
	pw := filepath.Join(l.home, "pw")
	l.write(pw, "test-only")
	l.run(repo, 0, "--password-file", pw, "merge_repo", "--encrypt", empty)
	l.run(repo, 1, "ls")
	l.run(repo, 0, "--password-file", pw, "verify")
	l.write(filepath.Join(src, "superblock.json.gz"), "do not overwrite")
	l.run(empty, 0, "merge", src)
	index := filepath.Join(empty, "superblock.json.gz")
	original := l.read(index)
	alias := filepath.Join(l.home, "alias")
	if err := os.Symlink(empty, alias); err != nil {
		t.Fatal(err)
	}
	l.run(empty, 1, "restore", "-o", empty, "superblock.json.gz")
	l.run(empty, 1, "restore", "-o", alias, "superblock.json.gz")
	l.run(empty, 1, "export", "-o", filepath.Join(alias, "example.tar"))
	if l.read(index) != original {
		t.Fatal("restore changed the repository")
	}
	l.contains(l.run(empty, 0, "merge", alias), "0 changes")
	if l.read(index) != original {
		t.Fatal("self-merge changed the index")
	}
	l.run(empty, 0, "verify")
	l.write(filepath.Join(l.home, ".erwtensoep.json"), `{"merge":{"encrpyt":true}}`)
	l.run(empty, 1, "merge", src)
	l.write(filepath.Join(l.home, ".erwtensoep.json"), `{"merge":{"encrypt":true}}`)
	encrypted := t.TempDir()
	l.run(encrypted, 0, "--password-file", pw, "merge", src)
	if _, err := os.Stat(filepath.Join(encrypted, storage.EncryptionHeader)); err != nil {
		t.Fatal(err)
	}
}

func TestEqualTimeReversionAndCheckedCopy(t *testing.T) {
	l := startLifecycle(t)
	for _, version := range []string{"0", "1"} {
		repo, src := t.TempDir(), t.TempDir()
		l.run(repo, 0, "init", "--archive-version", version)
		for _, data := range []string{"AAA", "BBB", "AAA", "CCC", "BBB"} {
			l.write(filepath.Join(src, "example.txt"), data)
			l.run(repo, 0, "merge", src)
			l.restore(repo, data)
		}
		l.run(repo, 0, "verify")
		if got := strings.Count(l.run(repo, 0, "history", "example.txt"), "snapshots="); got != 3 {
			t.Fatalf("duplicate versions: %d", got)
		}
		dst := t.TempDir()
		l.write(l.object(repo, "blocks"), "broken")
		reportedMergeLog(t, l.run(dst, 1, "merge_repo", "--copy_blocks", repo))
		reportedMergeLog(t, l.run(dst, 1, "merge_repo", "--verify-transfers", repo))
		if _, err := os.Stat(filepath.Join(dst, "superblock.json.gz")); !os.IsNotExist(err) {
			t.Fatal("published broken transfer")
		}
	}
}
func TestRotateAndRecoverEncryptedRoot(t *testing.T) {
	l := startLifecycle(t)
	repo, src := t.TempDir(), t.TempDir()
	old, next, final := filepath.Join(l.home, "old"), filepath.Join(l.home, "next"), filepath.Join(l.home, "final")
	for _, p := range []string{old, next, final} {
		l.write(p, filepath.Base(p)+" password")
	}
	l.write(filepath.Join(src, "example.txt"), "saved")
	l.run(repo, 0, "--password-file", old, "merge", "--encrypt", src)
	block := l.object(repo, "blocks")
	original := l.read(block)
	l.run(repo, 0, "--password-file", old, "passwd", "--add", "--new-password-file", next)
	l.restore(repo, "saved", "--password-file", old)
	l.run(repo, 0, "--password-file", next, "passwd", "--new-password-file", final)
	l.run(repo, 1, "--password-file", old, "ls")
	l.run(repo, 1, "--password-file", next, "ls")
	if original != l.read(block) {
		t.Fatal("password rotation rewrote immutable ciphertext")
	}
	l.run(repo, 0, "--password-file", final, "snapshot", "create", "newer")
	l.write(filepath.Join(repo, "superblock.json.gz"), "damaged")
	l.contains(l.run(repo, 0, "--read-only", "--password-file", final, "recover", "--list-indexes"), "previous: generation")
	l.run(repo, 0, "--password-file", final, "recover", "--restore-index", "previous")
	l.restore(repo, "saved", "--password-file", final)
}
func TestRetentionReplicationAndLogicalViews(t *testing.T) {
	l := startLifecycle(t)
	repo, src, dst := t.TempDir(), t.TempDir(), t.TempDir()
	l.run(repo, 0, "init")
	file := filepath.Join(src, "example.txt")
	l.write(file, "old")
	l.run(repo, 0, "merge", src)
	l.run(repo, 0, "snapshot", "create", "first")
	l.write(file, "new")
	l.run(repo, 0, "merge", src)
	l.contains(l.run(repo, 3, "--snapshot", "first", "diff"), "content")
	l.contains(l.run(repo, 0, "prune", "--keep-last", "1", "--dry-run"), "1 version,")
	l.run(repo, 0, "prune", "--keep-last", "1", "--yes")
	l.contains(l.run(repo, 0, "history", "example.txt"), "snapshot only")
	l.contains(l.run(dst, 0, "replicate", "--dry-run", repo), "1 new snapshot.")
	if items, _ := os.ReadDir(dst); len(items) != 0 {
		t.Fatalf("dry run wrote %v", items)
	}
	l.run(dst, 0, "replicate", repo)
	l.contains(l.run(dst, 0, "replicate", repo), "0 entries, 0 blobs, 0 blocks")
	l.run(dst, 0, "diff", repo)
	l.run(dst, 0, "diff", "--right-snapshot", "first", "--snapshot", "first")
	l.run(dst, 1, "--read-only", "heal", repo)
	l.run(dst, 1, "--read-only", "gc", "--yes")
	l.run(dst, 1, "--read-only", "replicate", repo)
	l.restore(dst, "old", "--snapshot", "first")
	l.restore(dst, "new")
	block := l.object(dst, "blocks")
	good := l.read(block)
	l.write(block, "damaged")
	l.contains(l.run(dst, 0, "heal", "--dry-run", repo), "1 block,")
	if l.read(block) != "damaged" {
		t.Fatal("dry run healed object")
	}
	l.run(dst, 0, "heal", repo)
	if l.read(block) != good {
		t.Fatal("did not heal block")
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	l.run(dst, 0, "heal", repo)
	l.run(dst, 0, "verify")
	out := filepath.Join(l.home, "tree.tar.gz")
	l.run(dst, 0, "--snapshot", "first", "export", "-o", out)
	l.run(dst, 1, "export", "-o", out)
	legacy := t.TempDir()
	l.run(legacy, 0, "merge", out)
	l.restore(legacy, "old")
	l.run(dst, 0, "--snapshot", "first", "diff", legacy)
	l.run(dst, 0, "prune", "--keep-snapshots", "0", "--yes")
	l.run(dst, 0, "gc", "--yes")
	l.run(dst, 0, "verify")
	l.restore(dst, "new")
}

func TestPackedAndLegacyRepositories(t *testing.T) {
	l := startLifecycle(t)
	pw := filepath.Join(l.home, "pw")
	l.write(pw, "fixture-password")
	for _, kind := range []string{"legacy", "encrypted"} {
		name, err := filepath.Abs("testdata/compat/" + kind + ".tar.gz")
		if err != nil {
			t.Fatal(err)
		}
		packed := "tgz://" + name
		l.restore(packed, "historical fixture\n", "--password-file", pw)
		l.run(packed, 1, "prune", "--yes", "--keep-last", "1")
		if kind == "encrypted" {
			l.restore(packed, "historical fixture\n", "--password-file", pw, "--snapshot", "fixture")
		}
		gz, err := gzip.NewReader(strings.NewReader(l.read(name)))
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		unpacked := t.TempDir()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			w, err := zw.Create("repo/" + h.Name)
			if err != nil {
				t.Fatal(err)
			}
			if !filepath.IsLocal(h.Name) || h.Typeflag != tar.TypeReg {
				t.Fatal("invalid test fixture member", h.Name)
			}
			path := filepath.Join(unpacked, h.Name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			l.write(path, string(data))
			if _, err = w.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(zw.Close(), gz.Close()); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(l.home, kind+".zip")
		l.write(path, b.String())
		url := "zip://" + path
		l.restore(url, "historical fixture\n", "--password-file", pw)
		l.run(url, 0, "--password-file", pw, "verify")
		l.run(url, 1, "rm", "*")
		l.run(url, 0, "compare", packed)
		if kind == "encrypted" {
			next := filepath.Join(l.home, "rotated")
			l.write(next, "new test password")
			l.run(unpacked, 0, "--password-file", pw, "passwd", "--add", "--new-password-file", next)
			l.restore(unpacked, "historical fixture\n", "--password-file", pw)
			l.restore(unpacked, "historical fixture\n", "--password-file", next, "--snapshot", "fixture")
		}
	}
}
func TestReadOnlyMountNodes(t *testing.T) {
	l := startLifecycle(t)
	repo, src := t.TempDir(), t.TempDir()
	file := filepath.Join(src, "example.txt")
	l.write(file, "abcdef")
	if err := os.Symlink("../outside", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	l.run(repo, 0, "merge", src)
	view, err := readView(archive.Options{ArchiveDir: repo})
	if err != nil {
		t.Fatal(err)
	}
	root, err := mountTree(view)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	node := mountNode{item: root.item.children["example.txt"], view: view}
	if _, _, err := node.Open(ctx, syscall.O_WRONLY); err != syscall.EROFS {
		t.Fatal(err)
	}
	res, no := node.Read(ctx, nil, make([]byte, 3), 2)
	if no != 0 {
		t.Fatal(no)
	}
	b, _ := res.Bytes(nil)
	if string(b) != "cde" {
		t.Fatal(string(b))
	}
	node.item = root.item.children["link"]
	if _, no := node.Readlink(ctx); no != syscall.EACCES {
		t.Fatal(no)
	}
	l.write(l.object(repo, "blocks"), "bad")
	node.item = root.item.children["example.txt"]
	if _, no := node.Read(ctx, nil, make([]byte, 1), 0); no != syscall.EIO {
		t.Fatal(no)
	}
}
