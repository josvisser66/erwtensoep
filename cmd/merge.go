package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	rootCmd.AddCommand(mergeCmd)
	addMinSizeFlag(mergeCmd)
	addMaxSizeFlag(mergeCmd)
	addDryRunFlag(mergeCmd)
	mergeCmd.Flags().StringVar(&options.ChangeDetection, "change-detection", "content", "Detect changes by content, precise timestamps or fast whole-second metadata (content, precise, fast)")
	addSuperblockWriteThresholdFlag(mergeCmd)
	mergeCmd.Flags().BoolVar(&options.SinglePass, "single_pass", false, "Read each tar source once, temporarily storing blocks even for excluded files")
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
		"By default, each tar is validated before import.\n" +
		"With --single_pass, blocks are staged as the tar is read. Excluded data\n" +
		"may reach the destination, including S3, before cleanup. The index is\n" +
		"updated only after the stream validates. Directory sources are unchanged.",
	RunE: func(cmd *cobra.Command, args []string) (resultErr error) {
		if len(args) == 0 {
			return errors.New("no sources specified")
		}

		sb, err := fs.GetSuperblock(&options)
		if err != nil {
			return err
		}

		var totalChanges, totalErrors int
		defer func() {
			// Keep completed imports even if a later source fails validation.
			if totalChanges > 0 {
				if err := sb.Write(); err != nil {
					resultErr = errors.Join(resultErr, fmt.Errorf("%w: %w", errSaveFailed, err))
				}
			}
		}()

		for _, arg := range args {
			fmt.Println(arg)
			c, e, err := sb.Merge(arg)
			totalChanges += c
			totalErrors += e
			fmt.Printf("Result for %s: %d changes, %d errors\n", arg, c, e)
			if err != nil {
				if totalChanges > 0 && !errors.Is(err, fs.ErrInterrupted) {
					return fmt.Errorf("%w: %w", errPartial, err)
				}
				return err
			}
		}

		if len(args) > 1 {
			fmt.Printf("Overall result: %d changes, %d errors\n", totalChanges, totalErrors)
		}

		if totalErrors != 0 {
			return fmt.Errorf("%w: %d merge errors", errPartial, totalErrors)
		}
		return nil
	},
}
