package fs

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

// ArchiveStats describes all saved versions. Byte totals cover referenced
// regular-file data only; metadata and unreferenced objects are excluded.
type ArchiveStats struct {
	Paths, Versions, RegularVersions, SymlinkVersions int
	MaxVersions, Blobs, Blocks                        int
	UnreferencedBlobs, UnreferencedBlocks             int
	BlockReferences, ReusedBlocks, CrossFileBlocks    int
	MaxBlockReferences                                int
	LogicalBytes, BlobBytes, BlockBytes, StoredBytes  int64
}

// dataUsage counts references without retaining a set of every referring path.
// Multiple versions or repeated blocks at one path do not imply cross-file use.
type dataUsage struct {
	references int
	firstPath  string
	crossFile  bool
	measured   bool
}

// Stats measures deduplication in two stages (whole-file contents, then blocks)
// and compression of the remaining unique blocks. Local storage uses file sizes
// without reading or decompressing block contents.
func (sb *Superblock) Stats() (*ArchiveStats, error) {
	if err := sb.options.ctx().Err(); err != nil {
		return nil, err
	}
	s := &ArchiveStats{Paths: len(sb.Entries)}
	blobs := make(map[string]*dataUsage)
	for path, versions := range sb.Entries {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		s.Versions += len(versions)
		s.MaxVersions = max(s.MaxVersions, len(versions))
		for _, version := range versions {
			switch v := version.(type) {
			case *Symlink:
				s.SymlinkVersions++
			case *RegularFile:
				if v == nil {
					return nil, fmt.Errorf("stats: missing file metadata for %q", path)
				}
				blob := sb.Blobs[v.BlobID]
				if blob == nil {
					return nil, fmt.Errorf("stats: file %q references missing blob %s", path, v.BlobID)
				}
				n, err := strconv.ParseInt(v.Size, 10, 64)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("stats: invalid file size %q for %q", v.Size, path)
				}
				blobSize, err := strconv.ParseInt(blob.Size, 10, 64)
				if err != nil || blobSize != n {
					return nil, fmt.Errorf("stats: file %q size %s does not match blob %s size %s", path, v.Size, v.BlobID, blob.Size)
				}
				s.RegularVersions++
				s.LogicalBytes += n
				usage := blobs[v.BlobID]
				if usage == nil {
					usage = &dataUsage{firstPath: path}
					blobs[v.BlobID] = usage
					s.BlobBytes += n
				}
				usage.references++
				usage.crossFile = usage.crossFile || usage.firstPath != path
			default:
				return nil, fmt.Errorf("stats: unsupported entry type %T for %q", version, path)
			}
		}
	}

	blocks := make(map[string]*dataUsage)
	for blobID, blobUsage := range blobs {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		blob := sb.Blobs[blobID]
		var blockBytes int64
		for _, blockID := range blob.Blocks {
			block := sb.Blocks[blockID]
			if block == nil {
				return nil, fmt.Errorf("stats: blob %s references missing block %s", blobID, blockID)
			}
			blockBytes += int64(block.Size)
			usage := blocks[blockID]
			if usage == nil {
				usage = &dataUsage{firstPath: blobUsage.firstPath}
				blocks[blockID] = usage
			}
			usage.references += blobUsage.references
			usage.crossFile = usage.crossFile || blobUsage.crossFile || usage.firstPath != blobUsage.firstPath
		}
		blobSize, _ := strconv.ParseInt(blob.Size, 10, 64) // Validated above.
		if blockBytes != blobSize {
			return nil, fmt.Errorf("stats: blob %s size %d does not match its blocks (%d bytes)", blobID, blobSize, blockBytes)
		}
	}

	stored, err := sb.storedBlockBytes(blocks)
	if err != nil {
		return nil, err
	}
	s.StoredBytes = stored
	for blockID, usage := range blocks {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		s.BlockBytes += int64(sb.Blocks[blockID].Size)
		s.BlockReferences += usage.references
		s.MaxBlockReferences = max(s.MaxBlockReferences, usage.references)
		if usage.references > 1 {
			s.ReusedBlocks++
		}
		if usage.crossFile {
			s.CrossFileBlocks++
		}
	}
	s.Blobs, s.Blocks = len(blobs), len(blocks)
	s.UnreferencedBlobs = len(sb.Blobs) - s.Blobs
	s.UnreferencedBlocks = len(sb.Blocks) - s.Blocks
	return s, nil
}

// Reuse the reference map to mark measured IDs, avoiding a second inventory
// and double-counting when only part of a listing is available.
func (sb *Superblock) storedBlockBytes(blocks map[string]*dataUsage) (int64, error) {
	var stored int64
	var count int64
	measure := func(blockID string) error {
		count++
		sb.options.Progress.Emit(progress.Event{Operation: "stats", Phase: "stored_size", Path: blockID, Count: count, Total: int64(len(blocks))})
		return sb.options.ctx().Err()
	}
	// A single HEAD is cheaper than scanning a prefix for one block. For
	// larger inventories consume the sizes already present in each LIST page.
	listed := false
	if len(blocks) > 1 {
		prefix := sb.blocksDir + "/"
		err := storage.ListBlobSizes(sb.storage, prefix, func(key string, n int64) error {
			id, ok := strings.CutPrefix(key, prefix)
			u := blocks[id]
			if !ok || u == nil || u.measured {
				return nil
			}
			if n < 0 {
				return fmt.Errorf("stats: negative stored size for block %s", id)
			}
			stored += n
			u.measured = true
			return measure(id)
		})
		if err != nil && !errors.Is(err, errors.ErrUnsupported) {
			return 0, fmt.Errorf("stats: listing stored blocks: %w", err)
		}
		listed = err == nil
		if listed && count == int64(len(blocks)) {
			return stored, nil
		}
	}
	for blockID, usage := range blocks {
		if usage.measured {
			continue
		}
		if err := sb.options.ctx().Err(); err != nil {
			return 0, err
		}
		if listed {
			return 0, fmt.Errorf("stats: measuring stored block %s: %w", blockID, os.ErrNotExist)
		}
		if err := measure(blockID); err != nil {
			return 0, err
		}
		n, err := storage.BlobSize(sb.storage, blobKey(sb.blocksDir, blockID))
		if err != nil {
			return 0, fmt.Errorf("stats: measuring stored block %s: %w", blockID, err)
		}
		if n < 0 {
			return 0, fmt.Errorf("stats: negative stored size for block %s", blockID)
		}
		stored += n
	}
	return stored, nil
}
