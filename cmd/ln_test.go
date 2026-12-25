package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLnCommand(t *testing.T) {
	l := startLifecycle(t)
	for _, format := range []string{"0", "1"} {
		t.Run(format, func(t *testing.T) {
			l := lifecycle{t, l.home, l.bin}
			repo, src, out := t.TempDir(), t.TempDir(), t.TempDir()
			l.run(repo, 0, "init", "--archive-version", format)
			// All versions have identical metadata. Reverting to the first
			// payload makes it current despite its lower revision.
			for _, contents := range []string{"AAA", "BBB", "AAA"} {
				l.write(filepath.Join(src, "note"), contents)
				l.run(repo, 0, "merge", src)
			}
			history := strings.Split(strings.TrimSpace(l.run(repo, 0, "history", "note")), "\n")
			if len(history) != 2 || !strings.Contains(history[1], "saved") {
				t.Fatalf("unexpected history: %q", history)
			}
			previousID := strings.Fields(history[1])[0]
			batch := filepath.Join(l.home, "links.json")
			l.write(batch, `[
				["note","saved/batch * latest"],
				{"source":"note","destination":"saved/batch older","version":"2"},
				{"source":"note","destination":"saved/batch by id","version":"`+previousID+`"}
			]`)
			l.run(repo, 0, "ln", "--batch", "links.json")
			l.run(repo, 0, "ln", "note", "saved/current")
			l.run(repo, 0, "ln", "--version", previousID, "note", "saved/by-id")
			l.run(repo, 0, "ln", "-v", "2", "note", "saved/previous")
			l.write(filepath.Join(src, "note"), "CCC")
			l.run(repo, 0, "merge", src)
			l.run(repo, 0, "restore", "--latest", "-o", out, "*", "saved/")
			for path, want := range map[string]string{
				"note": "CCC", "saved/current": "AAA", "saved/by-id": "BBB", "saved/previous": "BBB",
				"saved/batch * latest": "AAA", "saved/batch older": "BBB", "saved/batch by id": "BBB",
			} {
				if got := l.read(filepath.Join(out, path)); got != want {
					t.Fatalf("%s: got %q, want %q", path, got, want)
				}
			}
			l.run(repo, 0, "verify")
			index := filepath.Join(repo, "superblock.json.gz")
			before := l.read(index)
			for _, selector := range []string{"", "-1", "0", "4", "bad", "0000000000000001"} {
				l.contains(l.run(repo, 1, "ln", "--version="+selector, "note", "invalid"), "version")
			}
			l.run(repo, 1, "ln", "note")
			l.run(repo, 1, "ln", "note", "saved/current")
			l.run(repo, 1, "ln", "--batch", "missing.json")
			l.run(repo, 1, "ln", "--batch", batch, "note", "unused")
			l.run(repo, 1, "ln", "--batch=", "note", "unused")
			l.run(repo, 1, "ln", "--batch", batch, "--batch", batch)
			for _, last := range []string{
				`["missing","later"]`, `["note","saved/current"]`, `["note","first"]`,
				`{"source":"note","destination":"later","version":"9"}`, `["note","../bad"]`,
			} {
				l.write(batch, `[["note","first"],`+last+`]`)
				l.run(repo, 1, "ln", "--batch", batch)
			}
			l.contains(l.run(repo, 1, "--read-only", "ln", "--batch", batch), "requires write access")
			l.contains(l.run(repo, 1, "--read-only", "ln", "note", "copy"), "requires write access")
			l.contains(l.run(repo, 1, "--snapshot", "past", "ln", "note", "copy"), "read-only snapshot")
			if l.read(index) != before {
				t.Fatal("invalid ln changed the index")
			}
		})
	}
	l.write(filepath.Join(l.home, ".erwtensoep.json"), `{"ln":{"read-only":true}}`)
	l.contains(l.run(t.TempDir(), 0, "config", "ln"), `"read-only": true`)
	l.contains(l.run(t.TempDir(), 1, "ln", "note", "copy"), "requires write access")
}

func TestDecodeLinkBatchRejectsInvalidJSON(t *testing.T) {
	for _, input := range []string{
		"", "null", "[]", "{}", "[null]", "[", "[[]]", `[["a"]]`, `[["a","b","c"]]`,
		`[["a","b"]`, `[["a","b"]] []`, `[["a","b"]]junk`, `[[null,"b"]]`,
		`[{"source":"a"}]`, `[{"destination":"b"}]`, `[{"source":"a","destination":4}]`,
		`[{"source":"a","destination":"b","version":null}]`,
		`[{"source":"a","destination":"b","version":""}]`,
		`[{"source":"a","destination":"b","verison":"2"}]`,
		`[{"source":"a","destination":"b","destination":"c"}]`,
	} {
		if _, err := decodeLinkBatch(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestShellLnBatch(t *testing.T) {
	sb, _, _ := interactiveTombstoneFixture(t)
	var out bytes.Buffer
	s := newArchiveShell(sb, strings.NewReader(""), &out, &out)
	shellOutput(t, s, &out, "cd link")
	batch := filepath.Join(t.TempDir(), "batch [1].json")
	data := `[{"source":"a","destination":"new/old"},{"source":"a","destination":"new/current","version":"latest"}]`
	if err := os.WriteFile(batch, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	gen := sb.Generation
	shellOutput(t, s, &out, `ln -v 2 --batch "`+batch+`"`)
	if got := shellOutput(t, s, &out, "cat /new/old /new/current"); got != "firstsecond" || sb.Generation != gen+1 {
		t.Fatalf("linked files %q, generation %d", got, sb.Generation)
	}
}

func TestShellLn(t *testing.T) {
	sb, _, _ := interactiveTombstoneFixture(t)
	var out bytes.Buffer
	s := newArchiveShell(sb, strings.NewReader(""), &out, &out)
	shellOutput(t, s, &out, "cd link")
	shellOutput(t, s, &out, `ln child "../new/current note"`)
	shellOutput(t, s, &out, "ln --version 2 /a /new/old")
	if got := shellOutput(t, s, &out, `cat "../new/current note" /new/old`); got != "sharedfirst" {
		t.Fatalf("linked contents: %q", got)
	}
	shellOutput(t, s, &out, "cd /")
	shellOutput(t, s, &out, "ln -- ab -v2")
	shellOutput(t, s, &out, "ln -v* /new/dash")
	if got := shellOutput(t, s, &out, "cat /new/dash"); got != "shared" {
		t.Fatalf("glob match interpreted as a flag: %q", got)
	}
	for _, line := range []string{"ln ab", "ln /a/ /new/dir", "ln /link /new/link", "ln ab /new/", "ln ab /new/old"} {
		if err := s.execute(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
	if got := shellOutput(t, s, &out, "help ln"); !strings.Contains(got, "--version") {
		t.Fatal(got)
	}
}
