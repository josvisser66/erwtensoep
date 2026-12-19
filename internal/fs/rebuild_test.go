package fs

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestRebuildSuperblock(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	archiveDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(srcDir, "alpha.txt"), []byte("alpha"), 0600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "beta.txt"), []byte("beta"), 0600); err != nil {
		t.Fatalf("write: %v", err)
	}

	backend := storage.NewMemoryBackend()
	options := Options{
		ArchiveDir:               archiveDir,
		MinSize:                  0,
		MaxSize:                  math.MaxInt64,
		SuperblockWriteThreshold: math.MaxInt64,
		Storage:                  backend,
	}

	sb, err := GetSuperblock(&options)
	if err != nil {
		t.Fatalf("GetSuperblock: %v", err)
	}
	if _, _, err := sb.Merge(srcDir); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if err := sb.Write(); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Rebuild without a working active index, then open the candidate itself.
	if err := backend.DeleteBlob("superblock.json.gz"); err != nil {
		t.Fatal(err)
	}
	rebuildOptions := Options{
		ArchiveDir: archiveDir,
		Storage:    backend,
	}
	if err := RebuildSuperblock(&rebuildOptions); err != nil {
		t.Fatalf("RebuildSuperblock: %v", err)
	}
	if _, err := readRawObject(backend, "superblock.json.gz"); !os.IsNotExist(err) {
		t.Fatalf("rebuild touched the active index: %v", err)
	}
	candidate, err := readRawObject(backend, "rebuilt_superblock.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.PutBlob("superblock.json.gz", candidate); err != nil {
		t.Fatal(err)
	}

	sb2, err := GetSuperblock(&rebuildOptions)
	if err != nil {
		t.Fatalf("GetSuperblock after rebuild: %v", err)
	}

	if len(sb2.Entries) != len(sb.Entries) {
		t.Fatalf("entries mismatch: %d vs %d", len(sb2.Entries), len(sb.Entries))
	}
	if len(sb2.Blobs) != len(sb.Blobs) {
		t.Fatalf("blobs mismatch: %d vs %d", len(sb2.Blobs), len(sb.Blobs))
	}
	if len(sb2.Blocks) != len(sb.Blocks) {
		t.Fatalf("blocks mismatch: %d vs %d", len(sb2.Blocks), len(sb.Blocks))
	}
}
