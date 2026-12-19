package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func repositoryTestBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "erwtensoep")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func repositoryTestFixture(t *testing.T) string {
	t.Helper()
	source, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "file.txt"), []byte("hello from repository"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file.txt", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	opts := &fs.Options{ArchiveDir: root, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	sb, err := fs.GetSuperblock(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sb.Merge(source); err != nil {
		t.Fatal(err)
	}
	if err := sb.Write(); err != nil {
		t.Fatal(err)
	}
	return root
}

func packRepositoryTestFixture(t *testing.T, root, prefix string, legacy bool) string {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	if err := filepath.WalkDir(root, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		h := &tar.Header{Name: prefix + rel, Mode: 0600, Typeflag: tar.TypeReg}
		var data []byte
		if d.IsDir() {
			h.Typeflag = tar.TypeDir
		} else {
			data, err = os.ReadFile(name)
			if err != nil {
				return err
			}
			if rel == "superblock.json.gz" && legacy {
				gz, err := gzip.NewReader(bytes.NewReader(data))
				if err != nil {
					return err
				}
				data, err = io.ReadAll(gz)
				_ = gz.Close()
				if err != nil {
					return err
				}
				h.Name = prefix + "superblock.json"
			}
			h.Size = int64(len(data))
		}
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "repository.tar")
	if err := os.WriteFile(filename, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestTarRepositoryCommands(t *testing.T) {
	bin, root := repositoryTestBinary(t), repositoryTestFixture(t)
	env := append(os.Environ(), "HOME="+t.TempDir())
	for _, legacy := range []bool{false, true} {
		name := "modern"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			filename := packRepositoryTestFixture(t, root, "old-name/", legacy)
			before, err := os.ReadFile(filename)
			if err != nil {
				t.Fatal(err)
			}
			run := func(input string, args ...string) string {
				t.Helper()
				cmd := exec.Command(bin, append([]string{"-a", filename}, args...)...)
				cmd.Env, cmd.Stdin = env, strings.NewReader(input)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
				return string(out)
			}
			if out := run("", "ls"); !strings.Contains(out, "file.txt") {
				t.Fatal(out)
			}
			if out := run("", "stats"); !strings.Contains(out, "Stored blocks") {
				t.Fatal(out)
			}
			run("", "verify", "--shallow")
			run("", "verify")
			for _, args := range [][]string{{"fsck"}, {"fsck", "-n"}} {
				if out := run("yes\n", args...); !strings.Contains(out, "Archive is consistent") || strings.Contains(out, "Apply these repairs?") {
					t.Fatal(out)
				}
			}
			out := run("cat file.txt\nrm -i file.txt\ncat file.txt\nexit\n", "cli")
			if strings.Count(out, "hello from repository") != 2 || !strings.Contains(out, "read-only") || strings.Contains(out, "[y/N]") {
				t.Fatal(out)
			}
			destination := t.TempDir()
			run("", "restore", "--latest", "-o", destination, "file.txt", "link")
			if data, err := os.ReadFile(filepath.Join(destination, "file.txt")); err != nil || string(data) != "hello from repository" {
				t.Fatalf("%q %v", data, err)
			}
			if target, err := os.Readlink(filepath.Join(destination, "link")); err != nil || target != "file.txt" {
				t.Fatalf("%q %v", target, err)
			}
			// Explicit tar selection also works without a .tar filename suffix.
			renamed := filename + ".backup"
			if err := os.Rename(filename, renamed); err != nil {
				t.Fatal(err)
			}
			filename = renamed
			run("", "--storage-backend=tar", "--tar-prefix=old-name", "ls")
			after, err := os.ReadFile(filename)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("commands changed the tar")
			}
		})
	}
	// An unwrapped tar also opens automatically, including a damaged repository
	// that fsck must report without offering repair.
	if err := os.WriteFile(filepath.Join(root, "blocks", "invalid"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	filename := packRepositoryTestFixture(t, root, "./", false)
	cmd := exec.Command(bin, "-a", filename, "fsck")
	cmd.Env, cmd.Stdin = env, strings.NewReader("yes\n")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Check only; no changes made") || strings.Contains(string(out), "Apply these repairs?") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestReadOnlyCommandsExitBeforeAccess(t *testing.T) {
	bin := repositoryTestBinary(t)
	configDir := t.TempDir()
	env := append(os.Environ(), "HOME="+configDir, "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=")
	for _, prefix := range [][]string{
		{"--read-only", "-a", filepath.Join(t.TempDir(), "missing")},
		{"--read-only", "-a", "s3://bucket/work", "--endpoint-url="},
		{"-a", "tar://" + filepath.ToSlash(filepath.Join(t.TempDir(), "missing.tar"))},
		{"--read-only=false", "--storage-backend=tar", "-a", filepath.Join(t.TempDir(), "missing.backup")},
	} {
		for _, args := range [][]string{{"merge", "missing"}, {"merge", "--dry-run", "missing"}, {"rm", "file"}, {"rebuild"}, {"recover"}, {"fsck", "-y"}} {
			cmd := exec.Command(bin, append(append([]string{}, prefix...), args...)...)
			cmd.Env, cmd.Stdin = env, strings.NewReader("yes\n")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "requires write access: repository is read-only") || strings.Contains(string(out), "Indexing tar") || strings.Contains(string(out), "[y/N]") || strings.Contains(string(out), "Reading the superblock") {
				t.Fatalf("%v %v: %v\n%s", prefix, args, err, out)
			}
		}
	}
	// A missing read-only local repository cannot be created even by read commands.
	missing := filepath.Join(t.TempDir(), "absent")
	cmd := exec.Command(bin, "--read-only", "-a", missing, "ls")
	cmd.Env, cmd.Stdin = env, strings.NewReader("yes\n")
	if out, err := cmd.CombinedOutput(); err == nil || strings.Contains(string(out), "[y/N]") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("created missing read-only archive")
	}
	// Configuration supports the same protection, with explicit flag precedence.
	root := repositoryTestFixture(t)
	config, err := json.Marshal(map[string]any{"archive-dir": root, "read-only": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, ".erwtensoep.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(bin, "rebuild")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "read-only") {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd = exec.Command(bin, "--read-only=false", "rebuild")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("override: %v\n%s", err, out)
	}
}

