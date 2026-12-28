package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() {
	var abandoned, restore string
	var list, locks bool
	command := &cobra.Command{
		Use:   "recover",
		Short: "Finish cleanup after an interrupted repository write",
		Long: "Check the transaction journal against the active index and undo staged additions\n" +
			"or finish pending deletions. Only --restore-index replaces the index.\n" +
			"Azure leases expire within 60 seconds of the last renewal.\n" +
			"Verified stale local S3 claims are recovered automatically. Inspect claims\n" +
			"with --list-locks. Only release a claim manually after confirming the\n" +
			"original writer has stopped and all outstanding requests have finished.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if locks {
				claims, err := storage.ListWriterClaims(cmd.Context(), options.Storage)
				if err != nil {
					return err
				}
				if len(claims) == 0 {
					loc, _ := storage.ParseRepositoryLocation(options.ArchiveDir, options.StorageBackend)
					if loc.Backend == "s3" {
						fmt.Fprintln(cmd.OutOrStdout(), "No S3 writer claims.")
					} else {
						fmt.Fprintln(cmd.OutOrStdout(), "No active Azure leases.")
					}
				}
				for _, claim := range claims {
					fmt.Fprintf(cmd.OutOrStdout(), "%q  %s", claim.ID, claim.Status)
					if claim.Version == 1 {
						fmt.Fprintf(cmd.OutOrStdout(), "  host=%q pid=%d operation=%q created=%s heartbeat=%s boot=%q process_start=%q",
							claim.Hostname, claim.PID, claim.Operation, claim.Created.UTC().Format(time.RFC3339),
							claim.Heartbeat.UTC().Format(time.RFC3339), claim.BootID, claim.ProcessStart)
					}
					fmt.Fprintln(cmd.OutOrStdout())
				}
				return nil
			}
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
	command.Flags().BoolVar(&locks, "list-locks", false, "List S3 writer claims or Azure leases without modifying the archive")
	command.Flags().BoolVar(&list, "list-indexes", false, "Inspect active and backup indexes without writing")
	command.Flags().StringVar(&restore, "restore-index", "", "Validate all references and replace the live index (previous, fsck, rebuilt, recovery)")
	command.MarkFlagsMutuallyExclusive("restore-index", "list-indexes", "list-locks", "release-lock")
	rootCmd.AddCommand(command)
}
