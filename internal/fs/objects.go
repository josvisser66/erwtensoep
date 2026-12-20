package fs

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

type corruptObjectError struct{ err error }

func (e *corruptObjectError) Error() string { return e.err.Error() }
func (e *corruptObjectError) Unwrap() error { return e.err }

// Keep operating-system/backend read failures separate from damaged contents:
// a permission or device error must never be offered as a deletion repair.
type checkedReader struct {
	io.Reader
	count   int64
	readErr error
}

func (r *checkedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.count += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		r.readErr = err
	}
	return n, err
}

func readCheckedObject(backend storage.BlobReader, key string, decode func(io.Reader) error) error {
	file, err := backend.GetBlob(key)
	if err != nil {
		return err
	}
	raw := &checkedReader{Reader: file}
	buffered := bufio.NewReader(raw)
	// A lost header or index must never turn ciphertext into a proposed
	// deletion when fsck is reconstructing an archive.
	if magic, _ := buffered.Peek(len(storage.CipherMagic)); string(magic) == storage.CipherMagic {
		return errors.Join(storage.ErrEncrypted, file.Close())
	}
	gz, contentErr := gzip.NewReader(buffered)
	if contentErr == nil {
		data := &checkedReader{Reader: gz}
		contentErr = decode(data)
		if contentErr == nil && (len(gz.Extra) != 4 || int64(binary.LittleEndian.Uint32(gz.Extra)) != data.count) {
			contentErr = fmt.Errorf("gzip original-size field does not match contents")
		}
		_ = gz.Close()
	}
	closeErr := file.Close()
	if raw.readErr != nil || closeErr != nil {
		return errors.Join(raw.readErr, closeErr)
	}
	if contentErr != nil {
		return &corruptObjectError{contentErr}
	}
	return nil
}

func readCheckedBlock(backend storage.BlobReader, key, id string) (*Block, error) {
	return copyCheckedBlock(backend, key, id, io.Discard)
}

// Stream at most one block into a private restore file while validating it.
// The caller publishes the file only after all its blocks have passed.
func copyCheckedBlock(backend storage.BlobReader, key, id string, dst io.Writer) (*Block, error) {
	block := &Block{ID: id}
	err := readCheckedObject(backend, key, func(r io.Reader) error {
		h := archiveformat.NewHash(archiveformat.IDVersion(id))
		n, err := io.Copy(io.MultiWriter(h, dst), io.LimitReader(r, BlockSize+1))
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("empty block")
		}
		if n > BlockSize {
			return fmt.Errorf("block exceeds %d bytes", BlockSize)
		}
		if actual := archiveformat.Digest(h); actual != id {
			return fmt.Errorf("content hash is %s, expected %s", actual, id)
		}
		block.Size = uint32(n)
		return nil
	})
	return block, err
}

// Validate the gzip stream and descriptor before making it available to
// rebuild, fsck or a merge that encountered a previously staged object.
func readDescriptor[T any](backend storage.BlobReader, key, id string, parse func(json.RawMessage, string) (T, error)) (T, error) {
	var value T
	err := readCheckedObject(backend, key, func(r io.Reader) error {
		var raw json.RawMessage
		if err := archiveformat.DecodeJSON(r, &raw); err != nil {
			return err
		}
		var err error
		value, err = parse(raw, id)
		return err
	})
	if err != nil {
		var zero T
		return zero, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}
