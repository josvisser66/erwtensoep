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
		if err := checkRepositoryAccess(cmd); err != nil {
			return err
		}
		if err := ensureArchiveDir(cmd); err != nil {
			return err
		}
		return configureBackend()
	},
}

func init() {
	rootCmd.SetGlobalNormalizationFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "endpoint_url" {
			name = "endpoint-url"
		}
		return pflag.NormalizedName(name)
	})
	// All commands share the archive directory flag.
	addArchiveDirFlag(rootCmd)
	addBackendFlag(rootCmd)
}

func configureBackend() (err error) {
	options.Storage = nil
	defer func() {
		if err == nil && options.ReadOnly {
			options.Storage = storage.AsReadOnly(options.Storage)
		}
	}()
	switch strings.ToLower(backend) {
	case "auto", "local", "s3", "tar":
		if storage.IsS3Archive(options.ArchiveDir) {
			if strings.EqualFold(backend, "tar") {
				return errors.New("tar storage requires a local tar file")
			}
			// The URL selects the provider backend even with an older config
			// whose storage-backend value is still the former default, local.
			var err error
			options.Storage, err = storage.NewS3Backend(options.ArchiveDir, options.EndpointURL, options.Region)
			return err
		}
		if strings.EqualFold(backend, "s3") {
			return errors.New("S3 storage requires archive-dir in the form s3://bucket/prefix")
		}
		if tarRepositorySelected() {
			lastUpdate := time.Time{}
			options.Storage, err = storage.NewTarBackend(options.ArchiveDir, storage.TarOptions{
				Prefix: options.TarPrefix,
				Progress: func(paths, bytes int64) {
					if time.Since(lastUpdate) >= 2*time.Second {
						size := strings.TrimSpace(strings.TrimSuffix(humanize.IBytes(uint64(bytes)), "B"))
						fmt.Fprintf(os.Stderr, "Indexing tar: %s paths, %s file bytes\n", humanize.Comma(paths), size)
						lastUpdate = time.Now()
					}
				},
			})
			return err
		}
		options.Storage = storage.NewLocalBackend(options.ArchiveDir)
	case "memory":
		if storage.IsS3Archive(options.ArchiveDir) {
			return errors.New("memory storage cannot be used with an S3 archive URL")
		}
		options.Storage = storage.NewMemoryBackend()
	default:
		return errors.New("unknown storage backend: " + backend)
	}
	return nil
}

func tarRepositorySelected() bool {
	if strings.EqualFold(backend, "tar") {
		return true
	}
	return (strings.EqualFold(backend, "auto") || strings.EqualFold(backend, "local")) && storage.IsTarArchive(options.ArchiveDir)
}

// Reject commands that write before opening/indexing the repository or asking
// to create it. Checks on a read-only repository never offer to apply repairs.
func checkRepositoryAccess(cmd *cobra.Command) error {
	if !options.ReadOnly && !tarRepositorySelected() {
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
