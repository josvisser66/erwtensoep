package fs

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/utils"
)

// Rebuild needs only the original length of each unique block. Full payload
// validation belongs to fsck, particularly for large remote repositories.
func (sb *Superblock) readBlockHeader(id string) (*Block, error) {
	reader, err := sb.storage.GetBlob(blobKey(sb.blocksDir, id))
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(reader)
	if err != nil {
		return nil, errors.Join(err, reader.Close())
	}
	if err := errors.Join(gz.Close(), reader.Close()); err != nil {
		return nil, err
	}
	if len(gz.Extra) != 4 {
		return nil, fmt.Errorf("invalid gzip original-size field")
	}
	size := binary.LittleEndian.Uint32(gz.Extra)
	if err := archiveformat.CheckBlock(id, size); err != nil {
		return nil, err
	}
	return &Block{ID: id, Size: size}, nil
}

// RebuildSuperblock constructs a separate candidate even when the active
// index is missing or damaged. Publish it only after every reference checks out.
func RebuildSuperblock(options *Options) (result error) {
	defer utils.NewStopwatch("Rebuilding the super block").Stop()
	if err := ensureStorage(options); err != nil {
		return err
	}
	if storage.IsReadOnly(options.Storage) {
		return storage.ErrReadOnly
	}
	var lock *storage.WriterLock
	if !options.DryRun {
		var err error
		lock, err = options.Storage.LockWriter(context.Background())
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, lock.Release()) }()
	}
	if err := checkPending(options.Storage); err != nil {
		return err
	}
	sb := newSuperblock(options)
	sb.sbFile = "rebuilt_superblock.json"

	fmt.Println("Parsing blobs")
	if err := sb.storage.ListBlobs("blobs/", func(key string) error {
		id := strings.TrimPrefix(key, "blobs/")
		blob, err := readDescriptor(sb.storage, key, id, parseCheckedBlob)
		if err != nil {
			return err
		}
		for _, blockID := range blob.Blocks {
			if sb.Blocks[blockID] != nil {
				continue
			}
			block, err := sb.readBlockHeader(blockID)
			if err != nil {
				return fmt.Errorf("%s: block %s: %w", key, blockID, err)
			}
			sb.Blocks[blockID] = block
		}
		if err := sb.checkBlobReferences(blob); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		sb.Blobs[id] = blob
		fmt.Printf("%s %7d\r", id, len(sb.Blobs))
		return nil
	}); err != nil {
		return err
	}

	n := 0
	fmt.Println("\nParsing entries")
	if err := sb.storage.ListBlobs("entries/", func(key string) error {
		id := strings.TrimPrefix(key, "entries/")
		entry, err := readDescriptor(sb.storage, key, id, parseCheckedEntry)
		if err != nil {
			return err
		}
		if err := sb.checkEntryReference(entry); err != nil {
			return fmt.Errorf("%s: %q: %w", key, entry.GetPath(), err)
		}
		sb.addEntry(id, entry)
		n++
		fmt.Printf("%s %7d\r", id, n)
		return nil
	}); err != nil {
		return err
	}

	fmt.Println()
	if options.DryRun {
		return nil
	}
	sb.Generation = 1
	sb.LastUpdate = time.Now()
	data, err := sb.encodeIndex()
	if err != nil {
		return err
	}
	if err := lock.Check(); err != nil {
		return err
	}
	return sb.storage.PutBlob(sb.sbFile, data)
}
