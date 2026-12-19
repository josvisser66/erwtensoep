package fs

import "josvisser.nl/erwtensoep/internal/storage"

type Options struct {
	// ArchiveDir accepts a repository URL or a bare filesystem path.
	ArchiveDir               string
	StorageBackend           string
	S3                       storage.S3Options
	MinSize                  int64
	MaxSize                  int64
	SuperblockWriteThreshold int64
	DryRun                   bool
	SinglePass               bool // Stage blocks while reading explicit tar merge sources.
	ReadOnly                 bool
	TarPrefix                string
	// QuietIndex suppresses index progress messages while a TUI owns the terminal.
	QuietIndex bool
	// Storage optionally supplies an already-open backend.
	Storage storage.Backend

	// Absolute directory to exclude when merging a tree containing this repository.
	localArchiveDir string
}