func TestReadOnlyLocalAndS3Commands(t *testing.T) {
	bin, root := repositoryTestBinary(t), repositoryTestFixture(t)
	for _, kind := range []string{"local", "s3"} {
		t.Run(kind, func(t *testing.T) {
			location := root
			prefix := []string{"--read-only"}
			env := append(os.Environ(), "HOME="+t.TempDir(), "AWS_ACCESS_KEY_ID="+s3test.AccessKey, "AWS_SECRET_ACCESS_KEY="+s3test.SecretKey, "AWS_SESSION_TOKEN=")
			var server *s3test.Server
			if kind == "s3" {
				server = s3test.New(t)
				location = "s3://bucket/work"
				prefix = append(prefix, "--endpoint-url", server.URL)
				if err := filepath.WalkDir(root, func(name string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					rel, err := filepath.Rel(root, name)
					if err != nil {
						return err
					}
					data, err := os.ReadFile(name)
					if err != nil {
						return err
					}
					server.Put("work/"+filepath.ToSlash(rel), data)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			prefix = append(prefix, "-a", location)
			var before map[string][]byte
			if server != nil {
				before = server.Snapshot()
			}
			for _, args := range [][]string{{"ls"}, {"stats"}, {"verify"}, {"fsck"}, {"restore", "--latest", "-o", t.TempDir(), "file.txt"}, {"cli"}} {
				cmd := exec.Command(bin, append(append([]string{}, prefix...), args...)...)
				cmd.Env, cmd.Stdin = env, strings.NewReader("rm -i file.txt\ncat file.txt\nexit\n")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
				if args[0] == "cli" && (!strings.Contains(string(out), "read-only") || !strings.Contains(string(out), "hello from repository") || strings.Contains(string(out), "[y/N]")) {
					t.Fatal(string(out))
				}
			}
			if server != nil {
				if !reflect.DeepEqual(before, server.Snapshot()) {
					t.Fatal("read-only S3 objects changed")
				}
				for _, request := range server.Requests() {
					if request.Method != "GET" && request.Method != "HEAD" {
						t.Fatalf("write request: %+v", request)
					}
				}
			}
		})
	}
}
