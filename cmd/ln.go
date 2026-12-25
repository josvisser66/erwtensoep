package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/fs"
)

const lnUsage = "ln [-v ID|N] (SOURCE DESTINATION | --batch FILE)"

type linkRequest struct {
	Source      string `json:"source" jsonschema:"Literal archive-relative path of an existing file."`
	Destination string `json:"destination" jsonschema:"New archive-relative path including the filename."`
	Version     string `json:"version,omitempty" jsonschema:"Full live version ID or newest-first number as a string (1 = latest). Defaults to latest."`
}

func init() {
	cmd := &cobra.Command{
		Use:   lnUsage,
		Short: "Give saved file versions additional paths without copying their data",
		Long: "Link regular-file versions in the live archive. Use literal archive-relative\n" +
			"paths and include each new file name. Missing parent directories are inferred.\n" +
			"Existing paths are never replaced. The paths have independent histories.\n" +
			"Use history SOURCE to find a live version ID. Omit --version for the latest.\n\n" +
			"With --batch, supply a local JSON array of [source, destination] pairs or\n" +
			"objects with source, destination and optionally version (a string overriding\n" +
			"--version). All links are created in one transaction or none are created.",
		Example: "  erwtensoep -a @work ln notes.txt saved/notes.txt\n" +
			"  erwtensoep -a @work ln --version 2 notes.txt saved/previous.txt\n" +
			"  erwtensoep -a @work ln --batch links.json",
	}
	flags := newLinkFlags(cmd.Flags())
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		links, err := flags.requests(args, nil)
		if err != nil {
			return err
		}
		sb, err := fs.GetSuperblock(&options)
		if err != nil {
			return err
		}
		return linkArchiveVersions(sb, links, flags.version)
	}
	rootCmd.AddCommand(cmd)
}

type linkFlags struct {
	version string
	batch   []string
}

func newLinkFlags(f *pflag.FlagSet) *linkFlags {
	var flags linkFlags
	f.StringVarP(&flags.version, "version", "v", "latest", "Default full live version ID or number (1 = latest, 2 = previous)")
	f.StringArrayVar(&flags.batch, "batch", nil, "Create all links from a local JSON `file` in one transaction")
	return &flags
}

func (f *linkFlags) requests(args []string, shell *archiveShell) ([]linkRequest, error) {
	if len(f.batch) != 0 {
		if len(f.batch) != 1 || f.batch[0] == "" {
			return nil, errors.New("--batch requires exactly one file")
		}
		if len(args) != 0 {
			return nil, errors.New("--batch cannot be combined with source and destination arguments")
		}
		file, err := os.Open(f.batch[0])
		if err != nil {
			return nil, err
		}
		defer file.Close()
		links, err := decodeLinkBatch(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.Name(), err)
		}
		return links, nil
	}
	if len(args) != 2 {
		return nil, fmt.Errorf("usage: %s", lnUsage)
	}
	link := linkRequest{Source: args[0], Destination: args[1]}
	if shell != nil {
		source, err := shell.resolve(link.Source, false)
		if err != nil {
			return nil, err
		}
		if source.isDir() {
			return nil, fmt.Errorf("%s: is a directory", link.Source)
		}
		link.Source = source.entry.GetPath()
		link.Destination, err = shell.resolveEntryPath(link.Destination)
		if err != nil {
			return nil, err
		}
	}
	return []linkRequest{link}, nil
}

func decodeLinkBatch(r io.Reader) ([]linkRequest, error) {
	dec := json.NewDecoder(r)
	if start, err := dec.Token(); err != nil || start != json.Delim('[') {
		return nil, errors.New("expected a JSON array of links")
	}
	var links []linkRequest
	for dec.More() {
		link, err := decodeBatchLink(dec)
		if err != nil {
			return nil, fmt.Errorf("link %d: %w", len(links)+1, err)
		}
		links = append(links, link)
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("incomplete link array: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the link array")
	}
	if len(links) == 0 {
		return nil, errors.New("expected a nonempty JSON array of links")
	}
	return links, nil
}

// Decode fields individually so duplicate keys and explicit nulls cannot
// silently replace a reviewed path or fall back to the latest version.
func decodeBatchLink(dec *json.Decoder) (linkRequest, error) {
	var link linkRequest
	start, err := dec.Token()
	if err != nil {
		return link, err
	}
	switch start {
	case json.Delim('['):
		if err := dec.Decode(&link.Source); err != nil {
			return link, err
		}
		if err := dec.Decode(&link.Destination); err != nil {
			return link, err
		}
		if dec.More() {
			return link, errors.New("expected exactly two paths in a pair")
		}
	case json.Delim('{'):
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return link, err
			}
			var field *string
			switch key {
			case "source":
				field = &link.Source
			case "destination":
				field = &link.Destination
			case "version":
				field = &link.Version
			default:
				return link, fmt.Errorf("unknown field %q", key)
			}
			if *field != "" {
				return link, fmt.Errorf("duplicate field %q", key)
			}
			if err := dec.Decode(field); err != nil || *field == "" {
				return link, fmt.Errorf("%s must be a nonempty string", key)
			}
		}
	default:
		return link, errors.New("expected an object or a pair of paths")
	}
	if _, err := dec.Token(); err != nil {
		return link, err
	}
	if link.Source == "" || link.Destination == "" {
		return link, errors.New("source and destination are required")
	}
	return link, nil
}

func linkArchiveVersions(sb *fs.Superblock, requests []linkRequest, defaultVersion string) error {
	links := make([]fs.FileLink, len(requests))
	for i, request := range requests {
		selector := request.Version
		if selector == "" {
			selector = defaultVersion
		}
		id, err := linkVersionID(sb, request.Source, selector)
		if err != nil {
			return fmt.Errorf("link %d: %w", i+1, err)
		}
		links[i] = fs.FileLink{Source: request.Source, Destination: request.Destination, VersionID: id}
	}
	return sb.LinkVersions(links)
}

func linkVersionID(sb *fs.Superblock, source, selector string) (string, error) {
	switch {
	case selector == "latest":
		return "", nil
	case archiveformat.ValidID(selector):
		// A full ID can consist entirely of decimal digits.
		return selector, nil
	}
	n, err := strconv.ParseUint(selector, 10, 64)
	if err != nil || n == 0 {
		return "", fmt.Errorf("invalid version %q: use latest, a full version ID or a positive number", selector)
	}
	rows, err := sortedArchiveVersions(sb.Entries[source])
	if err != nil {
		return "", err
	}
	if n > uint64(len(rows)) {
		return "", fmt.Errorf("%q: version %d out of range (%d live versions)", source, n, len(rows))
	}
	return rows[n-1].id, nil
}

func (s *archiveShell) ln(args []string) error {
	f := pflag.NewFlagSet("ln", pflag.ContinueOnError)
	flags := newLinkFlags(f)
	if err := s.parseFlags(f, args, lnUsage); err != nil {
		return err
	}
	links, err := flags.requests(f.Args(), s)
	if err != nil {
		return err
	}
	generation := s.sb.Generation
	err = linkArchiveVersions(s.sb, links, flags.version)
	if s.sb.Generation != generation {
		s.nodes = archiveTree(s.sb)
	}
	return err
}
