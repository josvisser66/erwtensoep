package fs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Repository merges and single-pass tar imports write objects ahead of the
// index. Only objects created by this operation may be removed on failure.
type mergeStage struct {
	dst    *Superblock
	staged []stagedObject
}

type stagedObject struct {
	section, id string
}

// A previous interrupted import may have left an unindexed object. Validate
// it before reuse and never include it in this invocation's rollback list.
func (m *mergeStage) needsObject(section, id string, value any) (bool, error) {
	key := blobKey(section, id)
	_, err := storage.BlobSize(m.dst.storage, key)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if block, ok := value.(*Block); ok {
		actual, err := readCheckedBlock(m.dst.storage, key, id)
		if err != nil {
			return false, err
		}
		if actual.Size != block.Size {
			return false, fmt.Errorf("conflicting stored block %s", id)
		}
		return false, nil
	}
	err = readCheckedObject(m.dst.storage, key, true, func(r io.Reader) error {
		var raw json.RawMessage
		if err := decodeCheckedJSON(r, &raw); err != nil {
			return err
		}
		if blob, ok := value.(*Blob); ok {
			existing, err := parseCheckedBlob(raw, id)
			if err == nil && existing.Size == blob.Size && slices.Equal(existing.Blocks, blob.Blocks) {
				return nil
			}
		} else if existing, err := parseCheckedEntry(raw, id); err == nil && sameEntry(existing, value.(Entry)) {
			return nil
		}
		return fmt.Errorf("conflicting stored object %s", key)
	})
	return false, err
}

func (m *mergeStage) stageDescriptor(section, id string, value any) error {
	add, err := m.needsObject(section, id, value)
	if err != nil || !add {
		return err
	}
	// jsonWrite also accounts for simulated bytes without storing them.
	if err := m.dst.jsonWrite(section, id, value); err != nil {
		return err
	}
	if !m.dst.options.DryRun {
		m.staged = append(m.staged, stagedObject{section, id})
	}
	return nil
}

func (m *mergeStage) rollback() error {
	var failures []error
	for _, object := range m.staged {
		key := blobKey(object.section, object.id)
		if err := m.dst.storage.DeleteBlob(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("cleaning up %s: %w", key, err))
		}
	}
	return errors.Join(failures...)
}
