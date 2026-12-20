package fs

import (
	"archive/tar"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// HistoryRecord describes one saved version, including views from which it
// can still be restored after removal from the live generation.
type HistoryRecord struct {
	ID           string
	Entry        Entry
	Live, Latest bool
	Snapshots    []string
}

func History(opts Options, name string) ([]HistoryRecord, error) {
	opts.ReadOnly = true
	idx, err := OpenIndex(&opts)
	if err != nil {
		return nil, err
	}
	records := make(map[string]*HistoryRecord)
	collect := func(v Versions, snapshot string) {
		latest, _ := v.Latest()
		for id, e := range v {
			r := records[id]
			if r == nil {
				r = &HistoryRecord{ID: id, Entry: e}
				records[id] = r
			}
			if snapshot == "" {
				r.Live = true
				r.Latest = id == latest
			} else {
				r.Snapshots = append(r.Snapshots, snapshot)
			}
		}
	}
	live, err := idx.Lookup(name)
	if err != nil {
		return nil, err
	}
	collect(live, "")
	if s, ok := idx.(*segmentIndex); ok {
		// Look up just the path's partition, once per distinct segment.
		part := slot("entries", name)
		seen := map[string]Versions{s.sb.segments[part]: live}
		for _, snap := range s.Snapshots() {
			segments := s.sb.snapshots[snap.Name].Segments
			id := segments[part]
			v, ok := seen[id]
			if !ok {
				view := *s.sb
				view.segments = segments
				v, err = (&segmentIndex{sb: &view}).Lookup(name)
				if err != nil {
					return nil, err
				}
				seen[id] = v
			}
			collect(v, snap.Name)
		}
	}
	out := make([]HistoryRecord, 0, len(records))
	for _, r := range records {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b HistoryRecord) int { return CompareVersions(b.Entry, b.ID, a.Entry, a.ID) })
	return out, nil
}

// writeContent checks the full block before considering an export successful,
// including on legacy repositories whose fast preview reader checks only gzip.
func (sb *Superblock) writeContent(w io.Writer, f *RegularFile) error {
	b := sb.Blobs[f.BlobID]
	if b == nil {
		return fmt.Errorf("missing blob %s", f.BlobID)
	}
	var total int64
	for _, id := range b.Blocks {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		block, err := copyCheckedBlock(sb.storage, blobKey(sb.blocksDir, id), id, w)
		if err != nil {
			return fmt.Errorf("%q: %w", f.Path, err)
		}
		if indexed := sb.Blocks[id]; indexed == nil || block.Size != indexed.Size {
			return fmt.Errorf("incorrect size for block %s", id)
		}
		total += int64(block.Size)
	}
	if total != f.SizeBytes() {
		return fmt.Errorf("incorrect length for %q", f.Path)
	}
	return nil
}

// Export streams the selected logical tree in portable PAX tar format.
func (sb *Superblock) Export(out io.Writer, patterns []string) error {
	paths := slices.Sorted(maps.Keys(sb.Entries))
	if len(patterns) != 0 {
		paths = sb.matchingPaths(patterns)
		if len(paths) == 0 {
			return errors.New("no matching paths")
		}
	}
	if err := validateRestorePaths(paths); err != nil {
		return err
	}
	tw := tar.NewWriter(out)
	for _, name := range paths {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		_, entry := sb.Entries[name].Latest()
		stat := entry.GetFileStats()
		h := &tar.Header{Name: name, Mode: int64(stat.Mode.Perm()), ModTime: stat.MTime, Uname: stat.Owner, Gname: stat.Group, Format: tar.FormatPAX}
		switch e := entry.(type) {
		case *RegularFile:
			h.Typeflag = tar.TypeReg
			h.Size = e.SizeBytes()
		case *Symlink:
			h.Typeflag = tar.TypeSymlink
			h.Linkname = e.Target
		default:
			return fmt.Errorf("unsupported entry %q", name)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if f, ok := entry.(*RegularFile); ok {
			if err := sb.writeContent(tw, f); err != nil {
				return err
			}
		}
	}
	return tw.Close()
}

type Difference struct{ Kind, Path string }

// Diff compares the newest visible versions, ignoring repository-specific IDs,
// compression, encryption, and revision numbering. Equal-format comparisons
// use content addresses. Across formats read each distinct payload once.
func (sb *Superblock) Diff(right *Superblock, visit func(Difference) error) error {
	names := make(map[string]bool, len(sb.Entries))
	for name := range sb.Entries {
		names[name] = true
	}
	for name := range right.Entries {
		names[name] = true
	}
	digests := make(map[string]string)
	content := func(s *Superblock, e Entry) (string, error) {
		if link, ok := e.(*Symlink); ok {
			return "link:" + link.Target, nil
		}
		f := e.(*RegularFile)
		if sb.Version == right.Version {
			return f.BlobID, nil
		}
		key := fmt.Sprintf("%d/%s", s.Version, f.BlobID)
		if d, ok := digests[key]; ok {
			return d, nil
		}
		h := sha256.New()
		if err := s.writeContent(h, f); err != nil {
			return "", err
		}
		d := string(h.Sum(nil))
		digests[key] = d
		return d, nil
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		_, a := sb.Entries[name].Latest()
		_, b := right.Entries[name].Latest()
		kind := ""
		switch {
		case a == nil:
			kind = "added"
		case b == nil:
			kind = "removed"
		default:
			x, y := a.GetFileStats(), b.GetFileStats()
			if x.Mode.Type() != y.Mode.Type() {
				kind = "type"
			} else {
				leftID, err := content(sb, a)
				if err != nil {
					return err
				}
				rightID, err := content(right, b)
				if err != nil {
					return err
				}
				if leftID != rightID {
					kind = "content"
				}
			}
			if x.Mode.Perm() != y.Mode.Perm() || x.Owner != y.Owner || x.Group != y.Group || !x.MTime.Equal(y.MTime) {
				if kind != "" {
					kind += "+"
				}
				kind += "metadata"
			}
		}
		if kind != "" {
			if err := visit(Difference{kind, name}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ComparisonViews pins both sides to one root and unlocks the repository
// once. A later publication cannot change one side of this comparison.
func ComparisonViews(opts Options, right string) (*Superblock, *Superblock, error) {
	left := opts.Snapshot
	opts.ReadOnly = true
	opts.Snapshot = ""
	repo, err := OpenRepository(opts, OpenExisting)
	if err != nil {
		return nil, nil, err
	}
	live, err := repo.View()
	if err != nil {
		return nil, nil, err
	}
	live.cache = newCache(&opts)
	view := func(name string) (*Superblock, error) {
		if name == "" {
			return live, nil
		}
		return live.snapshotView(name)
	}
	a, err := view(left)
	if err != nil {
		return nil, nil, err
	}
	b, err := view(right)
	return a, b, err
}
