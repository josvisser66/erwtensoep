package fs

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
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
	slices.Sort(names)
	return names
}

// PathMove names a literal file or symlink, or the descendants of a directory.
type PathMove struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Directory   bool   `json:"directory,omitempty"`
}

// MovePath keeps the file manager's requirement that the parent already exists.
func (sb *Superblock) MovePath(source, dest string, directory bool) error {
	moves := []PathMove{{source, dest, directory}}
	targets, err := sb.moveTargets(moves, true)
	if err != nil {
		return err
	}
	return sb.moveEntries(targets, "")
}

// MovePlan holds only the original operands and the identity of the published
// index. A caller can preview, release the index and reopen it before applying.
type MovePlan struct {
	Paths, Versions   int
	moves             []PathMove
	snapshot, indexID string
}

// PlanMoves validates a batch against one live tree. Missing parent directories
// are inferred from the new paths. Nothing is written, including the snapshot.
func (sb *Superblock) PlanMoves(moves []PathMove, snapshot string) (*MovePlan, error) {
	if snapshot != "" {
		if err := sb.checkSnapshotChange(snapshot, false); err != nil {
			return nil, err
		}
	}
	targets, err := sb.moveTargets(moves, false)
	if err != nil {
		return nil, err
	}
	plan := &MovePlan{Paths: len(targets), moves: slices.Clone(moves), snapshot: snapshot, indexID: sb.indexID}
	for name := range targets {
		plan.Versions += len(sb.Entries[name])
	}
	return plan, nil
}

// ApplyMoves publishes the complete batch and optional pre-move snapshot in
// one transaction. beginTransaction rechecks the index under the writer lock.
func (sb *Superblock) ApplyMoves(plan *MovePlan) error {
	if plan == nil || plan.indexID != sb.indexID {
		return ErrChanged
	}
	targets, err := sb.moveTargets(plan.moves, false)
	if err != nil {
		return err
	}
	return sb.moveEntries(targets, plan.snapshot)
}

// Moves and hard links can infer new parent directories, but an existing
// file or another destination in the same batch cannot be a parent.
func (sb *Superblock) checkDestinationParents(destinations pathSet) error {
	for dest := range destinations {
		for dir := path.Dir(dest); dir != "."; dir = path.Dir(dir) {
			if destinations[dir] || len(sb.Entries[dir]) != 0 {
				return fmt.Errorf("destination %q conflicts with parent %q", dest, dir)
			}
		}
	}
	return nil
}

func (sb *Superblock) moveTargets(moves []PathMove, existingParent bool) (map[string]string, error) {
	if err := sb.requireWritable(); err != nil {
		return nil, err
	}
	if len(moves) == 0 {
		return nil, errors.New("at least one move is required")
	}
	destinations := make(pathSet)
	sources := make(map[string]int)
	for i, m := range moves {
		for _, name := range []string{m.Source, m.Destination} {
			if !archiveformat.ValidPath(name) {
				return nil, fmt.Errorf("invalid archive path %q", name)
			}
		}
		if m.Source == m.Destination || (m.Directory && strings.HasPrefix(m.Destination, m.Source+"/")) {
			return nil, errors.New("choose a different destination outside the selected entry")
		}
		if destinations[m.Destination] {
			return nil, fmt.Errorf("duplicate destination %q", m.Destination)
		}
		destinations[m.Destination] = true
		source := m.Source
		if m.Directory {
			source += "/"
		}
		if _, exists := sources[source]; exists {
			return nil, fmt.Errorf("duplicate source %q", source)
		}
		sources[source] = i
	}
	if !existingParent {
		if err := sb.checkDestinationParents(destinations); err != nil {
			return nil, err
		}
	}

	// Match the exact name and all directory prefixes in one pass over the
	// index, regardless of how many subtrees the batch moves.
	parent := path.Dir(moves[0].Destination)
	parentExists := parent == "."
	matched := make([]bool, len(moves))
	targets := make(map[string]string)
	for name := range sb.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		if destinations.covers(name) {
			return nil, fmt.Errorf("destination conflicts with existing path %q", name)
		}
		if existingParent && strings.HasPrefix(name, parent+"/") {
			parentExists = true
		}
		i, found := sources[name]
		for pos, c := range name {
			if c != '/' {
				continue
			}
			if j, ok := sources[name[:pos+1]]; ok {
				if found {
					return nil, fmt.Errorf("overlapping sources select %q twice", name)
				}
				i, found = j, true
			}
		}
		if !found {
			continue
		}
		matched[i] = true
		m := moves[i]
		target := m.Destination + name[len(m.Source):]
		if sb.tombstones.covers(target) {
			return nil, fmt.Errorf("destination %q is blocked by a tombstone", target)
		}
		targets[name] = target
	}
	if existingParent && !parentExists {
		return nil, fmt.Errorf("destination directory %q does not exist", parent)
	}
	for i, ok := range matched {
		if !ok {
			return nil, fmt.Errorf("%q: %w", moves[i].Source, os.ErrNotExist)
		}
	}
	return targets, nil
}

// Entry IDs include the path, so persist new descriptors before switching the
// index, then retire the old descriptors. Blobs and blocks are shared as before.
func (sb *Superblock) moveEntries(targets map[string]string, snapshot string) (result error) {
	next := maps.Clone(sb.Entries)
	newRecords := make(map[string]Entry)
	var oldIDs []string
	for name, target := range targets {
		if err := sb.options.ctx().Err(); err != nil {
			return err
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
			if snapshot == "" {
				oldIDs = append(oldIDs, id)
			}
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
	if snapshot != "" {
		// Every old descriptor remains pinned by this snapshot.
		tx.captureSnapshot(snapshot)
	} else {
		for _, id := range oldIDs {
			tx.plan.Retire = append(tx.plan.Retire, blobKey(sb.entriesDir, id))
		}
	}
	return tx.commit()
}
