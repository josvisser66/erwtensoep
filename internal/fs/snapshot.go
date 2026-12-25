package fs

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

// The catalog is an immutable extra segment. Readers predating snapshots
// reject this reserved slot instead of treating retained data as garbage.
const (
	snapshotSlot  = "snapshots/0"
	catalogPrefix = "index/snapshots/"
)

func segmentKey(slot, digest string) string {
	if slot == snapshotSlot {
		return catalogPrefix + digest
	}
	return "index/" + digest
}

// An unindexed historical entry is indistinguishable from a live one if
// the manifest is lost. Even a superseded catalog is reason to stop rather
// than silently promote deleted paths or lose the user's restore points.
func (sb *Superblock) requireNoCatalog() error {
	return sb.storage.ListBlobs(catalogPrefix, func(string) error {
		return errors.New("snapshot history found without a valid manifest: restore the original superblock before rebuilding or writing")
	})
}

type snapshotRecord struct {
	Generation int               `json:"generation"`
	Created    time.Time         `json:"created"`
	LastUpdate time.Time         `json:"last_update"`
	Segments   map[string]string `json:"segments"`
}

type SnapshotInfo struct {
	Name       string
	Generation int
	Created    time.Time
}

func validSnapshotName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) &&
		strings.TrimSpace(name) == name && !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (sb *Superblock) loadCatalog() error {
	records, err := readSegment[snapshotRecord](sb, snapshotSlot)
	if err != nil {
		return fmt.Errorf("snapshot catalog: %w", err)
	}
	for name, r := range records {
		if !validSnapshotName(name) || r.Segments == nil || r.Generation < 1 || r.Created.IsZero() || r.LastUpdate.IsZero() {
			return fmt.Errorf("invalid snapshot record %q", name)
		}
		if _, nested := r.Segments[snapshotSlot]; nested {
			return fmt.Errorf("nested snapshot catalog in %q", name)
		}
		if err := validateManifest(r.Segments); err != nil {
			return fmt.Errorf("snapshot %q: %w", name, err)
		}
	}
	sb.snapshots = records
	return nil
}

// No historical view can reach a writer, even through the interactive tools.
func (sb *Superblock) selectSnapshot(idx *archiveformat.Index, name string) error {
	r, ok := sb.snapshots[name]
	if !ok {
		return fmt.Errorf("snapshot %q does not exist", name)
	}
	sb.storage = storage.AsReadOnly(sb.storage)
	sb.segments = r.Segments
	sb.directories = nil // Snapshot records never duplicate the live directory hints.
	idx.Segments, idx.LastUpdate, idx.Generation = r.Segments, r.LastUpdate, r.Generation
	sb.historical = true
	return nil
}

func (sb *Superblock) snapshotView(name string) (*Superblock, error) {
	view := newSuperblock(sb.options)
	view.cache = sb.cache
	view.tombstones = sb.tombstones
	view.Version, view.storage, view.snapshots = sb.Version, sb.storage, sb.snapshots
	idx := &archiveformat.Index{Version: sb.Version}
	if err := view.selectSnapshot(idx, name); err != nil {
		return nil, err
	}
	defer view.trackIndexLoad()()
	if err := view.loadRecords(idx); err != nil {
		return nil, err
	}
	return view, nil
}

func (sb *Superblock) Snapshots() []SnapshotInfo {
	var infos []SnapshotInfo
	for _, name := range slices.Sorted(maps.Keys(sb.snapshots)) {
		r := sb.snapshots[name]
		infos = append(infos, SnapshotInfo{name, r.Generation, r.Created})
	}
	return infos
}

func (sb *Superblock) CreateSnapshot(name string) error { return sb.changeSnapshot(name, false) }
func (sb *Superblock) DeleteSnapshot(name string) error { return sb.changeSnapshot(name, true) }

func (sb *Superblock) checkSnapshotChange(name string, remove bool) error {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	if sb.Version != archiveformat.SegmentedVersion || !sb.readFromDisk {
		return errors.New("snapshots require a saved version 1 repository; use migrate for version 0")
	}
	if !validSnapshotName(name) {
		return fmt.Errorf("invalid snapshot name %q", name)
	}
	_, exists := sb.snapshots[name]
	if remove && !exists {
		return fmt.Errorf("snapshot %q does not exist", name)
	}
	if !remove && exists {
		return fmt.Errorf("snapshot %q already exists", name)
	}
	return nil
}

