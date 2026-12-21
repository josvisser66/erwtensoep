package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	group := &cobra.Command{
		Use:   "tombstone",
		Short: "Permanently remove paths from all views and exclude them from future merges",
		Long: "Tombstones match literal archive-relative paths and their descendants.\n" +
			"Adding one deletes all versions from the live archive and every named snapshot.\n" +
			"Removing a marker allows future imports but cannot undo the deletion.",
		Example: "  erwtensoep -a @work tombstone add --dry-run projects/cache\n" +
			"  erwtensoep -a @work tombstone add projects/cache\n" +
			"  erwtensoep -a @work tombstone list\n" +
			"  erwtensoep -a @work tombstone export /path/to/source\n" +
			"  erwtensoep -a @work tombstone remove projects/cache",
	}
	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "List literal paths blocked by tombstones", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sb, err := fs.OpenTombstones(&options)
			if err != nil {
				return err
			}
			return printTombstones(cmd.OutOrStdout(), sb.Tombstones())
		},
	}
	export := &cobra.Command{
		Use: "export [DIRECTORY]", Short: "Add missing tombstone rules to DIRECTORY/.erwtensoep (default current directory)",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) != 0 {
				dir = args[0]
			}
			sb, err := fs.OpenTombstones(&options)
			if err != nil {
				return err
			}
			n, err := sb.ExportTombstones(dir)
			if err != nil {
				return err
			}
			action := "Added"
			if options.DryRun {
				action = "Dry run: would add"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s to %s.\n", action, mergeCount(n, "rule"), filepath.Join(dir, ".erwtensoep"))
			return err
		},
	}
	export.Flags().BoolVar(&options.DryRun, "dry-run", false, "Preview without changing .erwtensoep")
	group.AddCommand(tombstoneChange(false), tombstoneChange(true), list, export)
	rootCmd.AddCommand(group)
}

func printTombstones(out io.Writer, names []string) error {
	for _, name := range names {
		if strings.IndexFunc(name, unicode.IsControl) >= 0 {
			name = strconv.Quote(name)
		}
		if _, err := fmt.Fprintln(out, name); err != nil {
			return err
		}
	}
	return nil
}

func tombstonePrompt(names []string) string {
	return fmt.Sprintf("Permanently delete all versions at and below %q from the live archive and ALL snapshots, and block future imports? [y/N]: ", names)
}

func confirmTombstone(in *bufio.Reader) error {
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return errors.New("tombstone creation canceled")
	}
}

func tombstoneSummary(report fs.TombstoneReport, remove, dryRun bool) string {
	action, verb := "Added", "deleted"
	if remove {
		action = "Removed"
	}
	if dryRun {
		action, verb = "Dry run: would add", "would delete"
		if remove {
			action = "Dry run: would remove"
		}
	}
	summary := action + " " + mergeCount(report.Markers, "tombstone")
	if !remove {
		summary += fmt.Sprintf(", %s %s (%s affected)", verb, mergeCount(report.Versions, "version"), mergeCount(report.Snapshots, "snapshot"))
	}
	return summary + "."
}

func tombstoneChange(remove bool) *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use: "add PATH...", Short: "Irreversibly delete every version at and below each literal path, including in all snapshots",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sb, err := fs.GetSuperblock(&options)
			if err != nil {
				return err
			}
			if !remove && !options.DryRun && !yes {
				writePrompt(cmd, tombstonePrompt(args))
				if err := confirmTombstone(bufio.NewReader(commandInput(cmd))); err != nil {
					return err
				}
			}
			report, err := sb.ChangeTombstones(args, remove)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), tombstoneSummary(report, remove, options.DryRun))
			return err
		},
	}
	c.Flags().BoolVar(&options.DryRun, "dry-run", false, "Preview without changing the repository")
	if remove {
		c.Use, c.Aliases = "remove PATH...", []string{"rm", "delete"}
		c.Short = "Remove exact markers to allow future imports (deleted versions stay deleted)"
	} else {
		c.Flags().BoolVarP(&yes, "yes", "y", false, "Delete all matching versions without confirmation")
	}
	return c
}
