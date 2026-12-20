package storage

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

// The format fixes the KDF parameters. No sizes or costs come from the
// repository. A different random salt gives each repository its own key.
const (
	EncryptionHeader = "erwtensoep.key"
	CipherMagic      = "ERWTENC1"
	saltBytes        = 16
)

var ErrEncrypted = errors.New("repository password required")
var ErrAuthentication = errors.New("repository authentication failed")

// Password returns a fresh buffer, which the caller clears after derivation.
type Password func(create bool) ([]byte, error)

type encryptedBackend struct {
	Backend
	aead   cipher.AEAD
	header []byte
}

func encryptedView(b Backend) (*encryptedBackend, bool) {
	if view, ok := b.(*readOnlyBackend); ok {
		b = view.Backend
	}
	e, ok := b.(*encryptedBackend)
	return e, ok
}

func IsEncrypted(b Backend) bool {
	_, ok := encryptedView(b)
	return ok
}

func (e *encryptedBackend) ReadOnly() bool                      { return IsReadOnly(e.Backend) }
func (e *encryptedBackend) BlobSize(key string) (int64, error)  { return BlobSize(e.Backend, key) }
func (e *encryptedBackend) BlobExists(key string) (bool, error) { return BlobExists(e.Backend, key) }
func (e *encryptedBackend) ListBlobSizes(prefix string, fn func(string, int64) error) error {
	return ListBlobSizes(e.Backend, prefix, fn)
}
func (e *encryptedBackend) InspectArchive() (*Inventory, error) { return InspectArchive(e.Backend) }
func (e *encryptedBackend) RemoveInvalidArchivePath(path string) error {
	if b, ok := e.Backend.(ArchiveInspector); ok {
		return b.RemoveInvalidArchivePath(path)
	}
	return errors.ErrUnsupported
}
func (e *encryptedBackend) PruneEmptyArchiveDirs() (int, error) {
	if b, ok := e.Backend.(ArchiveInspector); ok {
		return b.PruneEmptyArchiveDirs()
	}
	return 0, nil
}

