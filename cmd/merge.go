package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	addWorkersFlag(mergeCmd)
	addEncryptionFlags(mergeCmd, false)
	mergeCmd.Flags().Int("archive-version", 0, "Select the format for a new archive (0 for CRC64, 1 for SHA-256 segments). Existing archives keep their format")
	rootCmd.AddCommand(mergeCmd)
	addMinSizeFlag(mergeCmd)
	addMaxSizeFlag(mergeCmd)
	addDryRunFlag(mergeCmd)
	addAutoRecoverFlags(mergeCmd)
	mergeCmd.Flags().StringVar(&options.ChangeDetection, "change-detection", "content", "Detect changes by content, precise timestamps or fast whole-second metadata (content, precise, fast)")
	addSuperblockWriteThresholdFlag(mergeCmd)
	mergeCmd.Flags().BoolVar(&options.SinglePass, "single_pass", false, "Read each tar source once, temporarily storing blocks even for excluded files")
}

func addAutoRecoverFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("auto-recover", true, "Recover verified stale local S3 claims and pending destination journals before merging (skipped during --dry-run)")
	cmd.Flags().BoolVar(&options.NoAutoRecover, "no-auto-recover", false, "Leave writer claims and pending journals for manual recovery")
	cmd.MarkFlagsMutuallyExclusive("auto-recover", "no-auto-recover")
}

func mergeOptions(cmd *cobra.Command) fs.Options {
	opts := options
	// An explicit negative flag takes precedence over the configured default.
	if !cmd.Flags().Changed("no-auto-recover") {
		enabled, _ := cmd.Flags().GetBool("auto-recover")
		opts.NoAutoRecover = !enabled
	}
	return opts
}

var mergeCmd = &cobra.Command{
	Use:   "merge SOURCE...",
	Short: "Merge directories or the contents of tar archives",
	Long: "Merge one or more source directories, .tar, .tar.gz, or .tgz files.\n" +
		"Explicit tar sources are expanded into archive entries with a warning.\n" +
		"Tar files found within directories are stored as ordinary files.\n" +
		"Tar validation and reading progress appear on stderr. New entries are\n" +
		"listed during import. Content detection rereads files even if their size\n" +
		"and modification time match. Use precise for nanosecond metadata checks\n" +
		"or fast for legacy whole-second checks. Partial merges exit with code 2.\n" +
		"Merge errors go to a private log in /tmp. Its path appears on stderr\n" +
		"at the end of the run, even with --quiet.\n" +
		"Use --encrypt to create an encrypted repository in an empty destination.\n" +
		"New encrypted archives default to version 1. Keep the password and\n" +
		"erwtensoep.key safe. Later commands detect encryption automatically.\n" +
		"By default, each tar is validated before import.\n" +
		"With --single_pass, blocks are staged as the tar is read. Excluded data\n" +
		"may reach the destination, including S3 or Azure, before cleanup. The index is\n" +
		"updated only after the stream validates. Directory sources are unchanged.",
	RunE: func(cmd *cobra.Command, args []string) (result error) {
		if len(args) == 0 {
			return errors.New("no sources specified")
		}

		var log mergeErrorLog
		defer func() { result = log.finish(cmd.Name(), result) }()
		opts := mergeOptions(cmd)
		opts.Progress = log.reporter(opts.Progress)
		sb, err := fs.GetSuperblock(&opts)
		if err != nil {
			return err
		}

		if options.Encrypt && !cmd.Flags().Changed("archive-version") && sb.Generation == 0 {
			if err := sb.SelectVersion(1); err != nil {
				return err
			}
		}
		if cmd.Flags().Changed("archive-version") {
			version, err := cmd.Flags().GetInt("archive-version")
			if err != nil {
				return err
			}
			if err := sb.SelectVersion(version); err != nil {
				return err
			}
		}

		var totalChanges, totalErrors int
		for _, arg := range args {

			c, e, err := sb.Merge(arg)
			if errors.Is(err, fs.ErrInterrupted) {
				return err
			}
			totalChanges += c
			totalErrors += e
			if errors.Is(err, fs.ErrCommit) {
				fmt.Fprintf(cmd.OutOrStdout(), "Merge failed for %s after processing %d changes with %d file errors\n", arg, c, e)
				return fmt.Errorf("%w: %w", errSaveFailed, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Result for %s: %d changes, %d errors\n", arg, c, e)
			if err != nil {
				if totalChanges > 0 {
					return fmt.Errorf("%w: %w", errPartial, err)
				}
				return err
			}
		}

		if len(args) > 1 {
			fmt.Fprintf(cmd.OutOrStdout(), "Overall result: %d changes, %d errors\n", totalChanges, totalErrors)
		}

		if totalErrors != 0 {
			return fmt.Errorf("%w: %d merge errors", errPartial, totalErrors)
		}
		return nil
	},
}
