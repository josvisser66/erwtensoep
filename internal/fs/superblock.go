package fs

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

type Entry interface {
	isEntry()
	hash() string // Legacy version 0 entry ID
	GetPath() string
	GetFileStats() *FileStats
}

type Superblock struct {
	Version    int                 `json:"version"`
	Generation int                 `json:"generation"`
	Entries    map[string]Versions `json:"entries"`
	Blocks     map[string]*Block   `json:"blocks"`
	Blobs      map[string]*Blob    `json:"blobs"`
	LastUpdate time.Time           `json:"last_update"` // will be encoded as a string

	options      *Options
	srcDir       string
	sbFile       string
	readFromDisk bool
	refsValid    bool // Derived counts are invalidated by non-removal publications.
	snapshots    map[string]snapshotRecord
	tombstones   pathSet // repository-wide, immutable between publications
	historical   bool
	cache        *segmentCache
	directories  map[string]uint16
	changed      map[string]bool
	segments     map[string]string // Verified version 1 manifest, immutable between commits.
	indexID      string            // SHA-256 of the exact stored index, empty if absent.
	tx           *transaction      // set only on a private working copy
	preview      *Superblock       // isolated, cumulative dry-run view
	storage      storage.Backend

	blocksDir  string
	entriesDir string
	blobsDir   string

	bytesWritten      uint64
	totalBytesWritten uint64
}

func (sb *Superblock) Write() error {
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return err
	}
	return tx.finish(tx.commit())
}

func (sb *Superblock) maybeWrite() error {
	if sb.options.DryRun || sb.bytesWritten < uint64(sb.options.SuperblockWriteThreshold) {
		return nil
	}
	if sb.tx == nil {
		return sb.Write()
	}
	if !sb.tx.dirty {
		return nil
	}
	if err := sb.tx.commit(); err != nil {
		sb.tx.checkpointErr = fmt.Errorf("%w: %w", ErrCommit, err)
		return sb.tx.checkpointErr
	}
	sb.tx.detach()
	if err := sb.tx.reset(); err != nil {
		sb.tx.checkpointErr = fmt.Errorf("%w: %w", ErrCommit, err)
	}
	return sb.tx.checkpointErr
}

func newSuperblock(options *Options) *Superblock {
	return &Superblock{
		options: options,

		Version:    archiveformat.Version,
		Generation: 0,
		Entries:    make(map[string]Versions),
		Blobs:      make(map[string]*Blob),
		Blocks:     make(map[string]*Block),
		LastUpdate: time.Time{},
		storage:    options.Storage,
		sbFile:     "superblock.json.gz",
		blocksDir:  "blocks",
		entriesDir: "entries",
		blobsDir:   "blobs",
	}
}

func GetSuperblock(options *Options) (*Superblock, error) {
	if options.ArchiveDir == "" {
		return nil, errors.New("archive-dir is required")
	}

	defer options.Progress.Measure("index", "read_index", options.ArchiveDir)()

	if err := ensureStorage(options); err != nil {
		return nil, err
	}
	sb, err := loadSuperblock(options)
	if err != nil {
		return nil, err
	}
	if !sb.readFromDisk {
		options.Progress.Emit(progress.Event{Operation: "index", Phase: "new_index", Path: options.ArchiveDir})
	}
	return sb, nil
}

func (sb *Superblock) jsonWrite(baseDir, hash string, data interface{}) error {
	if entry, ok := data.(Entry); ok {
		data = withPreference(entry, false)
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return sb.dataWrite(baseDir, hash, b)
}

func (sb *Superblock) dataWrite(baseDir, hash string, data []byte) error {
	if err := sb.putData(blobKey(baseDir, hash), data); err != nil {
		return err
	}
	sb.recordWrite(uint64(len(data)))
	return nil
}

func (sb *Superblock) recordWrite(n uint64) {
	if !sb.options.DryRun {
		sb.bytesWritten += n
	}
	sb.totalBytesWritten += n
}

// putData may run concurrently for distinct keys. The coordinator records
// successful writes, updates the index and decides when to checkpoint.
func (sb *Superblock) putData(key string, data []byte) error {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	if sb.options.DryRun {
		return nil
	}
	var buf bytes.Buffer
	gzipWriter := gzip.NewWriter(&buf)
	// Store original length in the gzip extra field to avoid full decompression for size.
	gzipWriter.Extra = binary.LittleEndian.AppendUint32(gzipWriter.Extra, uint32(len(data)))
	n, err := gzipWriter.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return fmt.Errorf("unexpected number of bytes written: %d, expected %d", n, len(data))
	}
	if err := gzipWriter.Close(); err != nil {
		return err
	}
	if err := sb.tx.track(key); err != nil {
		return err
	}
	return sb.storage.PutBlob(key, buf.Bytes())
}

// SelectVersion applies an explicit format choice before the first merge.
// Existing archives may be checked against the choice, never converted here.
func (sb *Superblock) SelectVersion(version int) error {
	if err := archiveformat.CheckVersion(version); err != nil {
		return err
	}
	if sb.Version == version {
		return nil
	}
	if sb.readFromDisk || len(sb.Blocks)+len(sb.Blobs)+len(sb.Entries) != 0 {
		return fmt.Errorf("repository already uses archive version %d; use migrate for conversion to version 1", sb.Version)
	}
	if err := storage.RequireEmptyDestination(sb.storage); err != nil {
		return err
	}
	sb.Version = version
	return nil
}
