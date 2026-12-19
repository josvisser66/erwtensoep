package fs

import (
	"fmt"

	"josvisser.nl/erwtensoep/internal/storage"
)

type Options struct {
	// ArchiveDir accepts a repository URL or a bare filesystem path.
	ArchiveDir               string
	StorageBackend           string
	S3                       storage.S3Options
	MinSize                  int64
	MaxSize                  int64
	SuperblockWriteThreshold int64
	ChangeDetection          string
	Overwrite                string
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

// Empty strings select the defaults for callers that construct Options directly.
func ValidateChangeDetection(mode string) error {
	switch mode {
	case "", "fast", "precise", "content":
		return nil
	}
	return fmt.Errorf("invalid change-detection %q (use fast, precise or content)", mode)
}

func ValidateOverwrite(policy string) error {
	switch policy {
	case "", "replace", "skip", "error":
		return nil
	}
	return fmt.Errorf("invalid overwrite policy %q (use replace, skip or error)", policy)
}
