package fs

import (
	"errors"
	"fmt"
	"os"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

// FileLink selects one live source version. An empty VersionID selects the latest.
type FileLink struct {
	Source, Destination, VersionID string
}

// LinkVersion gives one live regular-file version a new, independent path.
func (sb *Superblock) LinkVersion(source, dest, id string) error {
	return sb.LinkVersions([]FileLink{{Source: source, Destination: dest, VersionID: id}})
}

// LinkVersions resolves every source against the original index, then publishes
// all new paths together. A source can supply any number of destinations.
func (sb *Superblock) LinkVersions(links []FileLink) (result error) {
	if err := sb.requireWritable(); err != nil {
		return err
	}
	if len(links) == 0 {
		return errors.New("at least one link is required")
	}
	ctx := sb.options.ctx()
	destinations := make(pathSet, len(links))
	entries := make([]*RegularFile, len(links))
	for i, link := range links {
		if err := ctx.Err(); err != nil {
			return err
		}
		if destinations[link.Destination] {
			return fmt.Errorf("duplicate destination %q", link.Destination)
		}
		entry, err := sb.linkEntry(link)
		if err != nil {
			return fmt.Errorf("link %d: %w", i+1, err)
		}
		destinations[link.Destination] = true
		entries[i] = entry
	}
	if err := sb.checkDestinationParents(destinations); err != nil {
		return err
	}
	// One pass catches both occupied paths and inferred directories.
	for name := range sb.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if destinations.covers(name) {
			return fmt.Errorf("destination conflicts with existing path %q", name)
		}
	}
	tx, err := sb.beginTransaction(ctx)
	if err != nil {
		return err
	}
	defer func() { result = tx.finish(result) }()
	tx.detachEntries()
	stage := mergeStage{dst: tx.work}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := entryID(sb.Version, entry)
		// A snapshot may already retain this exact destination descriptor.
		if err := stage.stageDescriptor(sb.entriesDir, id, entry); err != nil {
			return fmt.Errorf("link %q: %w", entry.Path, err)
		}
		tx.work.addEntry(id, entry)
	}
	return tx.commit()
}

func (sb *Superblock) linkEntry(link FileLink) (*RegularFile, error) {
	source, dest, id := link.Source, link.Destination, link.VersionID
	for _, name := range []string{source, dest} {
		if !archiveformat.ValidPath(name) {
			return nil, fmt.Errorf("invalid archive path %q", name)
		}
	}
	if sb.tombstones.covers(dest) {
		return nil, fmt.Errorf("destination %q is blocked by a tombstone", dest)
	}
	versions := sb.Entries[source]
	if len(versions) == 0 {
		return nil, fmt.Errorf("%q: %w", source, os.ErrNotExist)
	}
	if id == "" {
		id, _ = versions.Latest()
	}
	entry := versions[id]
	if entry == nil {
		return nil, fmt.Errorf("%q: live version %q: %w", source, id, os.ErrNotExist)
	}
	file, ok := entry.(*RegularFile)
	if !ok {
		return nil, fmt.Errorf("%q: version %s is not a regular file", source, id)
	}
	if file.Path != source || entryID(sb.Version, file) != id || sb.Blobs[file.BlobID] == nil {
		return nil, fmt.Errorf("inconsistent entry at %q, run fsck -n before linking it", source)
	}

	linked := *file
	linked.Path = dest
	linked.Current = false // The source's tie-breaking preference is path-specific.
	return &linked, nil
}
