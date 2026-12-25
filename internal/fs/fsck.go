package fs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	p "josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

type CheckIssue struct {
	Kind, Key, Detail, Action string
}

// CheckReport holds a read-only inspection and the exact proposed repair.
// Keep the archive idle between checking and applying the plan.
type CheckReport struct {
	Issues                 []CheckIssue
	Blocks, Blobs, Entries int
	Recovered              []string
	RecreatedEntries       int
	EmptyDirectories       int

	sb           *Superblock
	indexKey     string
	newEntries   map[string]Entry
	remove       map[string]bool
	invalidPaths []string
	blocked      error
	inventory    *storage.Inventory
}

func (r *CheckReport) add(kind, key, detail, action string) {
	r.Issues = append(r.Issues, CheckIssue{kind, key, detail, action})
}

func readRawObject(b storage.BlobReader, key string) ([]byte, error) {
	reader, err := b.GetBlob(key)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(reader)
	return data, errors.Join(err, reader.Close())
}

func (r *CheckReport) readIndex() (*archiveformat.Index, error) {
	defer r.sb.trackIndexLoad()()
	reader, key, err := openStoredSuperblock(r.sb.storage)
	r.indexKey = key
	if errors.Is(err, os.ErrNotExist) {
		if err := r.sb.requireNoCatalog(); err != nil {
			return nil, err
		}
		r.add("missing", key, "archive index is absent", "rebuild from valid stored objects")
		return &archiveformat.Index{}, nil
	}
	if err != nil {
		return nil, err
	}
	index, err := r.sb.readStoredIndex(reader, key)
	if err != nil {
		return nil, err
	}

	if err := r.sb.expandSegments(index, len(r.sb.snapshots) == 0); err != nil {
		return nil, err
	}
	r.sb.Generation, r.sb.LastUpdate = index.Generation, index.LastUpdate
	for _, problem := range index.Problems {
		r.add("corrupt", path.Join(key, problem.Field), problem.Detail, "rebuild index from valid stored objects")
	}
	return index, nil
}

