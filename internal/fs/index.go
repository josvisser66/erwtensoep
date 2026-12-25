package fs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

// Index is the read-only query surface for a single published generation.
// Missing keys return nil without an error. Results belong to the index.
// List visits each path with a literal prefix once, in unspecified order.
type Index interface {
	Lookup(path string) (Versions, error)
	List(prefix string, visit func(string, Versions) error) error
	GetBlob(id string) (*Blob, error)
	GetBlock(id string) (*Block, error)
	// ReadFirstBlock verifies and decompresses only the first data block.
	ReadFirstBlock(file *RegularFile) ([]byte, error)
	Snapshots() []SnapshotInfo
}

// OpenIndex chooses the query implementation from the repository header.
// Full validation (GetSuperblock, verify, fsck and writers) also follows
// references between sections. Query reads validate only requested records.
func OpenIndex(options *Options) (Index, error) {
	sb, err := openIndexRoot(options)
	if err != nil {
		return nil, err
	}
	if sb.Version == archiveformat.SegmentedVersion {
		return &segmentIndex{sb: sb}, nil
	}
	return sb, nil
}

// TombstoneIndex lets marker queries skip the data segments in version 1.
type TombstoneIndex interface {
	Tombstones() []string
	ExportTombstones(dir string) (int, error)
}

func OpenTombstones(options *Options) (TombstoneIndex, error) {
	sb, err := openIndexRoot(options)
	if err != nil {
		return nil, err
	}
	return sb, nil
}

func openIndexRoot(options *Options) (*Superblock, error) {
	if options.ArchiveDir == "" {
		return nil, errors.New("archive-dir is required")
	}
	defer options.Progress.Measure("index", "read_index", options.ArchiveDir)()
	if err := ensureStorage(options); err != nil {
		return nil, err
	}
	sb := newSuperblock(options)
	if err := sb.loadIndex(true); err != nil {
		return nil, err
	}
	return sb, nil
}

func (sb *Superblock) Lookup(name string) (Versions, error) {
	return sb.Entries[name], sb.options.ctx().Err()
}
func (sb *Superblock) GetBlock(id string) (*Block, error) {
	return sb.Blocks[id], sb.options.ctx().Err()
}
func (sb *Superblock) GetBlob(id string) (*Blob, error) { return sb.Blobs[id], sb.options.ctx().Err() }
func (sb *Superblock) List(prefix string, visit func(string, Versions) error) error {
	for name, v := range sb.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		if strings.HasPrefix(name, prefix) {
			if err := visit(name, v); err != nil {
				return err
			}
		}
	}
	return sb.options.ctx().Err()
}

type segmentIndex struct{ sb *Superblock }

func (s *segmentIndex) Snapshots() []SnapshotInfo { return s.sb.Snapshots() }

func (s *segmentIndex) Lookup(name string) (Versions, error) {
	rows, err := readSegment[map[string]json.RawMessage](s.sb, slot("entries", name))
	if err != nil {
		return nil, err
	}
	if _, ok := rows[name]; !ok {
		return nil, nil
	}
	return s.sb.parseVersions(name, rows[name])
}

func (s *segmentIndex) List(prefix string, visit func(string, Versions) error) error {
	mask := uint16(0xffff)
	if strings.HasSuffix(prefix, "/") && s.sb.directories != nil {
		mask = s.sb.directories[strings.TrimSuffix(prefix, "/")]
	}
	for part := range s.sb.segments {
		if !strings.HasPrefix(part, "entries/") || mask&(1<<strings.IndexByte(digits, part[8])) == 0 {
			continue
		}
		rows, err := readSegment[map[string]json.RawMessage](s.sb, part)
		if err != nil {
			return err
		}
		for name, raw := range rows {
			if err := s.sb.options.ctx().Err(); err != nil {
				return err
			}
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			v, err := s.sb.parseVersions(name, raw)
			if err != nil {
				return err
			}
			if err := visit(name, v); err != nil {
				return err
			}
		}
	}
	return s.sb.options.ctx().Err()
}

func (s *segmentIndex) GetBlock(id string) (*Block, error) {
	return lookupRecord(s.sb, "blocks", id, parseCheckedBlock)
}
func (s *segmentIndex) GetBlob(id string) (*Blob, error) {
	return lookupRecord(s.sb, "blobs", id, parseCheckedBlob)
}
func lookupRecord[T any](sb *Superblock, section, id string, parse func(json.RawMessage, string) (*T, error)) (*T, error) {
	rows, err := readSegment[json.RawMessage](sb, slot(section, id))
	if err != nil {
		return nil, err
	}
	raw, ok := rows[id]
	if !ok {
		return nil, nil
	}
	if !archiveformat.ValidIDFor(sb.Version, id) {
		return nil, fmt.Errorf("invalid %s ID %q", section, id)
	}
	return parse(raw, id)
}
