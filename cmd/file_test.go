package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/media"
)

// ID3v2.3 header and a title frame with room for four Latin-1 bytes.
const testMP3TitleHeader = "ID3\x03\x00\x00\x00\x00\x00\x0fTIT2\x00\x00\x00\x05\x00\x00\x00"

func TestFileCommand(t *testing.T) {
	l := startLifecycle(t)
	src := t.TempDir()
	// A complete ID3v2.3 title followed by more than one archive block.
	const name = "track [1].MP3"
	if err := os.Symlink(name, filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	l.write(filepath.Join(src, "empty"), "")
	for _, format := range []string{"0", "1"} {
		repo := t.TempDir()
		l.run(repo, 0, "init", "--archive-version", format)
		l.write(filepath.Join(src, name), testMP3TitleHeader+"Past"+strings.Repeat("x", fs.BlockSize))
		l.run(repo, 0, "merge", src)
		if format == "1" {
			l.run(repo, 0, "snapshot", "create", "before")
		}
		l.write(filepath.Join(src, name), testMP3TitleHeader+"Live"+strings.Repeat("y", fs.BlockSize))
		l.run(repo, 0, "merge", src)
		root := filepath.Join(repo, "superblock.json.gz")
		before := l.read(root)
		// Exercise the default progress mode. Stdout must contain JSON only.
		cmd := exec.Command(l.bin, "-a", repo, "file", "--json", name)
		cmd.Dir, cmd.Env = l.home, []string{"HOME=" + l.home}
		out, err := cmd.Output()
		var got media.Info
		if err != nil || json.Unmarshal(out, &got) != nil || got.Path != name ||
			got.Metadata["title"] != "Live" || !got.Partial || got.BytesRead != fs.BlockSize ||
			got.Size != int64(len(testMP3TitleHeader)+4+fs.BlockSize) || got.MIMEType != "audio/mpeg" {
			t.Fatalf("v%s file: %s, %v", format, out, err)
		}
		text := l.run(repo, 0, "--read-only", "file", name)
		l.contains(text, "Title: Live")
		l.contains(text, "first 1048576 bytes only")
		l.contains(l.run(repo, 0, "file", "empty"), "Format: empty")
		l.contains(l.run(repo, 1, "file", "link"), "not a regular file")
		l.run(repo, 1, "file", "missing")
		l.run(repo, 1, "file", "../outside")
		l.run(repo, 1, "file", name, "empty")
		if format == "1" {
			l.contains(l.run(repo, 0, "--snapshot", "before", "file", name), "Title: Past")
		}
		if l.read(root) != before {
			t.Fatal("file changed the archive")
		}
	}
}

func TestShellFile(t *testing.T) {
	s, out := testArchiveShell(t)
	shellOutput(t, s, out, "cd link")
	result := shellOutput(t, s, out, "file --json note.txt")
	var info media.Info
	if err := json.Unmarshal([]byte(result), &info); err != nil || info.Path != "dir/note.txt" ||
		info.MIMEType != "text/plain" || info.Partial || info.BytesRead != len(noteContents) {
		t.Fatal(result, err)
	}
	for _, line := range []string{"file", "file /dir/", "file /file-link", "file missing"} {
		if err := s.execute(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
	if text := shellOutput(t, s, out, "help file"); !strings.Contains(text, "--json") {
		t.Fatal(text)
	}
}

func TestFileTextEscapesControls(t *testing.T) {
	var b bytes.Buffer
	info := media.Info{Path: "a\nb", Metadata: map[string]any{"title": "a\x1b[2J", "artist": "Zoë"}}
	if err := writeFileInfo(&b, info); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(b.String(), "\x1b") || strings.Contains(b.String(), "a\nb") ||
		!strings.Contains(b.String(), "Artist: Zoë") {
		t.Fatal(b.String())
	}
}
