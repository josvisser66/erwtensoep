package fs

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"josvisser.nl/erwtensoep/internal/storage"
)

// All imports validate a pre-existing orphan before reuse. Only the shared
// transaction records ownership of genuinely new keys.
type mergeStage struct{ dst *Superblock }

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
	return m.dst.jsonWrite(section, id, value)
}
