package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func sourceOptions(cmd *cobra.Command, source storage.RepositoryLocation) (fs.Options, error) {
	backend, err := source.Open(options.S3, options.Azure, tarOptions(cmd))
	if err != nil {
		return fs.Options{}, fmt.Errorf("source: %w", err)
	}
	return fs.Options{Mode: fs.OpenExisting, ArchiveDir: source.Path, StorageBackend: source.Backend, Storage: backend, ReadOnly: true, Password: repositoryPassword(cmd, true), Context: cmd.Context(), CacheBytes: options.CacheBytes}, nil
}

func init() {
	for _, op := range []string{"heal", "replicate"} {
		var source storage.RepositoryLocation
		c := &cobra.Command{Use: op + " SOURCE", Short: "Replace damaged or missing objects from a validated donor", Args: cobra.ExactArgs(1),
			PersistentPreRunE: repositorySource(&source),
			RunE: func(cmd *cobra.Command, args []string) error {
				src, err := sourceOptions(cmd, source)
				if err != nil {
					return err
				}
				run := fs.Heal
				if op == "replicate" {
					run = fs.Replicate
				}
				report, err := run(options, src)
				if err != nil {
					return err
				}
				action := "Transferred"
				if options.DryRun {
					action = "Dry run: would transfer"
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s, %s, %s, %s (%s), %s.\n", action, mergeCount(report.Entries, "entry"), mergeCount(report.Blobs, "blob"), mergeCount(report.Blocks, "block"), mergeCount(report.Segments, "segment"), mergeBytes(uint64(report.Bytes)), mergeCount(report.Snapshots, "new snapshot"))
				return err
			}}
		if op == "replicate" {
			c.Short = "Copy missing live versions and snapshots, preserving destination history"
			addEncryptionFlags(c, true)
		} else {
			c.Flags().StringVar(&sourcePasswordFile, "source-password-file", "", "Donor password file (defaults to --password-file)")
		}
		c.Flags().BoolVar(&options.DryRun, "dry-run", false, "Validate and preview without writing")
		rootCmd.AddCommand(c)
	}
}
