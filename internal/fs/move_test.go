package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestMovePathVersionsAndDirectory(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	t.Setenv("AWS_SESSION_TOKEN", "")
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			var store storage.Backend = storage.NewLocalBackend(t.TempDir())
			if backend == "s3" {
				s3, err := storage.NewS3Backend("s3://bucket/mc", s3test.New(t).URL, "test-region-1")
				if err != nil {
					t.Fatal(err)
				}
				store = s3
			}
			sb, opts := removalArchive(t, store)
			// A regular file and an inferred directory share a name.
			src := t.TempDir()
			if err := os.Mkdir(filepath.Join(src, "partial.txt"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../literal-other.txt", filepath.Join(src, "partial.txt/link")); err != nil {
				t.Fatal(err)
			}
			if _, _, err := sb.Merge(src); err != nil {
				t.Fatal(err)
			}
			before := getSingleRegularFile(t, sb, "literal-other.txt").BlobID
			for _, dest := range []string{"/absolute", "", ".", "../path", "partial.txt", "missing/file"} {
				if err := sb.MovePath("literal*.txt", dest, false); err == nil {
					t.Fatalf("accepted destination %q", dest)
				}
			}
			if err := sb.MovePath("partial.txt", "partial.txt/sub", true); err == nil {
				t.Fatal("moved directory into itself")
			}
			if err := sb.MovePath("literal*.txt", "partial.txt/moved?", false); err != nil {
				t.Fatal(err)
			}
			if err := sb.MovePath("partial.txt", "renamed", true); err != nil {
				t.Fatal(err)
			}
			sb, err := GetSuperblock(opts)
			if err != nil {
				t.Fatal(err)
			}
			if len(sb.Entries["renamed/moved?"]) != 2 || len(sb.Entries["partial.txt"]) != 1 || sb.Entries["partial.txt/link"] != nil || sb.Entries["literal*.txt"] != nil {
				t.Fatalf("unexpected moved paths: %v", sb.Entries)
			}
			for id, value := range sb.Entries["renamed/moved?"] {
				file := value.(*RegularFile)
				if file.Path != "renamed/moved?" || id != file.hash() || file.BlobID != before {
					t.Fatalf("moved entry: %+v (%s)", file, id)
				}
			}
			if len(sb.Entries["renamed/link"]) != 1 {
				t.Fatal("missing moved link")
			}
			for _, v := range sb.Entries["renamed/link"] {
				if v.(*Symlink).Target != "../literal-other.txt" {
					t.Fatal("link target changed")
				}
			}
			report, err := CheckArchive(opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) != 0 {
				t.Fatalf("fsck after move: %+v", report.Issues)
			}
			ro := *opts
			ro.ReadOnly = true
			readOnly, err := GetSuperblock(&ro)
			if err != nil {
				t.Fatal(err)
			}
			if err := readOnly.MovePath("renamed", "other", true); !errors.Is(err, storage.ErrReadOnly) {
				t.Fatalf("read-only move: %v", err)
			}
		})
	}
}

func TestMoveFailedSaveRollsBackDescriptors(t *testing.T) {
	b := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	sb, opts := removalArchive(t, b)
	generation := sb.Generation
	b.writeErr = errors.New("index write failed")
	err := sb.MovePath("literal*.txt", "renamed", false)
	if !errors.Is(err, b.writeErr) || sb.Generation != generation || sb.Entries["renamed"] != nil {
		t.Fatalf("failed move: %v", err)
	}
	report, err := CheckArchive(opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("fsck after rollback: %+v", report.Issues)
	}
	b.writeErr = nil
	if err := sb.MovePath("literal*.txt", "renamed", false); err != nil {
		t.Fatalf("retry: %v", err)
	}
}