// CheckArchive validates all stored objects, including objects absent from the
// superblock. It never mutates storage. onCount may be nil. It receives
// the phase, completed object count, and total (-1 while discovering the layout).
func CheckArchive(options *Options, onCount func(phase string, count, total int)) (*CheckReport, error) {
	if options.ArchiveDir == "" {
		return nil, fmt.Errorf("archive-dir is required")
	}
	opts := *options
	if err := ensureStorage(&opts); err != nil {
		return nil, err
	}
	progress := func(section string, count, total int) {
		opts.Progress.Emit(p.Event{Operation: "fsck", Phase: "check", Section: section, Count: int64(count), Total: int64(total)})
		if onCount != nil {
			onCount(section, count, total)
		}
	}
	r := &CheckReport{sb: newSuperblock(&opts), newEntries: make(map[string]Entry), remove: make(map[string]bool)}
	if err := checkPending(opts.Storage); err != nil {
		if !errors.Is(err, ErrRecovery) {
			return nil, err
		}
		r.add("interrupted transaction", storage.JournalKey, err.Error(), "run recover, then rerun fsck")
		r.blocked = err
	}
	index, err := r.readIndex()
	if err != nil {
		return nil, err
	}
	historical, err := r.sb.snapshotOnly(index)
	if err != nil {
		return nil, err
	}
	reportDamage := func(key string, err error) {
		r.add("snapshot data", key, err.Error(), "restore this object from a backup")
		r.blocked = fmt.Errorf("cannot repair damaged snapshot data: %s: %w", key, err)
	}
	progress("directory layout", 0, -1)
	if err := opts.ctx().Err(); err != nil {
		return nil, err
	}
	inventory, err := storage.InspectArchive(opts.Storage)
	if err != nil {
		return nil, err
	}
	// A lost root can be recovered from self-describing object names.
	// Never combine two formats into a single repaired repository.
	haveVersion := index.HasVersion
	for _, key := range inventory.Objects {
		_, id, _ := strings.Cut(key, "/")
		if err := r.sb.observeObjectVersion(id, &haveVersion); err != nil {
			return nil, err
		}
	}
	r.inventory = inventory
	totals := make(map[string]int)
	if onCount != nil || opts.Progress != nil {
		count := len(inventory.Objects) + len(inventory.InvalidPaths) + len(inventory.EmptyDirs)
		progress("directory layout", count, count)
		for _, key := range inventory.Objects {
			if err := opts.ctx().Err(); err != nil {
				return nil, err
			}
			section, _, _ := strings.Cut(key, "/")
			totals[section]++
		}
	}
	seen := make(map[string]bool)
	for _, physical := range inventory.InvalidPaths {
		if err := opts.ctx().Err(); err != nil {
			return nil, err
		}
		r.invalidPaths = append(r.invalidPaths, physical)
		r.add("invalid layout", physical, "not a regular object at a valid storage location", "remove object without following symlinks")
		parts := strings.Split(physical, "/")
		if len(parts) == 5 && len(parts[1]) == 4 && len(parts[2]) == 4 && len(parts[3]) == 4 && (len(parts[4]) == 4 || len(parts[4]) == 52) {
			seen[parts[0]+"/"+strings.Join(parts[1:], "")] = true
		}
	}
	r.EmptyDirectories = len(inventory.EmptyDirs)
	for _, dir := range inventory.EmptyDirs {
		r.add("empty directory", dir, "contains no objects", "remove directory")
	}
	entries := make(map[string]Entry)
	for _, section := range []string{"blocks", "blobs", "entries"} {
		count := 0
		progress(section, count, totals[section])
		for _, key := range inventory.Objects {
			if err := opts.ctx().Err(); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(key, section+"/") {
				continue
			}
			if historical[key] {
				if err := r.sb.verifyObject(key); err != nil {
					reportDamage(key, err)
				}
				delete(historical, key)
				count++
				progress(section, count, totals[section])
				continue
			}
			seen[key] = true
			id := strings.TrimPrefix(key, section+"/")
			var contentErr error
			if !archiveformat.ValidID(id) {
				contentErr = &corruptObjectError{fmt.Errorf("invalid object hash %q", id)}
			} else {
				switch section {
				case "blocks":
					var block *Block
					block, contentErr = readCheckedBlock(opts.Storage, key, id)
					if contentErr == nil {
						r.sb.Blocks[id] = block
					}
				case "blobs":
					var blob *Blob
					blob, contentErr = readDescriptor(opts.Storage, key, id, parseCheckedBlob)
					if contentErr == nil {
						r.sb.Blobs[id] = blob
					}
				case "entries":
					var entry Entry
					entry, contentErr = readDescriptor(opts.Storage, key, id, parseCheckedEntry)
					if contentErr == nil {
						entries[id] = entry
					}
				}
			}
			if contentErr != nil {
				var corrupt *corruptObjectError
				if errors.As(contentErr, &corrupt) {
					r.add("corrupt", key, contentErr.Error(), "remove object")
					r.remove[key] = true
				} else if errors.Is(contentErr, os.ErrNotExist) {
					return nil, fmt.Errorf("archive changed while scanning %s; run fsck again", key)
				} else {
					return nil, fmt.Errorf("read %s: %w", key, contentErr)
				}
			}
			count++
			progress(section, count, totals[section])
		}
	}

	for key := range historical {
		reportDamage(key, os.ErrNotExist)
	}

	// A valid blob descriptor is still unusable if any data block is absent.
	for id, blob := range r.sb.Blobs {
		if err := r.sb.checkBlobReferences(blob); err != nil {
			r.add("broken blob", "blobs/"+id, err.Error(), "remove blob and referring entries")
			r.remove["blobs/"+id] = true
			delete(r.sb.Blobs, id)
		}
	}

	// Valid entry records missing from disk can be restored from the index.
	// Corrupt records on disk are deliberately not resurrected from the index.
	indexedEntries := make(map[string]Entry)
	for name, versions := range index.Entries {
		if len(versions) == 0 {
			r.add("index mismatch", r.indexKey+"/entries/"+name, "empty version group", "remove empty group")
		}
		for id, raw := range versions {
			if err := r.sb.observeObjectVersion(id, &haveVersion); err != nil {
				return nil, err
			}
			entry, err := parseIndexedEntry(name, id, raw)
			if err != nil {
				r.add("index mismatch", "entries/"+id, "invalid entry metadata in superblock: "+err.Error(), "use valid disk metadata or remove index record")
				continue
			}
			indexedEntries[id] = entry
			if disk := entries[id]; disk != nil {
				entries[id] = withPreference(disk, preferred(entry))
				if !sameEntry(entry, disk) {
					r.add("index mismatch", "entries/"+id, "disk entry differs from superblock", "use validated disk entry")
				}
			} else if !seen["entries/"+id] {
				entries[id] = entry
			}
		}
	}
	for id, entry := range entries {
		key := "entries/" + id
		if err := r.sb.checkEntryReference(entry); err != nil {
			r.add("broken entry", key, fmt.Sprintf("%q: %s", entry.GetPath(), err), "remove entry and all its index references")
			if seen[key] {
				r.remove[key] = true
			}
			delete(entries, id)
			continue
		}
		if !seen[key] {
			r.newEntries[id] = entry
			r.RecreatedEntries++
			r.add("missing entry", key, fmt.Sprintf("%q exists only in the superblock", entry.GetPath()), "recreate entry metadata from the valid index record")
		} else if indexedEntries[id] == nil {
			r.add("unindexed entry", key, fmt.Sprintf("valid stored entry for %q", entry.GetPath()), "add to superblock")
		}
	}

	for id := range indexedEntries {
		if entries[id] == nil && !seen["entries/"+id] {
			r.add("missing entry", "entries/"+id, "entry data is not recoverable", "remove index record")
		}
	}
	for _, section := range []struct {
		name    string
		indexed map[string]json.RawMessage
	}{
		{"blocks", index.Blocks}, {"blobs", index.Blobs},
	} {
		for id := range section.indexed {
			if !seen[section.name+"/"+id] {
				r.add("missing", section.name+"/"+id, "indexed object is absent from disk", "remove index record and invalid dependants")
			}
		}
	}

	for id, entry := range entries {
		if err := opts.ctx().Err(); err != nil {
			return nil, err
		}
		if r.sb.tombstones.covers(entry.GetPath()) {
			return nil, fmt.Errorf("cannot restore entry %q over a tombstone", entry.GetPath())
		}
		r.sb.addEntry(id, entry)
	}
	if err := r.recoverBlobs(entries); err != nil {
		r.blocked = err
	}
	blockRefs := make(map[string]bool)
	for id, blob := range r.sb.Blobs {
		for _, blockID := range blob.Blocks {
			blockRefs[blockID] = true
		}
		indexed, err := parseCheckedBlob(index.Blobs[id], id)
		if err != nil || !reflect.DeepEqual(indexed, blob) {
			r.add("index mismatch", "blobs/"+id, "valid disk blob is absent or different in the superblock", "rebuild blob index record")
		}
	}
	for id, block := range r.sb.Blocks {
		if !blockRefs[id] {
			r.add("unused block", "blocks/"+id, "no surviving blob references this block", "remove block")
			r.remove["blocks/"+id] = true
			delete(r.sb.Blocks, id)
			continue
		}
		indexed, err := parseCheckedBlock(index.Blocks[id], id)
		if err != nil || indexed.Size != block.Size {
			r.add("index mismatch", "blocks/"+id, "valid block differs from or is absent from the superblock", "rebuild block index record")
		}
	}
	r.Blocks, r.Blobs = len(r.sb.Blocks), len(r.sb.Blobs)
	for _, versions := range r.sb.Entries {
		r.Entries += len(versions)
	}
	sort.Slice(r.Issues, func(i, j int) bool {
		a, b := r.Issues[i], r.Issues[j]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Detail < b.Detail
	})
	if err := opts.ctx().Err(); err != nil {
		return nil, err
	}
	return r, nil
}

