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
			"Show each new file or symlink version on stderr as it is processed.\n" +
			"Reuse existing blocks, hard-link missing local blocks when possible, and\n" +
			"prefer server-side copies on the same S3 endpoint. Keep both repositories\n" +
			"idle during the merge. Use --copy_blocks for independent local copies.\n" +
			"Use --dry-run to preview entries, blobs, blocks and estimated transfer bytes.",
		Example: "  erwtensoep -a /backup/main merge_repo --dry-run /backup/old\n" +
			"  erwtensoep -a /backup/main merge_repo /backup/old\n" +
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
			out := cmd.ErrOrStderr()
			fmt.Fprintln(out, "Reading repository indexes and checking saved versions...")
			action := "Merging"
			var last time.Time
			if options.DryRun {
				action = "Dry run: would merge"
				last = time.Now()
			}
			report, err := fs.MergeRepositories(options, src, copyBlocks, func(r fs.MergeRepoProgress) {
				if entry := r.Entry; entry != nil {
					if link, ok := entry.(*fs.Symlink); ok {
						fmt.Fprintf(out, "%s %q -> %q [version %s]\n", action, link.Path, link.Target, r.VersionID)
					} else {
						fmt.Fprintf(out, "%s %q [%s, version %s]\n", action, entry.GetPath(),
							mergeBytes(uint64(entry.GetFileStats().SizeBytes())), r.VersionID)
					}
					return
				}
				if time.Since(last) >= 2*time.Second {
					if options.DryRun {
						fmt.Fprintf(out, "Dry run: checked %s so far\n", mergeCount(r.Blocks, "block"))
					} else {
						fmt.Fprintf(out, "Transferred %s (%s)\n", mergeCount(r.Blocks, "block"), blockBytes(r.Bytes))
					}
					last = time.Now()
				}
			})
			if err != nil {
				return err
			}
			if options.DryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "Dry run: would add %s, %s, %s.\n",
					mergeCount(report.Entries, "entry"), mergeCount(report.Blobs, "blob"), mergeCount(report.Blocks, "block"))
				fmt.Fprintf(cmd.OutOrStdout(), "Block data: %s uncompressed, %s stored.\n",
					mergeBytes(report.Bytes), mergeBytes(report.StoredBytes))
				fmt.Fprintf(cmd.OutOrStdout(), "Estimated block transfer through this client: %s.\n", mergeBytes(report.TransferBytes))
				fmt.Fprintf(cmd.OutOrStdout(), "Expected methods: %s, %s, %s.\n", mergeCount(report.Linked, "hard link"),
					mergeCount(report.ServerCopied, "server-side copy"), mergeCount(report.Copied, "direct copy"))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Added %s, %s, %s (%s). Hard-linked: %s, server-side copies: %s, copied: %s.\n",
				mergeCount(report.Entries, "version"), mergeCount(report.Blobs, "blob"), mergeCount(report.Blocks, "block"),
				blockBytes(report.Bytes), humanize.Comma(int64(report.Linked)), humanize.Comma(int64(report.ServerCopied)), humanize.Comma(int64(report.Copied)))
			return nil
		},
	}
	command.Flags().BoolVar(&copyBlocks, "copy_blocks", false, "Copy missing blocks instead of creating local hard links")
	command.Flags().BoolVar(&options.DryRun, "dry-run", false, "Preview additions and transfer sizes without writing to either repository")
	rootCmd.AddCommand(command)
}

func blockBytes(n uint64) string {
	return strings.ReplaceAll(humanize.Bytes(n), "kB", "KB")
}

func mergeBytes(n uint64) string {
	if n == 1 {
		return "1 byte"
	}
	exact := humanize.Comma(int64(n)) + " bytes"
	if n < 1000 {
		return exact
	}
	return fmt.Sprintf("%s (%s)", blockBytes(n), exact)
}

func mergeCount(n int, kind string) string {
	if n != 1 {
		if strings.HasSuffix(kind, "y") {
			kind = strings.TrimSuffix(kind, "y") + "ies"
		} else {
			kind += "s"
		}
	}
	return humanize.Comma(int64(n)) + " " + kind
}
