package fs

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// Stream one record at a time into gzip. Keep the same field order,
// escaping, sorted keys and final newline as encoding/json's version 0
// encoding. A pending removal can omit records without copying live maps.
func (sb *Superblock) writeIndex(dst io.Writer) error {
	plan := sb.pendingRemoval()
	w := bufio.NewWriter(dst)
	ctx := sb.options.ctx()
	fmt.Fprintf(w, `{"version":%d,"generation":%d,"entries":`, sb.Version, sb.Generation)
	if err := writeRecords(ctx, w, sb.Entries, plan.entryRecord); err != nil {
		return err
	}
	w.WriteString(`,"blocks":`)
	if err := writeRecords(ctx, w, sb.Blocks, plan.blockRecord); err != nil {
		return err
	}
	w.WriteString(`,"blobs":`)
	if err := writeRecords(ctx, w, sb.Blobs, plan.blobRecord); err != nil {
		return err
	}
	stamp, err := json.Marshal(sb.LastUpdate)
	if err != nil {
		return err
	}
	w.WriteString(`,"last_update":`)
	w.Write(stamp)
	if len(sb.tombstones) > 0 {
		data, err := json.Marshal(sb.Tombstones())
		if err != nil {
			return err
		}
		w.WriteString(`,"tombstones":`)
		w.Write(data)
	}
	w.WriteString("}\n")
	return w.Flush()
}

func writeRecords[T any](ctx context.Context, w *bufio.Writer, records map[string]T, selectRecord func(string, T) (T, bool)) error {
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	return writeRecordKeys(ctx, w, records, keys, selectRecord)
}

func writeRecordKeys[T any](ctx context.Context, w *bufio.Writer, records map[string]T, keys []string, selectRecord func(string, T) (T, bool)) error {
	slices.Sort(keys)
	w.WriteByte('{')
	first := true
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		value, keep := selectRecord(key, records[key])
		if !keep {
			continue
		}
		if !first {
			w.WriteByte(',')
		}
		first = false
		name, err := json.Marshal(key)
		if err != nil {
			return err
		}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		w.Write(name)
		w.WriteByte(':')
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return w.WriteByte('}')
}

func (sb *Superblock) pendingRemoval() *removalPlan {
	if sb.tx != nil && sb.tx.removal != nil {
		return sb.tx.removal
	}
	return &removalPlan{}
}

func (p *removalPlan) entryRecord(path string, v Versions) (Versions, bool) {
	if changed, ok := p.paths[path]; ok {
		return changed, len(changed) != 0
	}
	return v, true
}
func (p *removalPlan) blockRecord(id string, b *Block) (*Block, bool) {
	n, changed := p.blocks[id]
	return b, !changed || n != 0
}
func (p *removalPlan) blobRecord(id string, b *Blob) (*Blob, bool) {
	n, changed := p.blobs[id]
	return b, !changed || n != 0
}
