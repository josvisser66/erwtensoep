package fs

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

func parseCheckedBlock(raw json.RawMessage, id string) (*Block, error) {
	var block Block
	if err := json.Unmarshal(raw, &block); err != nil {
		return nil, err
	}
	if block.ID != id {
		return nil, fmt.Errorf("block ID %q does not match object name %s", block.ID, id)
	}
	if err := archiveformat.CheckBlock(id, block.Size); err != nil {
		return nil, err
	}
	return &block, nil
}

func parseCheckedBlob(raw json.RawMessage, id string) (*Blob, error) {
	var blob Blob
	if err := json.Unmarshal(raw, &blob); err != nil {
		return nil, err
	}
	if blob.Blocks == nil {
		return nil, fmt.Errorf("missing or null field blocks")
	}
	if blob.ID != id {
		return nil, fmt.Errorf("blob ID %q does not match object name %s", blob.ID, id)
	}
	n, err := archiveformat.Size(blob.Size)
	if err != nil {
		return nil, err
	}
	blob.size = n
	if err := archiveformat.CheckBlockList(id, blob.Blocks); err != nil {
		return nil, err
	}
	return &blob, nil
}

func parseCheckedEntry(raw json.RawMessage, id string) (Entry, error) {
	kind, err := archiveformat.ClassifyEntry(raw)
	if err != nil {
		return nil, err
	}
	var entry Entry
	switch kind {
	case archiveformat.RegularFile:
		rf := &RegularFile{}
		if err := json.Unmarshal(raw, rf); err != nil {
			return nil, err
		}
		if !archiveformat.ValidIDFor(archiveformat.IDVersion(id), rf.BlobID) || !rf.Mode.IsRegular() {
			return nil, fmt.Errorf("invalid file blob ID or mode")
		}
		entry = rf
	case archiveformat.Symlink:
		sl := &Symlink{}
		if err := json.Unmarshal(raw, sl); err != nil {
			return nil, err
		}
		if !archiveformat.ValidTarget(sl.Target) || sl.Mode.Type() != os.ModeSymlink {
			return nil, fmt.Errorf("invalid symlink target or mode")
		}
		entry = sl
	default:
		return nil, fmt.Errorf("unsupported entry type %d", kind)
	}
	name := entry.GetPath()
	if !archiveformat.ValidPath(name) {
		return nil, fmt.Errorf("invalid archive path %q", name)
	}
	stats := entry.GetFileStats()
	stats.size, err = archiveformat.Size(stats.Size)
	if err != nil {
		return nil, err
	}
	if actual := entryID(archiveformat.IDVersion(id), entry); actual != id {
		return nil, fmt.Errorf("entry hash is %s, expected %s", actual, id)
	}
	return entry, nil
}

func parseIndexedEntry(name, id string, raw json.RawMessage) (Entry, error) {
	entry, err := parseCheckedEntry(raw, id)
	if err != nil {
		return nil, err
	}
	if entry.GetPath() != name {
		return nil, fmt.Errorf("record path %q does not match index path %q", entry.GetPath(), name)
	}
	return entry, nil
}

// Check relationships separately from decoding. Fsck first discards damaged
// objects, then checks references against the records that survived.
func (sb *Superblock) checkBlobReferences(blob *Blob) error {
	var total int64
	for _, id := range blob.Blocks {
		block := sb.Blocks[id]
		if block == nil {
			return fmt.Errorf("missing block %s", id)
		}
		total += int64(block.Size)
	}
	if total != blob.size {
		return fmt.Errorf("declared size %s differs from block data size %d", blob.Size, total)
	}
	return nil
}

func (sb *Superblock) checkEntryReference(entry Entry) error {
	if rf, ok := entry.(*RegularFile); ok {
		blob := sb.Blobs[rf.BlobID]
		if blob == nil {
			return fmt.Errorf("missing blob %s", rf.BlobID)
		}
		if blob.size != rf.size {
			return fmt.Errorf("file size differs from blob %s size", rf.BlobID)
		}
	}
	return nil
}

