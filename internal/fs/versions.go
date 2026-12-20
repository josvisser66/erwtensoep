package fs

import (
	"cmp"
	"errors"
	"maps"
	"math"
)

// Versions holds the saved entries for a single archive path, keyed by entry ID.
type Versions map[string]Entry

// Latest selects the same saved version for browsing and restoration.
func (versions Versions) Latest() (string, Entry) {
	var newest Entry
	var newestID string
	for id, entry := range versions {
		if entry != nil && (newest == nil || CompareVersions(entry, id, newest, newestID) > 0) {
			newestID, newest = id, entry
		}
	}
	return newestID, newest
}

// CompareVersions returns a positive value if a is newer. Equal modification
// times use the revision assigned on import, then the historical ID tie break.
func CompareVersions(a Entry, aID string, b Entry, bID string) int {
	if order := a.GetFileStats().MTime.Compare(b.GetFileStats().MTime); order != 0 {
		return order
	}
	if preferred(a) != preferred(b) {
		if preferred(a) {
			return 1
		}
		return -1
	}
	if order := cmp.Compare(revision(a), revision(b)); order != 0 {
		return order
	}
	return cmp.Compare(aID, bID)
}

func revision(entry Entry) uint32 {
	if file, ok := entry.(*RegularFile); ok {
		return file.Revision
	}
	return 0
}

func (sb *Superblock) checkContent() bool {
	return sb.options.ChangeDetection == "" || sb.options.ChangeDetection == "content"
}

// resolveFileVersion reuses a matching version or reserves a revision for a
// new one. Include earlier members of this tar before publishing its index.
// Only version 0 uses a metadata-only ID for an initial file version.
func (sb *Superblock) resolveFileVersion(file *RegularFile, pending Versions) (bool, error) {
	if sb.checkContent() && file.BlobID == "" {
		return false, nil // Requires the payload first.
	}
	var match *RegularFile
	var matchID string
	var next uint32
	for _, versions := range []Versions{sb.Entries[file.Path], pending} {
		for id, value := range versions {
			old, ok := value.(*RegularFile)
			if !ok || old.MTime.Unix() != file.MTime.Unix() {
				continue
			}
			sameStats := old.Size == file.Size && old.Mode == file.Mode && old.Owner == file.Owner && old.Group == file.Group
			sameTime := old.MTime.Equal(file.MTime)
			if sameStats && (sameTime || sb.options.ChangeDetection == "fast") &&
				(!sb.checkContent() || old.BlobID == file.BlobID) {
				if match == nil || CompareVersions(old, id, match, matchID) > 0 {
					match, matchID = old, id
				}
			}
			if sameStats || sameTime {
				if old.Revision == math.MaxUint32 {
					return false, errors.New("file revision limit reached")
				}
				next = max(next, old.Revision+1)
			}
		}
	}
	if match != nil {
		file.BlobID, file.Revision = match.BlobID, match.Revision
		return true, nil
	}
	file.Revision = next
	return false, nil
}

func (sb *Superblock) addEntry(id string, entry Entry) {
	if sb.tx != nil {
		sb.tx.dirty = true
	}
	name := entry.GetPath()
	if sb.Entries[name] == nil {
		sb.Entries[name] = make(Versions)
	} else if sb.tx != nil && sb.tx.copiedVersions != nil && !sb.tx.copiedVersions[name] {
		sb.Entries[name] = maps.Clone(sb.Entries[name])
	}
	if sb.tx != nil && sb.tx.copiedVersions != nil {
		sb.tx.copiedVersions[name] = true
	}
	sb.Entries[name][id] = entry
}

func preferred(e Entry) bool { f, ok := e.(*RegularFile); return ok && f.Current }
func withPreference(e Entry, current bool) Entry {
	if f, ok := e.(*RegularFile); ok && f.Current != current {
		v := *f
		v.Current = current
		return &v
	}
	return e
}

// Keep immutable file descriptors independent of which version was last
// observed. An A -> B -> A reversion reuses the original descriptor and blob.
func (sb *Superblock) selectContent(file *RegularFile) bool {
	if !sb.checkContent() || file.BlobID == "" {
		return false
	}
	v := sb.Entries[file.Path]
	id := entryID(sb.Version, file)
	if len(v) < 2 || v[id] == nil {
		return false
	}
	current, e := v.Latest()
	if current == id || !e.GetFileStats().MTime.Equal(file.MTime) {
		return false
	}
	for key, old := range v {
		if changed := withPreference(old, key == id); changed != old {
			sb.addEntry(key, changed)
		}
	}
	return true
}

func (sb *Superblock) selectTarContents(members []*tarMember) int {
	seen := make(map[string]bool)
	n := 0
	for i := len(members) - 1; i >= 0; i-- {
		m := members[i]
		if !m.include || m.file == nil || seen[m.name] {
			continue
		}
		seen[m.name] = true
		if sb.selectContent(m.file) {
			n++
		}
	}
	return n
}
