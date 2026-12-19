package fs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"josvisser.nl/erwtensoep/internal/storage"
)

// MergeRepoReport counts distinct objects. Bytes is the uncompressed size of
// the newly installed blocks, including those linked or copied server-side.
type MergeRepoReport struct {
	Entries, Blobs, Blocks       int
	Linked, ServerCopied, Copied int
	Bytes                        uint64
	// Dry runs also measure compressed block sizes. TransferBytes excludes
	// predicted hard links and server-side copies, which bypass the client.
	StoredBytes, TransferBytes uint64
}

// readMergeIndex uses the same checked metadata decoder as fsck, without
// scanning the payloads. Never treat a missing source as an empty repository.
func readMergeIndex(opts *Options) (*Superblock, []byte, error) {
	sb := newSuperblock(opts)
	r := &CheckReport{sb: sb}
	idx, err := r.readIndex()
	if err != nil {
		return nil, nil, err
	}
	if !r.hadSuperblock {
		if sb.ReadOnly() {
			return nil, nil, errors.New("repository has no superblock")
		}
		// A legacy index is readable only as a source. Don't shadow it.
		if _, err := storage.BlobSize(sb.storage, "superblock.json"); err == nil {
			return nil, nil, errors.New("destination has a legacy read-only superblock")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return sb, nil, nil
	}
	if len(r.Issues) != 0 {
		return nil, nil, fmt.Errorf("%s: %s", r.Issues[0].Key, r.Issues[0].Detail)
	}
	sb.readFromDisk = true
	for id, raw := range idx.blocks {
		var block Block
		if !validArchiveHash(id) || json.Unmarshal(raw, &block) != nil || block.ID != id || block.Size == 0 || block.Size > BlockSize {
			return nil, nil, fmt.Errorf("invalid block metadata for %q", id)
		}
		sb.Blocks[id] = &block
	}
	for id, raw := range idx.blobs {
		blob, err := parseCheckedBlob(raw, id)
		if err != nil {
			return nil, nil, fmt.Errorf("blob %q: %w", id, err)
		}
		var size int64
		for _, blockID := range blob.Blocks {
			block := sb.Blocks[blockID]
			if block == nil {
				return nil, nil, fmt.Errorf("blob %s references missing block %s", id, blockID)
			}
			size += int64(block.Size)
		}
		if size != blob.size {
			return nil, nil, fmt.Errorf("blob %s has inconsistent size", id)
		}
		sb.Blobs[id] = blob
	}
	for name, versions := range idx.entries {
		sb.Entries[name] = make(map[string]interface{}, len(versions))
		for id, raw := range versions {
			entry, err := parseCheckedEntry(raw, id)
			if err != nil {
				return nil, nil, fmt.Errorf("entry %q: %w", name, err)
			}
			if entry.GetPath() != name || name == ".." {
				return nil, nil, fmt.Errorf("invalid path for entry %s", id)
			}
			if rf, ok := entry.(*RegularFile); ok {
				if blob := sb.Blobs[rf.BlobID]; blob == nil || blob.size != rf.size {
					return nil, nil, fmt.Errorf("entry %q has missing or inconsistent blob %s", name, rf.BlobID)
				}
			}
			sb.Entries[name][id] = entry
		}
	}
	return sb, r.original, nil
}

type repoMerge struct {
	dst, src *Superblock
	entries  map[string]Entry
	blobs    map[string]*Blob
	blocks   map[string]*Block
	staged   []string
}

// The archive identifies versions at one-second precision. Keep the existing
// timestamp when only the fractional seconds or timezone representation vary.
func sameRepoVersion(a, b Entry) bool {
	if a.GetPath() != b.GetPath() {
		return false
	}
	left, right := *a.GetFileStats(), *b.GetFileStats()
	if left.MTime.Unix() != right.MTime.Unix() {
		return false
	}
	left.MTime = right.MTime
	if left != right {
		return false
	}
	switch x := a.(type) {
	case *RegularFile:
		y, ok := b.(*RegularFile)
		return ok && x.BlobID == y.BlobID
	case *Symlink:
		y, ok := b.(*Symlink)
		return ok && x.Target == y.Target
	}
	return false
}

// Plan the union by version, then follow only the references needed for new
// entries. A regular-file ID omits the blob ID, so equality must be checked
// explicitly before treating two versions as duplicates.
func (m *repoMerge) plan() error {
	m.entries = make(map[string]Entry)
	m.blobs = make(map[string]*Blob)
	m.blocks = make(map[string]*Block)
	known := make(map[string]Entry)
	for _, versions := range m.dst.Entries {
		for id, value := range versions {
			known[id] = value.(Entry)
		}
	}
	for name, versions := range m.src.Entries {
		for id, value := range versions {
			entry := value.(Entry)
			if old := known[id]; old != nil {
				if !sameRepoVersion(old, entry) {
					return fmt.Errorf("conflicting entry %s for %q and %q", id, old.GetPath(), name)
				}
				continue
			}
			known[id] = entry
			m.entries[id] = entry
			rf, regular := entry.(*RegularFile)
			if !regular || m.blobs[rf.BlobID] != nil {
				continue
			}
			blob := m.src.Blobs[rf.BlobID]
			if old := m.dst.Blobs[blob.ID]; old != nil {
				if old.Size != blob.Size || !slices.Equal(old.Blocks, blob.Blocks) {
					return fmt.Errorf("conflicting blob %s for %q", blob.ID, name)
				}
				continue
			}
			m.blobs[blob.ID] = blob
			for _, blockID := range blob.Blocks {
				block := m.src.Blocks[blockID]
				if old := m.dst.Blocks[blockID]; old == nil {
					m.blocks[blockID] = block
				} else if old.Size != block.Size {
					return fmt.Errorf("conflicting block %s for %q", blockID, name)
				}
			}
		}
	}
	return nil
}

// A previous interrupted import may have left an unindexed object. Validate
// it before reuse and never include it in this invocation's rollback list.
func (m *repoMerge) needsObject(section, id string, value any) (bool, error) {
	key := blobKey(section, id)
	_, err := storage.BlobSize(m.dst.storage, key)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if block, ok := value.(*Block); ok {
		actual, err := readCheckedBlock(m.dst.storage, key, id)
		if err != nil {
			return false, err
		}
		if actual.Size != block.Size {
			return false, fmt.Errorf("conflicting stored block %s", id)
		}
		return false, nil
	}
	err = readCheckedObject(m.dst.storage, key, true, func(r io.Reader) error {
		var raw json.RawMessage
		if err := decodeCheckedJSON(r, &raw); err != nil {
			return err
		}
		if blob, ok := value.(*Blob); ok {
			existing, err := parseCheckedBlob(raw, id)
			if err == nil && existing.Size == blob.Size && slices.Equal(existing.Blocks, blob.Blocks) {
				return nil
			}
		} else if existing, err := parseCheckedEntry(raw, id); err == nil && sameEntry(existing, value.(Entry)) {
			return nil
		}
		return fmt.Errorf("conflicting stored object %s", key)
	})
	return false, err
}

func (m *repoMerge) stageDescriptor(section, id string, value any) error {
	add, err := m.needsObject(section, id, value)
	if err != nil || !add || m.dst.options.DryRun {
		return err
	}
	if err := m.dst.jsonWrite(section, id, value); err != nil {
		return err
	}
	m.staged = append(m.staged, blobKey(section, id))
	return nil
}

func (m *repoMerge) rollback() error {
	var failures []error
	for _, key := range m.staged {
		if err := m.dst.storage.DeleteBlob(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("cleaning up %s: %w", key, err))
		}
	}
	return errors.Join(failures...)
}

