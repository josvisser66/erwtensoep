package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"josvisser.nl/erwtensoep/internal/storage"
)

var rootCmd = &cobra.Command{
	Use:          "erwtensoep",
	SilenceUsage: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := applyConfig(cmd); err != nil {
			return err
		}
		if !requireArchive(cmd) {
			return nil
		}
		return configureRepository(cmd)
	},
}

func init() {
	rootCmd.SetGlobalNormalizationFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "endpoint_url" {
			name = "endpoint-url"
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

	var lastUpdate time.Time
	b, err := loc.Open(options.EndpointURL, options.Region, storage.TarOptions{
		Prefix: options.TarPrefix,
		Progress: func(paths, bytes int64) {
			if time.Since(lastUpdate) >= 2*time.Second {
				size := strings.TrimSpace(strings.TrimSuffix(humanize.IBytes(uint64(bytes)), "B"))
				fmt.Fprintf(cmd.ErrOrStderr(), "Indexing tar: %s paths, %s file bytes\n", humanize.Comma(paths), size)
				lastUpdate = time.Now()
			}
		},
	})
	if err != nil {
		return err
	}
	if options.ReadOnly {
		b = storage.AsReadOnly(b)
	}
	options.Storage = b
	return nil
}

// Reject commands that write before opening/indexing the repository or asking
// to create it. Checks on a read-only repository never offer to apply repairs.
func checkRepositoryAccess(cmd *cobra.Command, loc storage.RepositoryLocation) error {
	if !options.ReadOnly && loc.Backend != "tar" {
		return nil
	}
	switch cmd.Name() {
	case "merge", "rm", "rebuild":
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

func main() {
	// Execute the CLI root command.
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
