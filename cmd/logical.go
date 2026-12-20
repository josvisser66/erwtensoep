package main

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

func readView(opts fs.Options) (*fs.Superblock, error) {
	opts.ReadOnly = true
	r, err := fs.OpenRepository(opts, fs.OpenExisting)
	if err != nil {
		return nil, err
	}
	return r.View()
}
func init() {
	history := &cobra.Command{Use: "history PATH", Short: "Show saved versions of an exact path and the snapshots retaining them", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		records, err := fs.History(options, args[0])
		if err != nil {
			return err
		}
		if len(records) == 0 {
			return fmt.Errorf("%q: %w", args[0], os.ErrNotExist)
		}
		for _, r := range records {
			label := "snapshot only"
			if r.Latest {
				label = "current"
			} else if r.Live {
				label = "saved"
			}
			s := r.Entry.GetFileStats()
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s  %s  %s  %s  %s  snapshots=%q\n", r.ID, s.MTime.Format(time.RFC3339Nano), s.Mode, mergeBytes(uint64(s.SizeBytes())), label, r.Snapshots); err != nil {
				return err
			}
		}
		return nil
	}}
	var right storage.RepositoryLocation
	var snapshot string
	diff := &cobra.Command{Use: "diff [RIGHT]", Short: "Compare logical trees, including content and metadata (differences exit 3)", Args: cobra.MaximumNArgs(1),
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return repositorySource(&right)(cmd, args)
			}
			if snapshot == "" && !cmd.Flags().Changed("snapshot") && options.Snapshot == "" {
				return errors.New("specify a second repository or snapshot")
			}
			aliases, err := applyConfig(cmd)
			if err != nil {
				return err
			}
			return configureSelectedRepository(cmd, aliases)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var left, other *fs.Superblock
			var err error
			if len(args) == 0 {
				left, other, err = fs.ComparisonViews(options, snapshot)
			} else {
				left, err = readView(options)
				if err != nil {
					return err
				}
				opts, openErr := sourceOptions(cmd, right)
				if openErr != nil {
					return openErr
				}
				opts.Snapshot = snapshot
				other, err = readView(opts)
			}
			if err != nil {
				return err
			}
			different := false
			err = left.Diff(other, func(d fs.Difference) error {
				different = true
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%q\n", d.Kind, d.Path)
				return err
			})
			if err != nil {
				return err
			}
			if different {
				return errArchivesDiffer
			}
			return nil
		}}
	diff.Flags().StringVar(&snapshot, "right-snapshot", "", "Use this snapshot of RIGHT (defaults to its live tree)")
	diff.Flags().StringVar(&sourcePasswordFile, "source-password-file", "", "Password file for RIGHT (defaults to --password-file)")
	var output string
	var compress bool
	export := &cobra.Command{Use: "export [PATTERN...]", Short: "Export the latest selected files to a new tar or tar.gz file", RunE: func(cmd *cobra.Command, args []string) error {
		if output == "" {
			return errors.New("specify --output FILE or - for stdout")
		}
		sb, err := readView(options)
		if err != nil {
			return err
		}
		write := func(w io.Writer) error {
			if compress || strings.HasSuffix(output, ".tgz") || strings.HasSuffix(output, ".tar.gz") {
				gz := gzip.NewWriter(w)
				return errors.Join(sb.Export(gz, args), gz.Close())
			}
			return sb.Export(w, args)
		}
		if output == "-" {
			return write(cmd.OutOrStdout())
		}
		if err := sb.CheckOutput(output); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(output), ".erwtensoep-export-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if err := errors.Join(write(f), f.Sync(), f.Close()); err != nil {
			return err
		}
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		// Link in the same directory for atomic publication without clobbering.
		return os.Link(f.Name(), output)
	}}
	export.Flags().StringVarP(&output, "output", "o", "", "New output file (.tar.gz or .tgz enables compression), or -")
	export.Flags().BoolVar(&compress, "gzip", false, "Compress the tar stream with gzip")
	rootCmd.AddCommand(history, diff, export)
}
