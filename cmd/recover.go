package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	var abandoned, restore string
	var list bool
	command := &cobra.Command{
		Use:   "recover",
		Short: "Finish cleanup after an interrupted repository write",
		Long: "Check the transaction journal against the active index and undo staged additions\n" +
			"or finish pending deletions. Only --restore-index replaces the index.\n" +
			"Only release an S3 claim after confirming the original writer has stopped.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if list {
				items, err := fs.ListIndexes(options)
				if err != nil {
					return err
				}
				for _, item := range items {
					if item.Problem != nil {
						fmt.Fprintf(cmd.OutOrStdout(), "%s: %v\n", item.Name, item.Problem)
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "%s: generation %d\n", item.Name, item.Generation)
					}
				}
				return nil
			}
			if restore != "" {
				return fs.RestoreIndex(options, restore)
			}
			count, err := fs.Recover(&options, abandoned)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recovery complete. Objects processed: %d\n", count)
			return nil
		},
	}
	command.Flags().StringVar(&abandoned, "release-lock", "", "Release the exact S3 claim of a stopped writer")
	command.Flags().BoolVar(&list, "list-indexes", false, "Inspect active and backup indexes without writing")
	command.Flags().StringVar(&restore, "restore-index", "", "Validate all references and replace the live index (previous, fsck, rebuilt, recovery)")
	command.MarkFlagsMutuallyExclusive("restore-index", "list-indexes", "release-lock")
	rootCmd.AddCommand(command)
}
