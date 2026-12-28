package fs

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// The first line is an atomically replaced header. While staging, local
// writers append one durable object name per line. S3 writers reference
// separate batches of intents. Before publication the header
// is replaced with both possible outcomes and their exact cleanup sets.
type journal struct {
	ID      string          `json:"id"`
	Repair  bool            `json:"repair,omitempty"`
	Base    string          `json:"base"`
	Target  string          `json:"target,omitempty"`
	Created []string        `json:"created,omitempty"`
	Retire  []string        `json:"retire,omitempty"`
	Batches *journalBatches `json:"batches,omitempty"`
}

func checkPending(b storage.Backend) error {
	exists, err := storage.BlobExists(b, storage.JournalKey)
	if err != nil || !exists {
		return err
	}
	return ErrRecovery
}

func (tx *transaction) durable() bool {
	return storage.Durable(tx.live.storage)
}

func (tx *transaction) writeJournal() error {
	tx.started = true
	if !tx.durable() {
		return nil
	}
	return storeJournal(tx.live.storage, tx.plan)
}

func storeJournal(b storage.Backend, plan journal) error {
	// Staging updates stay small even for a merge with millions of keys.
	if plan.Batches != nil && plan.Target == "" {
		plan.Created, plan.Retire = nil, nil
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return b.PutBlob(storage.JournalKey, append(data, '\n'))
}

func (tx *transaction) startJournal() error {
	if tx.started {
		return nil
	}
	return tx.writeJournal()
}

func (tx *transaction) prepareJournal() error {
	if !tx.started && len(tx.plan.Retire) == 0 {
		return nil
	}
	return tx.writeJournal()
}

func (tx *transaction) clearJournal(b storage.Backend) error {
	if tx.started && tx.durable() {
		plan := tx.plan
		if !tx.published {
			// A failed prepare may have left the staging header in place.
			plan.Target = ""
		}
		if err := removeJournal(b, plan); err != nil {
			return fmt.Errorf("could not finish transaction journal: %w", err)
		}
	}
	tx.started = false
	return nil
}

func removeJournal(b storage.Backend, plan journal) error {
	if plan.Batches != nil {
		if err := plan.clearBatches(b); err != nil {
			return err
		}
	}
	if err := b.DeleteBlob(storage.JournalKey); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readJournal(b storage.Backend) (journal, error) {
	data, err := readRawObject(b, storage.JournalKey)
	if err != nil {
		return journal{}, err
	}
	var plan journal
	header, tail, ok := bytes.Cut(data, []byte{'\n'})
	if !ok || json.Unmarshal(header, &plan) != nil {
		return plan, errors.New("invalid transaction journal header")
	}
	token, err := hex.DecodeString(plan.ID)
	if err != nil || len(token) != 16 {
		return plan, errors.New("invalid transaction identifier")
	}
	for _, digest := range []string{plan.Base, plan.Target} {
		if digest != "" {
			raw, err := hex.DecodeString(digest)
			if err != nil || len(raw) != 32 {
				return plan, errors.New("invalid index digest in transaction journal")
			}
		}
	}
	if plan.Target != "" && plan.Target == plan.Base {
		return plan, errors.New("indistinguishable transaction outcomes")
	}
	if plan.Target != "" && len(tail) != 0 {
		return plan, errors.New("unexpected data after prepared transaction")
	}
	if plan.Batches != nil {
		if _, s3 := storage.Claims(b); !s3 || len(tail) != 0 || !plan.validBatches() {
			return plan, errors.New("invalid S3 transaction journal header")
		}
		return plan, nil
	}
	// An incomplete last append cannot have been followed by an object write.
	for len(tail) > 0 {
		var key []byte
		key, tail, ok = bytes.Cut(tail, []byte{'\n'})
		if !ok {
			break
		}
		plan.Created = append(plan.Created, string(key))
	}
	return plan, nil
}

// Recover resolves a stopped writer's journal without republishing an index.
// The current index alone determines whether to undo additions or finish
// deletions. Never treat an arbitrary journal path as permission to delete it.
func Recover(options *Options, abandoned string) (count int, err error) {
	if err := ensureStorage(options); err != nil {
		return 0, err
	}
	b := options.Storage
	if storage.IsReadOnly(b) {
		return 0, storage.ErrReadOnly
	}
	if options.DryRun {
		return 0, errors.New("cannot recover in dry-run mode")
	}
	if abandoned != "" {
		s3, ok := storage.Claims(b)
		if !ok {
			return 0, errors.New("--release-lock only applies to S3 repositories")
		}
		if err := s3.ReleaseAbandonedWriter(abandoned); err != nil {
			return 0, err
		}
	}
	lock, err := b.LockWriter(storage.WriterContext(options.ctx(), "recover", abandoned == ""))
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	for _, token := range lock.Reclaimed {
		options.Progress.Emit(progress.Event{Operation: "recover", Phase: "reclaimed", Path: token})
	}
	plan, err := readJournal(b)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	sb, err := loadSuperblock(options)
	if err != nil && plan.Repair {
		// The original damaged index cannot establish safe deletion candidates.
		// Leave all data for a fresh fsck, including any new recovery entries.
		original, readErr := readIndexState(b, false)
		if readErr == nil && original.id == plan.Base {
			if err := lock.Check(); err != nil {
				return 0, err
			}
			return 0, removeJournal(b, plan)
		}
	}
	if err != nil {
		return 0, fmt.Errorf("cannot verify active index for recovery: %w", err)
	}
	return sb.applyJournal(lock, plan, "recover")
}

// Keep the merge's writer lock throughout recovery and staging. The opened
// index is checked again against storage before deleting any journal keys.
func (sb *Superblock) recoverBeforeMerge(lock *storage.WriterLock) error {
	sb.options.Progress.Emit(progress.Event{Operation: "index", Phase: "auto_recover"})
	plan, err := readJournal(sb.storage)
	if err != nil {
		return fmt.Errorf("automatic recovery: %w", err)
	}
	count, err := sb.applyJournal(lock, plan, "index")
	if err != nil {
		return fmt.Errorf("automatic recovery: %w", err)
	}
	sb.options.Progress.Emit(progress.Event{Operation: "index", Phase: "recovered", Count: int64(count)})
	return nil
}

func (sb *Superblock) applyJournal(lock *storage.WriterLock, plan journal, operation string) (int, error) {
	b, options := sb.storage, sb.options
	var keys []string
	var err error
	switch {
	case plan.Target != "" && sb.indexID == plan.Target:
		keys = plan.Retire
	case sb.indexID == plan.Base:
		keys = plan.Created
		if plan.Target == "" && plan.Batches != nil {
			keys, err = plan.readBatches(b)
		} else if s3, ok := storage.Claims(b); ok && plan.Target == "" {
			// Older staging journals only recorded ownership on each object.
			keys, err = s3.CreatedBy(plan.ID)
		}
		if err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("transaction does not match the current index: %w", ErrChanged)
	}
	nKeys := len(keys)
	keys, err = sb.protectSnapshots(keys)
	if err != nil {
		return 0, err
	}
	if len(keys) != nKeys {
		return 0, errors.New("refusing to delete a snapshot object")
	}
	entries := make(map[string]bool)
	for _, versions := range sb.Entries {
		for id := range versions {
			entries[id] = true
		}
	}
	removable := keys[:0]
	for _, key := range keys {
		if err := options.ctx().Err(); err != nil {
			return 0, err
		}
		section, id, _ := strings.Cut(key, "/")
		if digest, ok := strings.CutPrefix(key, catalogPrefix); ok {
			id = digest
		}
		if !archiveformat.ValidID(id) {
			return 0, fmt.Errorf("invalid journal object %q", key)
		}
		// A repair may have recreated a descriptor missing from disk
		// that is already referenced by the old, still active index.
		if plan.Repair && sb.indexID == plan.Base && section == "entries" && entries[id] {
			continue
		}
		removable = append(removable, key)
		switch section {
		case "index":
			if !archiveformat.ValidIDFor(archiveformat.SegmentedVersion, id) || sb.indexID != plan.Base {
				return 0, fmt.Errorf("invalid journal segment %q", key)
			}
			for _, active := range sb.segments {
				if id == active {
					return 0, fmt.Errorf("refusing to delete indexed object %q", key)
				}
			}
			continue
		case "entries":
			if !entries[id] {
				continue
			}
		case "blobs":
			if sb.Blobs[id] == nil {
				continue
			}
		case "blocks":
			if sb.Blocks[id] == nil {
				continue
			}
		default:
			return 0, fmt.Errorf("invalid journal section %q", section)
		}
		return 0, fmt.Errorf("refusing to delete indexed object %q", key)
	}
	if err := lock.Check(); err != nil {
		return 0, err
	}
	current, err := readIndexState(b, false)
	if err != nil {
		return 0, err
	}
	if current.id != sb.indexID {
		return 0, ErrChanged
	}
	if err := deleteJournalObjects(options.ctx(), b, removable, options.Progress, operation); err != nil {
		return 0, err
	}
	if err := removeJournal(b, plan); err != nil {
		return 0, err
	}
	return len(removable), nil
}
