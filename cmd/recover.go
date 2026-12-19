package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	var abandoned string
	command := &cobra.Command{
		Use:   "recover",
		Short: "Finish cleanup after an interrupted repository write",
		Long: "Check the transaction journal against the active index and undo staged additions\n" +
			"or finish pending deletions. Recovery never replaces the index.\n" +
			"Only release an S3 claim after confirming the original writer has stopped.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			count, err := fs.Recover(&options, abandoned)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recovery complete. Objects processed: %d\n", count)
			return nil
		},
	}
	command.Flags().StringVar(&abandoned, "release-lock", "", "Release the exact S3 claim of a stopped writer")
	rootCmd.AddCommand(command)
}
