package fs

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

const (
	journalBatchSize  = 128
	journalBufferSize = 8 << 20
)

// A non-nil Batches distinguishes even an empty batched write-ahead journal
// from a legacy journal that needs an ownership scan.
type journalBatches struct {
	Count    int    `json:"count"`
	Digest   string `json:"digest,omitempty"`
	Cleaning bool   `json:"cleaning,omitempty"`
}

func (p journal) batchPrefix() string { return ".erwtensoep-transactions/" + p.ID + "/" }

func (p journal) batchKey(n int) string { return fmt.Sprintf("%s%08d", p.batchPrefix(), n) }

func (p journal) validBatches() bool {
	b := p.Batches
	if p.Target == "" && (len(p.Created) != 0 || len(p.Retire) != 0) {
		return false
	}
	if p.Target != "" && b.Cleaning {
		return false
	}
	if b.Count == 0 {
		return b.Digest == ""
	}
	digest, err := hex.DecodeString(b.Digest)
	return b.Count > 0 && err == nil && len(digest) == 32
}

func (p journal) batchDigest(previous string, data []byte) string {
	return indexDigest(append([]byte(p.ID+previous), data...))
}

// Publish each immutable page, then advance the small header before starting
// any of its PUTs or copies. A lost acknowledgement at either step is safe.
func (tx *transaction) recordBatch(keys []string) error {
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	if err := tx.startJournal(); err != nil {
		return fmt.Errorf("start journal: %w", err)
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	b := tx.plan.Batches
	if err := tx.live.storage.PutBlob(tx.plan.batchKey(b.Count+1), data); err != nil {
		return fmt.Errorf("write journal batch %d: %w", b.Count+1, err)
	}
	b.Count++
	b.Digest = tx.plan.batchDigest(b.Digest, data)
	if err := tx.writeJournal(); err != nil {
		return fmt.Errorf("record journal batch %d: %w", b.Count, err)
	}
	tx.plan.Created = append(tx.plan.Created, keys...)
	return nil
}

// Check the complete sequence before handing any names to recovery. Never
// interpret a missing page as the end of a transaction.
func (p journal) readBatches(b storage.Backend) ([]string, error) {
	if p.Batches.Cleaning {
		return nil, nil
	}
	var keys []string
	var digest string
	for i := range p.Batches.Count {
		data, err := readRawObject(b, p.batchKey(i+1))
		if err != nil {
			return nil, fmt.Errorf("read journal batch %d: %w", i+1, err)
		}
		var batch []string
		if json.Unmarshal(data, &batch) != nil || len(batch) == 0 || len(batch) > journalBatchSize {
			return nil, fmt.Errorf("invalid journal batch %d", i+1)
		}
		digest = p.batchDigest(digest, data)
		keys = append(keys, batch...)
	}
	if digest != p.Batches.Digest {
		return nil, errors.New("transaction journal batch digest mismatch")
	}
	return keys, nil
}

func (p journal) clearBatches(b storage.Backend) error {
	if p.Target != "" && p.Batches.Count == 0 {
		return nil
	}
	// Only start deleting pages once rollback is complete and a retry
	// no longer needs them. Prepared headers already stand alone.
	if p.Target == "" && !p.Batches.Cleaning && p.Batches.Count > 0 {
		clean := *p.Batches
		clean.Cleaning = true
		p.Batches = &clean
		if err := storeJournal(b, p); err != nil {
			return fmt.Errorf("finish journal rollback: %w", err)
		}
	}
	// List only this transaction's pages. This catches a page written just
	// before a header update and bounds retries by the pages still present,
	// even if the count in a recovered header is wrong.
	var keys []string
	prefix := p.batchPrefix()
	err := storage.StreamKeys(b, prefix, func(key string) error {
		n, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
		if err != nil || n < 1 || key != p.batchKey(n) {
			return fmt.Errorf("unexpected transaction journal key %q", key)
		}
		keys = append(keys, key)
		return nil
	})
	if err != nil {
		return err
	}
	return deleteJournalObjects(context.Background(), b, keys, nil, "")
}

// Rollback and recovery can cover many thousands of staged objects. Use
// the same bounded multi-delete as page cleanup, only after validation.
// Any partial failure leaves the journal for an idempotent retry.
func deleteJournalObjects(ctx context.Context, b storage.Backend, keys []string, events progress.Reporter, operation string) error {
	deleter, bulk := storage.BatchDeletion(b)
	if !bulk || len(keys) < 2 {
		return deleteWithProgress(ctx, b, keys, events, operation)
	}
	for start := 0; start < len(keys); {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+1000, len(keys))
		err := deleter.DeleteBatch(keys[start:end])
		if errors.Is(err, errors.ErrUnsupported) {
			return deleteWithProgress(ctx, b, keys[start:], func(e progress.Event) {
				e.Count += int64(start)
				e.Total = int64(len(keys))
				events.Emit(e)
			}, operation)
		}
		if err != nil {
			return err
		}
		events.Emit(progress.Event{Operation: operation, Phase: "retire", Path: keys[end-1], Count: int64(end), Total: int64(len(keys))})
		start = end
	}
	return nil
}

// A staged write owns its compressed buffer or a transfer operation. Only
// repository copies have a completion callback, queued by their coordinator.
type stagedWrite struct {
	key   string
	write func() error
	apply func() error
}

// stagePut takes ownership of data for a key known to be absent.
func (sb *Superblock) stagePut(key string, data []byte) error {
	if sb.tx == nil || sb.tx.plan.Batches == nil {
		if err := sb.tx.track(key); err != nil {
			return err
		}
		return sb.storage.PutBlob(key, data)
	}
	return sb.tx.enqueue(stagedWrite{key: key, write: func() error {
		return sb.storage.PutBlob(key, data)
	}}, len(data))
}

func (tx *transaction) enqueue(w stagedWrite, size int) error {
	tx.trackMu.Lock()
	defer tx.trackMu.Unlock()
	if tx.checkpointErr != nil {
		return tx.checkpointErr
	}
	if err := tx.ctx.Err(); err != nil {
		return err
	}
	if tx.pendingBytes+size > journalBufferSize {
		if err := tx.flushPending(); err != nil {
			return err
		}
	}
	tx.pending = append(tx.pending, w)
	tx.pendingBytes += size
	if len(tx.pending) == journalBatchSize || tx.pendingBytes >= journalBufferSize {
		return tx.flushPending()
	}
	return nil
}

// Called under trackMu or by the coordinator after workers have stopped.
// A batch can include previous files, so failure must abort the checkpoint.
func (tx *transaction) flushPending() error {
	if tx.checkpointErr != nil || len(tx.pending) == 0 {
		return tx.checkpointErr
	}
	batch := tx.pending
	tx.pending, tx.pendingBytes = nil, 0
	if err := tx.writeBatch(batch); err != nil {
		tx.checkpointErr = fmt.Errorf("%w: %w", ErrCommit, err)
	}
	return tx.checkpointErr
}

func (tx *transaction) writeBatch(batch []stagedWrite) error {
	keys := make([]string, len(batch))
	for i, w := range batch {
		keys[i] = w.key
	}
	if err := tx.recordBatch(keys); err != nil {
		return err
	}
	queue := newWorkQueue(tx.work.options)
	defer queue.wait()
	for _, w := range batch {
		if err := tx.ctx.Err(); err != nil {
			return err
		}
		err := queue.submit(func() error {
			if err := w.write(); err != nil {
				return fmt.Errorf("write %s: %w", w.key, err)
			}
			return nil
		}, func() error {
			if w.apply != nil {
				return w.apply()
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return queue.flush()
}
