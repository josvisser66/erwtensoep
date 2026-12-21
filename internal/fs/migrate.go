package fs

import (
	"bytes"
	"fmt"
	"io"
	"slices"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// MigrateRepository converts the indexed version 0 graph to version 1.
// No in-place conversion, checkpoints or hard links. The destination becomes
// readable only when all objects have been checked and the manifest commits.
func MigrateRepository(destination, source Options) (report MergeRepoReport, err error) {
	if err := ensureStorage(&destination); err != nil {
		return report, err
	}
	if storage.IsReadOnly(destination.Storage) {
		return report, storage.ErrReadOnly
	}
	source.ReadOnly = true
	if destination.Context != nil {
		source.Context = destination.Context
	}
	if err := ensureStorage(&source); err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	if err := storage.CheckMigrationRoots(destination.Storage, source.Storage); err != nil {
		return report, err
	}
	if err := checkPending(source.Storage); err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	destination.Progress.Emit(progress.Event{Operation: "migrate", Phase: "plan", DryRun: destination.DryRun})
	src, err := loadSuperblock(&source)
	if err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	if src.Version != archiveformat.Version {
		return report, fmt.Errorf("source already uses archive version %d", src.Version)
	}
	dst := newSuperblock(&destination)
	dst.Version = archiveformat.SegmentedVersion
	// Check before claiming the destination as well as under the lock.
	if err := storage.RequireEmptyDestination(dst.storage); err != nil {
		return report, err
	}
	tx, err := dst.beginTransaction(destination.ctx())
	if err != nil {
		return report, err
	}
	defer func() { err = tx.finish(err) }()
	if tx.lock != nil {
		if err := storage.RequireEmptyDestination(dst.storage); err != nil {
			return report, err
		}
	}
	dst = tx.work
	dst.tombstones = src.tombstones
	blockIDs, err := dst.migrateBlocks(src, &report)
	if err != nil {
		return report, err
	}

	blobIDs := make(map[string]string, len(src.Blobs))
	for old, blob := range src.Blobs {
		if err := tx.ctx.Err(); err != nil {
			return report, err
		}
		disk, err := readDescriptor(src.storage, "blobs/"+old, old, parseCheckedBlob)
		if err != nil {
			return report, err
		}
		if disk.Size != blob.Size || !slices.Equal(disk.Blocks, blob.Blocks) {
			return report, fmt.Errorf("source blob %s differs from index", old)
		}
		h := archiveformat.NewHash(dst.Version)
		for i, id := range disk.Blocks {
			disk.Blocks[i] = blockIDs[id]
			io.WriteString(h, disk.Blocks[i])
		}
		disk.ID = archiveformat.Digest(h)
		if err := dst.jsonWrite("blobs", disk.ID, disk); err != nil {
			return report, err
		}
		dst.Blobs[disk.ID], blobIDs[old] = disk, disk.ID
		report.Blobs++
	}
	for path, versions := range src.Entries {
		for old, entry := range versions {
			if err := tx.ctx.Err(); err != nil {
				return report, err
			}
			disk, err := readDescriptor(src.storage, "entries/"+old, old, parseCheckedEntry)
			if err != nil {
				return report, err
			}
			if !sameEntry(entry, disk) {
				return report, fmt.Errorf("source entry %s at %q differs from index", old, path)
			}
			disk = withPreference(disk, preferred(entry))
			if f, ok := disk.(*RegularFile); ok {
				f.BlobID = blobIDs[f.BlobID]
			}
			id := entryID(dst.Version, disk)
			if dst.Entries[path][id] != nil {
				return report, fmt.Errorf("duplicate migrated version at %q", path)
			}
			if err := dst.jsonWrite("entries", id, disk); err != nil {
				return report, err
			}
			dst.addEntry(id, disk)
			report.Entries++
		}
	}
	// Do not silently publish a mixture of generations if the source moved.
	current, err := readIndexState(src.storage, false)
	if err != nil {
		return report, err
	}
	if current.id != src.indexID {
		return report, fmt.Errorf("source: %w", ErrChanged)
	}
	if err := checkPending(src.storage); err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	if err := tx.ctx.Err(); err != nil {
		return report, err
	}
	if err := tx.commit(); err != nil {
		return report, err
	}
	destination.Progress.Emit(progress.Event{Operation: "migrate", Phase: "complete", Entries: uint64(report.Entries), Blobs: uint64(report.Blobs), Blocks: uint64(report.Blocks), Bytes: report.Bytes, DryRun: destination.DryRun})
	return report, nil
}

// Rehash each distinct block just once, including repeated blocks in a blob.
func (dst *Superblock) migrateBlocks(src *Superblock, report *MergeRepoReport) (map[string]string, error) {
	q := newWorkQueue(dst.options)
	defer q.wait()
	ids := make(map[string]string, len(src.Blocks))
	for old, block := range src.Blocks {
		if err := dst.options.ctx().Err(); err != nil {
			return nil, err
		}
		var id string
		err := q.submit(func() error {
			var data bytes.Buffer
			got, err := copyCheckedBlock(src.storage, "blocks/"+old, old, &data)
			if err != nil {
				return fmt.Errorf("source block %s: %w", old, err)
			}
			if got.Size != block.Size {
				return fmt.Errorf("source block %s size differs from index", old)
			}
			id = archiveformat.BlockID(dst.Version, data.Bytes())
			return dst.putData("blocks/"+id, data.Bytes())
		}, func() error {
			ids[old] = id
			dst.Blocks[id] = &Block{ID: id, Size: block.Size}
			report.Blocks++
			report.Bytes += uint64(block.Size)
			dst.options.Progress.Emit(progress.Event{Operation: "migrate", Phase: "transfer", Blocks: uint64(report.Blocks), Bytes: report.Bytes, DryRun: dst.options.DryRun})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return ids, q.flush()
}
