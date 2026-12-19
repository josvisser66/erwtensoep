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

const Version = 0

// Index keeps individual records raw so that one corrupt entry does not
// prevent fsck from recovering the others.
type Index struct {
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
	if version != Version {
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
				if err := CheckVersion(version); err != nil {
					return nil, err
				}
			}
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
	if err := checkEOF(d); err != nil {
		return unreadable(err)
	}
	for _, field := range []string{"version", "generation", "last_update", "entries", "blobs", "blocks"} {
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
