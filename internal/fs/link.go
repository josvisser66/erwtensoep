package fs

import (
	"fmt"
	"os"
)

// LinkVersion gives one live regular-file version a new, independent path.
// An empty ID selects the latest version. Only the entry metadata is new.
func (sb *Superblock) LinkVersion(source, dest, id string) (result error) {
	// Use the same literal path, parent, collision and tombstone checks as
	// a single-file move with inferred parent directories.
	if _, err := sb.moveTargets([]PathMove{{Source: source, Destination: dest}}, false); err != nil {
		return err
	}
	versions := sb.Entries[source]
	if id == "" {
		id, _ = versions.Latest()
	}
	entry := versions[id]
	if entry == nil {
		return fmt.Errorf("%q: live version %q: %w", source, id, os.ErrNotExist)
	}
	file, ok := entry.(*RegularFile)
	if !ok {
		return fmt.Errorf("%q: version %s is not a regular file", source, id)
	}
	if file.Path != source || entryID(sb.Version, file) != id || sb.Blobs[file.BlobID] == nil {
		return fmt.Errorf("inconsistent entry at %q, run fsck -n before linking it", source)
	}

	linked := *file
	linked.Path = dest
	linked.Current = false // The source's tie-breaking preference is path-specific.
	newID := entryID(sb.Version, &linked)
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return err
	}
	defer func() { result = tx.finish(result) }()
	// A snapshot may already retain this exact descriptor at dest.
	if err := (&mergeStage{dst: tx.work}).stageDescriptor(sb.entriesDir, newID, &linked); err != nil {
		return err
	}
	tx.detachEntries()
	tx.work.addEntry(newID, &linked)
	return tx.commit()
}
