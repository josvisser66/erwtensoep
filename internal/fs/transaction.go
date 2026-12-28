package fs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"sync"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

var (
	ErrChanged  = errors.New("repository index changed; reopen the repository and retry")
	ErrRecovery = errors.New("unfinished repository transaction; run recover before writing")
	ErrCommit   = errors.New("repository commit failed")
)

// Each writer gets a private working index. Unchanged maps may be shared;
// mutations replace those maps or explicitly detach them first. Only confirmed
// publication advances the live generation, including after a lost response.
type transaction struct {
	intents                       int
	trackMu                       sync.Mutex // Serialize journal intents from parallel block writers.
	pending                       []stagedWrite
	pendingBytes                  int
	live, work                    *Superblock
	lock                          *storage.WriterLock
	ctx                           context.Context
	plan                          journal
	started, published, uncertain bool
	backup                        string
	dirty                         bool
	checkpointErr                 error
	copiedVersions                map[string]bool
	catalogOnly                   bool
	removal                       *removalPlan
}

func (sb *Superblock) beginTransaction(ctx context.Context) (*transaction, error) {
	return sb.startTransaction(ctx, "")
}

func (sb *Superblock) startTransaction(ctx context.Context, mergeOperation string) (*transaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := sb.requireWritable(); err != nil {
		return nil, err
	}
	if err := archiveformat.CheckVersion(sb.Version); err != nil {
		return nil, err
	}
	tx := &transaction{live: sb, ctx: ctx, backup: sb.sbFile + ".bak"}
	if !sb.options.DryRun {
		autoRecover := mergeOperation != "" && !sb.options.NoAutoRecover
		lockCtx := ctx
		if mergeOperation != "" {
			lockCtx = storage.WriterContext(ctx, mergeOperation, autoRecover)
		}
		lock, err := sb.storage.LockWriter(lockCtx)
		if err != nil {
			if _, s3 := storage.Claims(sb.storage); s3 && autoRecover && errors.Is(err, storage.ErrWriterBusy) {
				return nil, fmt.Errorf("%w. Inspect with recover --list-locks. Run recover --release-lock CLAIM only after confirming the writer has stopped", err)
			}
			return nil, err
		}
		tx.lock = lock
		for _, token := range lock.Reclaimed {
			sb.options.Progress.Emit(progress.Event{Operation: "index", Phase: "reclaimed", Path: token})
		}
		err = checkPending(sb.storage)
		if autoRecover && errors.Is(err, ErrRecovery) {
			err = sb.recoverBeforeMerge(lock)
		}
		if err != nil {
			return nil, errors.Join(err, lock.Release())
		}
		if _, err := tx.current(false); err != nil {
			return nil, errors.Join(err, lock.Release())
		}
		if sb.indexID == "" && !storage.IsEncrypted(sb.storage) {
			// Another writer may have initialized encryption before we acquired
			// the lock, even if it never published a first generation.
			exists, err := storage.BlobExists(sb.storage, storage.EncryptionHeader)
			if err != nil {
				return nil, errors.Join(err, lock.Release())
			}
			if exists {
				return nil, errors.Join(storage.ErrEncrypted, lock.Release())
			}
		}
		if sb.options.Mode == CreateNew && !sb.readFromDisk {
			if err := storage.RequireEmptyDestination(sb.storage); err != nil {
				return nil, errors.Join(err, lock.Release())
			}
		}
		if err := storage.BindEncryption(sb.storage); err != nil {
			return nil, errors.Join(err, lock.Release())
		}
		// A lost version 1 root must never cause an implicit version 0
		// initialization over existing segments. Recovery reads the journal
		// independently, so it can still roll back a stopped first publication.
		if sb.Version == archiveformat.SegmentedVersion && sb.indexID == "" {
			if err := sb.requireNoCatalog(); err != nil {
				return nil, errors.Join(err, lock.Release())
			}
		}
		if sb.Version == archiveformat.Version && sb.indexID == "" {
			if err := sb.storage.ListBlobs("index/", func(string) error {
				return errors.New("found index segments without a superblock; run recover or fsck before writing")
			}); err != nil {
				return nil, errors.Join(err, lock.Release())
			}
		}
	}
	w := newSuperblock(sb.options)
	w.storage, w.sbFile, w.tx = sb.storage, sb.sbFile, tx
	w.directories = sb.directories
	w.tombstones = sb.tombstones
	w.Version, w.segments, w.snapshots = sb.Version, sb.segments, sb.snapshots
	w.Entries, w.Blobs, w.Blocks = sb.Entries, sb.Blobs, sb.Blocks
	w.Generation, w.LastUpdate, w.readFromDisk, w.indexID = sb.Generation, sb.LastUpdate, sb.readFromDisk, sb.indexID
	w.bytesWritten, w.totalBytesWritten = sb.bytesWritten, sb.totalBytesWritten

	tx.work = w
	if err := tx.reset(); err != nil {
		return nil, tx.finish(err)
	}
	return tx, nil
}

