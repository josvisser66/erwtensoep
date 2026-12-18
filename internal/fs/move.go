package fs

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"sort"
	"strings"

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
func (sb *Superblock) MovePath(source, dest string, directory bool) error {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	for _, name := range []string{source, dest} {
		if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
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
		target := dest + strings.TrimPrefix(name, source)
		versions := make(map[string]interface{}, len(sb.Entries[name]))
		for id, v := range sb.Entries[name] {
			var moved Entry
			switch e := v.(type) {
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
			original := v.(Entry)
			if original.GetPath() != name || original.hash() != id {
				return fmt.Errorf("inconsistent entry at %q; run fsck -n before moving it", name)
			}
			newID := moved.hash()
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

	removeRecords := func(ids []string) error {
		var failures []error
		for _, id := range ids {
			if err := sb.storage.DeleteBlob(blobKey(sb.entriesDir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("cleaning up entry %s: %w", id, err))
			}
		}
		return errors.Join(failures...)
	}
	var staged []string
	for id, entry := range newRecords {
		// An orphan or a hash collision must never be overwritten or removed
		// during rollback. Like other archive writers, this requires exclusive use.
		_, err := storage.BlobSize(sb.storage, blobKey(sb.entriesDir, id))
		if err == nil {
			err = fmt.Errorf("destination entry object %s already exists", id)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return errors.Join(err, removeRecords(staged))
		}
		staged = append(staged, id)
		if err := sb.jsonWrite(sb.entriesDir, id, entry); err != nil {
			return errors.Join(err, removeRecords(staged))
		}
	}
	previous, generation, updated := sb.Entries, sb.Generation, sb.LastUpdate
	sb.Entries = next
	if err := sb.Write(); err != nil {
		sb.Entries, sb.Generation, sb.LastUpdate = previous, generation, updated
		// A remote PUT can succeed even if its response is lost. Discard staged
		// descriptors only after confirming the previous index is still active.
		current, readErr := GetSuperblock(sb.options)
		if readErr == nil && current.Generation == generation && current.LastUpdate.Equal(updated) {
			return errors.Join(err, removeRecords(staged))
		}
		return errors.Join(fmt.Errorf("could not confirm move; reopen the archive and run fsck -n: %w", err), readErr)
	}
	if err := removeRecords(oldIDs); err != nil {
		return fmt.Errorf("move saved; old entry cleanup failed: %w", err)
	}
	return nil
}
