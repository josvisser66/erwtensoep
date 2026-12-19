package fs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/utils"
)

type Entry interface {
	isEntry()
	hash() string // 16 character hexadecimal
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
	indexID      string       // SHA-256 of the exact stored index, empty if absent.
	tx           *transaction // set only on a private working copy
	preview      *Superblock  // isolated, cumulative dry-run view
	storage      storage.Backend

	blocksDir  string
	entriesDir string
	blobsDir   string

	bytesWritten      uint64
	totalBytesWritten uint64

	sigReceived *atomic.Bool
}

func (sb *Superblock) Write() error {
	tx, err := sb.beginTransaction(context.Background())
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
		options:     options,
		sigReceived: new(atomic.Bool),
		Version:     archiveformat.Version,
		Generation:  0,
		Entries:     make(map[string]Versions),
		Blobs:       make(map[string]*Blob),
		Blocks:      make(map[string]*Block),
		LastUpdate:  time.Time{},
		storage:     options.Storage,
		sbFile:      "superblock.json.gz",
		blocksDir:   "blocks",
		entriesDir:  "entries",
		blobsDir:    "blobs",
	}
}

func GetSuperblock(options *Options) (*Superblock, error) {
	if options.ArchiveDir == "" {
		return nil, errors.New("archive-dir is required")
	}

	if !options.QuietIndex {
		defer utils.NewStopwatch("Reading the superblock").Stop()
	}

	if err := ensureStorage(options); err != nil {
		return nil, err
	}
	sb, err := loadSuperblock(options)
	if err != nil {
		return nil, err
	}
	if !sb.readFromDisk && !options.QuietIndex {
		fmt.Println("Creating new super block in", options.ArchiveDir)
	}
	return sb, nil
}

func (sb *Superblock) jsonWrite(baseDir, hash string, data interface{}) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return sb.dataWrite(baseDir, hash, b)
}

func (sb *Superblock) dataWrite(baseDir, hash string, data []byte) error {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	if sb.options.DryRun {
		sb.totalBytesWritten += uint64(len(data))
		return nil
	}
	key := blobKey(baseDir, hash)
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
	if err := sb.storage.PutBlob(key, buf.Bytes()); err != nil {
		return err
	}
	sb.bytesWritten += uint64(len(data))
	sb.totalBytesWritten += uint64(len(data))
	return nil
}
