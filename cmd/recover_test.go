package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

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
