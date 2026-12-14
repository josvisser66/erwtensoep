package storage

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadOnlyBackend(t *testing.T) {
	for _, b := range []Backend{NewMemoryBackend(), NewLocalBackend(t.TempDir())} {
		if err := b.PutBlob("blocks/0123456789abcdef", []byte("data")); err != nil {
			t.Fatal(err)
		}
		ro := AsReadOnly(b)
		if !IsReadOnly(ro) || AsReadOnly(ro) != ro || IsReadOnly(b) {
			t.Fatal("wrong read-only capability")
		}
		for _, err := range []error{ro.PutBlob("new", nil), ro.DeleteBlob("blocks/0123456789abcdef"), ro.(ArchiveInspector).RemoveInvalidArchivePath("blocks/invalid")} {
			if !errors.Is(err, ErrReadOnly) {
				t.Fatal(err)
			}
		}
		if _, err := ro.(ArchiveInspector).PruneEmptyArchiveDirs(); !errors.Is(err, ErrReadOnly) {
			t.Fatal(err)
		}
		r, err := ro.GetBlob("blocks/0123456789abcdef")
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || string(data) != "data" {
			t.Fatalf("%q %v", data, err)
		}
		if n, err := BlobSize(ro, "blocks/0123456789abcdef"); err != nil || n != 4 {
			t.Fatalf("%d %v", n, err)
		}
		want, err := InspectArchive(b)
		if err != nil {
			t.Fatal(err)
		}
		got, err := InspectArchive(ro)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%+v %v", got, err)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "blocks", "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "blocks", "invalid"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	b := AsReadOnly(NewLocalBackend(root))
	got, err := InspectArchive(b)
	if err != nil || len(got.InvalidPaths) != 1 || len(got.EmptyDirs) != 1 {
		t.Fatalf("lost physical inspection: %+v %v", got, err)
	}
}
