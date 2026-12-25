package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/media"
)

const fileJSONHelp = "Print one JSON object instead of text"

func init() {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "file PATH",
		Short: "Inspect media metadata in the first block of an archived file",
		Long: "Inspect the first block of the latest version of one archive-relative path\n" +
			"in the live archive or selected snapshot. The version must be a regular file.\n" +
			"JPEG and Nikon NEF photos, MP3 audio and MP4 movies may have additional\n" +
			"metadata beyond this block. No file is extracted.",
		Example: "  erwtensoep -a @work file photos/DSC_0001.NEF\n" +
			"  erwtensoep -a @work file --json videos/trip.mp4",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := options
			opts.ReadOnly = true
			index, err := fs.OpenIndex(&opts)
			if err != nil {
				return err
			}
			return inspectFile(cmd.OutOrStdout(), index, args[0], asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, fileJSONHelp)
	rootCmd.AddCommand(cmd)
}

func (s *archiveShell) file(args []string) error {
	f := pflag.NewFlagSet("file", pflag.ContinueOnError)
	asJSON := f.Bool("json", false, fileJSONHelp)
	const usage = "file [--json] PATH"
	if err := s.parseFlags(f, args, usage); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("usage: %s", usage)
	}
	n, err := s.resolve(f.Arg(0), false)
	if err != nil {
		return err
	}
	if n.isDir() {
		return fmt.Errorf("%q: is a directory", f.Arg(0))
	}
	return inspectFile(s.out, s.sb, n.entry.GetPath(), *asJSON)
}

func inspectFile(out io.Writer, index fs.Index, name string, asJSON bool) error {
	if !archiveformat.ValidPath(name) {
		return fmt.Errorf("invalid archive path %q", name)
	}
	versions, err := index.Lookup(name)
	if err != nil {
		return err
	}
	_, entry := versions.Latest()
	if entry == nil {
		return fmt.Errorf("%q: %w", name, os.ErrNotExist)
	}
	file, ok := entry.(*fs.RegularFile)
	if !ok {
		return fmt.Errorf("%q: not a regular file", name)
	}
	info, err := readFileMetadata(index, file)
	if err != nil {
		return fmt.Errorf("%q: %w", name, err)
	}
	if asJSON {
		return json.NewEncoder(out).Encode(info)
	}
	return writeFileInfo(out, info)
}

func readFileMetadata(index fs.Index, file *fs.RegularFile) (media.Info, error) {
	data, err := index.ReadFirstBlock(file)
	if err != nil {
		return media.Info{}, err
	}
	return media.Inspect(file.Path, file.SizeBytes(), data), nil
}

func writeFileInfo(out io.Writer, info media.Info) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\nFormat: %s (%s)\nSize: %d bytes\n", printableField(info.Path), info.Format, info.MIMEType, info.Size)
	appendFileMetadata(&b, info)
	_, err := io.WriteString(out, b.String())
	return err
}

func appendFileMetadata(b *strings.Builder, info media.Info) {
	if info.Partial {
		fmt.Fprintf(b, "Inspected: first %d bytes only (metadata may be incomplete)\n", info.BytesRead)
	}
	if len(info.Metadata) == 0 {
		b.WriteString("No supported metadata found in the first block.\n")
	}
	for _, key := range slices.Sorted(maps.Keys(info.Metadata)) {
		label := strings.ReplaceAll(key, "_", " ")
		switch {
		case key == "iso":
			label = "ISO"
		case strings.HasPrefix(label, "gps "):
			label = "GPS" + label[3:]
		default:
			label = strings.ToUpper(label[:1]) + label[1:]
		}
		fmt.Fprintf(b, "%s: %s\n", label, printableField(fmt.Sprint(info.Metadata[key])))
	}
}

// Embedded text and archive paths can contain terminal control sequences.
func printableField(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}
