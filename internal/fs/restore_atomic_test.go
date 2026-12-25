package fs

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreFailurePreservesDestination(t *testing.T) {
	for _, damage := range []string{"missing", "wrong-content", "wrong-size", "wrong-order"} {
		t.Run(damage, func(t *testing.T) {
			sb, opts := newTarArchive(t)
			payload := strings.Repeat("a", BlockSize) + "tail"
			if _, _, err := sb.Merge(writeTestTar(t, ".tar", []tarTestEntry{tarFile("report", payload)})); err != nil {
				t.Fatal(err)
			}
			id := sb.Blobs[getSingleRegularFile(t, sb, "report").BlobID].Blocks[1]
			var err error
			switch damage {
			case "missing":
				err = opts.Storage.DeleteBlob(blobKey("blocks", id))
			case "wrong-content":
				// Valid compressed data with an incorrect content ID.
				err = sb.dataWrite("blocks", id, []byte("oops"))
			case "wrong-size":
				sb.Blocks[id].Size++
			case "wrong-order":
				blocks := sb.Blobs[getSingleRegularFile(t, sb, "report").BlobID].Blocks
				blocks[0], blocks[1] = blocks[1], blocks[0]
			}
			if err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			file := filepath.Join(out, "report")
			if err := os.WriteFile(file, []byte("local copy"), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := sb.Restore([]string{"report"}, out); err == nil || n != 0 {
				t.Fatalf("restore damaged file: %d, %v", n, err)
			}
			after, err := os.Stat(file)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("restore replaced original: %v", err)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != "local copy" {
				t.Fatalf("lost original contents: %q, %v", data, err)
			}
			if files, err := os.ReadDir(out); err != nil || len(files) != 1 {
				t.Fatalf("temporary files left behind: %v, %v", files, err)
			}
			empty := t.TempDir()
			if _, err := sb.Restore([]string{"report"}, empty); err == nil {
				t.Fatal("unexpected success")
			}
			if files, err := os.ReadDir(empty); err != nil || len(files) != 0 {
				t.Fatalf("partial file left behind: %v, %v", files, err)
			}
		})
	}
}

func TestRestoreVersionsFrom(t *testing.T) {
	sb, opts := newTarArchive(t)
	opts.Overwrite = "replace"
	if _, _, err := sb.Merge(writeTestTar(t, ".tar", []tarTestEntry{
		tarFile("src/sub/file", "nested"), tarFile("src2/other", "other"),
	})); err != nil {
		t.Fatal(err)
	}
	selected := sb.LatestVersions([]string{"src/sub/file"})
	for _, base := range []string{"sr", "src2", "..", "/src", "src/.", "src/sub/file"} {
		out := filepath.Join(t.TempDir(), "absent")
		if n, err := sb.RestoreVersionsFrom(selected, base, out, "skip"); n != 0 || err == nil {
			t.Fatalf("accepted base %q: %d, %v", base, n, err)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("created output for invalid base %q: %v", base, err)
		}
	}
	out, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(out, "sub")); err != nil {
		t.Fatal(err)
	}
	if n, err := sb.RestoreVersionsFrom(selected, "src", out, "skip"); n != 0 || err == nil {
		t.Fatalf("followed a parent symlink: %d, %v", n, err)
	}
	if paths, err := os.ReadDir(outside); err != nil || len(paths) != 0 {
		t.Fatalf("wrote outside destination: %v, %v", paths, err)
	}
	if n, err := sb.RestoreVersionsFrom(selected, "src/sub", out, "skip"); n != 1 || err != nil {
		t.Fatalf("restore relative to src/sub: %d, %v", n, err)
	}
	assertRestoredText(t, out, "file", "nested")
	if n, err := sb.RestoreVersionsFrom(selected, "src/sub", out, "skip"); n != 0 || err != nil {
		t.Fatalf("skip existing file: %d, %v", n, err)
	}
	if n, err := sb.RestoreVersions(selected, out); n != 1 || err != nil {
		t.Fatalf("restore original path: %d, %v", n, err)
	}
	assertRestoredText(t, out, "src/sub/file", "nested")
	if opts.Overwrite != "replace" {
		t.Fatal("changed the configured overwrite policy")
	}
}

func TestRestoreOverwriteAndContainment(t *testing.T) {
	sb, opts := newTarArchive(t)
	if _, _, err := sb.Merge(writeTestTar(t, ".tar", []tarTestEntry{
		tarFile("file", "saved"), tarLink("link", "file", tar.TypeSymlink), tarFile("sub/file", "nested"),
	})); err != nil {
		t.Fatal(err)
	}
	out, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(out, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Restore([]string{"sub/"}, out); err == nil {
		t.Fatal("followed an existing parent symlink")
	}
	if paths, err := os.ReadDir(outside); err != nil || len(paths) != 0 {
		t.Fatalf("wrote outside output: %v, %v", paths, err)
	}
	if err := validateRestorePaths([]string{"../file"}); err == nil {
		t.Fatal("accepted parent traversal")
	}
	for _, name := range []string{"file", "link"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		child := filepath.Join(dir, "keep")
		if err := os.WriteFile(child, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		opts.Overwrite = "replace"
		if _, err := sb.Restore([]string{name}, filepath.Dir(dir)); err == nil {
			t.Fatalf("replaced a directory with %s", name)
		}
		if data, err := os.ReadFile(child); err != nil || string(data) != "keep" {
			t.Fatal("directory contents lost")
		}
		dest := filepath.Join(out, name)
		if err := os.Symlink(child, dest); err != nil {
			t.Fatal(err)
		}
		opts.Overwrite = "skip"
		if n, err := sb.Restore([]string{name}, out); err != nil || n != 0 {
			t.Fatalf("skip %s: %d, %v", name, n, err)
		}
		opts.Overwrite = "error"
		if n, err := sb.Restore([]string{name}, out); n != 0 || !errors.Is(err, os.ErrExist) {
			t.Fatalf("error policy %s: %d, %v", name, n, err)
		}
		if target, err := os.Readlink(dest); err != nil || target != child {
			t.Fatalf("changed skipped link %q: %v", target, err)
		}
		opts.Overwrite = "replace"
		if n, err := sb.Restore([]string{name}, out); err != nil || n != 1 {
			t.Fatalf("replace %s: %d, %v", name, n, err)
		}
		if data, err := os.ReadFile(child); err != nil || string(data) != "keep" {
			t.Fatal("followed a destination symlink")
		}
		if data, err := os.ReadFile(dest); err != nil || string(data) != "saved" {
			t.Fatalf("new contents %q: %v", data, err)
		}
		if n, err := sb.Restore([]string{name}, t.TempDir()); err != nil || n != 1 {
			t.Fatalf("publish %s: %d, %v", name, n, err)
		}
	}
	for _, policy := range []string{"skip", "error"} {
		opts.Overwrite = policy
		empty := t.TempDir()
		if n, err := sb.Restore([]string{"file", "link"}, empty); err != nil || n != 2 {
			t.Fatalf("%s on absent paths: %d, %v", policy, n, err)
		}
		if target, err := os.Readlink(filepath.Join(empty, "link")); err != nil || target != "file" {
			t.Fatalf("non-replacing link: %q, %v", target, err)
		}
	}
}