func (tx *transaction) reset() error {
	tx.plan = journal{Base: tx.live.indexID}
	tx.dirty = false
	tx.intents = 0
	tx.started, tx.published, tx.uncertain = false, false, false
	if tx.lock == nil {
		return nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tx.plan.ID = hex.EncodeToString(nonce[:])
	if storage.UsesBatches(tx.live.storage) {
		tx.plan.Batches = &journalBatches{}
	}
	tx.work.storage = storage.ForTransaction(tx.live.storage, tx.plan.ID)
	return nil
}

// Merges add versions and immutable objects. Detach these maps at the start
// and after each committed checkpoint so later failures cannot alter it.
func (tx *transaction) detach() {
	tx.detachEntries()
	sb := tx.work
	sb.Blocks = maps.Clone(sb.Blocks)
	sb.Blobs = maps.Clone(sb.Blobs)
}

// An entry-only addition can keep sharing both content maps.
func (tx *transaction) detachEntries() {
	sb := tx.work
	sb.Entries = maps.Clone(sb.Entries)
	// Individual version maps are cloned on their first modification.
	tx.copiedVersions = make(map[string]bool)
}

type indexState struct {
	data     []byte
	id, etag string
}

func indexDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func readIndexState(b storage.Backend, keepBytes bool) (indexState, error) {
	r, _, err := openStoredSuperblock(b)
	if errors.Is(err, os.ErrNotExist) {
		return indexState{}, nil
	}
	if err != nil {
		return indexState{}, err
	}
	// Only the backup needs a second in-memory copy of a large index.
	h := sha256.New()
	var buf bytes.Buffer
	var dst io.Writer = h
	if keepBytes {
		dst = io.MultiWriter(h, &buf)
	}
	etag := storage.ETag(r)
	_, err = io.Copy(dst, r)
	if err = errors.Join(err, r.Close()); err != nil {
		return indexState{}, err
	}
	return indexState{buf.Bytes(), hex.EncodeToString(h.Sum(nil)), etag}, nil
}

func (tx *transaction) current(keepBytes bool) (indexState, error) {
	if err := tx.lock.Check(); err != nil {
		return indexState{}, err
	}
	state, err := readIndexState(tx.live.storage, keepBytes)
	if err != nil {
		return state, err
	}
	if state.id != tx.live.indexID {
		return state, ErrChanged
	}
	return state, nil
}

// Record a single intent before an immediate write. Object storage normally goes
// through enqueue instead so multiple writes share a durable intent.
func (tx *transaction) track(key string) error {
	if tx == nil || tx.lock == nil {
		return nil
	}
	tx.trackMu.Lock()
	defer tx.trackMu.Unlock()
	if tx.checkpointErr != nil {
		return tx.checkpointErr
	}
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	if tx.plan.Batches != nil {
		if err := tx.flushPending(); err != nil {
			return err
		}
		if err := tx.recordBatch([]string{key}); err != nil {
			tx.checkpointErr = fmt.Errorf("%w: %w", ErrCommit, err)
		}
		return tx.checkpointErr
	}
	if err := tx.startJournal(); err != nil {
		tx.checkpointErr = fmt.Errorf("%w: start journal: %w", ErrCommit, err)
		return tx.checkpointErr
	}
	if err := storage.AppendIntent(tx.live.storage, key, tx.intents); err != nil {
		tx.checkpointErr = fmt.Errorf("%w: record intent: %w", ErrCommit, err)
		return tx.checkpointErr
	}
	tx.intents++
	tx.plan.Created = append(tx.plan.Created, key)
	return nil
}

func (sb *Superblock) encodeIndex() ([]byte, error) {
	if err := archiveformat.CheckVersion(sb.Version); err != nil {
		return nil, err
	}
	if sb.Version == archiveformat.SegmentedVersion {
		return sb.encodeManifest()
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	err := sb.writeIndex(gz)
	if err = errors.Join(err, gz.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (tx *transaction) publish(previous indexState, data []byte) error {
	b := tx.live.storage
	remote := storage.Conditional(b)
	// A conditional PUT closes the race between the backup and publication.
	// Otherwise recheck the exact bytes under the writer lock at the last moment.
	if remote && (previous.id == "" || previous.etag != "") {
		if err := tx.lock.Check(); err != nil {
			return err
		}
		err := storage.PublishConditional(b, tx.live.sbFile, data, previous.id != "", previous.etag)
		if !errors.Is(err, storage.ErrConditionsUnsupported) {
			return err
		}
		// A provider without conditional PUT still participates in the
		// exclusive claim protocol. Revalidate after the unsupported request.
	}
	if _, err := tx.current(false); err != nil {
		return err
	}
	return b.PutBlob(tx.live.sbFile, data)
}

func (tx *transaction) commit() error {
	// Another in-flight block may have failed to journal even when the
	// first error reported by the queue was an ordinary file failure.
	if tx.checkpointErr != nil {
		return tx.checkpointErr
	}
	if tx.lock == nil {
		return nil
	}
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	w, sb := tx.work, tx.live
	defer w.options.Progress.Measure("index", "write_index", w.options.ArchiveDir)()
	protected, err := w.protectSnapshots(tx.plan.Retire)
	if err != nil {
		return err
	}
	if tx.plan.Repair && len(protected) != len(tx.plan.Retire) {
		return errors.New("repair would discard data referenced by a snapshot: restore the damaged objects from backup")
	}
	tx.plan.Retire = protected
	w.Generation++
	w.LastUpdate = time.Now()
	data, err := w.encodeIndex()
	if err != nil {
		return err
	}
	if err := tx.flushPending(); err != nil {
		return err
	}
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	previous, err := tx.current(true)
	if err != nil {
		return err
	}
	if previous.id != "" {
		if err := sb.storage.PutBlob(tx.backup, previous.data); err != nil {
			return fmt.Errorf("backing up superblock: %w", err)
		}
	}
	tx.plan.Target = indexDigest(data)
	if err := tx.prepareJournal(); err != nil {
		return err
	}
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	if err := tx.publish(previous, data); err != nil {
		// A canceled PUT may already be durable. Probe it independently.
		probe, cancel := context.WithTimeout(context.WithoutCancel(tx.ctx), 30*time.Second)
		defer cancel()
		current, readErr := readIndexState(storage.WithContext(probe, sb.storage), false)
		switch {
		case readErr != nil || (current.id != previous.id && current.id != tx.plan.Target):
			tx.uncertain = true
			return errors.Join(fmt.Errorf("cannot confirm index publication; staged data preserved: %w", err), readErr)
		case current.id == previous.id:
			if previous.id == "" {
				return fmt.Errorf("publishing superblock failed (no index created): %w", err)
			}
			return fmt.Errorf("publishing superblock failed (previous index still active): %w", err)
		}
		// The exact bytes were accepted despite the failed acknowledgement.
	}
	tx.published = true

	sb.directories = w.directories
	sb.tombstones = w.tombstones
	sb.Version, sb.segments, sb.snapshots = w.Version, w.segments, w.snapshots
	sb.Entries, sb.Blobs, sb.Blocks = w.Entries, w.Blobs, w.Blocks
	sb.refsValid = false
	if tx.removal != nil {
		tx.removal.apply(sb)
	}
	sb.Generation, sb.LastUpdate = w.Generation, w.LastUpdate
	sb.indexID, w.indexID = tx.plan.Target, tx.plan.Target
	sb.readFromDisk, w.readFromDisk = true, true
	sb.bytesWritten, w.bytesWritten = 0, 0
	sb.totalBytesWritten = w.totalBytesWritten
	sb.preview = nil
	sb.options.Progress.Emit(progress.Event{Operation: "index", Phase: "published", Count: int64(w.Generation)})
	if len(tx.plan.Retire) > 0 {
		if _, err := tx.current(false); err != nil {
			return fmt.Errorf("index committed, cleanup deferred: %w", err)
		}
		if err := deleteWithProgress(tx.ctx, sb.storage, tx.plan.Retire, sb.options.Progress, "index"); err != nil {
			return fmt.Errorf("index committed, cleanup failed: %w", err)
		}
	}
	// Publication is confirmed. A late interrupt must not strand a clean journal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(tx.ctx), 30*time.Second)
	defer cancel()
	return tx.clearJournal(storage.WithContext(ctx, sb.storage))
}

func deleteObjects(b storage.Backend, keys []string) error {
	return deleteWithProgress(context.Background(), b, keys, nil, "")
}

func deleteWithProgress(ctx context.Context, b storage.Backend, keys []string, events progress.Reporter, operation string) error {
	var failures []error
	for i, key := range keys {
		events.Emit(progress.Event{Operation: operation, Phase: "retire", Path: key, Count: int64(i + 1), Total: int64(len(keys))})
		if err := ctx.Err(); err != nil {
			return errors.Join(err, errors.Join(failures...))
		}
		if err := b.DeleteBlob(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("delete %s: %w", key, err))
		}
	}
	return errors.Join(failures...)
}

// finish never rolls back a confirmed or ambiguous publication. If either
// ownership or the original index has changed, preserve all objects for review.
func (tx *transaction) finish(result error) error {
	if tx.lock == nil {
		return result
	}
	if !tx.published && !tx.uncertain && tx.started {
		// Cancellation applies to the operation, never to its rollback.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(tx.ctx), time.Minute)
		defer cancel()
		b := storage.WithContext(ctx, tx.live.storage)
		err := tx.lock.Check()
		if err == nil {
			var current indexState
			current, err = readIndexState(b, false)
			if err == nil && current.id != tx.live.indexID {
				err = ErrChanged
			}
		}
		if err == nil {
			err = deleteJournalObjects(ctx, b, tx.plan.Created, nil, "")
		}
		if err == nil {
			err = tx.clearJournal(b)
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("rollback incomplete: %w", err))
		}
	}
	if tx.started && tx.durable() {
		result = errors.Join(result, ErrRecovery)
	}
	return errors.Join(result, tx.lock.Release())
}

// A partial source may have installed blocks before a read or descriptor
// failed. Preserve prior orphans and any data shared with a completed file.
func (tx *transaction) discardIncomplete() error {
	if err := tx.flushPending(); err != nil {
		return err
	}
	w := tx.work
	used := make(map[string]bool)
	for _, versions := range w.Entries {
		for id, e := range versions {
			used["entries/"+id] = true
			if f, ok := e.(*RegularFile); ok {
				used["blobs/"+f.BlobID] = true
			}
		}
	}
	for id, blob := range w.Blobs {
		if !used["blobs/"+id] && tx.live.Blobs[id] == nil {
			delete(w.Blobs, id)
			continue
		}
		for _, block := range blob.Blocks {
			used["blocks/"+block] = true
		}
	}
	for id := range w.Blocks {
		if !used["blocks/"+id] && tx.live.Blocks[id] == nil {
			delete(w.Blocks, id)
		}
	}
	var unused, kept []string
	for _, key := range tx.plan.Created {
		if used[key] {
			kept = append(kept, key)
		} else {
			unused = append(unused, key)
		}
	}
	if len(unused) > 0 {
		if _, err := tx.current(false); err != nil {
			return err
		}
		if err := deleteObjects(w.storage, unused); err != nil {
			return err
		}
	}
	tx.plan.Created = kept
	return nil
}
