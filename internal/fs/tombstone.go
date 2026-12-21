package fs

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

// Marker names are literal archive paths. Walk only component boundaries, so
// a marker for "a/b" covers "a/b/file" without matching "a/backup".
type pathSet map[string]bool

func (paths pathSet) covers(name string) bool {
	if len(paths) == 0 {
		return false
	}
	for !paths[name] {
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return false
		}
		name = name[:i]
	}
	return true
}

// Tombstones returns a stable list for both index formats and rule exports.
func (sb *Superblock) Tombstones() []string {
	return slices.Sorted(maps.Keys(sb.tombstones))
}

type TombstoneReport struct {
	Markers, Versions, Snapshots int
}

// PreviewTombstones counts the same versions and snapshots as placement
// without changing the open session's options or acquiring a writer lock.
func (sb *Superblock) PreviewTombstones(names []string) (TombstoneReport, error) {
	preview, opts := *sb, *sb.options
	opts.DryRun = true
	preview.options = &opts
	return preview.ChangeTombstones(names, false)
}

// ChangeTombstones makes marker changes, history edits and object retirement
// one transaction. Removing a marker never reconstructs deleted history.
func (sb *Superblock) ChangeTombstones(names []string, remove bool) (report TombstoneReport, result error) {
	if err := sb.requireWritable(); err != nil {
		return report, err
	}
	if len(names) == 0 {
		return report, errors.New("specify at least one tombstone path")
	}
	paths := make(pathSet)
	maps.Copy(paths, sb.tombstones)
	for _, raw := range names {
		name := strings.TrimSuffix(raw, "/")
		if !archiveformat.ValidPath(name) {
			return report, fmt.Errorf("invalid tombstone path %q", raw)
		}
		if remove {
			delete(paths, name)
		} else {
			paths[name] = true
		}
	}
	if remove {
		report.Markers = len(sb.tombstones) - len(paths)
	} else {
		report.Markers = len(paths) - len(sb.tombstones)
	}
	if report.Markers == 0 {
		return report, nil
	}

	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return report, err
	}
	defer func() { result = tx.finish(result) }()
	w := tx.work
	w.tombstones = paths
	tx.catalogOnly = true
	if !remove {
		candidates := make(pathSet)
		w.Entries = maps.Clone(sb.Entries)
		changed, err := w.excludePaths(paths, candidates)
		if err != nil {
			return report, err
		}
		tx.catalogOnly = !changed
		w.snapshots, report.Snapshots, err = w.filterSnapshots(sb, candidates, nil)
		if err != nil {
			return report, err
		}
		// The same version may occur in many snapshots. Count it only once.
		// commit protects all remaining snapshot references before deletion.
		w.eachObject(func(key string) { delete(candidates, key) })
		for key := range candidates {
			if strings.HasPrefix(key, "entries/") {
				report.Versions++
			}
			tx.plan.Retire = append(tx.plan.Retire, key)
		}
	}
	if sb.options.DryRun {
		return report, nil
	}
	return report, tx.commit()
}

// Filter each distinct historical graph once, retaining the names and dates
// of all snapshots that share it. Placement records retirement candidates.
// Replication collects only the donor objects still needed at the destination.
func (dst *Superblock) filterSnapshots(src *Superblock, candidates pathSet, transfers objectSet) (map[string]snapshotRecord, int, error) {
	catalog := maps.Clone(src.snapshots)
	shared := *src
	shared.cache = newCache(src.options)
	// A nil replacement means the original segments can be used as-is.
	seen := make(map[string]map[string]string)
	affected := 0
	for name, record := range src.snapshots {
		id := viewID(record.Segments)
		next, done := seen[id]
		if !done {
			view, err := shared.snapshotView(name)
			if err != nil {
				return nil, 0, err
			}
			changed, err := view.excludePaths(dst.tombstones, candidates)
			if err != nil {
				return nil, 0, err
			}
			if changed {
				next = make(map[string]string)
				// For replication previews we still need the resulting IDs to
				// detect name conflicts, but stageSection skips physical writes.
				if !dst.options.DryRun || transfers != nil {
					if err := dst.stageRecords(next, view, &removalPlan{}); err != nil {
						return nil, 0, err
					}
				}
				view.segments = nil // Filtered segments are generated locally.
			}
			if transfers != nil {
				transfers.include(view)
			}
			seen[id] = next
		}
		if next != nil {
			affected++
			record.Segments = next
			catalog[name] = record
		}
	}
	return catalog, affected, nil
}

// Only operate on detached maps. Track possible deletions without assuming
// that content is exclusive to the paths being removed.
func (view *Superblock) excludePaths(paths pathSet, candidates pathSet) (bool, error) {
	changed := false
	for name, versions := range view.Entries {
		if err := view.options.ctx().Err(); err != nil {
			return false, err
		}
		if !paths.covers(name) {
			continue
		}
		changed = true
		delete(view.Entries, name)
		if candidates == nil {
			continue
		}
		for id, e := range versions {
			candidates["entries/"+id] = true
			if file, ok := e.(*RegularFile); ok {
				candidates["blobs/"+file.BlobID] = true
				for _, block := range view.Blobs[file.BlobID].Blocks {
					candidates["blocks/"+block] = true
				}
			}
		}
	}
	if changed {
		view.retainReferencedData()
	}
	return changed, nil
}
