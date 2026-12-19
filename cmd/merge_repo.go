package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() {
	var source storage.RepositoryLocation
	var copyBlocks bool
	command := &cobra.Command{
		Use:   "merge_repo SOURCE",
		Short: "Merge saved versions from a source repository into the repository selected by -a",
		Long: "Import all missing file and symlink versions from SOURCE into the destination\n" +
			"selected by -a or archive-dir. Use a directory, repository URL or @name.\n" +
			"SOURCE is opened read-only and may be an uncompressed tar repository.\n" +
			"Reuse existing blocks, hard-link missing local blocks when possible, and\n" +
			"prefer server-side copies on the same S3 endpoint. Keep both repositories\n" +
			"idle during the merge. Use --copy_blocks for independent local copies.",
		Example: "  erwtensoep -a /backup/main merge_repo /backup/old\n" +
			"  erwtensoep -a @independent merge_repo --copy_blocks @main",
		Args: cobra.ExactArgs(1),
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			aliases, err := applyConfig(cmd)
			if err != nil {
				return err
			}
			repo, err := aliases.resolve(args[0])
			if err != nil {
				return fmt.Errorf("source: %w", err)
			}
			source, err = storage.ParseRepositoryLocation(repo.URL, "auto")
			if err != nil {
				return fmt.Errorf("source: %w", err)
			}
			return configureSelectedRepository(cmd, aliases)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			backend, err := source.Open(options.S3, tarOptions(cmd))
			if err != nil {
				return fmt.Errorf("source: %w", err)
			}
			src := fs.Options{ArchiveDir: source.Path, StorageBackend: source.Backend, Storage: backend, ReadOnly: true}
			var last time.Time
			report, err := fs.MergeRepositories(options, src, copyBlocks, func(r fs.MergeRepoReport) {
				if time.Since(last) >= 2*time.Second {
					fmt.Fprintf(cmd.ErrOrStderr(), "Transferred %s (%s)\n", mergeCount(r.Blocks, "block"), blockBytes(r.Bytes))
					last = time.Now()
				}
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Added %s, %s, %s (%s). Hard-linked: %s, server-side copies: %s, copied: %s.\n",
				mergeCount(report.Entries, "version"), mergeCount(report.Blobs, "blob"), mergeCount(report.Blocks, "block"),
				blockBytes(report.Bytes), humanize.Comma(int64(report.Linked)), humanize.Comma(int64(report.ServerCopied)), humanize.Comma(int64(report.Copied)))
			return nil
		},
	}
	command.Flags().BoolVar(&copyBlocks, "copy_blocks", false, "Copy missing blocks instead of creating local hard links")
	rootCmd.AddCommand(command)
}

func blockBytes(n uint64) string {
	return strings.ReplaceAll(humanize.Bytes(n), "kB", "KB")
}

func mergeCount(n int, kind string) string {
	if n != 1 {
		kind += "s"
	}
	return humanize.Comma(int64(n)) + " " + kind
}
