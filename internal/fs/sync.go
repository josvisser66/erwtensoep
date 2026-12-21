package fs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"josvisser.nl/erwtensoep/internal/storage"
)

type SyncReport struct {
	Entries, Blobs, Blocks, Segments, Snapshots int
	Bytes                                       int64
}

func (r *SyncReport) add(key string, n int64) {
	switch {
	case strings.HasPrefix(key, "entries/"):
		r.Entries++
	case strings.HasPrefix(key, "blobs/"):
		r.Blobs++
	case strings.HasPrefix(key, "blocks/"):
		r.Blocks++
	default:
		r.Segments++
	}
	r.Bytes += n
}

type singleObject struct {
	data []byte
}

func (s singleObject) GetBlob(string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.data)), nil
}

func checkedBytes(b storage.BlobReader, key string, expected any) ([]byte, error) {
	r, err := b.GetBlob(key)
	if err != nil {
		return nil, err
	}
	var reader io.Reader = r
	if strings.HasPrefix(key, "blocks/") {
		reader = io.LimitReader(r, (2<<20)+1)
	}
	data, err := io.ReadAll(reader)
	if err = errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	if strings.HasPrefix(key, "blocks/") && len(data) > 2<<20 {
		return nil, errors.New("excessive stored block size")
	}
	if err := checkObject(singleObject{data: data}, key, expected); err != nil {
		return nil, err
	}
	return data, nil
}

func repairable(err error) bool {
	var corrupt *corruptObjectError
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, storage.ErrAuthentication) || errors.As(err, &corrupt)
}

// An authenticated live root supplies the segment digests. If an immutable
// segment is damaged, use a matching donor segment while building the plan.
// Never substitute the donor's root, key header or transaction journal.
type repairView struct {
	storage.Backend
	donor storage.Backend
}

