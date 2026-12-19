package fs

import (
	"errors"
	"fmt"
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
	switch expected := value.(type) {
	case *Blob:
		existing, err := readDescriptor(m.dst.storage, key, id, parseCheckedBlob)
		if err != nil {
			return false, err
		}
		if existing.Size == expected.Size && slices.Equal(existing.Blocks, expected.Blocks) {
			return false, nil
		}
	case Entry:
		existing, err := readDescriptor(m.dst.storage, key, id, parseCheckedEntry)
		if err != nil {
			return false, err
		}
		if sameEntry(existing, expected) {
			return false, nil
		}
	}
	return false, fmt.Errorf("conflicting stored object %s", key)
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
