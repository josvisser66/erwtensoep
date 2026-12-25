package fs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"josvisser.nl/erwtensoep/internal/storage"
)

var indexNames = []string{"active", "previous", "fsck", "rebuilt", "recovery"}
var indexFiles = map[string]string{
	"active": "superblock.json.gz", "previous": "superblock.json.gz.bak",
	"fsck": "superblock.json.gz.fsck.bak", "rebuilt": "rebuilt_superblock.json", "recovery": "superblock.json.gz.recovery.bak",
}

type IndexCandidate struct {
	Name       string
	Generation int
	Problem    error
}

// Open the actual storage name first. Encrypted backups have distinct
// authenticated names but carry the same compressed index format.
func (r *Repository) candidate(name string) (*Superblock, []byte, error) {
	key, ok := indexFiles[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown index %q", name)
	}
	b := newSuperblock(&r.options)
	defer b.trackIndexLoad()()
	data, err := readRawObject(b.storage, key)
	if err != nil {
		return nil, nil, err
	}
	idx, err := b.readStoredIndex(io.NopCloser(bytes.NewReader(data)), b.sbFile)
	if err != nil {
		return nil, nil, err
	}
	if len(idx.Problems) > 0 {
		return nil, nil, fmt.Errorf("invalid %s index: %s", name, idx.Problems[0].Detail)
	}
	if err := b.loadRecords(idx); err != nil {
		return nil, nil, err
	}
	b.readFromDisk = true
	return b, data, nil
}

func ListIndexes(o Options) ([]IndexCandidate, error) {
	r, err := OpenRepository(o, OpenForRecovery)
	if err != nil {
		return nil, err
	}
	var result []IndexCandidate
	for _, name := range indexNames {
		exists, err := storage.BlobExists(r.options.Storage, indexFiles[name])
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		b, _, err := r.candidate(name)
		item := IndexCandidate{Name: name, Problem: err}
		if b != nil {
			item.Generation = b.Generation
		}
		result = append(result, item)
	}
	return result, nil
}

// Walk each reachable immutable object at most once. Keep its expected
// descriptor to distinguish damaged data from a valid but conflicting record.
type objectSet map[string]any

func (s objectSet) include(v *Superblock) {
	for id, block := range v.Blocks {
		s["blocks/"+id] = block
	}
	for id, blob := range v.Blobs {
		s["blobs/"+id] = blob
	}
	for _, versions := range v.Entries {
		for id, e := range versions {
			s["entries/"+id] = e
		}
	}
	for slot, id := range v.segments {
		s[segmentKey(slot, id)] = id
	}
}
func (sb *Superblock) reachable() (objectSet, error) {
	s := make(objectSet)
	s.include(sb)
	return s, sb.visitSnapshots(s.include)
}

// A bounded single-object check is shared by recovery, healing and
// replication. Backend I/O failures are never classified as corruption.
func checkObject(b storage.BlobReader, key string, expected any) error {
	_, id, _ := strings.Cut(key, "/")
	mismatch := func() error { return &corruptObjectError{fmt.Errorf("%s differs from the index", key)} }
	switch x := expected.(type) {
	case string:
		data, err := readRawObject(b, key)
		if err != nil {
			return err
		}
		if indexDigest(data) != x {
			return mismatch()
		}
	case *Block:
		got, err := readCheckedBlock(b, key, id)
		if err != nil {
			return err
		}
		if got.Size != x.Size {
			return mismatch()
		}
	case *Blob:
		got, err := readDescriptor(b, key, id, parseCheckedBlob)
		if err != nil {
			return err
		}
		if got.Size != x.Size {
			return mismatch()
		}
	case Entry:
		got, err := readDescriptor(b, key, id, parseCheckedEntry)
		if err != nil {
			return err
		}
		if !sameEntry(got, x) {
			return mismatch()
		}
	default:
		return errors.New("unknown repository object type")
	}
	return nil
}

func RestoreIndex(o Options, name string) (result error) {
	if name == "active" || indexFiles[name] == "" {
		return fmt.Errorf("choose previous, fsck, rebuilt or recovery")
	}
	r, err := OpenRepository(o, OpenForRecovery)
	if err != nil {
		return err
	}
	b := r.options.Storage
	if storage.IsReadOnly(b) {
		return storage.ErrReadOnly
	}
	lock, err := b.LockWriter(o.ctx())
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lock.Release()) }()
	if err := checkPending(b); err != nil {
		return err
	}
	if err := storage.BindEncryption(b); err != nil {
		return err
	}
	candidate, data, err := r.candidate(name)
	if err != nil {
		return err
	}
	objects, err := candidate.reachable()
	if err != nil {
		return err
	}
	for key, expected := range objects {
		if err := o.ctx().Err(); err != nil {
			return err
		}
		if err := checkObject(b, key, expected); err != nil {
			return fmt.Errorf("cannot promote %s: %s: %w", name, key, err)
		}
	}
	// Keep a readable previous generation before the atomic replacement.
	// An unreadable authenticated root must not overwrite a usable backup.
	old, err := readRawObject(b, indexFiles["active"])
	if err == nil {
		if bytes.Equal(old, data) {
			return nil
		}
		if _, _, valid := r.candidate("active"); valid == nil {
			if err := b.PutBlob(indexFiles["recovery"], old); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, storage.ErrAuthentication) {
		return err
	}
	if err := lock.Check(); err != nil {
		return err
	}
	if err := o.ctx().Err(); err != nil {
		return err
	}
	return b.PutBlob(indexFiles["active"], data)
}
