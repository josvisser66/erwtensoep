package fs

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

func (sb *Superblock) ReadFirstBlock(file *RegularFile) ([]byte, error) {
	return sb.readFirstBlock(sb, file)
}

func (s *segmentIndex) ReadFirstBlock(file *RegularFile) ([]byte, error) {
	return s.sb.readFirstBlock(s, file)
}

// Use the actual first block, even for archives with short non-final blocks.
// A segmented index needs only the referenced blob and first block records.
func (sb *Superblock) readFirstBlock(index Index, file *RegularFile) ([]byte, error) {
	blob, err := index.GetBlob(file.BlobID)
	if err != nil {
		return nil, err
	}
	if blob == nil || blob.size != file.size || (len(blob.Blocks) == 0) != (file.size == 0) {
		return nil, fmt.Errorf("missing or inconsistent blob %s", file.BlobID)
	}
	if len(blob.Blocks) == 0 {
		return nil, nil
	}
	id := blob.Blocks[0]
	block, err := index.GetBlock(id)
	if err != nil {
		return nil, err
	}
	if block == nil || int64(block.Size) > file.size || (len(blob.Blocks) == 1) != (int64(block.Size) == file.size) {
		return nil, fmt.Errorf("missing or inconsistent first block %s", id)
	}
	var buf bytes.Buffer
	got, err := copyCheckedBlock(sb.storage, blobKey(sb.blocksDir, id), id, &buf)
	if err != nil {
		return nil, fmt.Errorf("block %s: %w", id, err)
	}
	if got.Size != block.Size {
		return nil, fmt.Errorf("block %s: size differs from index", id)
	}
	return buf.Bytes(), nil
}

// OpenRegularFile streams an archived version without extracting it to disk.
// Only one compressed block is open at a time. The caller must close the reader,
// including when it stops reading before EOF.
func (sb *Superblock) OpenRegularFile(file *RegularFile) (io.ReadCloser, error) {
	return sb.OpenRegularFileAt(file, 0)
}

// OpenRegularFileAt starts at an uncompressed byte offset. Skip whole blocks
// using their metadata so a backward page on S3 only reopens the needed block.
func (sb *Superblock) OpenRegularFileAt(file *RegularFile, offset int64) (io.ReadCloser, error) {
	return sb.openFileAt(file, offset, sb.Version == archiveformat.SegmentedVersion)
}

// OpenCheckedFileAt validates every block touched, even in version 0.
func (sb *Superblock) OpenCheckedFileAt(file *RegularFile, offset int64) (io.ReadCloser, error) {
	return sb.openFileAt(file, offset, true)
}

func (sb *Superblock) openFileAt(file *RegularFile, offset int64, verify bool) (io.ReadCloser, error) {
	if err := sb.options.ctx().Err(); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, fmt.Errorf("%s: negative offset", file.Path)
	}
	blob, ok := sb.Blobs[file.BlobID]
	if !ok {
		return nil, fmt.Errorf("%s: blob %s: %w", file.Path, file.BlobID, os.ErrNotExist)
	}
	r := &fileReader{verify: verify, sb: sb, blocks: blob.Blocks}
	for offset > 0 {
		if len(r.blocks) == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		id := r.blocks[0]
		block := sb.Blocks[id]
		if block == nil {
			return nil, fmt.Errorf("%s: block %s: %w", file.Path, id, os.ErrNotExist)
		}
		if offset < int64(block.Size) {
			if _, err := io.CopyN(io.Discard, r, offset); err != nil {
				return nil, errors.Join(err, r.Close())
			}
			break
		}
		offset -= int64(block.Size)
		r.blocks = r.blocks[1:]
	}
	return r, nil
}

type fileReader struct {
	verify  bool
	sb      *Superblock
	blocks  []string
	checked bytes.Buffer // One verified version 1 block at a time.
	source  io.ReadCloser
	gzip    *gzip.Reader
	closed  bool
}

func (r *fileReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, os.ErrClosed
	}
	if err := r.sb.options.ctx().Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.verify {
		return r.readVerified(p)
	}
	for {
		if r.gzip == nil {
			if len(r.blocks) == 0 {
				return 0, io.EOF
			}
			key := blobKey(r.sb.blocksDir, r.blocks[0])
			source, err := r.sb.storage.GetBlob(key)
			if err != nil {
				return 0, fmt.Errorf("block %s: %w", r.blocks[0], err)
			}
			zr, err := gzip.NewReader(source)
			if err != nil {
				_ = source.Close()
				return 0, fmt.Errorf("block %s: %w", r.blocks[0], err)
			}
			r.source, r.gzip = source, zr
			r.blocks = r.blocks[1:]
		}
		n, err := r.gzip.Read(p)
		if err != io.EOF {
			return n, err
		}
		if err := r.closeBlock(); err != nil {
			return n, err
		}
		if n > 0 {
			return n, nil
		}
	}
}

func (r *fileReader) closeBlock() error {
	if r.gzip == nil {
		return nil
	}
	err := errors.Join(r.gzip.Close(), r.source.Close())
	r.gzip, r.source = nil, nil
	return err
}

func (r *fileReader) Close() error {
	r.closed = true
	return r.closeBlock()
}

// Do not expose corrupt contents to an interactive viewer. A partial read
// checks the entire containing block, without fetching subsequent blocks.
func (r *fileReader) readVerified(p []byte) (int, error) {
	if r.checked.Len() == 0 && len(r.blocks) > 0 {
		id := r.blocks[0]
		got, err := copyCheckedBlock(r.sb.storage, blobKey(r.sb.blocksDir, id), id, &r.checked)
		if err != nil {
			r.checked.Reset()
			return 0, fmt.Errorf("block %s: %w", id, err)
		}
		if expected := r.sb.Blocks[id]; expected == nil || expected.Size != got.Size {
			r.checked.Reset()
			return 0, fmt.Errorf("block %s: size differs from index", id)
		}
		r.blocks = r.blocks[1:]
	}
	return r.checked.Read(p)
}
