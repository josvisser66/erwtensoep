package main

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	cmd := &cobra.Command{
		Use:   "ln SOURCE DESTINATION",
		Short: "Give a saved file version another path without copying its data",
		Long: "Link one regular-file version in the live archive. Use literal archive-relative\n" +
			"paths and include the new file name. Missing parent directories are inferred.\n" +
			"Existing paths are never replaced. The two paths have independent histories.\n" +
			"Use history SOURCE to find a live version ID. Omit --version for the latest.",
		Example: "  erwtensoep -a @work ln notes.txt saved/notes.txt\n" +
			"  erwtensoep -a @work ln --version 2 notes.txt saved/previous.txt",
		Args: cobra.ExactArgs(2),
	}
	version := linkVersionFlag(cmd.Flags())
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		sb, err := fs.GetSuperblock(&options)
		if err != nil {
			return err
		}
		return linkArchiveVersion(sb, args[0], args[1], *version)
	}
	rootCmd.AddCommand(cmd)
}

func linkVersionFlag(flags *pflag.FlagSet) *string {
	return flags.StringP("version", "v", "latest", "Select a full live version ID or a number (1 = latest, 2 = previous)")
}

func linkArchiveVersion(sb *fs.Superblock, source, dest, selector string) error {
	switch {
	case selector == "latest":
		return sb.LinkVersion(source, dest, "")
	case archiveformat.ValidID(selector):
		// A full ID can consist entirely of decimal digits.
		return sb.LinkVersion(source, dest, selector)
	}
	n, err := strconv.ParseUint(selector, 10, 64)
	if err != nil || n == 0 {
		return fmt.Errorf("invalid version %q: use latest, a full version ID or a positive number", selector)
	}
	rows, err := sortedArchiveVersions(sb.Entries[source])
	if err != nil {
		return err
	}
	if n > uint64(len(rows)) {
		return fmt.Errorf("%q: version %d out of range (%d live versions)", source, n, len(rows))
	}
	return sb.LinkVersion(source, dest, rows[n-1].id)
}

func (s *archiveShell) ln(args []string) error {
	const usage = "ln [-v ID|N] SOURCE DESTINATION"
	f := pflag.NewFlagSet("ln", pflag.ContinueOnError)
	version := linkVersionFlag(f)
	if err := s.parseFlags(f, args, usage); err != nil {
		return err
	}
	if f.NArg() != 2 {
		return fmt.Errorf("usage: %s", usage)
	}
	source, err := s.resolve(f.Arg(0), false)
	if err != nil {
		return err
	}
	if source.isDir() {
		return fmt.Errorf("%s: is a directory", f.Arg(0))
	}
	dest, err := s.resolveEntryPath(f.Arg(1))
	if err != nil {
		return err
	}
	generation := s.sb.Generation
	err = linkArchiveVersion(s.sb, source.entry.GetPath(), dest, *version)
	if s.sb.Generation != generation {
		s.nodes = archiveTree(s.sb)
	}
	return err
}
