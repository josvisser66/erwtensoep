package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

var rootCmd = &cobra.Command{
	Use: "erwtensoep",
	Long: "Create, browse, and restore deduplicated archives.\n\n" +
		"Define named repositories under repositories in ~/.erwtensoep.json.\n" +
		"Give each name a url and optional read-only setting, then use it as\n" +
		"-a @name, merge_repo @source or compare @first @second.\n" +
		"Use ./@name for a literal path.\n\n" +
		"In ~/.erwtensoep.json, set server, region and credentials for each\n" +
		"bucket under s3-buckets. Credentials contain access-key and secret-key.\n" +
		"A leading $ in either key reads an environment variable. Without a\n" +
		"configured pair, S3 uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.\n" +
		"Use 'erwtensoep config encrypt' to password-protect literal keys.",
	SilenceUsage: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		aliases, err := applyConfig(cmd)
		if err != nil {
			return err
		}
		// Reject invalid policies before opening or creating a repository.
		switch cmd.Name() {
		case "merge":
			if err := fs.ValidateChangeDetection(options.ChangeDetection); err != nil {
				return err
			}
		case "restore":
			if err := fs.ValidateOverwrite(options.Overwrite); err != nil {
				return err
			}
		}
		if !requireArchive(cmd) {
			return nil
		}
		return configureSelectedRepository(cmd, aliases)
	},
}

func configureSelectedRepository(cmd *cobra.Command, aliases repositoryAliases) error {
	repo, err := aliases.resolve(options.ArchiveDir)
	if err != nil {
		return err
	}
	options.ArchiveDir = repo.URL
	// A name can add protection to the command defaults. Only an
	// explicit --read-only=false can lift it on a writable backend.
	if repo.ReadOnly && !cmd.Flags().Changed("read-only") {
		options.ReadOnly = true
	}
	return configureRepository(cmd)
}

func init() {
	rootCmd.SetGlobalNormalizationFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "endpoint_url" {
			name = "endpoint-url"
		} else if name == "copy-blocks" {
			name = "copy_blocks"
		}
		return pflag.NormalizedName(name)
	})
	// The repository location flag is inherited by all archive commands.
	addArchiveDirFlag(rootCmd)
	addBackendFlag(rootCmd)
}

func configureRepository(cmd *cobra.Command) error {
	loc, err := storage.ParseRepositoryLocation(options.ArchiveDir, options.StorageBackend)
	if err != nil {
		return err
	}
	if err := checkRepositoryAccess(cmd, loc); err != nil {
		return err
	}
	if loc.Backend == "local" {
		if err := ensureArchiveDir(cmd, loc.Path); err != nil {
			return err
		}
	}

	b, err := loc.Open(options.S3, tarOptions(cmd))
	if err != nil {
		return err
	}
	if options.ReadOnly {
		b = storage.AsReadOnly(b)
	}
	options.Storage = b
	return nil
}

func tarOptions(cmd *cobra.Command) storage.TarOptions {
	var lastUpdate time.Time
	return storage.TarOptions{
		Prefix: options.TarPrefix,
		Progress: func(paths, bytes int64) {
			if paths == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "Indexing tar...")
				lastUpdate = time.Now()
			} else if time.Since(lastUpdate) >= 2*time.Second {
				size := strings.TrimSpace(strings.TrimSuffix(humanize.IBytes(uint64(bytes)), "B"))
				fmt.Fprintf(cmd.ErrOrStderr(), "Indexing tar: %s paths, %s file bytes\n", humanize.Comma(paths), size)
				lastUpdate = time.Now()
			}
		},
	}
}

// Reject commands that write before opening/indexing the repository or asking
// to create it. Checks on a read-only repository never offer to apply repairs.
func checkRepositoryAccess(cmd *cobra.Command, loc storage.RepositoryLocation) error {
	if !options.ReadOnly && loc.Backend != "tar" {
		return nil
	}
	switch cmd.Name() {
	case "merge", "merge_repo", "rm", "rebuild", "recover":
		return fmt.Errorf("%s requires write access: %w", cmd.Name(), storage.ErrReadOnly)
	case "fsck":
		yes, _ := cmd.Flags().GetBool("yes")
		if yes {
			return fmt.Errorf("fsck --yes requires write access: %w", storage.ErrReadOnly)
		}
		return cmd.Flags().Set("no", "true")
	}
	return nil
}

var (
	errPartial        = errors.New("operation incomplete")
	errArchivesDiffer = errors.New("archives differ")
	errSaveFailed     = errors.New("could not save the repository index")
)

// Keep exit status independent of human-readable error text and wrapping.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errSaveFailed):
		return 1
	case errors.Is(err, fs.ErrInterrupted):
		return 130
	case errors.Is(err, errPartial):
		return 2
	case errors.Is(err, errArchivesDiffer), errors.Is(err, errFSCKUnrepaired), errors.Is(err, fs.ErrVerification):
		return 3
	default:
		return 1
	}
}

func main() {
	// Execute the CLI root command.
	if err := rootCmd.Execute(); err != nil {
		os.Exit(exitCode(err))
	}
}
