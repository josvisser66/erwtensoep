package fs

import (
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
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

// Rebuild needs the live index records only when excluding snapshot-only data.
func (sb *Superblock) readRebuildIndex() (*archiveformat.Index, error) {
	defer sb.trackIndexLoad()()
	reader, key, err := openStoredSuperblock(sb.storage)
	if errors.Is(err, os.ErrNotExist) {
		return &archiveformat.Index{}, sb.requireNoCatalog()
	}
	if err != nil {
		return nil, err
	}
	idx, err := sb.readStoredIndex(reader, key)
	if err == nil && len(sb.snapshots) > 0 {
		err = sb.expandSegments(idx, false)
	}
	return idx, err
}

// RebuildSuperblock constructs a separate candidate even when the active
// index is missing or damaged. Publish it only after every reference checks out.
func RebuildSuperblock(options *Options) (result error) {
	defer options.Progress.Measure("rebuild", "rebuild_time", options.ArchiveDir)()
	if err := ensureStorage(options); err != nil {
		return err
	}
	if storage.IsReadOnly(options.Storage) {
		return storage.ErrReadOnly
	}
	var lock *storage.WriterLock
	if !options.DryRun {
		var err error
		lock, err = options.Storage.LockWriter(options.ctx())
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
	idx, err := sb.readRebuildIndex()
	if err != nil {
		return err
	}
	haveVersion := idx.HasVersion
	historical, err := sb.snapshotOnly(idx)
	if err != nil {
		return err
	}
	if len(sb.snapshots) > 0 {
		sb.Generation = idx.Generation
	}

	options.Progress.Emit(progress.Event{Operation: "rebuild", Phase: "blobs"})
	if err := sb.storage.ListBlobs("blobs/", func(key string) error {
		if err := options.ctx().Err(); err != nil {
			return err
		}
		if historical[key] {
			return nil
		}
		id := strings.TrimPrefix(key, "blobs/")
		if err := sb.observeObjectVersion(id, &haveVersion); err != nil {
			return err
		}
		blob, err := readDescriptor(sb.storage, key, id, parseCheckedBlob)
		if err != nil {
			return err
		}
		for _, blockID := range blob.Blocks {
			if err := options.ctx().Err(); err != nil {
				return err
			}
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
		options.Progress.Emit(progress.Event{Operation: "rebuild", Phase: "blobs", Path: id, Blobs: uint64(len(sb.Blobs)), Blocks: uint64(len(sb.Blocks))})
		return nil
	}); err != nil {
		return err
	}

	n := 0
	options.Progress.Emit(progress.Event{Operation: "rebuild", Phase: "entries"})
	if err := sb.storage.ListBlobs("entries/", func(key string) error {
		if err := options.ctx().Err(); err != nil {
			return err
		}
		if historical[key] {
			return nil
		}
		id := strings.TrimPrefix(key, "entries/")
		if err := sb.observeObjectVersion(id, &haveVersion); err != nil {
			return err
		}
		entry, err := readDescriptor(sb.storage, key, id, parseCheckedEntry)
		if err != nil {
			return err
		}
		if err := sb.checkEntryReference(entry); err != nil {
			return fmt.Errorf("%s: %q: %w", key, entry.GetPath(), err)
		}
		if sb.tombstones.covers(entry.GetPath()) {
			return fmt.Errorf("cannot rebuild: entry %q conflicts with a tombstone", entry.GetPath())
		}
		sb.addEntry(id, entry)
		n++
		options.Progress.Emit(progress.Event{Operation: "rebuild", Phase: "entries", Path: id, Entries: uint64(n)})
		return nil
	}); err != nil {
		return err
	}

	if err := options.ctx().Err(); err != nil {
		return err
	}
	if options.DryRun {
		return nil
	}
	sb.Generation++
	sb.LastUpdate = time.Now()
	data, err := sb.encodeIndex()
	if err != nil {
		return err
	}
	if err := options.ctx().Err(); err != nil {
		return err
	}
	if err := lock.Check(); err != nil {
		return err
	}
	return sb.storage.PutBlob(sb.sbFile, data)
}
