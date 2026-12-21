// Package archiveformat checks the on-disk archive format without accessing
// storage. Ordinary readers reject damaged metadata. Recovery tools can still
// inspect intact sections and individual records.
package archiveformat

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"time"
)

const (
	// Version remains the default for newly created, unmigrated repositories.
	Version          = 0
	SegmentedVersion = 1
)

// Index keeps individual records raw so that one corrupt entry does not
// prevent fsck from recovering the others.
type Index struct {
	Directories   map[string]uint16
	Tombstones    []string
	HasVersion    bool
	Version       int
	Segments      map[string]string
	Generation    int
	LastUpdate    time.Time
	Entries       map[string]map[string]json.RawMessage
	Blobs, Blocks map[string]json.RawMessage
	Problems      []Problem
}

// Problem describes a repairable index defect. Unsupported versions always
// return an error, even if another part of the index is also damaged.
type Problem struct {
	Field, Detail string
}

// DecodeJSON requires exactly one value and consumes the entire gzip trailer.
func DecodeJSON(r io.Reader, dst any) error {
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	return checkEOF(decoder)
}

func checkEOF(decoder *json.Decoder) error {
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return fmt.Errorf("multiple JSON values")
	}
	return nil
}

func CheckVersion(version int) error {
	if version != Version && version != SegmentedVersion {
		return fmt.Errorf("unsupported archive version %d", version)
	}
	return nil
}

// DecodeIndex returns recoverable format problems separately from an
// unsupported version, for which even an attempted repair would be unsafe.
func DecodeIndex(r io.Reader, compressed bool) (*Index, error) {
	unreadable := func(err error) (*Index, error) {
		return &Index{Problems: []Problem{{"", "unreadable index: " + err.Error()}}}, nil
	}
	if compressed {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return unreadable(err)
		}
		defer gz.Close()
		r = gz
	}
	d := json.NewDecoder(r)
	start, err := d.Token()
	if err != nil {
		return unreadable(err)
	}
	if start == nil {
		return unreadable(errors.New("null superblock"))
	}
	if start != json.Delim('{') {
		return unreadable(errors.New("expected a JSON object"))
	}

	// Decode each section directly into its record map. Avoid retaining an
	// extra raw copy of the entire decompressed index alongside these records.
	idx := &Index{}
	valid := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return unreadable(err)
		}
		name, ok := key.(string)
		if !ok {
			return unreadable(errors.New("invalid index field name"))
		}
		if _, seen := valid[name]; seen {
			return nil, fmt.Errorf("duplicate index field %q", name)
		}
		if name == "version" {
			var raw json.RawMessage
			if err := d.Decode(&raw); err != nil {
				return unreadable(err)
			}
			version, err := strconv.Atoi(string(raw))
			if errors.Is(err, strconv.ErrRange) {
				return nil, fmt.Errorf("unsupported archive version %s", raw)
			}
			valid[name] = err == nil
			if err == nil {
				idx.Version, idx.HasVersion = version, true
				if err := CheckVersion(version); err != nil {
					return nil, err
				}
			}
			continue
		}
		if name == "tombstones" {
			if err := d.Decode(&idx.Tombstones); err != nil || idx.Tombstones == nil {
				return nil, errors.New("invalid tombstone list")
			}
			for i, p := range idx.Tombstones {
				if !ValidPath(p) || i > 0 && p <= idx.Tombstones[i-1] {
					return nil, fmt.Errorf("invalid or unsorted tombstone path %q", p)
				}
			}
			valid[name] = true
			continue
		}
		if name == "segments" {
			idx.Segments, err = decodeSegments(d)
			if err != nil {
				return nil, fmt.Errorf("invalid version 1 manifest: %w", err)
			}
			valid[name] = true
			continue
		}
		valid[name], err = idx.decodeField(d, name)
		if err != nil {
			return unreadable(err)
		}
	}
	if _, err := d.Token(); err != nil {
		return unreadable(err)
	}
	fields := []string{"version", "generation", "last_update"}
	if idx.Version == SegmentedVersion {
		if !valid["segments"] {
			return nil, fmt.Errorf("unsupported archive version 1 layout: missing segment manifest")
		}
		for _, name := range []string{"entries", "blobs", "blocks"} {
			if _, seen := valid[name]; seen {
				return nil, fmt.Errorf("archive version 1 mixes inline records and segments")
			}
		}
	} else {
		if _, seen := valid["segments"]; seen {
			return nil, fmt.Errorf("unexpected segments for archive version %d", idx.Version)
		}
		fields = append(fields, "entries", "blobs", "blocks")
	}
	if err := checkEOF(d); err != nil {
		return unreadable(err)
	}
	for _, field := range fields {
		if !valid[field] {
			idx.Problems = append(idx.Problems, Problem{field, "invalid or missing index field"})
		}
	}
	return idx, nil
}

// A wrong field type is recoverable. A syntax or stream error means the
// document cannot be trusted, even if some records have already been read.
func (idx *Index) decodeField(d *json.Decoder, name string) (bool, error) {
	var err error
	var present bool
	switch name {
	case "directories":
		err = d.Decode(&idx.Directories)
		present = idx.Directories != nil
	case "entries":
		err = d.Decode(&idx.Entries)
		present = idx.Entries != nil
	case "blobs":
		err = d.Decode(&idx.Blobs)
		present = idx.Blobs != nil
	case "blocks":
		err = d.Decode(&idx.Blocks)
		present = idx.Blocks != nil
	default:
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return false, err
		}
		switch name {
		case "generation":
			n, err := strconv.Atoi(string(raw))
			if err != nil || n < 0 || n == math.MaxInt {
				return false, nil
			}
			idx.Generation = n
		case "last_update":
			if string(raw) == "null" || json.Unmarshal(raw, &idx.LastUpdate) != nil {
				return false, nil
			}
		}
		return true, nil
	}
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		return false, nil
	}
	return present, err
}

// Encoding/json normally accepts duplicate map keys. In a manifest that
// could hide part of a generation, so require each slot exactly once at most.
func decodeSegments(d *json.Decoder) (map[string]string, error) {
	start, err := d.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('{') {
		return nil, errors.New("expected a segments object")
	}
	ids := make(map[string]string)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		slot, ok := token.(string)
		if !ok {
			return nil, errors.New("invalid segment key")
		}
		if _, exists := ids[slot]; exists {
			return nil, fmt.Errorf("duplicate segment %q", slot)
		}
		var id string
		if err := d.Decode(&id); err != nil {
			return nil, err
		}
		if !ValidIDFor(SegmentedVersion, id) {
			return nil, fmt.Errorf("invalid segment digest for %q", slot)
		}
		ids[slot] = id
	}
	_, err = d.Token()
	return ids, err
}
