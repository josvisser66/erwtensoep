package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() {
	var source storage.RepositoryLocation
	command := &cobra.Command{
		Use:   "migrate SOURCE",
		Short: "Copy a version 0 repository to an empty version 1 repository with SHA-256 IDs",
		Long: `Read a version 0 repository from SOURCE and write its indexed contents to
a separate, empty repository selected by -a. Keep the source idle. All saved
versions, symlinks and shared data are preserved. Each distinct block is read
and validated once. The source is opened read-only and stays in version 0.

Version 1 requires a compatible erwtensoep reader. It stores SHA-256 object
IDs and a manifest of immutable index segments. Use --dry-run to validate the
source and preview the conversion without creating any destination files.
Use --encrypt to create an encrypted copy. Keep the repository password and
erwtensoep.key safe. Encryption is chosen independently for the destination.`,
		Example:           "  erwtensoep -a /backup/new migrate --dry-run /backup/old\n  erwtensoep -a @new migrate --workers 4 @old",
		Args:              cobra.ExactArgs(1),
		PersistentPreRunE: repositorySource(&source),
		RunE: func(cmd *cobra.Command, args []string) error {
			backend, err := source.Open(options.S3, tarOptions(cmd))
			if err != nil {
				return fmt.Errorf("source: %w", err)
			}
			src := fs.Options{ArchiveDir: source.Path, StorageBackend: source.Backend, Storage: backend, ReadOnly: true, Password: repositoryPassword(cmd, true)}
			report, err := fs.MigrateRepository(options, src)
			if err != nil {
				return err
			}
			action := "Migrated"
			if options.DryRun {
				action = "Dry run: would migrate"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s, %s, %s (%s) to version 1.\n", action, mergeCount(report.Entries, "version"), mergeCount(report.Blobs, "blob"), mergeCount(report.Blocks, "block"), blockBytes(report.Bytes))
			return err
		},
	}
	command.Flags().BoolVar(&options.DryRun, "dry-run", false, "Validate and preview without writing")
	addWorkersFlag(command)
	addEncryptionFlags(command, true)
	rootCmd.AddCommand(command)
}
