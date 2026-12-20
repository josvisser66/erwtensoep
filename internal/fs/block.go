package fs

import "josvisser.nl/erwtensoep/internal/archiveformat"

const BlockSize = archiveformat.BlockSize

type Block struct {
	ID string `json:"id"`
	// We do not need to store size as a string because it is always leq the BlockSize.
	// Also: This is the original size of the block before compression.
	Size uint32 `json:"size"`

	refs int // Occurrences across indexed blobs, including repeated IDs.
}
