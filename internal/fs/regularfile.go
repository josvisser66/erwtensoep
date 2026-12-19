package fs

import (
	"fmt"
	"hash/crc64"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/dustin/go-humanize"
	"josvisser.nl/erwtensoep/internal/utils"
)

type RegularFile struct {
	FileStats
	Path     string `json:"path"`
	BlobID   string `json:"blob_id"`
	Revision uint32 `json:"revision,omitempty"`
}

// Buffer pool for block reads; protects shared reuse across concurrent merges.
var bufPool = &bufferPool{}

type bufferPool struct {
	mu   sync.Mutex
	pool [][]byte
}

func (bp *bufferPool) Get() []byte {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	n := len(bp.pool)
	if n == 0 {
		return make([]byte, BlockSize)
	}
	buf := bp.pool[n-1]
	bp.pool[n-1] = nil
	bp.pool = bp.pool[:n-1]
	return buf
}

func (bp *bufferPool) Put(buf []byte) {
	if len(buf) != BlockSize {
		return
	}
	bp.mu.Lock()
	bp.pool = append(bp.pool, buf)
	bp.mu.Unlock()
}

func (rf *RegularFile) isEntry()                 {}
func (rf *RegularFile) GetFileStats() *FileStats { return &rf.FileStats }
func (rf *RegularFile) GetPath() string          { return rf.Path }

func FromJsonRF(o map[string]interface{}) *RegularFile {
	blobID, ok := o["blob_id"].(string)
	if !ok {
		return nil
	}
	path, ok := o["path"].(string)
	if !ok {
		return nil
	}
	rf := &RegularFile{Path: path, BlobID: blobID}
	if value, exists := o["revision"]; exists {
		n, ok := value.(float64)
		if !ok || n != float64(uint32(n)) {
			return nil
		}
		rf.Revision = uint32(n)
	}
	rf.FileStats.FromJson(o)
	return rf
}

func (rf *RegularFile) blobify(sb *Superblock, path string) (*Blob, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return rf.blobifyReader(sb, f)
}

func (rf *RegularFile) blobifyReader(sb *Superblock, source io.Reader) (*Blob, error) {
	blob, err := rf.readBlob(sb, source, sb.storeBlock)
	if err != nil {
		return nil, err
	}
	if known := sb.Blobs[blob.ID]; known != nil {
		return known, nil
	}
	if err := sb.jsonWrite(sb.blobsDir, blob.ID, blob); err != nil {
		return nil, err
	}
	sb.Blobs[blob.ID] = blob
	return blob, nil
}

func (sb *Superblock) storeBlock(id string, data []byte) error {
	if sb.Blocks[id] != nil {
		return nil
	}
	block := &Block{ID: id, Size: uint32(len(data))}
	if exists, err := sb.blockExists(block); err != nil {
		return err
	} else if !exists {
		if err := sb.dataWrite(sb.blocksDir, id, data); err != nil {
			return err
		}
	} else {
		fmt.Printf("Block already exists on disk: %v\n", block)
	}
	sb.Blocks[id] = block
	return nil
}

// Full block reads keep content addressing independent of the source reader's
// chunk sizes (local files, gzip streams, or tar members).
// The caller controls when to publish the blocks and blob descriptor.
func (rf *RegularFile) readBlob(sb *Superblock, source io.Reader, store func(string, []byte) error) (*Blob, error) {
	sw := utils.NewStopwatch("")
	fmt.Printf("%s [%s bytes]\n", rf.Path, humanize.Comma(rf.size))

	buf := bufPool.Get()
	defer bufPool.Put(buf)

	blob := &Blob{
		Blocks: make([]string, 0, min(1024, 1+rf.size/BlockSize)),
		Size:   rf.Size,
		size:   rf.size,
	}

	// The blob ID is derived from the sequence of block IDs to make it content-addressed.
	blobIDHash := crc64.New(crc64.MakeTable(crc64.ECMA))
	var countBytesRead int64

	for {
		if sb.sigReceived.Load() {
			return nil, ErrInterrupted
		}
		fmt.Printf("%-12s\r", strings.ReplaceAll(humanize.Bytes(uint64(countBytesRead)), "kB", "KB"))
		n, err := io.ReadFull(source, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return nil, err
		} else if n == 0 {
			break
		}

		countBytesRead += int64(n)
		// Block IDs are CRC64 of the block content.
		h := crc64.New(crc64.MakeTable(crc64.ECMA))
		h.Write(buf[0:n])
		id := fmt.Sprintf("%016x", h.Sum64())

		if err := store(id, buf[:n]); err != nil {
			return nil, err
		}
		blob.Blocks = append(blob.Blocks, id)
		blobIDHash.Write([]byte(id))
		if err != nil {
			break
		}
	}
	if countBytesRead != rf.size {
		return nil, fmt.Errorf("%s: read %d bytes, expected %d", rf.Path, countBytesRead, rf.size)
	}

	fmt.Printf("%d bytes took %s (%s/sec)\n", countBytesRead, sw.Elapsed(), humanize.Bytes(uint64(float64(countBytesRead)/sw.Elapsed().Seconds())))
	blob.ID = fmt.Sprintf("%016x", blobIDHash.Sum64())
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
	return sb.mergeRegularEntry(rf, func() (*Blob, error) { return rf.blobify(sb, fullPath) })
}

func (sb *Superblock) inSizeRange(rf *RegularFile) bool {
	if rf.size < sb.options.MinSize || rf.size > sb.options.MaxSize {
		fmt.Printf("%s skipped: Size %d not in [%d, %d]\n", rf.Path, rf.size, sb.options.MinSize, sb.options.MaxSize)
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
	ID := rf.hash()
	versions := sb.Entries[rf.Path]
	if versions[ID] != nil {
		return 0, fmt.Errorf("conflicting version ID %s for %q", ID, rf.Path)
	}
	if err := sb.jsonWrite(sb.entriesDir, ID, rf); err != nil {
		return 0, err
	}
	if versions == nil {
		versions = make(map[string]interface{})
		sb.Entries[rf.Path] = versions
	}
	versions[ID] = rf
	return 1, nil
}
