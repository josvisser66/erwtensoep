package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func init() {
	var shallow, verbose bool
	var leftPrefix, rightPrefix, rightBackend, rightEndpoint, rightRegion string
	command := &cobra.Command{
		Use:   "compare [LEFT] RIGHT",
		Short: "Compare two repositories in both directions",
		Long: "Compare every physical file in two directory, tar/gzip, or S3 archives.\n" +
			"Report files only on either side, different contents, types or link targets,\n" +
			"and duplicate or unsupported members. Includes blocks, blobs, entries,\n" +
			"superblocks, backups and unindexed files, without loading a superblock.\n" +
			"Ignore directories, timestamps, ownership and permissions. Never extract\n" +
			"or modify files. Keep both inputs idle throughout the comparison.\n" +
			"Use a directory path, file:///dir, tar:///file, or s3://bucket/prefix on either side.\n" +
			"Bare regular files are also accepted as tar inputs. Compare requires persistent storage.\n" +
			"Supply LEFT as the first argument or use --archive-dir / -a.\n" +
			"Global backend/S3 flags select LEFT; RIGHT defaults to auto detection\n" +
			"and inherits the global endpoint/region unless overridden.",
		Args: cobra.RangeArgs(1, 2),
		// Open both sources through read-only physical walkers, avoiding normal
		// repository initialization, creation prompts and superblock loading.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := applyConfig(cmd); err != nil {
				return err
			}
			if len(args) == 2 {
				if cmd.Flags().Changed("archive-dir") {
					return errors.New("specify LEFT either positionally or with --archive-dir, not both")
				}
				options.ArchiveDir = args[0]
			}
			if options.ArchiveDir == "" {
				return errors.New("left archive is required (supply LEFT or --archive-dir)")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			left := storage.ArchiveWalkOptions{Backend: options.StorageBackend, EndpointURL: options.EndpointURL, Region: options.Region, TarPrefix: options.TarPrefix}
			right := left
			right.Backend = rightBackend
			if cmd.Flags().Changed("left-tar-prefix") {
				left.TarPrefix = leftPrefix
			}
			if cmd.Flags().Changed("right-tar-prefix") {
				right.TarPrefix = rightPrefix
			}
			if cmd.Flags().Changed("right-endpoint-url") {
				right.EndpointURL = rightEndpoint
			}
			if cmd.Flags().Changed("right-region") {
				right.Region = rightRegion
			}
			compareOptions := fs.CompareOptions{Shallow: shallow, Left: left, Right: right,
				Issue: func(issue fs.CompareIssue) error {
					label := issue.Kind
					if issue.Side != "" {
						label = issue.Side + " " + label
					}
					_, err := fmt.Fprintf(cmd.OutOrStdout(), "[%s] %q: %s\n", label, issue.Path, issue.Detail)
					return err
				},
			}
			if verbose {
				var lastPhase string
				var lastUpdate time.Time
				compareOptions.Progress = func(side string, paths, bytes int64) {
					if side != lastPhase || time.Since(lastUpdate) >= 2*time.Second {
						size := strings.TrimSpace(strings.TrimSuffix(humanize.IBytes(uint64(bytes)), "B"))
						fmt.Fprintf(cmd.ErrOrStderr(), "Checking %s: %s paths, %s file bytes\n", side, humanize.Comma(paths), size)
						lastPhase, lastUpdate = side, time.Now()
					}
				}
			}
			report, err := fs.CompareArchives(options.ArchiveDir, args[len(args)-1], compareOptions)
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
				options.ArchiveDir, args[len(args)-1], prefixes, mode,
				humanize.Comma(report.LeftFiles), humanize.Comma(report.RightFiles), humanize.Comma(report.Matched),
				humanize.Comma(report.LeftOnly), humanize.Comma(report.RightOnly), humanize.Comma(report.Different), humanize.Comma(report.InvalidMembers)); err != nil {
				return err
			}
			if !report.Equal() {
				return errors.New("archives differ")
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Archives match under the selected comparison.")
			return err
		},
	}
	command.Flags().BoolVar(&shallow, "shallow", false, "Compare names, types, sizes and link targets without hashing file contents")
	command.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show progress on stderr")
	command.Flags().StringVar(&leftPrefix, "left-tar-prefix", "", "Override --tar-prefix for LEFT (use . for none)")
	command.Flags().StringVar(&rightPrefix, "right-tar-prefix", "", "Override --tar-prefix for RIGHT (use . for none)")
	command.Flags().StringVar(&rightBackend, "right-backend", "auto", "RIGHT storage backend (auto, local, tar, s3)")
	command.Flags().StringVar(&rightEndpoint, "right-endpoint-url", "", "RIGHT S3 endpoint (default: --endpoint-url)")
	command.Flags().StringVar(&rightRegion, "right-region", "", "RIGHT S3 signing region (default: --region)")
	rootCmd.AddCommand(command)
}
