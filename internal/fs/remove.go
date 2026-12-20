package fs

import (
	"errors"
	"fmt"
	"maps"
)

// RemoveTargets returns sorted, unique paths using the same selection rules as
// RestoreTargets: exact files take precedence; a trailing slash selects only
// descendants. Removal permits selecting a file and its descendants together.
func (sb *Superblock) RemoveTargets(patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, errors.New("no remove patterns specified")
	}

	return sb.matchingPaths(patterns), nil
}

// Remove deletes entries matching patterns and prunes unreferenced blobs and blocks.
func (sb *Superblock) Remove(patterns []string) (int, error) {
	targets, err := sb.RemoveTargets(patterns)
	if err != nil {
		return 0, err
	}
	return sb.RemovePaths(targets)
}

// RemovePaths removes all versions of exact archive paths, without interpreting
// glob characters. Missing paths and duplicate operands are ignored.
// The updated index is saved before deleting unreferenced objects, so a failed
// index write does not first destroy the data it still references.
func (sb *Superblock) RemovePaths(paths []string) (int, error) {
	selected := make(map[string][]string, len(paths))
	for _, name := range paths {
		for id := range sb.Entries[name] {
			selected[name] = append(selected[name], id)
		}
	}
	pathsRemoved, _, err := sb.removeVersions(selected)
	return pathsRemoved, err
}

// RemoveVersions removes only the selected IDs at exact archive paths and
// returns the number of versions removed. Empty selections, missing IDs/paths,
// and duplicates are ignored. Other versions keep their data references.
func (sb *Superblock) RemoveVersions(selected map[string][]string) (int, error) {
	_, versionsRemoved, err := sb.removeVersions(selected)
	return versionsRemoved, err
}

// A removal records only changed paths and reference deltas. Zero-count
// objects also include previously unreferenced indexed data. An empty version
// group means the path has no surviving versions.
type removalPlan struct {
	paths         map[string]Versions
	blobs, blocks map[string]int // final counts for affected IDs
}

// Loaded indexes already carry these counts. After a merge, rebuild once
// before the next removal. A failed pass leaves the cache invalid.
func (sb *Superblock) countReferences() error {
	if sb.refsValid {
		return nil
	}
	for _, block := range sb.Blocks {
		block.refs = 0
	}
	for id, blob := range sb.Blobs {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		blob.refs = 0
		for _, key := range blob.Blocks {
			block := sb.Blocks[key]
			if block == nil {
				return fmt.Errorf("cannot remove: blob %s references missing block %s", id, key)
			}
			block.refs++
		}
	}
	for _, versions := range sb.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return err
		}
		for _, entry := range versions {
			if f, ok := entry.(*RegularFile); ok {
				blob := sb.Blobs[f.BlobID]
				if blob == nil {
					return fmt.Errorf("cannot remove: entry references missing blob %s", f.BlobID)
				}
				blob.refs++
			}
		}
	}
	sb.refsValid = true
	return nil
}

func (sb *Superblock) removeVersions(selected map[string][]string) (int, int, error) {
	if err := sb.requireWritable(); err != nil {
		return 0, 0, err
	}
	plan := &removalPlan{paths: make(map[string]Versions), blobs: make(map[string]int), blocks: make(map[string]int)}
	removed := make(map[string]bool)
	var count int
	for name, ids := range selected {
		if err := sb.options.ctx().Err(); err != nil {
			return 0, 0, err
		}
		versions := sb.Entries[name]
		var changed bool
		for _, id := range ids {
			entry, ok := versions[id]
			if !ok {
				continue
			}
			if !changed {
				versions = maps.Clone(versions)
				changed = true
			}
			delete(versions, id)
			removed[id] = true
			count++
			if file, ok := entry.(*RegularFile); ok {
				plan.blobs[file.BlobID] = 0
			}
		}
		if changed {
			plan.paths[name] = versions
		}
	}
	if count == 0 || sb.options.DryRun {
		return len(plan.paths), count, nil
	}
	if err := sb.countReferences(); err != nil {
		return 0, 0, err
	}

	for id, blob := range sb.Blobs {
		if blob.refs == 0 {
			plan.blobs[id] = 0
		}
	}
	// Protect shared physical entry IDs. Entries is also editable in memory,
	// so confirm the surviving references to each candidate blob during the
	// same pass. Never retire a blob based solely on a cached count.
	for path, versions := range sb.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return 0, 0, err
		}
		if replacement, ok := plan.paths[path]; ok {
			versions = replacement
		}
		for id, entry := range versions {
			delete(removed, id)
			if file, ok := entry.(*RegularFile); ok {
				if _, candidate := plan.blobs[file.BlobID]; candidate {
					plan.blobs[file.BlobID]++
				}
			}
		}
	}
	var retire []string
	for id := range removed {
		retire = append(retire, blobKey(sb.entriesDir, id))
	}
	for id, n := range plan.blobs {
		if err := sb.options.ctx().Err(); err != nil {
			return 0, 0, err
		}
		blob := sb.Blobs[id]
		if blob == nil {
			return 0, 0, fmt.Errorf("cannot remove: entry references missing blob %s", id)
		}
		if n == 0 {
			retire = append(retire, blobKey(sb.blobsDir, id))
			for _, blockID := range blob.Blocks {
				plan.blocks[blockID]++
			}
		}
	}
	for id, block := range sb.Blocks {
		if err := sb.options.ctx().Err(); err != nil {
			return 0, 0, err
		}
		n := block.refs - plan.blocks[id]
		if n == block.refs && n != 0 {
			continue
		}
		if n < 0 {
			return 0, 0, fmt.Errorf("inconsistent reference count for block %s", id)
		}
		plan.blocks[id] = n
		if n == 0 {
			retire = append(retire, blobKey(sb.blocksDir, id))
		}
	}
	tx, err := sb.beginTransaction(sb.options.ctx())
	if err != nil {
		return 0, 0, err
	}
	tx.removal = plan
	tx.plan.Retire = retire
	err = tx.finish(tx.commit())
	if !tx.published {
		return 0, 0, err
	}
	return len(plan.paths), count, err
}

// Apply the sparse changes only after the new index is confirmed. A cleanup
// failure still leaves both the reference counts and the index committed.
func (p *removalPlan) apply(sb *Superblock) {
	for path, versions := range p.paths {
		if len(versions) == 0 {
			delete(sb.Entries, path)
		} else {
			sb.Entries[path] = versions
		}
	}
	for id, n := range p.blobs {
		if n == 0 {
			delete(sb.Blobs, id)
		} else {
			sb.Blobs[id].refs = n
		}
	}
	for id, n := range p.blocks {
		if n == 0 {
			delete(sb.Blocks, id)
		} else {
			sb.Blocks[id].refs = n
		}
	}
	sb.refsValid = true
}
