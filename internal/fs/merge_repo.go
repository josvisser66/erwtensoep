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

func (m *repoMerge) stageBlob(blob *Blob, copier *storage.BlockCopier, report *MergeRepoReport, progress func(MergeRepoProgress)) error {
	for _, id := range blob.Blocks {
		if err := m.dst.options.ctx().Err(); err != nil {
			return err
		}
		// The destination index also tracks blocks staged earlier in this
		// invocation, including repeated blocks in the same file.
		if m.dst.Blocks[id] != nil {
			continue
		}
		block := m.src.Blocks[id]
		add, err := m.needsObject(m.dst.blocksDir, id, block)
		if err != nil {
			return fmt.Errorf("destination block %s: %w", id, err)
		}
		if add {
			key := blobKey(m.dst.blocksDir, id)
			var method storage.BlockTransfer
			if m.dst.options.DryRun {
				var stored int64
				method, stored, err = copier.Estimate(key)
				if err != nil {
					return fmt.Errorf("estimate block %s: %w", id, err)
				}
				report.StoredBytes += uint64(stored)
				if method == storage.BlockCopied {
					report.TransferBytes += uint64(stored)
				}
			} else {
				if err := m.dst.tx.track(key); err != nil {
					return err
				}
				method, err = copier.Copy(key)
				if err != nil {
					return fmt.Errorf("transfer block %s: %w", id, err)
				}
			}
			switch method {
			case storage.BlockLinked:
				report.Linked++
			case storage.BlockServerCopied:
				report.ServerCopied++
			default:
				report.Copied++
			}
			report.Blocks++
			report.Bytes += uint64(block.Size)
			m.dst.options.Progress.Emit(report.event("transfer", m.dst.options.DryRun))
			if progress != nil {
				progress(MergeRepoProgress{MergeRepoReport: *report})
			}
		}
		m.dst.Blocks[id] = block
	}
	if err := m.stageDescriptor(m.dst.blobsDir, blob.ID, blob); err != nil {
		return fmt.Errorf("destination blob %s: %w", blob.ID, err)
	}
	m.dst.Blobs[blob.ID] = blob
	report.Blobs++
	return nil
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
	if err := m.plan(); err != nil {
		return report, err
	}
	if err := destination.ctx().Err(); err != nil {
		return report, err
	}
	if len(m.entries) == 0 {
		destination.Progress.Emit(report.event("complete", destination.DryRun))
		return report, nil
	}
	tx, err := m.dst.beginTransaction(m.dst.options.ctx())
	if err != nil {
		return report, err
	}
	defer func() { err = tx.finish(err) }()
	// This private destination was opened solely for the merge.
	m.dst = tx.work
	copier := storage.NewBlockCopier(m.dst.storage, m.src.storage, copyBlocks)
	for _, version := range m.entries {
		id, entry := version.id, version.entry
		event := report.event("version", destination.DryRun)
		event.Path, event.Version, event.Total = entry.GetPath(), id, entry.GetFileStats().SizeBytes()
		if link, ok := entry.(*Symlink); ok {
			event.Target = link.Target
		}
		destination.Progress.Emit(event)
		if progress != nil {
			progress(MergeRepoProgress{MergeRepoReport: report, Entry: entry, VersionID: id})
		}
		if err := destination.ctx().Err(); err != nil {
			return report, err
		}
		if file, ok := entry.(*RegularFile); ok {
			if blob := m.blobs[file.BlobID]; blob != nil {
				if err := m.stageBlob(blob, copier, &report, progress); err != nil {
					return report, fmt.Errorf("merging %q: %w", file.Path, err)
				}
				delete(m.blobs, file.BlobID)
			}
		}
		if err := m.stageDescriptor(m.dst.entriesDir, id, entry); err != nil {
			return report, fmt.Errorf("destination entry %s: %w", id, err)
		}
		m.dst.addEntry(id, entry)
		report.Entries++
	}
	if err := destination.ctx().Err(); err != nil {
		return report, err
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
