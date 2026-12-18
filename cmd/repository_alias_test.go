package main

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamedRepositoryCommands(t *testing.T) {
	bin, root := repositoryTestBinary(t), repositoryTestFixture(t)
	home, work := t.TempDir(), t.TempDir()
	tarFile := packRepositoryTestFixture(t, root, "snapshot/", false)
	localURL := (&url.URL{Scheme: "file", Path: root}).String()
	tarURL := (&url.URL{Scheme: "tar", Path: tarFile}).String()
	run := func(wantError bool, input string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Stdin = work, strings.NewReader(input)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantError {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	// Even without a configuration file, a typo must never create a directory.
	if out := run(true, "yes\n", "-a", "@missing", "ls"); !strings.Contains(out, "unknown repository") || strings.Contains(out, "[y/N]") {
		t.Fatal(out)
	}
	cfg, err := json.Marshal(map[string]any{
		"archive-dir": "@local",
		"cli":         map[string]string{"archive-dir": "@protected"},
		"repositories": map[string]any{
			"local":     map[string]string{"url": localURL},
			"protected": map[string]any{"url": root, "read-only": true},
			"snapshot":  map[string]string{"url": tarURL},
			"temp":      map[string]string{"url": "memory://"},
			"new":       map[string]string{"url": "./@literal"},
			"empty":     map[string]string{},
			"nested":    map[string]string{"url": "@local"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	if out := run(false, "", "ls"); !strings.Contains(out, "file.txt") {
		t.Fatal(out)
	}
	if out := run(false, "", "--archive-dir=@snapshot", "ls"); !strings.Contains(out, "file.txt") || !strings.Contains(out, "Indexing tar") {
		t.Fatal(out)
	}
	for _, args := range [][]string{
		{"compare", "@local", "@snapshot"},
		{"compare", "@snapshot"},
		{"-a", "@snapshot", "compare", "@protected"},
		{"compare", tarFile, "@local"},
	} {
		if out := run(false, "", args...); !strings.Contains(out, "Archives match") {
			t.Fatal(out)
		}
	}
	if out := run(false, "rm file.txt\ncat file.txt\nexit\n", "cli"); !strings.Contains(out, "read-only") || !strings.Contains(out, "hello from repository") {
		t.Fatal(out)
	}
	for _, args := range [][]string{
		{"-a", "@protected", "merge", "missing"},
		{"-a", "@protected", "rm", "file.txt"},
		{"-a", "@protected", "fsck", "-y"},
		{"-a", "@local", "--read-only", "rebuild"},
		{"-a", "@snapshot", "--read-only=false", "rebuild"},
	} {
		if out := run(true, "yes\n", args...); !strings.Contains(out, "read-only") || strings.Contains(out, "Indexing tar") {
			t.Fatal(out)
		}
	}
	run(false, "", "-a", "@protected", "--read-only=false", "rebuild")
	run(false, "", "-a", "@temp", "ls")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-a", "@", "ls"}, "missing repository name"},
		{[]string{"-a", "@empty", "ls"}, "nonempty url"},
		{[]string{"-a", "@nested", "ls"}, "nested"},
		{[]string{"compare", "@LOCAL", "@snapshot"}, "left archive: unknown repository"},
		{[]string{"compare", "@missing"}, "right archive: unknown repository"},
		{[]string{"compare", "@temp", "@local"}, "memory repositories"},
	} {
		if out := run(true, "yes\n", tc.args...); !strings.Contains(out, tc.want) || strings.Contains(out, "[y/N]") {
			t.Fatalf("%v: %s", tc.args, out)
		}
	}

	// Only repository positions expand aliases. Sources, entries and restore
	// destinations beginning with @ retain their literal names.
	if err := os.Mkdir(filepath.Join(work, "@source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "@source", "@local"), []byte("literal"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "yes\n", "-a", "@new", "merge", "@source")
	run(false, "", "-a", "./@literal", "restore", "-o", "@output", "@local")
	if data, err := os.ReadFile(filepath.Join(work, "@output", "@local")); err != nil || string(data) != "literal" {
		t.Fatalf("literal restore: %q, %v", data, err)
	}
}
