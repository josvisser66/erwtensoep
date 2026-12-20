package fs

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

var ErrVerification = errors.New("verify failed")

// Verify checks that referenced blobs exist and that stored blobs are referenced.
// It runs in two phases: scan stored blobs (optional decompression) and then
// compare the stored sets with the superblock references.
func (sb *Superblock) Verify(shallow bool) error {
	ctx := sb.options.ctx()
	if err := ctx.Err(); err != nil {
		return err
	}
	report := func(phase, section string, count, total int64) error {
		sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: phase, Section: section, Count: count, Total: total})
		return ctx.Err()
	}
	type verifyIssue struct {
		key     string
		prefix  string
		detail  string
		matches []string
	}

	var (
		missing []verifyIssue
		orphans []string
		corrupt []verifyIssue
	)

	// Build maps from IDs to entry paths for tracing.
	blockRefs := make(map[string][]string)
	blobRefs := make(map[string][]string)
	for path, versions := range sb.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, v := range versions {
			if rf, ok := v.(*RegularFile); ok {
				blobRefs[rf.BlobID] = append(blobRefs[rf.BlobID], path)
			}
		}
	}
	for blobID, blob := range sb.Blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, blockID := range blob.Blocks {
			blockRefs[blockID] = append(blockRefs[blockID], blobRefs[blobID]...)
		}
	}

	addIssue := func(dst *[]verifyIssue, prefix, id string, detail string) {
		key := blobKey(prefix, id)
		var matches []string
		switch prefix {
		case "blocks":
			matches = append(matches, blockRefs[id]...)
		case "blobs":
			matches = append(matches, blobRefs[id]...)
		case "entries":
			matches = append(matches, id)
		}
		*dst = append(*dst, verifyIssue{
			key:     key,
			prefix:  prefix,
			detail:  detail,
			matches: matches,
		})
	}

	// verifyStored scans stored blobs under a prefix and records their IDs.
	// When shallow is false, it also fully decompresses each blob to detect corruption.
	verifyStored := func(prefix string, stored map[string]struct{}) error {
		var scanned int64
		if err := report("verify_scan", prefix, 0, -1); err != nil {
			return err
		}
		queue := newWorkQueue(sb.options)
		defer queue.wait()
		err := sb.storage.ListBlobs(prefix+"/", func(key string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := key[len(prefix)+1:]
			var problem error
			record := func() error {
				stored[id] = struct{}{}
				if problem != nil {
					addIssue(&corrupt, prefix, id, problem.Error())
				}
				scanned++
				return report("verify_scan", prefix, scanned, -1)
			}
			if shallow {
				return record()
			}
			return queue.submit(func() error {
				problem = sb.verifyObject(key)
				// Collect all corrupt objects. Only cancellation stops the scan.
				return ctx.Err()
			}, record)
		})
		if err != nil {
			return err
		}
		if err := queue.flush(); err != nil {
			return err
		}
		return report("verify_scan", prefix, scanned, scanned)
	}

	storedBlocks := make(map[string]struct{})
	if err := verifyStored("blocks", storedBlocks); err != nil {
		return err
	}
	storedBlobs := make(map[string]struct{})
	if err := verifyStored("blobs", storedBlobs); err != nil {
		return err
	}
	storedEntries := make(map[string]struct{})
	if err := verifyStored("entries", storedEntries); err != nil {
		return err
	}

	blockIDs := make([]string, 0, len(sb.Blocks))
	for id := range sb.Blocks {
		if err := ctx.Err(); err != nil {
			return err
		}
		blockIDs = append(blockIDs, id)
	}
	blobIDs := make([]string, 0, len(sb.Blobs))
	for id := range sb.Blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		blobIDs = append(blobIDs, id)
	}
	entryIDs := make([]string, 0, len(sb.Entries))
	for _, versions := range sb.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		for id := range versions {
			entryIDs = append(entryIDs, id)
		}
	}
	total := int64(len(blockIDs) + len(blobIDs) + len(entryIDs))
	var checked int64
	if err := report("references", "", 0, total); err != nil {
		return err
	}
	entries := make(map[string]struct{}, len(entryIDs))
	for _, id := range entryIDs {
		entries[id] = struct{}{}
	}
	sections := []struct {
		prefix string
		ids    []string
		stored map[string]struct{}
	}{
		{"blocks", blockIDs, storedBlocks}, {"blobs", blobIDs, storedBlobs}, {"entries", entryIDs, storedEntries},
	}
	for _, section := range sections {
		for _, id := range section.ids {
			if _, ok := section.stored[id]; !ok {
				addIssue(&missing, section.prefix, id, "missing")
			}
			checked++
			if err := report("references", section.prefix, checked, total); err != nil {
				return err
			}
		}
	}
	total = int64(len(storedBlocks) + len(storedBlobs) + len(storedEntries))
	checked = 0
	if err := report("orphans", "", 0, total); err != nil {
		return err
	}
	for _, section := range sections {
		for id := range section.stored {
			var indexed bool
			switch section.prefix {
			case "blocks":
				_, indexed = sb.Blocks[id]
			case "blobs":
				_, indexed = sb.Blobs[id]
			case "entries":
				_, indexed = entries[id]
			}
			if !indexed {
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
	for _, group := range []struct {
		phase  string
		issues []verifyIssue
	}{{"missing", missing}, {"corrupt", corrupt}} {
		for _, issue := range group.issues {
			sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: group.phase, Level: "error", Section: issue.prefix, Path: issue.key, Detail: issue.detail, Related: issue.matches})
		}
	}
	for _, key := range orphans {
		sb.options.Progress.Emit(progress.Event{Operation: "verify", Phase: "unreferenced", Level: "error", Path: key})
	}
	return fmt.Errorf("%w%s", ErrVerification, msg)
}

func (sb *Superblock) verifyObject(key string) (err error) {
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
