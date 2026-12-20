package main

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	for _, action := range []string{"gc", "prune"} {
		var yes bool
		var keep, history int
		var age time.Duration
		c := &cobra.Command{Use: action, Args: cobra.NoArgs, Short: "Collect unused immutable objects while retaining live, snapshot and backup references",
			RunE: func(cmd *cobra.Command, args []string) error {
				if age < 0 {
					return errors.New("--older-than cannot be negative")
				}
				sb, err := fs.GetSuperblock(&options)
				if err != nil {
					return err
				}
				if !options.DryRun && !yes {
					writePrompt(cmd, "Apply "+action+"? Unreferenced data will be permanently removed. [y/N]: ")
					answer, _ := bufio.NewReader(commandInput(cmd)).ReadString('\n')
					switch strings.ToLower(strings.TrimSpace(answer)) {
					case "yes", "y":
					default:
						return errors.New("canceled")
					}
				}
				var report fs.MaintenanceReport
				if action == "gc" {
					report, err = sb.Collect()
				} else {
					p := fs.Retention{KeepLast: keep, KeepSnapshots: history}
					if age > 0 {
						p.Before = time.Now().Add(-age)
					}
					report, err = sb.Prune(p)
				}
				if err != nil {
					return err
				}
				prefix := "Removed"
				if options.DryRun {
					prefix = "Dry run: would remove"
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s, %s and %s (%s).\n", prefix, mergeCount(report.Versions, "version"), mergeCount(report.Snapshots, "snapshot"), mergeCount(report.Objects, "object"), mergeBytes(uint64(report.Bytes)))
				return err
			}}
		c.Flags().BoolVar(&options.DryRun, "dry-run", false, "Plan without changing the repository")
		c.Flags().BoolVarP(&yes, "yes", "y", false, "Apply without prompting")
		if action == "prune" {
			c.Short = "Keep the newest versions per path or the newest snapshots"
			c.Flags().IntVar(&keep, "keep-last", -1, "Keep at least N versions per path (minimum 1)")
			c.Flags().IntVar(&history, "keep-snapshots", -1, "Keep at least N newest named snapshots (0 removes all)")
			c.Flags().DurationVar(&age, "older-than", 0, "Only remove versions or snapshots older than this duration, e.g. 720h")
		}
		rootCmd.AddCommand(c)
	}
}
