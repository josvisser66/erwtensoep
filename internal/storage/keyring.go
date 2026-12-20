package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

// Data envelopes remain ERWTENC1. Version 2 key headers wrap one random
// object key independently for each password. The final tag authenticates
// the entire ordered slot list, including its random repository identifier.
const (
	ringMagic  = CipherMagic + "KEY2"
	legacySize = 64
	prefixSize = len(ringMagic) + 16
	tagSize    = chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
	slotSize   = saltBytes + tagSize + chacha20poly1305.KeySize
	maxSlots   = 8
)

func readHeader(b Backend) ([]byte, error) {
	r, err := b.GetBlob(EncryptionHeader)
	if err != nil {
		return nil, err
	}
	h, err := io.ReadAll(io.LimitReader(r, int64(prefixSize+maxSlots*slotSize+tagSize+1)))
	if err = errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	n := len(h) - prefixSize - tagSize
	legacy := len(h) == legacySize && bytes.HasPrefix(h, []byte(CipherMagic))
	if !legacy && (!bytes.HasPrefix(h, []byte(ringMagic)) || n < slotSize || n%slotSize != 0 || n > maxSlots*slotSize) {
		return nil, fmt.Errorf("%w: invalid encryption header", ErrAuthentication)
	}
	return h, nil
}

func derive(pass, salt []byte) []byte {
	return argon2.IDKey(pass, salt, 3, 64*1024, 4, chacha20poly1305.KeySize)
}

func cipherFor(key []byte) *encryptedBackend {
	// Callers supply exactly one fixed-width, generated or derived key.
	c, err := chacha20poly1305.NewX(key)
	if err != nil {
		panic(err)
	}
	return &encryptedBackend{aead: c}
}

func unlockHeader(h, pass []byte) ([]byte, error) {
	if len(h) == legacySize {
		key := derive(pass, h[len(CipherMagic):legacySize-tagSize])
		if _, err := cipherFor(key).open(string(h[:legacySize-tagSize]), h[legacySize-tagSize:]); err == nil {
			return key, nil
		}
		clear(key)
	} else {
		body := h[:len(h)-tagSize]
		for i := prefixSize; i < len(body); i += slotSize {
			wrap := derive(pass, h[i:i+saltBytes])
			key, err := cipherFor(wrap).open(string(h[:prefixSize]), h[i+saltBytes:i+slotSize])
			clear(wrap)
			if err != nil {
				continue
			}
			if _, err := cipherFor(key).open(string(body), h[len(body):]); err == nil {
				return key, nil
			}
			clear(key)
			break
		}
	}
	return nil, fmt.Errorf("%w: wrong password or damaged encryption header", ErrAuthentication)
}

func wrapKey(previous, key, pass []byte) ([]byte, error) {
	if len(pass) == 0 {
		return nil, ErrEncrypted
	}
	var body []byte
	if previous != nil {
		body = bytes.Clone(previous[:len(previous)-tagSize])
		if len(body) >= prefixSize+maxSlots*slotSize {
			return nil, errors.New("repository password limit reached")
		}
	} else {
		body = make([]byte, prefixSize)
		copy(body, ringMagic)
		if _, err := rand.Read(body[len(ringMagic):]); err != nil {
			return nil, err
		}
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	wrap := derive(pass, salt)
	defer clear(wrap)
	slot, err := cipherFor(wrap).seal(string(body[:prefixSize]), key)
	if err != nil {
		return nil, err
	}
	body = append(append(body, salt...), slot...)
	tag, err := cipherFor(key).seal(string(body), nil)
	if err != nil {
		return nil, err
	}
	return append(body, tag...), nil
}

// RotatePassword atomically replaces just the header. Adding an independent
// recovery password preserves existing slots. Replacement revokes all slots
// in the live header. Historic copies of the header remain sensitive.
func RotatePassword(ctx context.Context, b Backend, old, next Password, add bool) (result error) {
	if IsReadOnly(b) {
		return ErrReadOnly
	}
	h, err := readHeader(b)
	if err != nil {
		return err
	}
	pass, err := old(false)
	defer clear(pass)
	if err != nil {
		return err
	}
	key, err := unlockHeader(h, pass)
	if err != nil {
		return err
	}
	defer clear(key)
	fresh, err := next(true)
	defer clear(fresh)
	if err != nil {
		return err
	}
	var base []byte
	if add {
		base = h
		if len(h) == legacySize {
			base, err = wrapKey(nil, key, pass)
			if err != nil {
				return err
			}
		}
	}
	updated, err := wrapKey(base, key, fresh)
	if err != nil {
		return err
	}
	lock, err := b.LockWriter(ctx)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Release()) }()
	if pending, err := BlobExists(b, JournalKey); err != nil {
		return err
	} else if pending {
		return errors.New("run recover before changing passwords")
	}
	actual, err := readHeader(b)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, h) {
		return errors.New("repository encryption header changed")
	}
	if err := lock.Check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.PutBlob(EncryptionHeader, updated)
}
