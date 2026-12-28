package fs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

// An immutable segment is a gzip-compressed JSON object. A generation
// publishes just the root manifest after every referenced object is durable.
// Slots are stable across insertions and independent of iteration order.
type manifest struct {
	Directories map[string]uint16 `json:"directories,omitempty"`
	Tombstones  []string          `json:"tombstones,omitempty"`
	Version     int               `json:"version"`
	Generation  int               `json:"generation"`
	LastUpdate  time.Time         `json:"last_update"`
	Segments    map[string]string `json:"segments"`
}

const digits = "0123456789abcdef"

func partition(key string) byte {
	sum := sha256.Sum256([]byte(key))
	return sum[0] >> 4
}

func slot(section, key string) string {
	if section == "snapshots" {
		return snapshotSlot
	}
	return section + "/" + string(digits[partition(key)])
}

func validateManifest(segments map[string]string) error {
	for name, id := range segments {
		section, suffix, _ := strings.Cut(name, "/")
		if (section != "entries" && section != "blocks" && section != "blobs" && name != snapshotSlot) ||
			len(suffix) != 1 || !strings.Contains(digits, suffix) || !archiveformat.ValidIDFor(archiveformat.SegmentedVersion, id) {
			return fmt.Errorf("invalid index segment %q with digest %q", name, id)
		}
	}
	return nil
}

func (sb *Superblock) encodeManifest() ([]byte, error) {
	segments := make(map[string]string)
	if sb.tx != nil && sb.tx.catalogOnly {
		maps.Copy(segments, sb.segments)
		delete(segments, snapshotSlot)
	} else {
		sb.changed = sb.changedSlots()
		defer func() { sb.changed = nil }()
		sb.reuseClean(segments)
		if err := sb.stageRecords(segments, sb, sb.pendingRemoval()); err != nil {
			return nil, err
		}
	}
	if len(sb.snapshots) > 0 {
		if err := stageSection(sb, segments, "snapshots", sb.snapshots, func(_ string, r snapshotRecord) (snapshotRecord, bool) { return r, true }); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	sb.directories = sb.directoryHints()
	err := json.NewEncoder(gz).Encode(manifest{
		Directories: sb.directories, Tombstones: sb.Tombstones(), Version: sb.Version,
		Generation: sb.Generation, LastUpdate: sb.LastUpdate, Segments: segments,
	})
	if err := errors.Join(err, gz.Close()); err != nil {
		return nil, err
	}
	sb.segments = segments
	return out.Bytes(), nil
}

// Write a live or filtered historical view using the destination transaction.
func (sb *Superblock) stageRecords(segments map[string]string, view *Superblock, plan *removalPlan) error {
	if err := stageSection(sb, segments, "blocks", view.Blocks, plan.blockRecord); err != nil {
		return err
	}
	if err := stageSection(sb, segments, "blobs", view.Blobs, plan.blobRecord); err != nil {
		return err
	}
	return stageSection(sb, segments, "entries", view.Entries, plan.entryRecord)
}

func stageSection[T any](sb *Superblock, next map[string]string, section string, records map[string]T, selectRecord func(string, T) (T, bool)) error {
	ctx := sb.options.ctx()
	groups := make(map[string][]string)
	for key, record := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, keep := selectRecord(key, record); keep {
			name := slot(section, key)
			if sb.changed != nil && section != "snapshots" && !sb.changed[name] {
				continue
			}
			groups[name] = append(groups[name], key)
		}
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := bufio.NewWriter(gz)
	for name, keys := range groups {
		out.Reset()
		gz.Reset(&out)
		w.Reset(gz)
		if err := writeRecordKeys(ctx, w, records, keys, selectRecord); err != nil {
			return err
		}
		if err := errors.Join(w.Flush(), gz.Close()); err != nil {
			return err
		}
		id := indexDigest(out.Bytes())
		next[name] = id
		if sb.segments[name] == id || sb.options.DryRun {
			continue
		}
		key := segmentKey(name, id)
		// A previous generation may already have stored exactly this segment.
		// Never trust an unreferenced object just because its name matches.
		old, err := readRawObject(sb.storage, key)
		switch {
		case err == nil && bytes.Equal(old, out.Bytes()):
			continue
		case errors.Is(err, os.ErrNotExist):
			data := out.Bytes()
			if sb.tx != nil && sb.tx.plan.Batches != nil {
				// The next segment must not reuse a pending upload's buffer.
				out = bytes.Buffer{}
			}
			if err := sb.stagePut(key, data); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			continue
		case err != nil:
			return fmt.Errorf("%s: %w", key, err)
		case sb.tx == nil || !sb.tx.plan.Repair:
			return fmt.Errorf("%s: conflicting stored index segment", key)
		}
		if err := sb.storage.PutBlob(key, out.Bytes()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

func readSegment[T any](sb *Superblock, name string) (map[string]T, error) {
	if err := sb.options.ctx().Err(); err != nil {
		return nil, err
	}
	id, present := sb.segments[name]
	if !present {
		return nil, nil
	}
	key := segmentKey(name, id)
	data := sb.cache.lookup(key)
	var err error
	if data == nil {
		data, err = readRawObject(sb.storage, key)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	corrupt := func(err error) (map[string]T, error) {
		return nil, &corruptObjectError{fmt.Errorf("%s (%s): %w", key, name, err)}
	}
	if indexDigest(data) != id {
		return corrupt(errors.New("index segment SHA-256 mismatch"))
	}
	sb.cache.put(key, data)
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return corrupt(err)
	}
	var rows map[string]T
	if err := errors.Join(archiveformat.DecodeJSON(gz, &rows), gz.Close()); err != nil {
		return corrupt(err)
	}
	if len(rows) == 0 {
		return corrupt(errors.New("empty index segment"))
	}
	section, _, _ := strings.Cut(name, "/")
	for k := range rows {
		if slot(section, k) != name {
			return corrupt(fmt.Errorf("misplaced record %q", k))
		}
	}
	return rows, nil
}

// Full-index commands retain version 0's cross-record validation. Fsck can
// reconstruct damaged or missing segments from the independent descriptors.
func (sb *Superblock) expandSegments(idx *archiveformat.Index, repair bool) error {
	if idx.Version != archiveformat.SegmentedVersion {
		return nil
	}
	advance := sb.indexCounter(idx)
	idx.Entries = make(map[string]map[string]json.RawMessage)
	idx.Blocks = make(map[string]json.RawMessage)
	idx.Blobs = make(map[string]json.RawMessage)
	for name := range idx.Segments {
		if name == snapshotSlot {
			continue
		}
		var err error
		if strings.HasPrefix(name, "entries/") {
			var rows map[string]map[string]json.RawMessage
			rows, err = readSegment[map[string]json.RawMessage](sb, name)
			maps.Copy(idx.Entries, rows)
		} else {
			var rows map[string]json.RawMessage
			rows, err = readSegment[json.RawMessage](sb, name)
			if strings.HasPrefix(name, "blocks/") {
				maps.Copy(idx.Blocks, rows)
			} else {
				maps.Copy(idx.Blobs, rows)
			}
		}
		if err != nil {
			var corrupt *corruptObjectError
			if !repair || (!errors.As(err, &corrupt) && !errors.Is(err, os.ErrNotExist)) {
				return err
			}
			idx.Problems = append(idx.Problems, archiveformat.Problem{Field: name, Detail: err.Error()})
			delete(sb.segments, name)
		}
		advance()
	}
	return nil
}