// Capture the published view, even if this transaction also changes live paths.
func (tx *transaction) captureSnapshot(name string) {
	sb := tx.live
	segments := maps.Clone(sb.segments)
	delete(segments, snapshotSlot)
	tx.work.snapshots = make(map[string]snapshotRecord, len(sb.snapshots)+1)
	maps.Copy(tx.work.snapshots, sb.snapshots)
	tx.work.snapshots[name] = snapshotRecord{sb.Generation, time.Now().UTC(), sb.LastUpdate, segments}
}

func (sb *Superblock) changeSnapshot(name string, remove bool) (err error) {
	if err := sb.checkSnapshotChange(name, remove); err != nil {
		return err
	}
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return err
	}
	defer func() { err = tx.finish(err) }()
	tx.catalogOnly = true
	if remove {
		old, err := sb.snapshotView(name)
		if err != nil {
			return err
		}
		tx.work.snapshots = maps.Clone(sb.snapshots)
		delete(tx.work.snapshots, name)
		// Start with the old view's objects, then subtract live references.
		// The commit path protects all remaining snapshots as well.
		candidates := old.objectKeys()
		sb.eachObject(func(key string) { delete(candidates, key) })
		tx.plan.Retire = slices.Sorted(maps.Keys(candidates))
	} else {
		tx.captureSnapshot(name)
	}
	return tx.commit()
}

func (sb *Superblock) eachObject(visit func(string)) {
	for id := range sb.Blocks {
		visit("blocks/" + id)
	}
	for id := range sb.Blobs {
		visit("blobs/" + id)
	}
	for _, versions := range sb.Entries {
		for id := range versions {
			visit("entries/" + id)
		}
	}
}

func (sb *Superblock) objectKeys() map[string]bool {
	keys := make(map[string]bool)
	sb.eachObject(func(key string) { keys[key] = true })
	return keys
}

// Process one historical index at a time. A damaged snapshot stops cleanup
// before publication. A missing reference is never permission to delete.
func (sb *Superblock) visitSnapshots(visit func(*Superblock)) error {
	shared := *sb
	shared.cache = newCache(sb.options)
	seen := make(map[string]bool)
	for name, r := range sb.snapshots {
		id := viewID(r.Segments)
		if seen[id] {
			continue
		}
		seen[id] = true
		view, err := shared.snapshotView(name)
		if err != nil {
			return fmt.Errorf("snapshot %q: %w", name, err)
		}
		visit(view)
	}
	return nil
}

func (sb *Superblock) protectSnapshots(keys []string) ([]string, error) {
	if len(sb.snapshots) == 0 || len(keys) == 0 {
		return keys, nil
	}
	candidates := make(map[string]bool, len(keys))
	for _, key := range keys {
		candidates[key] = true
	}
	err := sb.visitSnapshots(func(view *Superblock) {
		view.eachObject(func(key string) { delete(candidates, key) })
		for _, id := range view.segments {
			delete(candidates, "index/"+id)
		}
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(keys, func(key string) bool { return !candidates[key] }), nil
}

// Snapshot-only objects are part of the physical inventory but cannot be
// resurrected as live entries or lost+found files during repair or rebuild.
func (sb *Superblock) snapshotOnly(idx *archiveformat.Index) (map[string]bool, error) {
	if len(sb.snapshots) == 0 {
		return nil, nil
	}
	keys := make(map[string]bool)
	if err := sb.visitSnapshots(func(view *Superblock) { view.eachObject(func(key string) { keys[key] = true }) }); err != nil {
		return nil, err
	}
	for id := range idx.Blocks {
		delete(keys, "blocks/"+id)
	}
	for id := range idx.Blobs {
		delete(keys, "blobs/"+id)
	}
	for _, versions := range idx.Entries {
		for id := range versions {
			delete(keys, "entries/"+id)
		}
	}
	return keys, nil
}
