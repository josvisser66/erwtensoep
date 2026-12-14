package main

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestCompareCommand(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "erwtensoep")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	archive := t.TempDir()
	file := filepath.Join(archive, "superblock.json")
	if err := os.WriteFile(file, []byte("AAAA"), 0600); err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	w := tar.NewWriter(&buffer)
	if err := w.WriteHeader(&tar.Header{Name: "old-name/superblock.json", Size: 4, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("AAAA")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "repository.tar")
	if err := os.WriteFile(filename, buffer.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	// Isolate the command from any user configuration.
	configDir := t.TempDir()
	env := append(os.Environ(), "HOME="+configDir)
	run := func(wantError bool, args ...string) (string, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader("yes\n")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if (err != nil) != wantError {
			t.Fatalf("%v: %v\nstdout=%s\nstderr=%s", args, err, stdout.String(), stderr.String())
		}
		return stdout.String(), stderr.String()
	}
	for _, args := range [][]string{
		{"compare", archive, filename},
		{"compare", filename, archive},
		{"compare", filename, filename},
		{"compare", archive, archive},
		{"compare", filename, archive, "--storage-backend=tar"},
		{"compare", archive, filename, "--right-backend=tar"},
		{"compare", filename, filename, "--tar-prefix=wrong", "--left-tar-prefix=old-name", "--right-tar-prefix=old-name"},
		{"-a", archive, "compare", filename},
		{"compare", "-a", archive, filename, "--tar-prefix", "old-name"},
	} {
		out, progress := run(false, args...)
		if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "SHA-256") || progress != "" {
			t.Fatalf("out=%s stderr=%s", out, progress)
		}
	}
	out, progress := run(false, "compare", "-v", archive, filename)
	if !strings.Contains(progress, "Checking right:") || !strings.Contains(progress, "Checking left:") {
		t.Fatalf("out=%s progress=%s", out, progress)
	}
	_, removed := run(true, "tarverify", archive, filename)
	if !strings.Contains(removed, "unknown command") {
		t.Fatalf("removed command remains registered: %s", removed)
	}
	if err := os.WriteFile(file, []byte("BBBB"), 0600); err != nil {
		t.Fatal(err)
	}
	out, _ = run(true, "compare", archive, filename)
	if !strings.Contains(out, "[different]") || !strings.Contains(out, "different: 1") {
		t.Fatal(out)
	}
	out, _ = run(false, "compare", "--shallow", archive, filename)
	if !strings.Contains(out, "file contents not checked") {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(archive, "extra"), []byte("extra"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	out, _ = run(true, "compare", archive, filename)
	if !strings.Contains(out, "[left only] \"extra\"") || !strings.Contains(out, "[right only] \"superblock.json\"") {
		t.Fatal(out)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	run(true, "compare", missing, filename)
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("compare created the missing archive")
	}
	run(true, "compare")
	run(true, "compare", archive, filename, "extra")
	run(true, "-a", archive, "compare", archive, filename)
	run(true, "compare", "s3://bucket/prefix", filename)
	run(true, "--storage-backend=memory", "compare", archive, filename)
	run(true, "compare", archive, filename, "--right-backend=memory")
	run(true, "compare", filename, archive, "--right-backend=tar")
	// A per-command configuration selects the archive and shallow mode, and an
	// explicit flag can still request a full comparison.
	config := "{\"compare\":{\"archive-dir\":" + "\"" + archive + "\",\"shallow\":true}}"
	if err := os.WriteFile(filepath.Join(configDir, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(archive, "extra")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("BBBB"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "compare", filename)
	run(true, "compare", "--shallow=false", filename)
	if got, err := os.ReadFile(file); err != nil || string(got) != "BBBB" {
		t.Fatalf("compare changed archive contents: %q, %v", got, err)
	}
}

func TestCompareCommandIndependentS3Settings(t *testing.T) {
	bin := repositoryTestBinary(t)
	first, second := s3test.New(t), s3test.New(t)
	first.Put("left/superblock.json", []byte("index"))
	second.Put("right/superblock.json", []byte("index"))
	beforeFirst, beforeSecond := first.Snapshot(), second.Snapshot()
	cmd := exec.Command(bin, "compare", "s3://bucket/left", "s3://bucket/right", "--endpoint-url", first.URL, "--region=left-region", "--right-endpoint-url", second.URL, "--right-region=right-region", "--read-only")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "AWS_ACCESS_KEY_ID="+s3test.AccessKey, "AWS_SECRET_ACCESS_KEY="+s3test.SecretKey, "AWS_SESSION_TOKEN=")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "matched: 1") {
		t.Fatalf("%v\n%s", err, out)
	}
	if !reflect.DeepEqual(beforeFirst, first.Snapshot()) || !reflect.DeepEqual(beforeSecond, second.Snapshot()) {
		t.Fatal("compare modified S3 archives")
	}
	for i, server := range []*s3test.Server{first, second} {
		region := []string{"left-region", "right-region"}[i]
		for _, request := range server.Requests() {
			if request.Method != "GET" || !strings.Contains(request.Authorization, "/"+region+"/s3/") {
				t.Fatalf("wrong read request: %+v", request)
			}
		}
	}
}
