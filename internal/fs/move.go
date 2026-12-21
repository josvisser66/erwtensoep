package fs

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"sort"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// PathEntries selects literal names; a directory selects only its descendants.
// A file and an inferred directory with the same name are independent.
func (sb *Superblock) PathEntries(name string, directory bool) []string {
	if !directory {
		if len(sb.Entries[name]) != 0 {
			return []string{name}
		}
		return nil
	}
	var names []string
	for p := range sb.Entries {
		if strings.HasPrefix(p, name+"/") {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	return names
}

// MovePath renames all versions of a file, symlink or inferred directory.
// Entry IDs include the path, so persist new descriptors before switching the
// index, then retire the old descriptors. Blobs and blocks are shared as before.
func (sb *Superblock) MovePath(source, dest string, directory bool) (result error) {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	for _, name := range []string{source, dest} {
		if !archiveformat.ValidPath(name) {
			return fmt.Errorf("invalid archive path %q", name)
		}
	}
	if source == dest || (directory && strings.HasPrefix(dest, source+"/")) {
		return errors.New("choose a different destination outside the selected entry")
	}
	names := sb.PathEntries(source, directory)
	if len(names) == 0 {
		return fmt.Errorf("%q: %w", source, os.ErrNotExist)
	}
	parent := path.Dir(dest)
	parentExists := parent == "."
	for p := range sb.Entries {
		if p == dest || strings.HasPrefix(p, dest+"/") {
			return fmt.Errorf("destination %q already exists", dest)
		}
		if strings.HasPrefix(p, parent+"/") {
			parentExists = true
		}
	}
	if !parentExists {
		return fmt.Errorf("destination directory %q does not exist", parent)
	}

	next := maps.Clone(sb.Entries)
	newRecords := make(map[string]Entry)
	var oldIDs []string
	for _, name := range names {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		target := dest + strings.TrimPrefix(name, source)
		if sb.tombstones.covers(target) {
			return fmt.Errorf("destination %q is blocked by a tombstone", target)
		}
		versions := make(Versions, len(sb.Entries[name]))
		for id, original := range sb.Entries[name] {
			var moved Entry
			switch e := original.(type) {
			case *RegularFile:
				copy := *e
				copy.Path = target
				moved = &copy
			case *Symlink:
				copy := *e
				copy.Path = target
				moved = &copy
			default:
				return fmt.Errorf("%q: unknown entry type", name)
			}
			if original.GetPath() != name || entryID(sb.Version, original) != id {
				return fmt.Errorf("inconsistent entry at %q; run fsck -n before moving it", name)
			}
			newID := entryID(sb.Version, moved)
			if _, exists := newRecords[newID]; exists {
				return fmt.Errorf("conflicting destination entry ID %s", newID)
			}
			newRecords[newID] = moved
			versions[newID] = moved
			oldIDs = append(oldIDs, id)
		}
		delete(next, name)
		next[target] = versions
	}
	if sb.options.DryRun {
		return nil
	}

	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return err
	}
	defer func() { result = tx.finish(result) }()
	var count int64
	var pinned map[string]bool
	for id, entry := range newRecords {
		count++
		sb.options.Progress.Emit(progress.Event{Operation: "move", Phase: "move", Path: entry.GetPath(), Count: count, Total: int64(len(newRecords))})
		if err := tx.ctx.Err(); err != nil {
			return err
		}
		// Do not overwrite an unindexed object or take ownership of it.
		key := blobKey(sb.entriesDir, id)
		exists, err := storage.BlobExists(sb.storage, key)
		if err != nil {
			return err
		}
		if exists {
			// A previous move can have left exactly this descriptor pinned.
			// Scan each snapshot at most once, even for a directory move.
			if pinned == nil && len(sb.snapshots) > 0 {
				pinned = make(map[string]bool)
				if err := sb.visitSnapshots(func(view *Superblock) {
					for _, versions := range view.Entries {
						for oldID := range versions {
							if newRecords[oldID] != nil {
								pinned[oldID] = true
							}
						}
					}
				}); err != nil {
					return err
				}
			}
			if pinned[id] {
				if err := (&mergeStage{dst: tx.work}).stageDescriptor(sb.entriesDir, id, entry); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("destination entry object %s already exists", id)
		}
		if err := tx.work.jsonWrite(sb.entriesDir, id, entry); err != nil {
			return err
		}
	}
	tx.work.Entries = next
	for _, id := range oldIDs {
		tx.plan.Retire = append(tx.plan.Retire, blobKey(sb.entriesDir, id))
	}
	return tx.commit()
}
