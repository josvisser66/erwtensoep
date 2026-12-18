package fs

import "josvisser.nl/erwtensoep/internal/storage"

type Options struct {
	// ArchiveDir accepts a repository URL or a bare filesystem path.
	ArchiveDir               string
	StorageBackend           string
	EndpointURL              string
	Region                   string
	MinSize                  int64
	MaxSize                  int64
	SuperblockWriteThreshold int64
	DryRun                   bool
	ReadOnly                 bool
	TarPrefix                string
	// QuietIndex suppresses index progress messages while a TUI owns the terminal.
	QuietIndex bool
	// Storage optionally supplies an already-open backend.
	Storage storage.Backend

	// Absolute directory to exclude when merging a tree containing this repository.
	localArchiveDir string
}