func sameEntry(a, b Entry) bool {
	left, _ := json.Marshal(withPreference(a, false))
	right, _ := json.Marshal(withPreference(b, false))
	return bytes.Equal(left, right)
}

func (r *CheckReport) recoverBlobs(entries map[string]Entry) error {
	refs := make(map[string]bool)
	occupied := make(map[string]bool)
	for _, entry := range entries {
		for p := entry.GetPath(); p != "."; p = path.Dir(p) {
			occupied[p] = true
		}
		if file, ok := entry.(*RegularFile); ok {
			refs[file.BlobID] = true
		}
	}
	var ids []string
	for id := range r.sb.Blobs {
		if !refs[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) > 0 && r.sb.Entries["lost+found"] != nil {
		r.add("recovery blocked", "lost+found", "an archived file or symlink occupies the recovery directory", "move or remove that entry before repairing")
		return fmt.Errorf("cannot recover orphan blobs: lost+found is an archived file or symlink")
	}
	for _, id := range ids {
		name := "lost+found/" + id
		for suffix := 1; occupied[name]; suffix++ {
			name = fmt.Sprintf("lost+found/%s-%d", id, suffix)
		}
		if r.sb.tombstones.covers(name) {
			r.add("recovery blocked", name, "recovery path is covered by a tombstone", "remove the tombstone before recovering this blob")
			return fmt.Errorf("cannot recover orphan blob at tombstoned path %q", name)
		}
		blob := r.sb.Blobs[id]
		entry := &RegularFile{Path: name, BlobID: id, FileStats: FileStats{
			Owner: "-", Group: "-", Size: blob.Size, size: blob.size, Mode: 0600, MTime: time.Now().UTC().Truncate(time.Second),
		}}
		for entries[entryID(r.sb.Version, entry)] != nil {
			entry.MTime = entry.MTime.Add(time.Second)
		}
		savedID := entryID(r.sb.Version, entry)
		entries[savedID] = entry
		r.newEntries[savedID] = entry
		delete(r.remove, "entries/"+savedID)
		r.sb.addEntry(savedID, entry)
		occupied[name] = true
		r.Recovered = append(r.Recovered, name)
		r.add("orphan blob", "blobs/"+id, "no valid entry refers to this blob", "recover as "+name)
	}
	return nil
}

func (r *CheckReport) ReadOnly() bool { return r.sb.ReadOnly() }

// Repair applies the reviewed plan, preserves the old superblock, and writes a
// complete replacement index. Failures are reported; no repair is called clean
// if object deletion or directory pruning fails.
func (r *CheckReport) Repair() (result error) {
	if err := r.sb.requireWritable(); err != nil {
		return err
	}
	if r.blocked != nil {
		return r.blocked
	}
	if r.sb.options.DryRun {
		return fmt.Errorf("cannot repair in dry-run mode")
	}
	if len(r.Issues) == 0 {
		return nil
	}
	tx, err := r.sb.beginTransaction(r.sb.options.ctx())
	if err != nil {
		return err
	}
	defer func() { result = tx.finish(result) }()
	// An overlapping writer may have staged and then rolled back objects
	// during inspection without changing the index. Reject a stale inventory.
	inventory, err := storage.InspectArchive(r.sb.storage)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(inventory, r.inventory) {
		return fmt.Errorf("repository inventory changed since inspection; run fsck again")
	}
	tx.backup = "superblock.json.gz.fsck.bak"
	tx.plan.Repair = true
	var ids []string
	for id := range r.newEntries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := r.sb.options.ctx().Err(); err != nil {
			return err
		}
		key := blobKey("entries", id)
		exists, err := storage.BlobExists(r.sb.storage, key)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%s changed since inspection; run fsck again", key)
		}
		if err := tx.work.jsonWrite("entries", id, r.newEntries[id]); err != nil {
			return fmt.Errorf("write recovered entry: %w", err)
		}
	}
	for key := range r.remove {
		tx.plan.Retire = append(tx.plan.Retire, key)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(tx.plan.Retire)))
	if err := tx.commit(); err != nil {
		return fmt.Errorf("repair: %w", err)
	}
	// Malformed physical paths are never replayed from a recovery journal.
	// Clean only the reviewed inventory, after the new index is durable.
	var errs []error
	if inspector, ok := r.sb.storage.(storage.ArchiveInspector); ok {
		for _, physical := range r.invalidPaths {
			if err := r.sb.options.ctx().Err(); err != nil {
				return err
			}
			if err := inspector.RemoveInvalidArchivePath(physical); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
		if _, err := inspector.PruneEmptyArchiveDirs(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
