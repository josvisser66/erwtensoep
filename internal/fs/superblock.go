package fs

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	storage      storage.Backend

	blocksDir  string
	entriesDir string
	blobsDir   string

	bytesWritten      uint64
	totalBytesWritten uint64

	sigReceived atomic.Bool
}

func (sb *Superblock) Write() error {
	return sb.writeWithBackup(nil)
}

// A caller that already holds the compressed index can avoid fetching it
// again from storage solely to create the backup.
func (sb *Superblock) writeWithBackup(previous []byte) error {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	if err := archiveformat.CheckVersion(sb.Version); err != nil {
		return err
	}
	if !sb.options.QuietIndex {
		defer utils.NewStopwatch("Writing the super block").Stop()
	}

	if sb.options.DryRun {
		return nil
	}
	if previous != nil {
		if err := sb.storage.PutBlob(sb.sbFile+".bak", previous); err != nil {
			return fmt.Errorf("backing up superblock: %w", err)
		}
	} else if sb.readFromDisk {
		// Keep a backup of the previous superblock for manual recovery.
		if fin, err := sb.storage.GetBlob(sb.sbFile); err == nil {
			defer fin.Close()
			if data, err := io.ReadAll(fin); err == nil {
				_ = sb.storage.PutBlob(fmt.Sprintf("%s.bak", sb.sbFile), data)
			}
		}
	}
	sb.Generation++
	sb.LastUpdate = time.Now()
	var buf bytes.Buffer
	wr := gzip.NewWriter(&buf)
	encoder := json.NewEncoder(wr)
	if err := encoder.Encode(sb); err != nil {
		_ = wr.Close()
		return err
	}
	if err := wr.Close(); err != nil {
		return err
	}
	if err := sb.storage.PutBlob(sb.sbFile, buf.Bytes()); err != nil {
		return err
	}
	sb.bytesWritten = 0
	return nil
}

func (sb *Superblock) maybeWrite() error {
	// Periodically persist the superblock based on accumulated bytes written.
	if sb.bytesWritten >= uint64(sb.options.SuperblockWriteThreshold) {
		return sb.Write()
	}
	return nil
}

func newSuperblock(options *Options) *Superblock {
	return &Superblock{
		options:    options,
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

	if !options.QuietIndex {
		defer utils.NewStopwatch("Reading the superblock").Stop()
	}

	if err := ensureStorage(options); err != nil {
		return nil, err
	}
	sb, _, err := loadSuperblock(options, false)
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
	if err := sb.storage.PutBlob(key, buf.Bytes()); err != nil {
		return err
	}
	sb.bytesWritten += uint64(len(data))
	sb.totalBytesWritten += uint64(len(data))
	return nil
}
