package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerFlagsAndPrecedence(t *testing.T) {
	bin, home := repositoryTestBinary(t), t.TempDir()
	dir, repo, copyDir := t.TempDir(), filepath.Join(home, "repo"), filepath.Join(home, "copy")
	if err := os.WriteFile(filepath.Join(dir, "input"), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(fails bool, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = home
		cmd.Stdin = strings.NewReader("yes\n")
		cmd.Env = []string{"HOME=" + home}
		out, err := cmd.CombinedOutput()
		if (err != nil) != fails || (fails && !strings.Contains(string(out), "workers must be between 1 and 64")) {
			t.Fatalf("%v: %v, %s", args, err, out)
		}
	}
	run(true, "-a", repo, "merge", "--workers=0", dir)
	run(true, "-a", repo, "merge_repo", "--workers=-1", dir)
	run(true, "-a", repo, "verify", "--workers=65")
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(`{"workers":0,"verify":{"workers":2}}`), 0600); err != nil {
		t.Fatal(err)
	}
	run(true, "-a", repo, "merge", dir)
	if _, err := os.Stat(repo); !os.IsNotExist(err) {
		t.Fatalf("invalid worker count touched the repository: %v", err)
	}
	run(false, "-a", repo, "merge", "--workers", "2", dir)
	run(false, "-a", repo, "verify")
	run(false, "-a", copyDir, "merge_repo", "--workers=2", repo)
	run(false, "-a", copyDir, "verify", "--workers", "64")
}
