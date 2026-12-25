package fs

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// Start before the first backend request. The end event releases the terminal
// indicator even if opening, decoding or validating the index fails.
func (sb *Superblock) trackIndexLoad() func() {
	report := sb.options.Progress
	report.Emit(progress.Event{Operation: "index", Phase: "load_index", Section: "read", Total: -1})
	return func() {
		report.Emit(progress.Event{Operation: "index", Phase: "load_index", Section: "end"})
	}
}

// The backend may be a stream. Report bytes as they arrive without another
// request to determine object size, or a second pass through the decoder.
type indexReader struct {
	io.Reader
	report progress.Reporter
	bytes  uint64
}

func (r *indexReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	before := r.bytes
	r.bytes += uint64(n)
	if r.bytes>>20 != before>>20 {
		r.report.Emit(progress.Event{Operation: "index", Phase: "load_index", Section: "read", Bytes: r.bytes, Total: -1})
	}
	return n, err
}

// A version 0 root gives exact record counts. A version 1 manifest gives
// segment counts without reading the data twice. Its catalog is already loaded.
func (sb *Superblock) indexCounter(idx *archiveformat.Index) func() {
	e := progress.Event{Operation: "index", Phase: "load_index", Section: "records"}
	e.Total = int64(len(idx.Blocks) + len(idx.Blobs) + len(idx.Entries))
	stride := int64(4096)
	if idx.Version == archiveformat.SegmentedVersion {
		e.Section = "segments"
		e.Total = int64(len(idx.Segments))
		if _, ok := idx.Segments[snapshotSlot]; ok {
			e.Total--
		}
		stride = 1
	}
	report := sb.options.Progress
	report.Emit(e)
	return func() {
		e.Count++
		if e.Count%stride == 0 || e.Count == e.Total {
			report.Emit(e)
		}
	}
}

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
		if exists, legacyErr := storage.BlobExists(b, "superblock.json"); legacyErr != nil {
			return nil, key, legacyErr
		} else if exists {
			return nil, key, errors.New("repository has a legacy read-only superblock; open it with --read-only")
		}
		return nil, key, err
	}
	legacy, legacyErr := b.GetBlob("superblock.json")
	if errors.Is(legacyErr, os.ErrNotExist) {
		return nil, key, err
	}
	return legacy, "superblock.json", legacyErr
}

// Fingerprint the exact stored bytes, including malformed input that fsck
// can repair. A storage failure must never become a repairable format problem.
func (sb *Superblock) readStoredIndex(reader io.ReadCloser, key string) (*archiveformat.Index, error) {
	source := &checkedReader{Reader: storage.ContextReader{Context: sb.options.ctx(), Reader: reader}}
	h := sha256.New()
	input := io.TeeReader(source, h)
	if sb.options.Progress != nil {
		input = &indexReader{Reader: input, report: sb.options.Progress}
	}
	buffered := bufio.NewReader(input)
	if magic, _ := buffered.Peek(len(storage.CipherMagic)); string(magic) == storage.CipherMagic {
		return nil, errors.Join(fmt.Errorf("%w: open with the original erwtensoep.key header", storage.ErrEncrypted), reader.Close())
	}
	idx, err := archiveformat.DecodeIndex(buffered, key == "superblock.json.gz")
	if err == nil {
		// A broken stream can stop the decoder before the end of the object.
		_, err = io.Copy(io.Discard, input)
	}
	if err := errors.Join(err, source.readErr, reader.Close()); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	sb.indexID = hex.EncodeToString(h.Sum(nil))
	if len(idx.Problems) != 0 {
		if err := sb.requireNoCatalog(); err != nil {
			return nil, err
		}
	}
	if idx.Version == archiveformat.SegmentedVersion {
		if err := validateManifest(idx.Segments); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		sb.segments = idx.Segments
		sb.directories = idx.Directories
		if err := sb.loadCatalog(); err != nil {
			return nil, err
		}
	}
	sb.Version = idx.Version
	sb.tombstones = make(pathSet, len(idx.Tombstones))
	for _, name := range idx.Tombstones {
		sb.tombstones[name] = true
	}
	return idx, nil
}

// loadSuperblock is the strict path shared by ordinary commands and both
// sides of a repository merge. Only writable repositories can start empty.
func loadSuperblock(options *Options) (*Superblock, error) {
	sb := newSuperblock(options)
	if err := sb.loadIndex(false); err != nil {
		return nil, err
	}
	return sb, nil
}

func (sb *Superblock) loadIndex(lazy bool) error {
	defer sb.trackIndexLoad()()
	reader, key, err := openStoredSuperblock(sb.storage)
	if errors.Is(err, os.ErrNotExist) {
		if sb.options.Mode == OpenExisting && !sb.ReadOnly() {
			return fmt.Errorf("repository has no superblock: use init to create a repository or fsck -n to inspect it: %w", err)
		}
		if sb.ReadOnly() {
			return fmt.Errorf("read-only repository has no superblock; use fsck -n to inspect stored objects: %w", err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	idx, err := sb.readStoredIndex(reader, key)
	if err != nil {
		return err
	}
	if len(idx.Problems) != 0 {
		p := idx.Problems[0]
		return fmt.Errorf("%s: %s", path.Join(key, p.Field), p.Detail)
	}
	if sb.options.Snapshot != "" {
		if err := sb.selectSnapshot(idx, sb.options.Snapshot); err != nil {
			return err
		}
	}
	if lazy && sb.Version == archiveformat.SegmentedVersion {
		sb.cache = newCache(sb.options)
		sb.Generation, sb.LastUpdate, sb.readFromDisk = idx.Generation, idx.LastUpdate, true
		return nil
	}
	if err := sb.loadRecords(idx); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	sb.readFromDisk = true
	return nil
}
