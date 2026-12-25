package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func (s *archiveShell) tombstone(args []string) error {
	f := pflag.NewFlagSet("tombstone", pflag.ContinueOnError)
	yes := f.BoolP("yes", "y", false, "Skip confirmation")
	dry := f.Bool("dry-run", false, "Count affected versions and snapshots without changing the archive")
	if err := s.parseFlags(f, args, "tombstone [add] [-y] [--dry-run] PATH... | tombstone list\nPermanently remove all versions of each path and its descendants from the live archive and ALL snapshots, then block future imports."); err != nil {
		return err
	}
	if s.sb.ReadOnly() {
		return storage.ErrReadOnly
	}
	operands := f.Args()
	// Respect an explicit -- before a path that looks like a subcommand.
	if len(operands) > 0 && f.ArgsLenAtDash() != 0 {
		switch operands[0] {
		case "add":
			operands = operands[1:]
		case "list", "ls", "remove", "rm", "delete", "export":
			return errors.New("use tombstone add PATH... or tombstone list in this shell")
		}
	}
	if len(operands) == 0 {
		return errors.New("missing path")
	}

	// Resolve the entire selection before confirming or changing anything.
	names := make([]string, 0, len(operands))
	for _, operand := range operands {
		name, err := s.resolveEntryPath(strings.TrimRight(operand, "/"))
		if err != nil {
			return err
		}
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)

	var report fs.TombstoneReport
	var err error
	if *dry {
		report, err = s.sb.PreviewTombstones(names)
	} else {
		if !*yes {
			if _, err := fmt.Fprint(s.out, tombstonePrompt(names)); err != nil {
				return err
			}
			if err := confirmTombstone(s.in); err != nil {
				return err
			}
		}
		generation := s.sb.Generation
		report, err = s.sb.ChangeTombstones(names, false)
		// A cleanup error can be reported after successful publication.
		if generation != s.sb.Generation {
			s.refreshAfterRemoval()
		}
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(s.out, tombstoneSummary(report, false, *dry))
	return err
}
