package fs

import (
	"context"
	"fmt"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

type Options struct {
	Mode            OpenMode
	VerifyTransfers bool
	CacheBytes      int64
	repositoryFile  string
	// Context controls the lifetime of this invocation. Nil means no cancellation.
	Context context.Context
	// Progress receives synchronous events. A nil reporter keeps library calls silent.
	Progress progress.Reporter
	// Workers bounds concurrent block operations. Zero selects the serial default.
	Workers int
	// ArchiveDir accepts a repository URL or a bare filesystem path.
	ArchiveDir               string
	StorageBackend           string
	S3                       storage.S3Options
	Azure                    storage.AzureOptions
	MinSize                  int64
	MaxSize                  int64
	SuperblockWriteThreshold int64
	ChangeDetection          string
	Overwrite                string
	DryRun                   bool
	NoAutoRecover            bool // Stop a merge if the destination has an unfinished transaction.
	SinglePass               bool // Stage blocks while reading explicit tar merge sources.
	ReadOnly                 bool
	TarPrefix                string
	// Storage optionally supplies an already-open backend.
	Storage storage.Backend
	// Password is consulted only for an encrypted repository or explicit creation.
	Password storage.Password
	Encrypt  bool
	Snapshot string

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

func (o *Options) ctx() context.Context {
	if o == nil || o.Context == nil {
		return context.Background()
	}
	return o.Context
}
