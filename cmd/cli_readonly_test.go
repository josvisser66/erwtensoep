package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func TestShellReadOnlyDispatch(t *testing.T) {
	root := repositoryTestFixture(t)
	before, err := os.ReadFile(filepath.Join(root, "superblock.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	sb, err := fs.GetSuperblock(&fs.Options{ArchiveDir: root, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var out, warnings bytes.Buffer
	s := newArchiveShell(sb, strings.NewReader("untouched\n"), &out, &warnings)
	for _, command := range []string{
		"ln file.txt copy", "ln --version 2 * copy", "ln -- --help copy",
		"rm file.txt", "rm -i file.txt", "rm --all-versions file.txt", "rm -rf *",
		"rm --force missing", "rm --invalid-option *", "rm -- --help",
		"rm --help=false file.txt", "rm --help --help=false file.txt",
		"tombstone add -y *", "tombstone /file.txt", "tombstone -- --help", "tombstone add --dry-run file.txt",
	} {
		out.Reset()
		err := s.execute(command)
		if !errors.Is(err, storage.ErrReadOnly) || !strings.Contains(err.Error(), "requires write access") {
			t.Fatalf("%s: %v", command, err)
		}
		if out.Len() != 0 {
			t.Fatalf("%s printed a prompt or output: %s", command, out.String())
		}
	}
	if answer, err := s.in.ReadString('\n'); err != nil || answer != "untouched\n" {
		t.Fatalf("blocked commands consumed input: %q, %v", answer, err)
	}
	for _, command := range []string{"help rm", "rm --help", "rm -r --help", "rm --help=false --help=true"} {
		if got := shellOutput(t, s, &out, command); !strings.Contains(got, "Usage: rm") {
			t.Fatalf("%s: %s", command, got)
		}
	}
	for _, command := range []string{"ls", "pwd", "cd /", "versions file.txt", "file --json file.txt", "cat --latest file.txt", "more --latest file.txt", "du --latest -s /", "help"} {
		shellOutput(t, s, &out, command)
	}
	for _, command := range []string{"help tombstone", "tombstone add --help"} {
		if got := shellOutput(t, s, &out, command); !strings.Contains(got, "Usage: tombstone") {
			t.Fatalf("%s: %s", command, got)
		}
	}
	shellOutput(t, s, &out, "tombstone list")
	if got := shellOutput(t, s, &out, "cat file.txt"); got != "hello from repository" {
		t.Fatal(got)
	}
	after, err := os.ReadFile(filepath.Join(root, "superblock.json.gz"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only shell changed repository index")
	}
	if err := s.execute("exit"); !errors.Is(err, errShellExit) {
		t.Fatal(err)
	}
}

func TestShellDispatchChecksRegisteredWriteRequirement(t *testing.T) {
	root := repositoryTestFixture(t)
	sb, err := fs.GetSuperblock(&fs.Options{ArchiveDir: root, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	const name = "test-write-command"
	shellCommandHandlers[name] = shellCommand{
		requiresWrite: true,
		run:           func(*archiveShell, []string) error { called = true; return nil },
	}
	t.Cleanup(func() { delete(shellCommandHandlers, name) })
	var out bytes.Buffer
	s := newArchiveShell(sb, strings.NewReader(""), &out, &out)
	if err := s.execute(name + " *"); !errors.Is(err, storage.ErrReadOnly) || called {
		t.Fatalf("write handler reached on read-only repository: called=%v err=%v", called, err)
	}
	writable, err := fs.GetSuperblock(&fs.Options{ArchiveDir: root})
	if err != nil {
		t.Fatal(err)
	}
	s = newArchiveShell(writable, strings.NewReader(""), &out, &out)
	if err := s.execute(name); err != nil || !called {
		t.Fatalf("writable dispatch: called=%v err=%v", called, err)
	}
}
