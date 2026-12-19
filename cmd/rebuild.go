package main

import (
	"errors"

	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	rootCmd.AddCommand(rebuildCmd)
}

var rebuildCmd = &cobra.Command{
	Use:   "rebuild",
	Short: "Build a separate index from validated archive metadata",
	Long: "Check stored entry and blob records, their references and block size headers.\n" +
		"Write a gzip-compressed rebuilt_superblock.json without replacing the active index.\n" +
		"Use fsck -n to verify block contents.",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return errors.New("No arguments are expected")
		}

		// Rebuilds metadata from blobs and entries on disk.
		return fs.RebuildSuperblock(&options)
	},
}
