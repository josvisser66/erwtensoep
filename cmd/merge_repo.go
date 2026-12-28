package main

import (
	"fmt"
	"strings"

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
			"A new destination adopts the source format. Existing versions must match.\n" +
			"Only live versions are imported. Snapshot history stays in the source.\n" +
			"Use --encrypt to require an encrypted destination. If either side is\n" +
			"encrypted, missing blocks pass through this client for conversion.\n" +
			"Use migrate to convert version 0 to version 1 before combining formats.\n" +
			"Show each new file or symlink version on stderr as it is processed.\n" +
			"Reuse existing blocks, hard-link missing local blocks when possible, and\n" +
			"prefer server-side copies on the same S3 endpoint. Keep both repositories\n" +
			"idle during the merge. Use --copy_blocks for independent local copies.\n" +
			"Use --dry-run to preview entries, blobs, blocks and estimated transfer bytes.\n" +
			"On a merge error, stderr shows the path to a private log in /tmp.",
		Example: "  erwtensoep -a /backup/main merge_repo --dry-run /backup/old\n" +
			"  erwtensoep -a /backup/main merge_repo /backup/old\n" +
			"  erwtensoep -a @independent merge_repo --copy_blocks @main",
		Args:              cobra.ExactArgs(1),
		PersistentPreRunE: repositorySource(&source),
		RunE: func(cmd *cobra.Command, args []string) (result error) {
			var log mergeErrorLog
			defer func() { result = log.finish(cmd.Name(), result) }()
			src, err := sourceOptions(cmd, source)
			if err != nil {
				return err
			}
			report, err := fs.MergeRepositories(mergeOptions(cmd), src, copyBlocks, nil)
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
	addAutoRecoverFlags(command)
	addWorkersFlag(command)
	addEncryptionFlags(command, true)
	command.Flags().BoolVar(&options.VerifyTransfers, "verify-transfers", false, "Validate transferred blocks at the destination before publishing (automatic with encryption)")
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

// Resolve the source independently of -a, including aliases, tar options and
// S3 bucket and Azure account credentials. A source is always opened read-only.
func repositorySource(source *storage.RepositoryLocation) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		aliases, err := applyConfig(cmd)
		if err != nil {
			return err
		}
		repo, err := aliases.resolve(args[0])
		if err != nil {
			return fmt.Errorf("source: %w", err)
		}
		*source, err = storage.ParseRepositoryLocation(repo.URL, "auto")
		if err != nil {
			return fmt.Errorf("source: %w", err)
		}
		return configureSelectedRepository(cmd, aliases)
	}
}