func (v repairView) GetBlob(key string) (io.ReadCloser, error) {
	if !strings.HasPrefix(key, "index/") {
		return v.Backend.GetBlob(key)
	}
	id := key[strings.LastIndexByte(key, '/')+1:]
	data, err := checkedBytes(v.Backend, key, id)
	if repairable(err) {
		data, err = checkedBytes(v.donor, key, id)
	}
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func openPair(dst, src *Options) error {
	src.ReadOnly = true
	src.Mode = OpenExisting
	src.Context = dst.Context
	if err := ensureStorage(dst); err != nil {
		return err
	}
	if storage.IsReadOnly(dst.Storage) {
		return storage.ErrReadOnly
	}
	if err := ensureStorage(src); err != nil {
		return fmt.Errorf("source: %w", err)
	}
	if err := storage.CheckMigrationRoots(dst.Storage, src.Storage); err != nil {
		return err
	}
	if err := checkPending(src.Storage); err != nil {
		return fmt.Errorf("source: %w", err)
	}
	return checkPending(dst.Storage)
}

func unchanged(src *Superblock) error {
	state, err := readIndexState(src.storage, false)
	if err != nil {
		return err
	}
	if state.id != src.indexID {
		return fmt.Errorf("source: %w", ErrChanged)
	}
	return checkPending(src.storage)
}

// Heal repairs individual immutable objects. Validate the entire proposed
// set first, then recheck each replacement from the exact bytes installed.
// Each replacement is atomic and resumable. Healthy objects are untouched.
func Heal(dst, src Options) (report SyncReport, result error) {
	dst.Mode = OpenExisting
	if err := openPair(&dst, &src); err != nil {
		return report, err
	}
	source, err := loadSuperblock(&src)
	if err != nil {
		return report, err
	}
	opt := dst
	opt.Storage = repairView{dst.Storage, src.Storage}
	target, err := loadSuperblock(&opt)
	if err != nil {
		return report, err
	}
	if source.Version != target.Version {
		return report, errors.New("heal requires matching archive formats")
	}
	objects, err := target.reachable()
	if err != nil {
		return report, err
	}
	target.storage = dst.Storage
	tx, err := target.beginTransaction(dst.ctx())
	if err != nil {
		return report, err
	}
	defer func() { result = tx.finish(result) }()
	var fixes []string
	for key, expected := range objects {
		if err := dst.ctx().Err(); err != nil {
			return report, err
		}
		problem := checkObject(dst.Storage, key, expected)
		if problem == nil {
			continue
		}
		if !repairable(problem) {
			return report, fmt.Errorf("inspect %s: %w", key, problem)
		}
		data, err := checkedBytes(src.Storage, key, expected)
		if err != nil {
			return report, fmt.Errorf("no valid replacement for %s: %w", key, err)
		}
		fixes = append(fixes, key)
		report.add(key, int64(len(data)))
	}
	if dst.DryRun || len(fixes) == 0 {
		return report, nil
	}
	if err := unchanged(source); err != nil {
		return report, err
	}
	if _, err := tx.current(false); err != nil {
		return report, err
	}
	for _, key := range fixes {
		if err := tx.ctx.Err(); err != nil {
			return report, err
		}
		data, err := checkedBytes(src.Storage, key, objects[key])
		if err != nil {
			return report, err
		}
		if err := dst.Storage.PutBlob(key, data); err != nil {
			return report, err
		}
		if err := checkObject(dst.Storage, key, objects[key]); err != nil {
			return report, err
		}
	}
	return report, nil
}

// Filter the private source view before transfer planning. An original
// snapshot segment can contain excluded records, so build its replacement
// at the destination and transfer only objects the filtered view references.
func (src *Superblock) replicationObjects(dst *Superblock) (objectSet, error) {
	if len(dst.tombstones) == 0 {
		return src.reachable()
	}
	if _, err := src.excludePaths(dst.tombstones, nil); err != nil {
		return nil, err
	}
	objects := make(objectSet)
	objects.include(src)
	catalog, _, err := dst.filterSnapshots(src, nil, objects)
	if err != nil {
		return nil, err
	}
	src.snapshots = catalog
	return objects, nil
}

// Replicate is additive. Preserve destination-only versions and snapshots,
// import source-only history, and never replace a conflicting named view.
func Replicate(dst, src Options) (report SyncReport, result error) {
	if err := openPair(&dst, &src); err != nil {
		return report, err
	}
	source, err := loadSuperblock(&src)
	if err != nil {
		return report, err
	}
	target, err := loadSuperblock(&dst)
	if err != nil {
		return report, err
	}
	if !target.readFromDisk {
		if err := storage.RequireEmptyDestination(target.storage); err != nil {
			return report, err
		}
		target.Version = source.Version
	}
	if source.Version != target.Version {
		return report, errors.New("replication requires matching archive formats")
	}
	tx, err := target.beginTransaction(dst.ctx())
	if err != nil {
		return report, err
	}
	defer func() { result = tx.finish(result) }()
	tx.detach()
	w := tx.work
	objects, err := source.replicationObjects(w)
	if err != nil {
		return report, err
	}
	if !target.readFromDisk {
		w.tombstones = source.tombstones
	}
	w.snapshots = maps.Clone(target.snapshots)
	if w.snapshots == nil {
		w.snapshots = make(map[string]snapshotRecord)
	}
	for name, record := range source.snapshots {
		if old, exists := w.snapshots[name]; exists {
			if !old.Created.Equal(record.Created) || viewID(old.Segments) != viewID(record.Segments) {
				return report, fmt.Errorf("conflicting snapshot %q", name)
			}
			continue
		}
		w.snapshots[name] = record
		report.Snapshots++
	}
	m := repoMerge{mergeStage: mergeStage{dst: w}, src: source}
	if err := m.plan(); err != nil {
		return report, err
	}
	// Build the union catalog locally. Only historical segments must be
	// transferred verbatim; live segments are regenerated on publication.
	historic := make(map[string]bool)
	for _, r := range source.snapshots {
		for _, id := range r.Segments {
			historic["index/"+id] = true
		}
	}
	existing, err := target.reachable()
	if err != nil {
		return report, err
	}
	for key, expected := range objects {
		if err := tx.ctx.Err(); err != nil {
			return report, err
		}
		if strings.HasPrefix(key, "index/") && !historic[key] {
			continue
		}
		if current := existing[key]; current != nil {
			if a, ok := current.(Entry); ok && !sameEntry(a, expected.(Entry)) {
				return report, fmt.Errorf("conflicting entry %s", key)
			}
			continue
		}
		exists, err := storage.BlobExists(w.storage, key)
		if err != nil {
			return report, err
		}
		if exists {
			if err := checkObject(w.storage, key, expected); err != nil {
				return report, fmt.Errorf("destination %s: %w", key, err)
			}
			continue
		}
		data, err := checkedBytes(src.Storage, key, expected)
		if err != nil {
			return report, fmt.Errorf("source %s: %w", key, err)
		}
		report.add(key, int64(len(data)))
		if dst.DryRun {
			continue
		}
		if err := tx.track(key); err != nil {
			return report, err
		}
		if err := w.storage.PutBlob(key, data); err != nil {
			return report, err
		}
	}
	maps.Copy(w.Blocks, source.Blocks)
	maps.Copy(w.Blobs, source.Blobs)
	for _, v := range m.entries {
		w.addEntry(v.id, v.entry)
	}
	// A source can reselect a saved payload without creating any object.
	// Match its tie-break preference when both repositories have the same
	// version set, leaving a divergent destination's selection undisturbed.
	preferenceChanged := false
	for name, versions := range source.Entries {
		if len(versions) != len(w.Entries[name]) {
			continue
		}
		for id, entry := range versions {
			old := w.Entries[name][id]
			if updated := withPreference(old, preferred(entry)); updated != old {
				w.addEntry(id, updated)
				preferenceChanged = true
			}
		}
	}
	if err := unchanged(source); err != nil {
		return report, err
	}
	if dst.DryRun || !preferenceChanged && target.readFromDisk && len(m.entries) == 0 && report.Snapshots == 0 && report.Bytes == 0 {
		return report, nil
	}
	return report, tx.commit()
}
