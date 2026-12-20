package main

import (
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	addWorkersFlag(verifyCmd)
	rootCmd.AddCommand(verifyCmd)
	addVerifyFlags(verifyCmd)
}

var verifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Verify archive integrity",
	Long: "Check indexed objects and their gzip integrity. Version 1 also checks\n" +
		"SHA-256 object IDs. Use --shallow for presence checks or fsck for repairs.",
	RunE: func(cmd *cobra.Command, args []string) error {
		sb, err := fs.GetSuperblock(&options)
		if err != nil {
			return err
		}
		return sb.Verify(shallowVerify)
	},
}
