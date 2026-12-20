package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	var yes bool
	snap := &cobra.Command{Use: "snapshot", Short: "Manage named read-only views of a version 1 repository",
		Long: "Capture all current paths and saved versions. A snapshot shares existing\nblocks and protects them when the live archive changes. Use --snapshot NAME\nwith ls, restore, verify, stats, cli or mc to read a saved view."}
	snap.Example = "  erwtensoep -a @backup snapshot create friday\n" +
		"  erwtensoep -a @backup snapshot list\n" +
		"  erwtensoep -a @backup --snapshot friday restore --latest -o /tmp/restore '*'\n" +
		"  erwtensoep -a @backup snapshot delete friday"
	create := &cobra.Command{Use: "create NAME", Short: "Save the current generation without copying file data", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sb, err := fs.GetSuperblock(&options)
			if err != nil {
				return err
			}
			if err := sb.CreateSnapshot(args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created snapshot %q.\n", args[0])
			return err
		}}
	list := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List snapshot names, saved generations and creation times", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			index, err := fs.OpenIndex(&options)
			if err != nil {
				return err
			}
			items := index.Snapshots()
			if len(items) == 0 {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "No snapshots.")
				return err
			}
			for _, item := range items {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\tgeneration %d\t%s\n", item.Name, item.Generation, item.Created.Format(time.RFC3339)); err != nil {
					return err
				}
			}
			return nil
		}}
	del := &cobra.Command{Use: "delete NAME", Aliases: []string{"rm"}, Short: "Delete a snapshot and release objects used only by it", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sb, err := fs.GetSuperblock(&options)
			if err != nil {
				return err
			}
			if !yes {
				writePrompt(cmd, fmt.Sprintf("Delete snapshot %q and any data only it retains? [y/N]: ", args[0]))
				line, err := bufio.NewReader(commandInput(cmd)).ReadString('\n')
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				switch strings.ToLower(strings.TrimSpace(line)) {
				case "y", "yes":
				default:
					return errors.New("snapshot deletion canceled")
				}
			}
			if err := sb.DeleteSnapshot(args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted snapshot %q.\n", args[0])
			return err
		}}
	del.Flags().BoolVarP(&yes, "yes", "y", false, "Delete without asking for confirmation")
	snap.AddCommand(create, list, del)
	rootCmd.AddCommand(snap)
}
