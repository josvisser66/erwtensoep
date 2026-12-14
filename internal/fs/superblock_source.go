package fs

import (
	"errors"
	"io"
	"os"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Read-only repositories may contain the older plain JSON index. Never fall
// back after corruption or permission errors in the preferred compressed index.
func openStoredSuperblock(b storage.Backend) (io.ReadCloser, string, error) {
	const key = "superblock.json.gz"
	r, err := b.GetBlob(key)
	if !errors.Is(err, os.ErrNotExist) || !storage.IsReadOnly(b) {
		return r, key, err
	}
	legacy, legacyErr := b.GetBlob("superblock.json")
	if errors.Is(legacyErr, os.ErrNotExist) {
		return nil, key, err
	}
	return legacy, "superblock.json", legacyErr
}