// MergeRepositories saves the destination once, after every referenced block
// and descriptor is present. The source is always opened read-only. Both
// repositories must remain idle for the duration of the operation.
func MergeRepositories(destination, source Options, copyBlocks bool, progress func(MergeRepoReport)) (report MergeRepoReport, err error) {
	if err := ensureStorage(&destination); err != nil {
		return report, err
	}
	if storage.IsReadOnly(destination.Storage) {
		return report, storage.ErrReadOnly
	}
	source.ReadOnly = true
	if err := ensureStorage(&source); err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	m := &repoMerge{}
	m.src, _, err = readMergeIndex(&source)
	if err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	var original []byte
	m.dst, original, err = readMergeIndex(&destination)
	if err != nil {
		return report, fmt.Errorf("destination: %w", err)
	}
	if err := m.plan(); err != nil || len(m.entries) == 0 {
		return report, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.rollback())
		}
	}()
	copier := storage.NewBlockCopier(m.dst.storage, m.src.storage, copyBlocks)
	for id, block := range m.blocks {
		add, err := m.needsObject(m.dst.blocksDir, id, block)
		if err != nil {
			return report, fmt.Errorf("destination block %s: %w", id, err)
		}
		if add {
			key := blobKey(m.dst.blocksDir, id)
			var method storage.BlockTransfer
			if destination.DryRun {
				var stored int64
				method, stored, err = copier.Estimate(key)
				if err != nil {
					return report, fmt.Errorf("estimate block %s: %w", id, err)
				}
				report.StoredBytes += uint64(stored)
				if method == storage.BlockCopied {
					report.TransferBytes += uint64(stored)
				}
			} else {
				method, err = copier.Copy(key)
				if err != nil {
					return report, fmt.Errorf("transfer block %s: %w", id, err)
				}
				m.staged = append(m.staged, key)
			}
			switch method {
			case storage.BlockLinked:
				report.Linked++
			case storage.BlockServerCopied:
				report.ServerCopied++
			default:
				report.Copied++
			}
			report.Blocks++
			report.Bytes += uint64(block.Size)
			if progress != nil {
				progress(report)
			}
		}
		m.dst.Blocks[id] = block
	}
	for id, blob := range m.blobs {
		if err := m.stageDescriptor(m.dst.blobsDir, id, blob); err != nil {
			return report, fmt.Errorf("destination blob %s: %w", id, err)
		}
		m.dst.Blobs[id] = blob
		report.Blobs++
	}
	for id, entry := range m.entries {
		if err := m.stageDescriptor(m.dst.entriesDir, id, entry); err != nil {
			return report, fmt.Errorf("destination entry %s: %w", id, err)
		}
		name := entry.GetPath()
		if m.dst.Entries[name] == nil {
			m.dst.Entries[name] = make(map[string]interface{})
		}
		m.dst.Entries[name][id] = entry
		report.Entries++
	}
	if destination.DryRun {
		return report, nil
	}
	if err := m.dst.writeWithBackup(original); err != nil {
		// A remote write can succeed despite a lost acknowledgement. Only
		// discard staged objects if the old index is still active.
		current, readErr := readRawObject(m.dst.storage, m.dst.sbFile)
		unchanged := original == nil && errors.Is(readErr, os.ErrNotExist) ||
			readErr == nil && bytes.Equal(current, original)
		if !unchanged {
			m.staged = nil
			return report, fmt.Errorf("could not confirm merge, run fsck -n: %w", err)
		}
		return report, err
	}
	return report, nil
}
