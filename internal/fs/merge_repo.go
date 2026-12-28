package fs

import (
	"cmp"
	"fmt"
	"slices"

	p "josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// MergeRepoReport counts distinct objects. Bytes is the uncompressed size of
// the newly installed blocks, including those linked or copied server-side.
type MergeRepoReport struct {
	Entries, Blobs, Blocks       int
	Linked, ServerCopied, Copied int
	Bytes                        uint64
	// Dry runs also measure compressed block sizes. TransferBytes excludes
	// predicted hard links and server-side copies, which bypass the client.
	StoredBytes, TransferBytes uint64
}

// MergeRepoProgress reports a version just before processing it, including
// versions that need no block transfers. Block updates carry only the totals.
type MergeRepoProgress struct {
	MergeRepoReport
	Entry     Entry
	VersionID string
}

type repoMerge struct {
	mergeStage
	src     *Superblock
	entries []mergeVersion
	blobs   map[string]*Blob
}

type mergeVersion struct {
	id    string
	entry Entry
}

// Original IDs use whole seconds. Revised versions also bind the fractional
// timestamp, revision and blob ID. Timezone representation is immaterial.
func sameRepoVersion(a, b Entry) bool {
	if a.GetPath() != b.GetPath() {
		return false
	}
	left, right := *a.GetFileStats(), *b.GetFileStats()
	if left.MTime.Unix() != right.MTime.Unix() {
		return false
	}
	left.MTime = right.MTime
	if left != right {
		return false
	}
	switch x := a.(type) {
	case *RegularFile:
		y, ok := b.(*RegularFile)
		return ok && x.BlobID == y.BlobID && x.Revision == y.Revision && (x.Revision == 0 || x.MTime.Equal(y.MTime))
	case *Symlink:
		y, ok := b.(*Symlink)
		return ok && x.Target == y.Target
	}
	return false
}

// Plan the union by version, then follow only the references needed for new
// entries. A regular-file ID omits the blob ID, so equality must be checked
// explicitly before treating two versions as duplicates.
func (m *repoMerge) plan() error {
	m.blobs = make(map[string]*Blob)
	known := make(map[string]Entry)
	for _, versions := range m.dst.Entries {
		if err := m.dst.options.ctx().Err(); err != nil {
			return err
		}
		for id, value := range versions {
			known[id] = value
		}
	}
	for name, versions := range m.src.Entries {
		if m.dst.tombstones.covers(name) {
			continue
		}
		if err := m.dst.options.ctx().Err(); err != nil {
			return err
		}
		for id, entry := range versions {
			if old := known[id]; old != nil {
				if !sameRepoVersion(old, entry) {
					return fmt.Errorf("conflicting entry %s for %q and %q", id, old.GetPath(), name)
				}
				continue
			}
			known[id] = entry
			if len(m.dst.Entries[name]) != 0 {
				entry = withPreference(entry, false)
			}
			m.entries = append(m.entries, mergeVersion{id, entry})
			rf, regular := entry.(*RegularFile)
			if !regular || m.blobs[rf.BlobID] != nil {
				continue
			}
			blob := m.src.Blobs[rf.BlobID]
			if old := m.dst.Blobs[blob.ID]; old != nil {
				if old.Size != blob.Size || !slices.Equal(old.Blocks, blob.Blocks) {
					return fmt.Errorf("conflicting blob %s for %q", blob.ID, name)
				}
				continue
			}
			m.blobs[blob.ID] = blob
			for _, blockID := range blob.Blocks {
				if err := m.dst.options.ctx().Err(); err != nil {
					return err
				}
				block := m.src.Blocks[blockID]
				if old := m.dst.Blocks[blockID]; old != nil && old.Size != block.Size {
					return fmt.Errorf("conflicting block %s for %q", blockID, name)
				}
			}
		}
	}
	// Keep versions of one path together in a repeatable order.
	slices.SortFunc(m.entries, func(a, b mergeVersion) int {
		if order := cmp.Compare(a.entry.GetPath(), b.entry.GetPath()); order != 0 {
			return order
		}
		return CompareVersions(b.entry, b.id, a.entry, a.id)
	})
	return nil
}

// Only the immutable block metadata, the storage clients and the journal
// are used by workers. Versions, the working index and the report stay on
// the submitting goroutine.
type blockTransfer struct {
	block  *Block
	added  bool
	method storage.BlockTransfer
	stored int64
}

func (t *blockTransfer) prepare(m *repoMerge, copier *storage.BlockCopier) error {
	id := t.block.ID
	add, err := m.needsObject(m.dst.blocksDir, id, t.block)
	if err != nil {
		return fmt.Errorf("destination block %s: %w", id, err)
	}
	if !add {
		return nil
	}
	t.added = true
	key := blobKey(m.dst.blocksDir, id)
	if m.dst.options.DryRun {
		if m.dst.options.Encrypt && !storage.IsEncrypted(m.dst.storage) {
			// A preview does not create an encryption header or request a new
			// password. A real encrypted import always passes through the client.
			t.method = storage.BlockCopied
			t.stored, err = storage.BlobSize(m.src.storage, key)
		} else {
			t.method, t.stored, err = copier.Estimate(key)
		}
		if err != nil {
			return fmt.Errorf("estimate block %s: %w", id, err)
		}
		return nil
	}
	// The coordinator groups S3 copies with other pending writes after
	// workers have checked which destination keys actually need copying.
	if m.dst.tx.plan.Batches != nil {
		return nil
	}
	if err := m.dst.tx.track(key); err != nil {
		return err
	}
	return t.copy(m, copier)
}

func (t *blockTransfer) copy(m *repoMerge, copier *storage.BlockCopier) error {
	id := t.block.ID
	key := blobKey(m.dst.blocksDir, id)
	var err error
	t.method, err = copier.CopyValidated(key, func(data []byte) error { return checkObject(singleObject{data: data}, key, t.block) })
	if err == nil && (m.dst.options.VerifyTransfers || storage.IsEncrypted(m.dst.storage) || storage.IsEncrypted(m.src.storage)) {
		var got *Block
		got, err = readCheckedBlock(m.dst.storage, key, id)
		if err == nil && got.Size != t.block.Size {
			err = fmt.Errorf("transferred block has unexpected size")
		}
	}
	if err != nil {
		return fmt.Errorf("transfer block %s: %w", id, err)
	}
	return nil
}

func (r *MergeRepoReport) record(t *blockTransfer) {
	r.StoredBytes += uint64(t.stored)
	switch t.method {
	case storage.BlockLinked:
		r.Linked++
	case storage.BlockServerCopied:
		r.ServerCopied++
	default:
		r.Copied++
		r.TransferBytes += uint64(t.stored)
	}
	r.Blocks++
	r.Bytes += uint64(t.block.Size)
}

// Group up to one version per worker so transfers can overlap across small
// files. Descriptors and index updates stay on the submitting goroutine.
func (m *repoMerge) stageVersions(copier *storage.BlockCopier, report *MergeRepoReport, progress func(MergeRepoProgress)) error {
	options := m.dst.options
	queue := newWorkQueue(options)
	defer queue.wait()
	// Shared IDs need only one transfer, even before the first result is indexed.
	pending := make(map[string]bool)
	stageBlocks := func(path string, blob *Blob) error {
		for _, id := range blob.Blocks {
			if err := options.ctx().Err(); err != nil {
				return err
			}
			if m.dst.Blocks[id] != nil || pending[id] {
				continue
			}
			pending[id] = true
			transfer := blockTransfer{block: m.src.Blocks[id]}
			record := func() error {
				report.record(&transfer)
				options.Progress.Emit(report.event("transfer", options.DryRun))
				if progress != nil {
					progress(MergeRepoProgress{MergeRepoReport: *report})
				}
				return options.ctx().Err()
			}
			err := queue.submit(func() error {
				if err := transfer.prepare(m, copier); err != nil {
					return fmt.Errorf("merging %q: %w", path, err)
				}
				return nil
			}, func() error {
				delete(pending, id)
				m.dst.Blocks[id] = transfer.block
				if !transfer.added {
					return options.ctx().Err()
				}
				if m.dst.tx.plan.Batches == nil {
					return record()
				}
				return m.dst.tx.enqueue(stagedWrite{
					key: blobKey(m.dst.blocksDir, id),
					write: func() error {
						if err := transfer.copy(m, copier); err != nil {
							return fmt.Errorf("merging %q: %w", path, err)
						}
						return nil
					},
					apply: record,
				}, 0)
			})
			if err != nil {
				return err
			}
		}
		return nil
	}

	for versions := range slices.Chunk(m.entries, max(1, options.Workers)) {
		var blobs []*Blob
		for _, version := range versions {
			id, entry := version.id, version.entry
			event := report.event("version", options.DryRun)
			event.Path, event.Version, event.Total = entry.GetPath(), id, entry.GetFileStats().SizeBytes()
			if link, ok := entry.(*Symlink); ok {
				event.Target = link.Target
			}
			options.Progress.Emit(event)
			if progress != nil {
				progress(MergeRepoProgress{MergeRepoReport: *report, Entry: entry, VersionID: id})
			}
			if err := options.ctx().Err(); err != nil {
				return err
			}
			if file, ok := entry.(*RegularFile); ok {
				if blob := m.blobs[file.BlobID]; blob != nil {
					if err := stageBlocks(file.Path, blob); err != nil {
						return err
					}
					blobs = append(blobs, blob)
					delete(m.blobs, file.BlobID)
				}
			}
		}
		if err := queue.flush(); err != nil {
			return err
		}
		for _, blob := range blobs {
			if err := m.stageDescriptor(m.dst.blobsDir, blob.ID, blob); err != nil {
				return fmt.Errorf("destination blob %s: %w", blob.ID, err)
			}
			m.dst.Blobs[blob.ID] = blob
			report.Blobs++
		}
		for _, version := range versions {
			if err := m.stageDescriptor(m.dst.entriesDir, version.id, version.entry); err != nil {
				return fmt.Errorf("destination entry %s: %w", version.id, err)
			}
			m.dst.addEntry(version.id, version.entry)
			report.Entries++
		}
	}
	return m.dst.tx.flushPending()
}

// MergeRepositories saves the destination once, after every referenced block
// and descriptor is present. The source is always opened read-only. Keep
// the source idle. The destination is locked and rechecked after planning.
func MergeRepositories(destination, source Options, copyBlocks bool, progress func(MergeRepoProgress)) (report MergeRepoReport, err error) {
	if err := ensureStorage(&destination); err != nil {
		return report, err
	}
	if storage.IsReadOnly(destination.Storage) {
		return report, storage.ErrReadOnly
	}
	if destination.Context != nil {
		source.Context = destination.Context
	}
	destination.Progress.Emit(p.Event{Operation: "merge_repo", Phase: "plan", DryRun: destination.DryRun})
	if source.Progress == nil {
		source.Progress = destination.Progress
	}
	source.ReadOnly = true
	if err := ensureStorage(&source); err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	m := &repoMerge{}
	m.src, err = loadSuperblock(&source)
	if err != nil {
		return report, fmt.Errorf("source: %w", err)
	}
	m.dst, err = loadSuperblock(&destination)
	if err != nil {
		return report, fmt.Errorf("destination: %w", err)
	}
	if !m.dst.readFromDisk {
		if err := m.dst.SelectVersion(m.src.Version); err != nil {
			return report, err
		}
	}
	if m.src.Version != m.dst.Version {
		return report, fmt.Errorf("cannot merge archive version %d into version %d: use migrate to convert the version 0 repository first", m.src.Version, m.dst.Version)
	}
	if err := m.plan(); err != nil {
		return report, err
	}
	if err := destination.ctx().Err(); err != nil {
		return report, err
	}
	// A no-op import can still have a pending journal. Avoid creating a
	// writer claim when there is nothing to import or recover.
	noChanges := len(m.entries) == 0 && (m.dst.readFromDisk || destination.DryRun)
	needsWriter := !noChanges
	if noChanges && !destination.DryRun {
		needsWriter, err = storage.BlobExists(m.dst.storage, storage.JournalKey)
		if err != nil {
			return report, err
		}
	}
	var tx *transaction
	if needsWriter {
		tx, err = m.dst.startTransaction(destination.ctx(), !destination.NoAutoRecover)
		if err != nil {
			return report, err
		}
		defer func() { err = tx.finish(err) }()
	}
	if noChanges {
		destination.Progress.Emit(report.event("complete", destination.DryRun))
		return report, nil
	}
	// This private destination was opened solely for the merge.
	m.dst = tx.work
	copier := storage.NewBlockCopier(m.dst.storage, m.src.storage, copyBlocks)
	if err := m.stageVersions(copier, &report, progress); err != nil {
		return report, err
	}
	if err := destination.ctx().Err(); err != nil {
		return report, err
	}
	if destination.VerifyTransfers && !destination.DryRun {
		if err := unchanged(m.src); err != nil {
			return report, err
		}
	}
	if err := tx.commit(); err != nil {
		return report, err
	}
	destination.Progress.Emit(report.event("complete", destination.DryRun))
	return report, nil
}

func (r MergeRepoReport) event(phase string, dry bool) p.Event {
	return p.Event{Operation: "merge_repo", Phase: phase, DryRun: dry, Entries: uint64(r.Entries), Blobs: uint64(r.Blobs), Blocks: uint64(r.Blocks), Bytes: r.Bytes}
}
