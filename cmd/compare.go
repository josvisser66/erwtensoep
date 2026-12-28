package main

import (
	"errors"
	"fmt"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() {
	var shallow, verbose bool
	var leftArchive, rightArchive string
	var leftPrefix, rightPrefix, rightBackend, rightEndpoint, rightRegion string
	command := &cobra.Command{
		Use:   "compare [LEFT] RIGHT",
		Short: "Compare two repositories in both directions",
		Long: "Compare every physical file in two directory, tar/gzip, ZIP, S3 or Azure archives.\n" +
			"Report files only on either side, different contents, types or link targets,\n" +
			"and duplicate or unsupported members. Includes blocks, blobs, entries,\n" +
			"superblocks, backups and unindexed files, without loading a superblock.\n" +
			"Encrypted inputs are compared as stored, without a repository password.\n" +
			"Ignore directories, timestamps, ownership and permissions. Never extract\n" +
			"or modify input files. Keep both inputs idle throughout the comparison.\n" +
			"Large comparisons use temporary disk space for sorted file metadata.\n" +
			"Use @name, a directory path, file:///dir, tar:///file, zip:///file, tgz:///file, s3://bucket/prefix or azure://account/container/prefix on either side.\n" +
			"Bare regular files are also accepted as tar inputs. Compare requires persistent storage.\n" +
			"Supply LEFT as the first argument or use --archive-dir / -a.\n" +
			"Global backend selection applies to LEFT. RIGHT defaults to auto detection.\n" +
			"Each S3 input uses its own server, region and credentials from s3-buckets\n" +
			"in ~/.erwtensoep.json. Explicit --endpoint-url and --region override both\n" +
			"inputs unless you supply the corresponding --right-* flag.",
		Args: cobra.RangeArgs(1, 2),
		// Open both sources through read-only physical walkers, avoiding normal
		// repository initialization, creation prompts and superblock loading.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if options.Snapshot != "" {
				return errors.New("compare operates on physical repositories and cannot select a snapshot")
			}
			aliases, err := applyConfig(cmd)
			if err != nil {
				return err
			}
			leftLocation := options.ArchiveDir
			if len(args) == 2 {
				if cmd.Flags().Changed("archive-dir") {
					return errors.New("specify LEFT either positionally or with --archive-dir, not both")
				}
				leftLocation = args[0]
			}
			if leftLocation == "" {
				return errors.New("left archive is required (supply LEFT or --archive-dir)")
			}
			left, err := aliases.resolve(leftLocation)
			if err != nil {
				return fmt.Errorf("left archive: %w", err)
			}
			right, err := aliases.resolve(args[len(args)-1])
			if err != nil {
				return fmt.Errorf("right archive: %w", err)
			}
			leftArchive, rightArchive = left.URL, right.URL
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			left := storage.ArchiveWalkOptions{
				Backend: options.StorageBackend, TarPrefix: options.TarPrefix, S3: options.S3, Azure: options.Azure,
			}
			right := left
			right.Backend = rightBackend
			if cmd.Flags().Changed("left-tar-prefix") {
				left.TarPrefix = leftPrefix
			}
			if cmd.Flags().Changed("right-tar-prefix") {
				right.TarPrefix = rightPrefix
			}
			if cmd.Flags().Changed("right-endpoint-url") {
				right.S3.EndpointURL = rightEndpoint
				right.S3.OverrideEndpoint = true
			}
			if cmd.Flags().Changed("right-region") {
				right.S3.Region = rightRegion
				right.S3.OverrideRegion = true
			}
			compareOptions := fs.CompareOptions{Context: options.Context, Events: options.Progress, Shallow: shallow, Left: left, Right: right,
				Issue: func(issue fs.CompareIssue) error {
					label := issue.Kind
					if issue.Side != "" {
						label = issue.Side + " " + label
					}
					_, err := fmt.Fprintf(cmd.OutOrStdout(), "[%s] %q: %s\n", label, issue.Path, issue.Detail)
					return err
				},
			}
			report, err := fs.CompareArchives(leftArchive, rightArchive, compareOptions)
			if err != nil {
				return fmt.Errorf("compare incomplete: %w", err)
			}
			mode := "SHA-256 contents, types and link targets"
			if shallow {
				mode = "shallow: names, types, sizes and link targets; file contents not checked"
			}
			prefixes := ""
			if report.LeftPrefix != "" {
				prefixes += fmt.Sprintf("Left tar prefix: %q.\n", report.LeftPrefix)
			}
			if report.RightPrefix != "" {
				prefixes += fmt.Sprintf("Right tar prefix: %q.\n", report.RightPrefix)
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Left: %q; right: %q.\n%sComparison: %s.\n"+
				"Left: %s files; right: %s files; matched: %s.\n"+
				"Left only: %s; right only: %s; different: %s; invalid members: %s.\n",
				leftArchive, rightArchive, prefixes, mode,
				humanize.Comma(report.LeftFiles), humanize.Comma(report.RightFiles), humanize.Comma(report.Matched),
				humanize.Comma(report.LeftOnly), humanize.Comma(report.RightOnly), humanize.Comma(report.Different), humanize.Comma(report.InvalidMembers)); err != nil {
				return err
			}
			if !report.Equal() {
				return errArchivesDiffer
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Archives match under the selected comparison.")
			return err
		},
	}
	command.Flags().BoolVar(&shallow, "shallow", false, "Compare names, types, sizes and link targets without hashing file contents")
	command.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show progress on stderr")
	command.Flags().StringVar(&leftPrefix, "left-tar-prefix", "", "Override --tar-prefix for LEFT (use . for none)")
	command.Flags().StringVar(&rightPrefix, "right-tar-prefix", "", "Override --tar-prefix for RIGHT (use . for none)")
	command.Flags().StringVar(&rightBackend, "right-backend", "auto", "RIGHT storage backend (auto, local, tar, zip, tgz, s3, azure)")
	command.Flags().StringVar(&rightEndpoint, "right-endpoint-url", "", "Override the S3 server URL for RIGHT only")
	command.Flags().StringVar(&rightRegion, "right-region", "", "Override the S3 signing region for RIGHT only")
	rootCmd.AddCommand(command)
}
