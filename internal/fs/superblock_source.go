package fs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

// Read-only repositories may contain the older plain JSON index. Never fall
// back after corruption or permission errors in the preferred compressed index.
func openStoredSuperblock(b storage.Backend) (io.ReadCloser, string, error) {
	const key = "superblock.json.gz"
	r, err := b.GetBlob(key)
	if !errors.Is(err, os.ErrNotExist) {
		return r, key, err
	}
	if !storage.IsReadOnly(b) {
		// A missing modern index must not let writers or fsck shadow a legacy one.
		if _, legacyErr := storage.BlobSize(b, "superblock.json"); legacyErr == nil {
			return nil, key, errors.New("repository has a legacy read-only superblock; open it with --read-only")
		} else if !errors.Is(legacyErr, os.ErrNotExist) {
			return nil, key, legacyErr
		}
		return nil, key, err
	}
	legacy, legacyErr := b.GetBlob("superblock.json")
	if errors.Is(legacyErr, os.ErrNotExist) {
		return nil, key, err
	}
	return legacy, "superblock.json", legacyErr
}

// Only fsck and the destination of merge_repo need the original for a backup.
// A storage read/close failure must never become a repairable format problem.
func readStoredIndex(reader io.ReadCloser, key string, keepOriginal bool) (*archiveformat.Index, []byte, error) {
	var original bytes.Buffer
	source := &checkedReader{Reader: reader}
	var input io.Reader = source
	if keepOriginal {
		input = io.TeeReader(source, &original)
	}
	idx, err := archiveformat.DecodeIndex(input, key == "superblock.json.gz")
	if keepOriginal && err == nil {
		// A broken stream can stop the decoder before the end of the object.
		_, err = io.Copy(io.Discard, input)
	}
	if err := errors.Join(err, source.readErr, reader.Close()); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", key, err)
	}
	return idx, original.Bytes(), nil
}

// loadSuperblock is the strict path shared by ordinary commands and both
// sides of a repository merge. Only writable repositories can start empty.
func loadSuperblock(options *Options, keepOriginal bool) (*Superblock, []byte, error) {
	sb := newSuperblock(options)
	reader, key, err := openStoredSuperblock(sb.storage)
	if errors.Is(err, os.ErrNotExist) {
		if sb.ReadOnly() {
			return nil, nil, fmt.Errorf("read-only repository has no superblock; use fsck -n to inspect stored objects: %w", err)
		}
		return sb, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	idx, original, err := readStoredIndex(reader, key, keepOriginal)
	if err != nil {
		return nil, nil, err
	}
	if len(idx.Problems) != 0 {
		p := idx.Problems[0]
		return nil, nil, fmt.Errorf("%s: %s", path.Join(key, p.Field), p.Detail)
	}
	if err := sb.loadRecords(idx); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", key, err)
	}
	sb.readFromDisk = true
	return sb, original, nil
}
