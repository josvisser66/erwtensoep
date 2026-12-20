package fs

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

var ErrVerification = errors.New("verify failed")

type verifyIssue struct {
	prefix, id, detail string
}

// Verify checks that referenced blobs exist and that stored blobs are referenced.
// It runs in two phases: scan stored blobs (optional decompression) and then
// compare the stored sets with the superblock references.
func (sb *Superblock) Verify(shallow bool) error {
	// A live check covers the union, including data retained only by snapshots.
	// A historical check is restricted to that snapshot's own objects.
	var selected map[string]bool
	if sb.historical {
		selected = sb.objectKeys()
	} else if len(sb.snapshots) > 0 {
		union := *sb
		union.Blocks, union.Blobs = maps.Clone(sb.Blocks), maps.Clone(sb.Blobs)
		union.Entries = make(map[string]Versions, len(sb.Entries))
		for path, v := range sb.Entries {
			union.Entries[path] = maps.Clone(v)
		}
		if err := sb.visitSnapshots(func(view *Superblock) {
			maps.Copy(union.Blocks, view.Blocks)
			maps.Copy(union.Blobs, view.Blobs)
			for name, versions := range view.Entries {
				if union.Entries[name] == nil {
					union.Entries[name] = versions
				} else {
					maps.Copy(union.Entries[name], versions)
				}
			}
		}); err != nil {
			return err
		}
		sb = &union
	}
	ctx := sb.options.ctx()
	if err := ctx.Err(); err != nil {
		return err
	}
	report := func(phase, section string, count, total int64) error {
		sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: phase, Section: section, Count: count, Total: total})
		return ctx.Err()
	}
	var missing, corrupt []verifyIssue
	var orphans []string

	// verifyStored scans stored blobs under a prefix and records their IDs.
	// When shallow is false, it also fully decompresses each blob to detect corruption.
	verifyStored := func(prefix string, stored map[string]bool) error {
		var scanned int64
		if err := report("verify_scan", prefix, 0, -1); err != nil {
			return err
		}
		queue := newWorkQueue(sb.options)
		defer queue.wait()
		record := func(id string, problem error) error {
			stored[id] = false
			if problem != nil {
				corrupt = append(corrupt, verifyIssue{prefix, id, problem.Error()})
			}
			scanned++
			return report("verify_scan", prefix, scanned, -1)
		}
		err := storage.StreamKeys(sb.storage, prefix+"/", func(key string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if selected != nil && !selected[key] {
				return nil
			}
			id := key[len(prefix)+1:]
			if shallow {
				return record(id, nil)
			}
			var problem error
			return queue.submit(func() error {
				problem = sb.verifyObject(key)
				// Collect all corrupt objects. Only cancellation stops the scan.
				return ctx.Err()
			}, func() error { return record(id, problem) })
		})
		if err != nil {
			return err
		}
		if err := queue.flush(); err != nil {
			return err
		}
		return report("verify_scan", prefix, scanned, scanned)
	}

	storedBlocks := make(map[string]bool, len(sb.Blocks))
	if err := verifyStored("blocks", storedBlocks); err != nil {
		return err
	}
	storedBlobs := make(map[string]bool, len(sb.Blobs))
	if err := verifyStored("blobs", storedBlobs); err != nil {
		return err
	}
	storedEntries := make(map[string]bool, len(sb.Entries))
	if err := verifyStored("entries", storedEntries); err != nil {
		return err
	}

	// Mark matches in the inventory itself. There is no need for a second
	// collection of IDs or for a reverse index of every referenced path.
	total := int64(len(sb.Blocks) + len(sb.Blobs))
	for _, versions := range sb.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		total += int64(len(versions))
	}
	var checked int64
	if err := report("references", "", 0, total); err != nil {
		return err
	}
	check := func(prefix, id string, stored map[string]bool) error {
		if _, ok := stored[id]; ok {
			stored[id] = true
		} else {
			missing = append(missing, verifyIssue{prefix, id, "missing"})
		}
		checked++
		return report("references", prefix, checked, total)
	}
	for id := range sb.Blocks {
		if err := check("blocks", id, storedBlocks); err != nil {
			return err
		}
	}
	for id := range sb.Blobs {
		if err := check("blobs", id, storedBlobs); err != nil {
			return err
		}
	}
	for _, versions := range sb.Entries {
		for id := range versions {
			if err := check("entries", id, storedEntries); err != nil {
				return err
			}
		}
	}
	total = int64(len(storedBlocks) + len(storedBlobs) + len(storedEntries))
	checked = 0
	if err := report("orphans", "", 0, total); err != nil {
		return err
	}
	for _, section := range []struct {
		prefix string
		stored map[string]bool
	}{{"blocks", storedBlocks}, {"blobs", storedBlobs}, {"entries", storedEntries}} {
		for id, matched := range section.stored {
			if !matched {
				orphans = append(orphans, blobKey(section.prefix, id))
			}
			checked++
			if err := report("orphans", section.prefix, checked, total); err != nil {
				return err
			}
		}
	}
	if len(missing) == 0 && len(orphans) == 0 && len(corrupt) == 0 {
		return nil
	}

	msg := ""
	if len(missing) > 0 {
		msg += fmt.Sprintf(": %d missing", len(missing))
	}
	if len(orphans) > 0 {
		msg += fmt.Sprintf(": %d unreferenced", len(orphans))
	}
	if len(corrupt) > 0 {
		msg += fmt.Sprintf(": %d corrupt", len(corrupt))
	}
	result := fmt.Errorf("%w%s", ErrVerification, msg)
	if sb.options.Progress == nil {
		return result
	}
	related, err := sb.verifyReferences(missing, corrupt)
	if err != nil {
		return err
	}
	for _, group := range []struct {
		phase  string
		issues []verifyIssue
	}{{"missing", missing}, {"corrupt", corrupt}} {
		for _, issue := range group.issues {
			if err := ctx.Err(); err != nil {
				return err
			}
			sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: group.phase, Level: "error", Section: issue.prefix, Path: blobKey(issue.prefix, issue.id), Detail: issue.detail, Related: related(issue)})
		}
	}
	for _, key := range orphans {
		if err := ctx.Err(); err != nil {
			return err
		}
		sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: "unreferenced", Level: "error", Path: key})
	}
	return result
}

