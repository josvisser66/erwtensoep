package fs

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

type MaintenanceReport struct {
	Versions, Snapshots, Objects int
	Bytes                        int64
}

func (r *MaintenanceReport) account(b storage.Backend, key string) error {
	n, err := storage.BlobSize(b, key)
	if err != nil {
		return err
	}
	r.Objects++
	r.Bytes += n
	return nil
}

// Collect only canonical immutable keys. Protect every readable root, even
// when its file data has already been released. An ambiguous root stops GC.
func (sb *Superblock) Collect() (report MaintenanceReport, result error) {
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return report, err
	}
	defer func() { result = tx.finish(result) }()
	if err := checkPending(sb.storage); err != nil {
		return report, err
	}
	protected, err := sb.reachable()
	if err != nil {
		return report, err
	}
	repo := Repository{options: *sb.options}
	for _, name := range indexNames[1:] {
		exists, err := storage.BlobExists(sb.storage, indexFiles[name])
		if err != nil {
			return report, err
		}
		if !exists {
			continue
		}
		other, _, err := repo.candidate(name)
		if err != nil {
			return report, fmt.Errorf("cannot establish references of %s index: %w", name, err)
		}
		otherSet, err := other.reachable()
		if err != nil {
			return report, err
		}
		maps.Copy(protected, otherSet)
	}
	var orphan []string
	for _, prefix := range []string{"index/", "entries/", "blobs/", "blocks/"} {
		err := storage.StreamKeys(sb.storage, prefix, func(key string) error {
			if err := sb.options.ctx().Err(); err != nil {
				return err
			}
			if protected[key] != nil {
				return nil
			}
			id, ok := strings.CutPrefix(key, prefix)
			if !ok {
				return errors.New("unexpected storage prefix")
			}
			if prefix == "index/" {
				id = strings.TrimPrefix(id, "snapshots/")
				if !archiveformat.ValidIDFor(archiveformat.SegmentedVersion, id) {
					return nil
				}
			} else if !archiveformat.ValidIDFor(sb.Version, id) {
				return nil
			}
			if err := report.account(sb.storage, key); err != nil {
				return err
			}
			orphan = append(orphan, key)
			return nil
		})
		if err != nil {
			return report, err
		}
	}
	if sb.options.DryRun || len(orphan) == 0 {
		return report, nil
	}
	if _, err := tx.current(false); err != nil {
		return report, err
	}
	// Every deletion is independent and idempotent. Recompute the set on
	// retry rather than replaying a stale list from a prior generation.
	if batch, ok := storage.BatchDeletion(sb.storage); ok {
		for len(orphan) > 0 {
			if err := tx.ctx.Err(); err != nil {
				return report, err
			}
			if err := tx.lock.Check(); err != nil {
				return report, err
			}
			n := min(1000, len(orphan))
			err := batch.DeleteBatch(orphan[:n])
			if errors.Is(err, errors.ErrUnsupported) {
				break
			}
			if err != nil {
				return report, err
			}
			orphan = orphan[n:]
		}
	}
	return report, deleteWithProgress(tx.ctx, sb.storage, orphan, sb.options.Progress, "gc")
}

type Retention struct {
	KeepLast, KeepSnapshots int // -1 disables a policy
	Before                  time.Time
}

// Rebuild the graph after removing entries. Data shared with another
// retained version stays reachable even if it occurs under a different name.
func (sb *Superblock) retainReferencedData() {
	blobs, blocks := sb.Blobs, sb.Blocks
	sb.Blobs = make(map[string]*Blob)
	sb.Blocks = make(map[string]*Block)
	sb.refsValid = false
	for _, versions := range sb.Entries {
		for _, e := range versions {
			file, ok := e.(*RegularFile)
			if !ok || sb.Blobs[file.BlobID] != nil {
				continue
			}
			blob := blobs[file.BlobID]
			sb.Blobs[file.BlobID] = blob
			for _, id := range blob.Blocks {
				sb.Blocks[id] = blocks[id]
			}
		}
	}
}

func (sb *Superblock) Prune(p Retention) (report MaintenanceReport, result error) {
	if p.KeepLast == 0 || p.KeepLast < -1 || p.KeepSnapshots < -1 || p.KeepLast < 0 && p.KeepSnapshots < 0 {
		return report, errors.New("set --keep-last to at least 1 or --keep-snapshots to a nonnegative count")
	}
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return report, err
	}
	defer func() { result = tx.finish(result) }()
	w := tx.work
	w.Entries = maps.Clone(sb.Entries)
	w.snapshots = maps.Clone(sb.snapshots)
	eligible := func(t time.Time) bool { return p.Before.IsZero() || t.Before(p.Before) }
	if p.KeepSnapshots >= 0 {
		items := sb.Snapshots()
		slices.SortFunc(items, func(a, b SnapshotInfo) int {
			if n := b.Created.Compare(a.Created); n != 0 {
				return n
			}
			return cmp.Compare(a.Name, b.Name)
		})
		for _, item := range items[min(p.KeepSnapshots, len(items)):] {
			if eligible(item.Created) {
				delete(w.snapshots, item.Name)
				report.Snapshots++
			}
		}
	}
	if p.KeepLast > 0 {
		for name, versions := range sb.Entries {
			if err := tx.ctx.Err(); err != nil {
				return report, err
			}
			if len(versions) <= p.KeepLast {
				continue
			}
			keys := slices.Collect(maps.Keys(versions))
			slices.SortFunc(keys, func(a, b string) int { return CompareVersions(versions[b], b, versions[a], a) })
			remaining := maps.Clone(versions)
			for _, id := range keys[p.KeepLast:] {
				if eligible(versions[id].GetFileStats().MTime) {
					delete(remaining, id)
					report.Versions++
				}
			}
			w.Entries[name] = remaining
		}
	}
	if report.Versions+report.Snapshots == 0 {
		return report, nil
	}
	w.retainReferencedData()
	old, err := sb.reachable()
	if err != nil {
		return report, err
	}
	keep, err := w.reachable()
	if err != nil {
		return report, err
	}
	for key := range old {
		if strings.HasPrefix(key, "index/") || keep[key] != nil {
			continue
		}
		if err := report.account(sb.storage, key); err != nil {
			return report, err
		}
		tx.plan.Retire = append(tx.plan.Retire, key)
	}
	if sb.options.DryRun {
		return report, nil
	}
	return report, tx.commit()
}
