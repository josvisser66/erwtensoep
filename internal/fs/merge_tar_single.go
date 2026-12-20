package fs

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"josvisser.nl/erwtensoep/internal/progress"
)

// Candidate blocks are streamed to their normal keys. Blob and entry
// descriptors wait for the final exclusion rules and a valid end of stream.
type tarImport struct {
	mergeStage
	blocks map[string]*Block
	blobs  map[string]*Blob
	added  *Superblock // Only the entries and dependencies selected after validation.
}

func (sb *Superblock) mergeTarSinglePass(input io.Reader, compressed bool) (changes int, err error) {
	t := &tarImport{
		mergeStage: mergeStage{dst: sb},
		blocks:     make(map[string]*Block),
		blobs:      make(map[string]*Blob),
		added:      newSuperblock(sb.options),
	}
	members, err := sb.scanTar(input, compressed, t.readFile)
	if err != nil {
		return 0, err
	}
	return t.finish(members)
}

func (t *tarImport) readFile(file *RegularFile, data io.Reader) error {
	// A later hard link can need this exact payload even if the path is
	// excluded, or matches the metadata of a version already in the index.
	t.dst.mergeEvent(progress.Event{Phase: "stage", Path: file.Path})
	blob, err := file.readBlob(t.dst, data, t.storeBlock)
	if err != nil {
		return err
	}
	file.BlobID = blob.ID
	if t.dst.Blobs[blob.ID] == nil && t.blobs[blob.ID] == nil {
		t.blobs[blob.ID] = blob
	}
	return nil
}

func (t *tarImport) storeBlock(id string, data []byte) error {
	if t.dst.Blocks[id] != nil || t.blocks[id] != nil {
		return nil
	}
	block := &Block{ID: id, Size: uint32(len(data))}
	add, err := t.needsObject(t.dst.blocksDir, id, block)
	if err != nil {
		return err
	}
	if add {
		if err := t.dst.dataWrite(t.dst.blocksDir, id, data); err != nil {
			return err
		}
	}
	t.blocks[id] = block
	return nil
}

// Resolve regular versions before their aliases, matching the two-pass
// importer's handling of duplicate path/version pairs.
func (t *tarImport) finish(members []*tarMember) (int, error) {
	sb := t.dst
	changes := 0
	for _, links := range []bool{false, true} {
		for _, member := range members {
			if err := sb.options.ctx().Err(); err != nil {
				return 0, err
			}
			if !member.include || (member.header.Typeflag == tar.TypeLink) != links {
				continue
			}
			n, err := t.addMember(member)
			if err != nil {
				return 0, fmt.Errorf("%s: %w", member.name, err)
			}
			changes += n
		}
	}
	if err := t.discardUnusedBlocks(); err != nil {
		return 0, err
	}
	if err := sb.options.ctx().Err(); err != nil {
		return 0, err
	}

	// Make this source eligible for publication only after validation.
	maps.Copy(sb.Blocks, t.added.Blocks)
	maps.Copy(sb.Blobs, t.added.Blobs)
	for _, versions := range t.added.Entries {
		for id, entry := range versions {
			sb.addEntry(id, entry)
		}
	}
	return changes, nil
}

func (t *tarImport) addMember(member *tarMember) (int, error) {
	h, name := member.header, member.name
	var entry Entry
	switch {
	case member.file != nil:
		file := member.file
		if !t.dst.inSizeRange(file) {
			return 0, nil
		}
		if member.target != nil {
			file.BlobID = member.target.file.BlobID
		}
		if known, err := t.dst.resolveFileVersion(file, t.added.Entries[name]); known || err != nil {
			return 0, err
		}
		entry = file
	case h.Typeflag == tar.TypeSymlink:
		entry = &Symlink{Path: name, Target: h.Linkname, FileStats: tarStats(h)}
	case h.Typeflag == tar.TypeDir:
		return 0, nil
	default:
		t.dst.mergeEvent(progress.Event{Phase: "unsupported_member", Level: "warning", Path: h.Name, Detail: string(h.Typeflag)})
		return 0, nil
	}

	id := entry.hash()
	if t.dst.Entries[name][id] != nil || t.added.Entries[name][id] != nil {
		if member.file != nil {
			return 0, fmt.Errorf("conflicting version ID %s", id)
		}
		return 0, nil
	}

	if file := member.file; file != nil {
		if err := t.keepBlob(file.BlobID); err != nil {
			return 0, err
		}
		if member.target != nil {
			t.dst.mergeEvent(progress.Event{Phase: "hardlink", Path: name, Target: member.target.name})
		} else {
			t.dst.mergeEvent(progress.Event{Phase: "add", Path: name, Version: id})
		}
	} else {
		t.dst.mergeEvent(progress.Event{Phase: "symlink", Path: name, Target: h.Linkname})
	}
	if err := t.stageDescriptor(t.dst.entriesDir, id, entry); err != nil {
		return 0, err
	}
	t.added.addEntry(id, entry)
	return 1, nil
}

func (t *tarImport) keepBlob(id string) error {
	if t.dst.Blobs[id] != nil || t.added.Blobs[id] != nil {
		return nil
	}
	blob := t.blobs[id]
	if blob == nil {
		return fmt.Errorf("missing staged blob %s", id)
	}
	if err := t.stageDescriptor(t.dst.blobsDir, id, blob); err != nil {
		return err
	}
	t.added.Blobs[id] = blob
	for _, blockID := range blob.Blocks {
		if block := t.blocks[blockID]; block != nil {
			t.added.Blocks[blockID] = block
		}
	}
	return nil
}

// The transaction owns precisely the objects introduced by this source.
// Drop excluded candidates after validation, before publishing the index.
func (t *tarImport) discardUnusedBlocks() error {
	tx := t.dst.tx
	kept := make([]string, 0, len(tx.plan.Created))
	for _, key := range tx.plan.Created {
		id, block := strings.CutPrefix(key, "blocks/")
		if !block || t.added.Blocks[id] != nil {
			kept = append(kept, key)
			continue
		}
		if err := t.dst.storage.DeleteBlob(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("discarding unused block %s: %w", key, err)
		}
	}
	tx.plan.Created = kept
	return nil
}
