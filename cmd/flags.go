package main

import (
	"fmt"
	"math"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

var (
	options       fs.Options
	long          bool
	outputDir     string
	shallowVerify bool
)

func addArchiveDirFlag(cmd *cobra.Command) string {
	flagName := "archive-dir"
	// --archive-dir and the archive-dir configuration key accept the same locations.
	cmd.PersistentFlags().StringVarP(&options.ArchiveDir, flagName, "a", "", "Repository @name, directory, existing tar filename, or URL (file:///dir, tar:///file, zip:///file, tgz:///file, s3://bucket/prefix, azure://account/container/prefix, memory://)")
	return flagName
}

func addWorkersFlag(cmd *cobra.Command) {
	cmd.Flags().IntVar(&options.Workers, "workers", 1, fmt.Sprintf("Maximum concurrent block operations (1-%d)", fs.MaxWorkers))
}

func addMinSizeFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().Int64Var(&options.MinSize, "min-size", 0, "Minimum size of file to handle")
}

func addMaxSizeFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().Int64Var(&options.MaxSize, "max-size", math.MaxInt64, "Maximum size of file to handle")
}

func addDryRunFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().BoolVar(&options.DryRun, "dry-run", false, "Do not write to the archive")
}

func addSuperblockWriteThresholdFlag(cmd *cobra.Command) {
	// Threshold controls how frequently the superblock is flushed while merging.
	cmd.PersistentFlags().Int64Var(&options.SuperblockWriteThreshold, "sb-write-threshold", humanize.GByte, "Write the Superblock after this many bytes have been written to the archive")
}

func addLongFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().BoolVarP(&long, "long", "l", false, "Lists long information, much like ls")
}

func addBackendFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(&options.StorageBackend, "storage-backend", "auto", "Storage backend (auto, local, tar, zip, tgz, s3, azure, memory). URLs select storage automatically. Packed repositories are read-only.")
	cmd.PersistentFlags().BoolVar(&options.ReadOnly, "read-only", false, "Deny all repository writes, including repairs and interactive edits")
	cmd.PersistentFlags().StringVar(&options.TarPrefix, "tar-prefix", "", "Repository prefix inside tar or ZIP (autodetect, use . for none)")
	cmd.PersistentFlags().StringVar(&options.S3.EndpointURL, "endpoint-url", "", "Override the S3 server URL from s3-buckets or endpoint_url (also --endpoint_url)")
	cmd.PersistentFlags().StringVar(&options.S3.Region, "region", "", "Override the configured S3 signing region (fallback AWS_REGION, AWS_DEFAULT_REGION, then us-east-1)")
}

func addOutputDirFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVarP(&outputDir, "output-dir", "o", "", "Output directory for restore")
}

func addVerifyFlags(cmd *cobra.Command) {
	cmd.PersistentFlags().BoolVar(&shallowVerify, "shallow", false, "Shallow verification (skip blob decompression)")
}