func (sb *Superblock) verifyObject(key string) (err error) {
	if sb.Version == archiveformat.SegmentedVersion {
		section, id, _ := strings.Cut(key, "/")
		if !archiveformat.ValidIDFor(sb.Version, id) {
			return fmt.Errorf("invalid version 1 object ID %q", id)
		}
		switch section {
		case "blocks":
			_, err = readCheckedBlock(sb.storage, key, id)
		case "blobs":
			_, err = readDescriptor(sb.storage, key, id, parseCheckedBlob)
		case "entries":
			_, err = readDescriptor(sb.storage, key, id, parseCheckedEntry)
		}
		return err
	}
	r, err := sb.storage.GetBlob(key)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, storage.ContextReader{Context: sb.options.ctx(), Reader: gz})
	return errors.Join(err, gz.Close())
}

// Trace only damaged IDs. Keep paths once per affected blob even if many
// of its blocks failed. Expand and deduplicate one diagnostic at a time.
func (sb *Superblock) verifyReferences(groups ...[]verifyIssue) (func(verifyIssue) []string, error) {
	blocks := make(map[string][]string)
	blobs := make(map[string][]string)
	entries := make(map[string][]string)
	for _, group := range groups {
		for _, issue := range group {
			switch issue.prefix {
			case "blocks":
				blocks[issue.id] = nil
			case "blobs":
				blobs[issue.id] = nil
			case "entries":
				entries[issue.id] = nil
			}
		}
	}
	if len(blocks) > 0 {
		for id, blob := range sb.Blobs {
			if err := sb.options.ctx().Err(); err != nil {
				return nil, err
			}
			for _, block := range blob.Blocks {
				if ids, wanted := blocks[block]; wanted && (len(ids) == 0 || ids[len(ids)-1] != id) {
					blocks[block] = append(ids, id)
					blobs[id] = nil
				}
			}
		}
	}
	if len(blobs)+len(entries) > 0 {
		for name, versions := range sb.Entries {
			if err := sb.options.ctx().Err(); err != nil {
				return nil, err
			}
			for id, entry := range versions {
				if _, wanted := entries[id]; wanted {
					entries[id] = append(entries[id], name)
				}
				if file, ok := entry.(*RegularFile); ok {
					if names, wanted := blobs[file.BlobID]; wanted && (len(names) == 0 || names[len(names)-1] != name) {
						blobs[file.BlobID] = append(names, name)
					}
				}
			}
		}
	}
	return func(issue verifyIssue) []string {
		var paths []string
		switch issue.prefix {
		case "entries":
			paths = entries[issue.id]
		case "blobs":
			paths = slices.Clone(blobs[issue.id])
		case "blocks":
			for _, id := range blocks[issue.id] {
				paths = append(paths, blobs[id]...)
			}
		}
		slices.Sort(paths)
		return slices.Compact(paths)
	}, nil
}