// OpenEncryption never writes. A new key header is installed only under the
// destination lock, after checking that the destination is still empty.
func OpenEncryption(b Backend, create bool, password Password) (Backend, error) {
	if IsEncrypted(b) {
		return b, nil
	}
	exists, err := BlobExists(b, EncryptionHeader)
	if err != nil {
		return nil, err
	}
	if !exists && !create {
		return b, nil
	}
	var salt, header []byte
	if exists {
		r, err := b.GetBlob(EncryptionHeader)
		if err != nil {
			return nil, err
		}
		const size = len(CipherMagic) + saltBytes + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
		header, err = io.ReadAll(io.LimitReader(r, int64(size)+1))
		if err = errors.Join(err, r.Close()); err != nil {
			return nil, err
		}
		if len(header) != size || !bytes.HasPrefix(header, []byte(CipherMagic)) {
			return nil, fmt.Errorf("%w: invalid encryption header", ErrAuthentication)
		}
		salt = header[len(CipherMagic) : len(CipherMagic)+saltBytes]
	} else {
		if IsReadOnly(b) {
			return nil, ErrReadOnly
		}
		if err := RequireEmptyDestination(b); err != nil {
			return nil, fmt.Errorf("encryption requires an empty repository: %w", err)
		}
		salt = make([]byte, saltBytes)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
	}
	if password == nil {
		return nil, ErrEncrypted
	}
	pass, err := password(!exists)
	defer clear(pass)
	if err != nil {
		return nil, err
	}
	if len(pass) == 0 {
		return nil, ErrEncrypted
	}
	key := argon2.IDKey(pass, salt, 3, 64*1024, 4, chacha20poly1305.KeySize)
	defer clear(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	e := &encryptedBackend{Backend: b, aead: aead, header: header}
	aad := append([]byte(CipherMagic), salt...)
	if exists {
		if _, err := e.open(string(aad), header[len(aad):]); err != nil {
			return nil, fmt.Errorf("%w: wrong password or damaged encryption header", ErrAuthentication)
		}
	} else {
		check, err := e.seal(string(aad), nil)
		if err != nil {
			return nil, err
		}
		e.header = append(aad, check...)
	}
	return e, nil
}

// Check the key header under the same writer lock as the index. Even an
// interrupted first import cannot cause a later writer to switch keys.
func BindEncryption(b Backend) error {
	e, ok := encryptedView(b)
	if !ok {
		return nil
	}
	r, err := e.Backend.GetBlob(EncryptionHeader)
	if errors.Is(err, os.ErrNotExist) {
		if err := RequireEmptyDestination(e.Backend); err != nil {
			return err
		}
		return e.Backend.PutBlob(EncryptionHeader, e.header)
	}
	if err != nil {
		return err
	}
	got, err := io.ReadAll(io.LimitReader(r, int64(len(e.header)+1)))
	if err = errors.Join(err, r.Close()); err != nil {
		return err
	}
	if !bytes.Equal(got, e.header) {
		return errors.New("repository encryption header changed")
	}
	return nil
}

func (e *encryptedBackend) seal(key string, data []byte) ([]byte, error) {
	n := make([]byte, e.aead.NonceSize(), e.aead.NonceSize()+len(data)+e.aead.Overhead())
	if _, err := rand.Read(n); err != nil {
		return nil, err
	}
	return e.aead.Seal(n, n, data, []byte(key)), nil
}
func (e *encryptedBackend) open(key string, data []byte) ([]byte, error) {
	n := e.aead.NonceSize()
	if len(data) < n+e.aead.Overhead() {
		return nil, ErrAuthentication
	}
	plain, err := e.aead.Open(nil, data[:n], data[n:], []byte(key))
	if err != nil {
		return nil, ErrAuthentication
	}
	return plain, nil
}

// Bind every object to its logical storage key. Segments and backup roots
// are encrypted independently, even when the underlying bytes are equal.
func (e *encryptedBackend) encode(key string, data []byte) ([]byte, error) {
	sealed, err := e.seal(CipherMagic+"\x00"+key, data)
	if err != nil {
		return nil, err
	}
	if key == JournalKey {
		return []byte(CipherMagic + base64.RawStdEncoding.EncodeToString(sealed) + "\n"), nil
	}
	return append([]byte(CipherMagic), sealed...), nil
}

func (e *encryptedBackend) PutBlob(key string, data []byte) error {
	if key == EncryptionHeader {
		return errors.New("cannot overwrite repository encryption header")
	}
	out, err := e.encode(key, data)
	if err != nil {
		return err
	}
	return e.Backend.PutBlob(key, out)
}
func (e *encryptedBackend) GetBlob(key string) (io.ReadCloser, error) {
	r, err := e.Backend.GetBlob(key)
	if err != nil {
		return nil, err
	}
	const maxBlock = 2 << 20
	var input io.Reader = r
	block := strings.HasPrefix(key, "blocks/")
	if block {
		input = io.LimitReader(r, maxBlock+1)
	}
	data, err := io.ReadAll(input)
	if err = errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	payload, ok := bytes.CutPrefix(data, []byte(CipherMagic))
	if !ok || (block && len(data) > maxBlock) {
		return nil, fmt.Errorf("%s: %w", key, ErrAuthentication)
	}
	var plain []byte
	if key == JournalKey {
		plain, err = e.decodeJournal(payload)
	} else {
		plain, err = e.open(CipherMagic+"\x00"+key, payload)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return &versionedReader{ReadCloser: io.NopCloser(bytes.NewReader(plain)), etag: ETag(r)}, nil
}

// The local journal appends one authenticated line per intent. Bind it to
// the initial header nonce and its position so lines cannot be transplanted.
func (e *encryptedBackend) decodeJournal(data []byte) ([]byte, error) {
	first, tail, ok := bytes.Cut(data, []byte{'\n'})
	if !ok {
		return nil, ErrAuthentication
	}
	raw, err := base64.RawStdEncoding.DecodeString(string(first))
	if err != nil {
		return nil, ErrAuthentication
	}
	header, err := e.open(CipherMagic+"\x00"+JournalKey, raw)
	if err != nil {
		return nil, err
	}
	for seq := 0; len(tail) > 0; seq++ {
		var line []byte
		line, tail, ok = bytes.Cut(tail, []byte{'\n'})
		if !ok {
			break
		} // Incomplete append precedes its corresponding write.
		sealed, err := base64.RawStdEncoding.DecodeString(string(line))
		if err != nil {
			return nil, ErrAuthentication
		}
		key, err := e.open(intentKey(first, seq), sealed)
		if err != nil {
			return nil, err
		}
		header = append(header, key...)
		header = append(header, '\n')
	}
	return header, nil
}
func intentKey(first []byte, seq int) string {
	return fmt.Sprintf("%s/intent/%s/%d", CipherMagic, first, seq)
}

// Transaction capabilities are forwarded without exposing the unencrypted
// storage to the block copier, which must re-encrypt across repositories.
func physical(b Backend) Backend {
	if e, ok := b.(*encryptedBackend); ok {
		return e.Backend
	}
	return b
}
func Durable(b Backend) bool {
	switch physical(b).(type) {
	case *LocalBackend, *S3Backend:
		return true
	}
	return false
}
func ForTransaction(b Backend, id string) Backend {
	if e, ok := b.(*encryptedBackend); ok {
		w := *e
		w.Backend = ForTransaction(e.Backend, id)
		return &w
	}
	if s, ok := b.(*S3Backend); ok {
		return s.ForTransaction(id)
	}
	return b
}
func AppendIntent(b Backend, key string, seq int) error {
	l, ok := physical(b).(*LocalBackend)
	if !ok {
		return nil
	}
	if e, ok := b.(*encryptedBackend); ok {
		r, err := l.GetBlob(JournalKey)
		if err != nil {
			return err
		}
		line, err := io.ReadAll(io.LimitReader(r, 4096))
		if err = errors.Join(err, r.Close()); err != nil {
			return err
		}
		first, _, ok := bytes.Cut(line, []byte{'\n'})
		if !ok || !bytes.HasPrefix(first, []byte(CipherMagic)) {
			return ErrAuthentication
		}
		sealed, err := e.seal(intentKey(first[len(CipherMagic):], seq), []byte(key))
		if err != nil {
			return err
		}
		key = base64.RawStdEncoding.EncodeToString(sealed)
	}
	return l.AppendIntent(key)
}
func S3Writer(b Backend) (*S3Backend, bool) {
	s, ok := physical(b).(*S3Backend)
	return s, ok
}
func PublishConditional(b Backend, key string, data []byte, exists bool, etag string) error {
	s, ok := S3Writer(b)
	if !ok {
		return ErrConditionsUnsupported
	}
	if e, ok := b.(*encryptedBackend); ok {
		var err error
		data, err = e.encode(key, data)
		if err != nil {
			return err
		}
	}
	return s.PublishIndex(key, data, exists, etag)
}

func (e *encryptedBackend) withContext(ctx context.Context) Backend {
	w := *e
	w.Backend = WithContext(ctx, e.Backend)
	return &w
}
