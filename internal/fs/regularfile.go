package fs

import (
	"fmt"
	"hash/crc64"
	"io"
	"os"
	"sync"
	"time"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
)

type RegularFile struct {
	FileStats
	Path     string `json:"path"`
	BlobID   string `json:"blob_id"`
	Revision uint32 `json:"revision,omitempty"`
	Current  bool   `json:"current,omitempty"` // index-only preference when a saved payload is selected again
}

// Workers return their own input buffer after the last read. Idle buffers
// can be released by the garbage collector after a highly parallel import.
var bufPool = sync.Pool{New: func() any { return new([BlockSize]byte) }}

func (rf *RegularFile) isEntry()                 {}
func (rf *RegularFile) GetFileStats() *FileStats { return &rf.FileStats }
func (rf *RegularFile) GetPath() string          { return rf.Path }

func (rf *RegularFile) blobify(sb *Superblock, path string) (*Blob, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return rf.blobifyReader(sb, f)
}

func (rf *RegularFile) blobifyReader(sb *Superblock, source io.Reader) (*Blob, error) {
	blob, err := rf.readBlob(sb, source, sb.Blocks)
	if err != nil {
		return nil, err
	}
	if known := sb.Blobs[blob.ID]; known != nil {
		return known, nil
	}
	if err := (&mergeStage{dst: sb}).stageDescriptor(sb.blobsDir, blob.ID, blob); err != nil {
		return nil, err
	}
	sb.Blobs[blob.ID] = blob
	return blob, nil
}

// storeBlock checks for an unindexed object before writing a distinct new
// block. Only the coordinator can decide which IDs need to be submitted.
func (sb *Superblock) storeBlock(id string, data []byte) (bool, error) {
	block := &Block{ID: id, Size: uint32(len(data))}
	add, err := (&mergeStage{dst: sb}).needsObject(sb.blocksDir, id, block)
	if err != nil || !add {
		return false, err
	}
	return true, sb.putData(blobKey(sb.blocksDir, id), data)
}

// Full block reads keep content addressing independent of the source reader's
// chunk sizes (local files, gzip streams, or tar members). A single-pass tar
// stages into a separate map until the entire stream has been validated.
func (rf *RegularFile) readBlob(sb *Superblock, source io.Reader, staged map[string]*Block) (*Blob, error) {
	start := time.Now()
	sb.mergeEvent(progress.Event{Phase: "file", Path: rf.Path, Total: rf.size})
	blob := &Blob{
		Blocks: make([]string, 0, min(1024, 1+rf.size/BlockSize)),
		Size:   rf.Size, size: rf.size,
	}
	blobIDHash := archiveformat.NewHash(sb.Version)
	var countBytesRead int64
	pending := make(map[string]bool)
	queue := newWorkQueue(sb.options)
	defer queue.wait()

	for {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		buf := bufPool.Get().(*[BlockSize]byte)
		n, readErr := io.ReadFull(source, buf[:])
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			bufPool.Put(buf)
			return nil, readErr
		}
		if n == 0 {
			bufPool.Put(buf)
			break
		}

		id := archiveformat.BlockID(sb.Version, buf[:n])
		unique := sb.Blocks[id] == nil && staged[id] == nil && !pending[id]
		if unique {
			pending[id] = true
		}
		var added bool
		err := queue.submit(func() error {
			defer bufPool.Put(buf)
			if !unique {
				return nil
			}
			var err error
			added, err = sb.storeBlock(id, buf[:n])
			return err
		}, func() error {
			if unique {
				delete(pending, id)
				if added {
					sb.recordWrite(uint64(n))
				} else {
					sb.mergeEvent(progress.Event{Phase: "reuse", Path: id, Bytes: uint64(n)})
				}
				staged[id] = &Block{ID: id, Size: uint32(n)}
			}
			// Repeated IDs still contribute to the blob hash and read progress.
			countBytesRead += int64(n)
			blob.Blocks = append(blob.Blocks, id)
			blobIDHash.Write([]byte(id))
			sb.mergeEvent(progress.Event{Phase: "read", Path: rf.Path, Bytes: uint64(countBytesRead), Total: rf.size, Blocks: uint64(len(blob.Blocks))})
			return sb.options.ctx().Err()
		})
		if err != nil {
			return nil, err
		}
		if readErr != nil {
			break
		}
	}
	if err := queue.flush(); err != nil {
		return nil, err
	}
	if countBytesRead != rf.size {
		return nil, fmt.Errorf("%s: read %d bytes, expected %d", rf.Path, countBytesRead, rf.size)
	}

	sb.mergeEvent(progress.Event{Phase: "file_done", Path: rf.Path, Bytes: uint64(countBytesRead), Blocks: uint64(len(blob.Blocks)), Elapsed: time.Since(start)})
	blob.ID = archiveformat.Digest(blobIDHash)
	return blob, nil
}

func (rf *RegularFile) hash() string {
	h := crc64.New(crc64.MakeTable(crc64.ECMA))
	h.Write([]byte("regularfile"))
	h.Write([]byte(rf.Path))
	rf.FileStats.hash(h)

	// Keep original IDs byte-for-byte for existing entries. Only versions
	// that need to disambiguate metadata include a revision and content ID.
	if rf.Revision > 0 {
		fmt.Fprintf(h, "\x00revision:%d:%d:%d:%s", rf.Revision, rf.MTime.Unix(), rf.MTime.Nanosecond(), rf.BlobID)
	}
	return fmt.Sprintf("%016x", h.Sum64())
}

func (sb *Superblock) mergeRegularfile(fullPath string, info os.FileInfo, relativePath string) (int, error) {
	rf := &RegularFile{Path: relativePath, FileStats: newFileStats(info)}
	n, err := sb.mergeRegularEntry(rf, func() (*Blob, error) { return rf.blobify(sb, fullPath) })
	if err == nil && sb.selectContent(rf) && n == 0 {
		n++
	}
	return n, err
}

func (sb *Superblock) inSizeRange(rf *RegularFile) bool {
	if rf.size < sb.options.MinSize || rf.size > sb.options.MaxSize {
		sb.mergeEvent(progress.Event{Phase: "size_skip", Path: rf.Path, Total: rf.size})
		return false
	}
	return true
}

func (sb *Superblock) mergeRegularEntry(rf *RegularFile, readBlob func() (*Blob, error)) (int, error) {
	if !sb.inSizeRange(rf) {
		return 0, nil
	}
	if !sb.checkContent() {
		if known, err := sb.resolveFileVersion(rf, nil); err != nil || known {
			return 0, err
		}
	}
	blob, err := readBlob()
	if err != nil {
		return 0, err
	}
	rf.BlobID = blob.ID
	if sb.checkContent() {
		if known, err := sb.resolveFileVersion(rf, nil); err != nil || known {
			return 0, err
		}
	}
	ID := entryID(sb.Version, rf)
	versions := sb.Entries[rf.Path]
	if versions[ID] != nil {
		return 0, fmt.Errorf("conflicting version ID %s for %q", ID, rf.Path)
	}
	if err := (&mergeStage{dst: sb}).stageDescriptor(sb.entriesDir, ID, rf); err != nil {
		return 0, err
	}
	sb.addEntry(ID, rf)
	return 1, nil
}
