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
	var plan removalPlan
	if sb.tx != nil && sb.tx.removal != nil {
		plan = *sb.tx.removal
	}
	w := bufio.NewWriter(dst)
	ctx := sb.options.ctx()
	fmt.Fprintf(w, `{"version":%d,"generation":%d,"entries":`, sb.Version, sb.Generation)
	if err := writeRecords(ctx, w, sb.Entries, func(path string, v Versions) (Versions, bool) {
		if changed, ok := plan.paths[path]; ok {
			return changed, len(changed) != 0
		}
		return v, true
	}); err != nil {
		return err
	}
	w.WriteString(`,"blocks":`)
	if err := writeRecords(ctx, w, sb.Blocks, func(id string, b *Block) (*Block, bool) {
		n, changed := plan.blocks[id]
		return b, !changed || n != 0
	}); err != nil {
		return err
	}
	w.WriteString(`,"blobs":`)
	if err := writeRecords(ctx, w, sb.Blobs, func(id string, b *Blob) (*Blob, bool) {
		n, changed := plan.blobs[id]
		return b, !changed || n != 0
	}); err != nil {
		return err
	}
	stamp, err := json.Marshal(sb.LastUpdate)
	if err != nil {
		return err
	}
	w.WriteString(`,"last_update":`)
	w.Write(stamp)
	w.WriteString("}\n")
	return w.Flush()
}

func writeRecords[T any](ctx context.Context, w *bufio.Writer, records map[string]T, selectRecord func(string, T) (T, bool)) error {
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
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
