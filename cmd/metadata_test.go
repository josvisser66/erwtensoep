package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCommandsRejectDamagedIndexBeforeWriting(t *testing.T) {
	bin, root := repositoryTestBinary(t), repositoryTestFixture(t)
	home, source := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "new"), []byte("new content"), 0600); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "superblock.json.gz")
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	snapshot := func() map[string]string {
		t.Helper()
		files := make(map[string]string)
		if err := filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			b, err := os.ReadFile(name)
			files[name] = string(b)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	for _, tc := range []struct{ old, new, want string }{
		{`"version":0`, `"version":1`, "unsupported archive version 1"},
		{`"owner":`, `"owner":false,"ignored":`, "owner"},
	} {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(bytes.ReplaceAll(plain, []byte(tc.old), []byte(tc.new))); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(index, buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		before := snapshot()
		commands := [][]string{{"ls"}, {"cli"}, {"stats"}, {"merge", source}, {"rm", "file.txt"}}
		if strings.Contains(tc.want, "version") {
			commands = append(commands, []string{"fsck", "-y"})
		}
		for _, args := range commands {
			cmd := exec.Command(bin, append([]string{"-a", root}, args...)...)
			cmd.Env = append(os.Environ(), "HOME="+home)
			cmd.Stdin = strings.NewReader("yes\n")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) || bytes.Contains(out, []byte("panic:")) {
				t.Fatalf("%v: expected %q, got %v\n%s", args, tc.want, err, out)
			}
			if args[0] == "merge" && !strings.Contains(reportedMergeLog(t, string(out)), tc.want) {
				t.Fatalf("merge log did not identify %q", tc.want)
			}
			if !reflect.DeepEqual(before, snapshot()) {
				t.Fatalf("%v changed the damaged archive", args)
			}
		}
	}
}
