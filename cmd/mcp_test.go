package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"josvisser.nl/erwtensoep/internal/fs"
)

// Exercise the actual stdio entry point including configuration, discovery,
// typed argument validation and the absence of CLI progress on stdout.
func TestArchiveMCP(t *testing.T) {
	bin, home, root, src := repositoryTestBinary(t), t.TempDir(), t.TempDir(), t.TempDir()
	opts := fs.Options{ArchiveDir: root, MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64}
	if err := fs.Initialize(opts, 1); err != nil {
		t.Fatal(err)
	}
	sb, err := fs.GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(src, "inbox"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inbox/a*.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"inbox/a*.txt": "example", "inbox/.hidden": "x", "utf8": strings.Repeat("x", 8191) + "€", "binary": "a\x00b",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := sb.Merge(src); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"mcp":{"archive-dir":"@work"},"repositories":{"work":{"url":%q},"protected":{"url":%q,"read-only":true}}}`, root, root)
	if err := os.WriteFile(filepath.Join(home, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := func(args ...string) *mcp.ClientSession {
		t.Helper()
		proc := exec.CommandContext(ctx, bin, append([]string{"mcp"}, args...)...)
		proc.Env = []string{"HOME=" + home}
		proc.Stderr = os.Stderr
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: proc}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	session := start()
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 10 {
		t.Fatalf("discovery: %v %v", tools, err)
	}
	type args = map[string]any
	call := func(name string, input args, wantErr string) args {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.IsError != (wantErr != "") || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, wantErr) {
			t.Fatalf("%s: expected error %q, got %+v", name, wantErr, result.Content[0])
		}
		if result.IsError {
			return nil
		}
		var out args
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if rows := call("list_archive", args{"limit": 2}, ""); rows["total"] != 4.0 || rows["next_offset"] != 2.0 {
		t.Fatal(rows)
	}
	if rows := call("list_archive", args{"directory": "inbox", "offset": 1}, ""); rows["entries"].([]any)[0].(args)["path"] != "inbox/a*.txt" {
		t.Fatal(rows)
	}
	call("list_archive", args{"directory": ".."}, "invalid archive directory")
	call("list_archive", args{"limit": 201}, "limit")
	call("list_archive", args{"archive": "relative"}, "absolute")
	call("list_archive", args{"archive": "@unknown"}, "unknown repository")
	call("read_text", args{"path": "link"}, "regular file")
	call("read_text", args{"path": "binary"}, "UTF-8")
	if out := call("read_text", args{"path": "utf8"}, ""); out["truncated"] != true || len(out["text"].(string)) != 8191 {
		t.Fatalf("invalid UTF-8 truncation")
	}
	call("create_snapshot", args{"archive": "@protected", "name": "bad"}, "read-only")
	missing := filepath.Join(home, "absent")
	call("create_snapshot", args{"archive": missing, "name": "bad"}, "no superblock")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("created missing repository")
	}
	moves := []args{{"source": "inbox", "destination": "2026/team", "directory": true}, {"source": "link", "destination": "2026/link"}}
	call("preview_moves", args{"archive": "@protected", "moves": moves}, "read-only")
	first := call("preview_moves", args{"moves": moves}, "")
	if first["applied"] != false || first["before_snapshot"] == "" || first["paths"] != 3.0 || call("list_snapshots", args{}, "")["total"] != 0.0 {
		t.Fatal(first)
	}
	manual := call("create_snapshot", args{"name": "initial"}, "")
	call("apply_moves", args{"preview_id": first["preview_id"]}, "index changed")
	next := call("preview_moves", args{"moves": moves, "before_snapshot": "original"}, "")
	apply := args{"preview_id": next["preview_id"]}
	if out := call("apply_moves", apply, ""); out["applied"] != true || out["before_snapshot"] != "original" {
		t.Fatal(out)
	}
	call("apply_moves", apply, "used preview")
	call("read_text", args{"path": "inbox/a*.txt"}, "regular file")
	for _, input := range []args{{"path": "2026/team/a*.txt"}, {"path": "inbox/a*.txt", "snapshot": "original"}} {
		if out := call("read_text", input, ""); out["text"] != "example" {
			t.Fatal(out)
		}
	}
	if out := call("diff_snapshot", args{"snapshot": "original", "limit": 1}, ""); out["total"] != 6.0 || out["next_offset"] != 1.0 {
		t.Fatal(out)
	}
	if out := call("diff_snapshot", args{"snapshot": "initial", "right": "original"}, ""); out["total"] != 0.0 {
		t.Fatal(out)
	}
	del := args{"name": "initial", "generation": manual["generation"], "confirm": false}
	call("delete_snapshot", del, "confirmation")
	del["confirm"], del["generation"] = true, 0
	call("delete_snapshot", del, "generation")
	del["generation"] = manual["generation"]
	call("delete_snapshot", del, "")
	if out := call("list_snapshots", args{}, ""); out["total"] != 1.0 || out["entries"].([]any)[0].(args)["name"] != "original" {
		t.Fatal(out)
	}

	source := "2026/team/a*.txt"
	rows := call("list_archive", args{"directory": "2026/team", "offset": 1}, "")
	version := rows["entries"].([]any)[0].(args)["latest_version_id"]
	if version == nil || version == "" {
		t.Fatal(rows)
	}
	link := args{"source": source, "destination": "Work/a*.txt", "version": version}
	call("link_file", args{"archive": "@protected", "source": source, "destination": "new"}, "read-only")
	call("link_file", args{"source": "2026/link", "destination": "new"}, "regular file")
	call("link_file", args{"source": source, "destination": "new", "version": "2"}, "out of range")
	if out := call("link_file", link, ""); out["path"] != link["destination"] || out["versions"] != 1.0 || out["latest_version_id"] == version {
		t.Fatal(out)
	}
	call("link_file", link, "conflicts")
	for _, path := range []string{source, "Work/a*.txt"} {
		if out := call("read_text", args{"path": path}, ""); out["text"] != "example" {
			t.Fatal(out)
		}
	}
	if out := call("list_snapshots", args{}, ""); out["total"] != 1.0 {
		t.Fatal(out)
	}
	batch := []args{
		{"source": source, "destination": "Sorted/one", "version": version},
		{"source": source, "destination": "Sorted/two"},
	}
	call("link_files", args{"links": []args{batch[0], link}}, "conflicts")
	call("list_archive", args{"directory": "Sorted"}, "does not exist")
	call("link_files", args{"links": []args{}}, "at least one link")
	call("link_files", args{"archive": "@protected", "links": batch}, "read-only")
	if out := call("link_files", args{"links": batch}, ""); out["links"] != 2.0 || out["generation"] == nil {
		t.Fatal(out)
	}
	if out := call("list_archive", args{"directory": "Sorted"}, ""); out["total"] != 2.0 {
		t.Fatal(out)
	}
	session = start("-a", "@work", "--read-only")
	defer session.Close()
	call("list_archive", args{"recursive": true, "snapshot": "original"}, "")
	call("list_archive", args{"archive": root}, "restricted")
	call("create_snapshot", args{"name": "bad"}, "read-only")
	call("link_file", link, "read-only")
	call("link_files", args{"links": batch}, "read-only")

	// Encrypted repositories use a pinned password file, never protocol input.
	password := filepath.Join(home, "password")
	if err := os.WriteFile(password, []byte("temporary test password\n"), 0600); err != nil {
		t.Fatal(err)
	}
	private := t.TempDir()
	merge := exec.CommandContext(ctx, bin, "-a", private, "--password-file", password, "merge", "--encrypt", src)
	merge.Env = []string{"HOME=" + home}
	if out, err := merge.CombinedOutput(); err != nil {
		t.Fatalf("encrypted fixture: %v\n%s", err, out)
	}
	session = start("-a", private, "--password-file", password)
	defer session.Close()
	preview := call("preview_moves", args{"moves": moves}, "")
	result := call("apply_moves", args{"preview_id": preview["preview_id"]}, "")
	if result["before_snapshot"] != preview["before_snapshot"] || !strings.HasPrefix(result["before_snapshot"].(string), "codex-before-g") {
		t.Fatal(result)
	}
	call("read_text", args{"path": "inbox/a*.txt", "snapshot": result["before_snapshot"]}, "")
	call("read_text", args{"path": "2026/team/a*.txt"}, "")
}

func TestArchiveMCPLegacy(t *testing.T) {
	ctx := context.Background()
	a := archiveTools{base: fs.Options{ArchiveDir: repositoryTestFixture(t), Mode: fs.OpenExisting}}
	if out, err := a.linkFile(ctx, linkFileInput{linkRequest: linkRequest{Source: "file.txt", Destination: "linked/file.txt"}}); err != nil || out.Kind != "file" || out.Versions != 1 {
		t.Fatalf("legacy link: %+v %v", out, err)
	}
	in := previewInput{Moves: []fs.PathMove{{Source: "file.txt", Destination: "new/name.txt"}}}
	in.BeforeSnapshot = "before"
	if _, err := a.previewMoves(ctx, in); err == nil || !strings.Contains(err.Error(), "version 1") {
		t.Fatalf("legacy snapshot: %v", err)
	}
	in.BeforeSnapshot = ""
	p, err := a.previewMoves(ctx, in)
	if err != nil || p.ArchiveVersion != 0 || p.BeforeSnapshot != "" {
		t.Fatalf("legacy preview: %+v %v", p, err)
	}
	if _, err := a.applyMoves(ctx, applyInput{PreviewID: p.PreviewID}); err != nil {
		t.Fatal(err)
	}
	if out, err := a.readText(ctx, textInput{Path: "new/name.txt"}); err != nil || out.Text != "hello from repository" {
		t.Fatalf("legacy text: %+v %v", out, err)
	}
	if out, err := a.readText(ctx, textInput{Path: "linked/file.txt"}); err != nil || out.Text != "hello from repository" {
		t.Fatalf("legacy linked text: %+v %v", out, err)
	}
}