// loadRecords consumes the validated raw index. Release records as they
// become typed entries and share already-validated path and ID strings.
func (sb *Superblock) loadRecords(index *archiveformat.Index) error {
	advance := sb.indexCounter(index)
	sb.Blocks = make(map[string]*Block, len(index.Blocks))
	sb.Version, sb.Generation, sb.LastUpdate = index.Version, index.Generation, index.LastUpdate
	sb.Blobs = make(map[string]*Blob, len(index.Blobs))
	sb.Entries = make(map[string]Versions, len(index.Entries))
	if sb.Version == archiveformat.SegmentedVersion {
		// Materialize only one raw partition alongside the typed index. Process
		// sections in dependency order so the same checks apply to both formats.
		for _, section := range []string{"blocks/", "blobs/", "entries/"} {
			for part := range index.Segments {
				if !strings.HasPrefix(part, section) {
					continue
				}
				var rows archiveformat.Index
				var err error
				switch section {
				case "blocks/":
					rows.Blocks, err = readSegment[json.RawMessage](sb, part)
				case "blobs/":
					rows.Blobs, err = readSegment[json.RawMessage](sb, part)
				case "entries/":
					rows.Entries, err = readSegment[map[string]json.RawMessage](sb, part)
				}
				if err != nil {
					return err
				}
				if err := sb.consumeRecords(&rows, nil); err != nil {
					return err
				}
				advance()
			}
		}
	} else if err := sb.consumeRecords(index, advance); err != nil {
		return err
	}
	if err := sb.options.ctx().Err(); err != nil {
		return err
	}
	sb.refsValid = true
	return nil
}

func (sb *Superblock) consumeRecords(index *archiveformat.Index, advance func()) error {
	for id, raw := range index.Blocks {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		if archiveformat.ValidID(id) && archiveformat.IDVersion(id) != sb.Version {
			return fmt.Errorf("block %q has the wrong ID format for version %d", id, sb.Version)
		}
		block, err := parseCheckedBlock(raw, id)
		if err != nil {
			return fmt.Errorf("block %q: %w", id, err)
		}
		block.ID = id
		sb.Blocks[id] = block
		delete(index.Blocks, id)
		if advance != nil {
			advance()
		}
	}
	index.Blocks = nil
	for id, raw := range index.Blobs {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		if archiveformat.ValidID(id) && archiveformat.IDVersion(id) != sb.Version {
			return fmt.Errorf("blob %q has the wrong ID format for version %d", id, sb.Version)
		}
		blob, err := parseCheckedBlob(raw, id)
		if err != nil {
			return fmt.Errorf("blob %q: %w", id, err)
		}
		if err := sb.checkBlobReferences(blob); err != nil {
			return fmt.Errorf("blob %s: %w", id, err)
		}
		blob.ID = id
		sb.Blobs[id] = blob
		for i, blockID := range blob.Blocks {
			block := sb.Blocks[blockID]
			blob.Blocks[i] = block.ID
			block.refs++
		}
		delete(index.Blobs, id)
		if advance != nil {
			advance()
		}
	}
	index.Blobs = nil
	for name, versions := range index.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		saved, err := sb.parseVersions(name, versions)
		if err != nil {
			return err
		}
		for id, entry := range saved {
			if err := sb.checkEntryReference(entry); err != nil {
				return fmt.Errorf("entry %q (%s): %w", name, id, err)
			}
			switch v := entry.(type) {
			case *RegularFile:
				blob := sb.Blobs[v.BlobID]
				v.Path, v.BlobID = name, blob.ID
				blob.refs++
			case *Symlink:
				v.Path = name
			}
		}
		sb.Entries[name] = saved
		delete(index.Entries, name)
		if advance != nil {
			advance()
		}
	}
	return nil
}

func (sb *Superblock) parseVersions(name string, versions map[string]json.RawMessage) (Versions, error) {
	if sb.tombstones.covers(name) {
		return nil, fmt.Errorf("entry %q is blocked by a tombstone", name)
	}
	version := sb.Version
	if len(versions) == 0 {
		return nil, fmt.Errorf("entry %q: empty version group", name)
	}
	saved := make(Versions, len(versions))
	var hasCurrent bool
	for id, raw := range versions {
		if archiveformat.ValidID(id) && archiveformat.IDVersion(id) != version {
			return nil, fmt.Errorf("entry %q has the wrong ID format for version %d", id, version)
		}
		entry, err := parseIndexedEntry(name, id, raw)
		if err != nil {
			return nil, fmt.Errorf("entry %q (%s): %w", name, id, err)
		}
		if preferred(entry) {
			if hasCurrent {
				return nil, fmt.Errorf("multiple current versions for %q", name)
			}
			hasCurrent = true
		}
		saved[id] = entry
	}
	return saved, nil
}
