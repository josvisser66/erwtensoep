package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/fs"
)

type pageInput struct {
	Offset int `json:"offset,omitempty" jsonschema:"Zero-based offset from the previous next_offset."`
	Limit  int `json:"limit,omitempty" jsonschema:"Page size, 1 to 200. Default 100."`
}

func (p *pageInput) validate() error {
	if p.Limit == 0 {
		p.Limit = 100
	}
	if p.Offset < 0 || p.Limit < 1 || p.Limit > 200 {
		return errors.New("offset must be nonnegative and limit must be between 1 and 200")
	}
	return nil
}

type archivePage[T any] struct {
	Entries    []T `json:"entries"`
	Total      int `json:"total"`
	NextOffset int `json:"next_offset,omitempty"`
}

func page[T any](items []T, p pageInput) archivePage[T] {
	start := min(p.Offset, len(items))
	end := min(start+p.Limit, len(items))
	out := archivePage[T]{Entries: items[start:end], Total: len(items)}
	if end < len(items) {
		out.NextOffset = end
	}
	return out
}

type listArchiveInput struct {
	archiveInput
	pageInput
	Snapshot  string `json:"snapshot,omitempty" jsonschema:"Named snapshot. Omit for live paths."`
	Directory string `json:"directory,omitempty" jsonschema:"Literal archive directory without slashes at either end. Omit for the root."`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"Return all files and symlinks below this directory, omitting inferred directory rows."`
}

type archiveItem struct {
	Path            string `json:"path"`
	Kind            string `json:"kind"`
	Versions        int    `json:"versions,omitempty"`
	LatestVersionID string `json:"latest_version_id,omitempty"`
	Size            string `json:"size_bytes,omitempty"`
	Modified        string `json:"modified,omitempty"`
	Target          string `json:"target,omitempty"`
}

func describeArchiveItem(name string, versions fs.Versions) archiveItem {
	id, latest := versions.Latest()
	stats := latest.GetFileStats()
	item := archiveItem{
		Path: name, Kind: "file", Versions: len(versions), LatestVersionID: id,
		Size: stats.Size, Modified: stats.MTime.Format(time.RFC3339Nano),
	}
	if link, ok := latest.(*fs.Symlink); ok {
		item.Kind, item.Target = "symlink", link.Target
	}
	return item
}

func (a *archiveTools) listArchive(ctx context.Context, in listArchiveInput) (archivePage[archiveItem], error) {
	var empty archivePage[archiveItem]
	if err := in.validate(); err != nil {
		return empty, err
	}
	prefix := ""
	if in.Directory != "" {
		if !archiveformat.ValidPath(in.Directory) {
			return empty, fmt.Errorf("invalid archive directory %q", in.Directory)
		}
		prefix = in.Directory + "/"
	}
	o, err := a.repository(ctx, in.Archive, true)
	if err != nil {
		return empty, err
	}
	o.Snapshot = in.Snapshot
	idx, err := fs.OpenIndex(&o)
	if err != nil {
		return empty, err
	}
	// Keep directory keys separate from exact file names in collision cases.
	items := make(map[string]archiveItem)
	err = idx.List(prefix, func(name string, versions fs.Versions) error {
		if child, _, nested := strings.Cut(name[len(prefix):], "/"); nested && !in.Recursive {
			dir := prefix + child
			items[dir+"/"] = archiveItem{Path: dir, Kind: "directory"}
			return nil
		}
		items[name] = describeArchiveItem(name, versions)
		return nil
	})
	if err != nil {
		return empty, err
	}
	if prefix != "" && len(items) == 0 {
		return empty, fmt.Errorf("archive directory %q does not exist", in.Directory)
	}
	keys := page(slices.Sorted(maps.Keys(items)), in.pageInput)
	out := archivePage[archiveItem]{Entries: []archiveItem{}, Total: keys.Total, NextOffset: keys.NextOffset}
	for _, k := range keys.Entries {
		out.Entries = append(out.Entries, items[k])
	}
	return out, nil
}

type textInput struct {
	archiveInput
	Snapshot string `json:"snapshot,omitempty"`
	Path     string `json:"path" jsonschema:"Exact archive-relative file path."`
}

type textResult struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

func (a *archiveTools) readText(ctx context.Context, in textInput) (textResult, error) {
	if !archiveformat.ValidPath(in.Path) {
		return textResult{}, errors.New("invalid archive file path")
	}
	o, err := a.repository(ctx, in.Archive, true)
	if err != nil {
		return textResult{}, err
	}
	o.Snapshot = in.Snapshot
	sb, err := fs.GetSuperblock(&o)
	if err != nil {
		return textResult{}, err
	}
	_, latest := sb.Entries[in.Path].Latest()
	file, ok := latest.(*fs.RegularFile)
	if !ok {
		return textResult{}, fmt.Errorf("%q is not an archived regular file", in.Path)
	}
	reader, err := sb.OpenCheckedFileAt(file, 0)
	if err != nil {
		return textResult{}, err
	}
	const limit = 8192
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err := errors.Join(err, reader.Close()); err != nil {
		return textResult{}, err
	}
	truncated := len(data) > limit
	if truncated {
		end := limit
		for end > limit-utf8.UTFMax && !utf8.RuneStart(data[end]) {
			end--
		}
		data = data[:end]
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return textResult{}, errors.New("file is not UTF-8 text")
	}
	return textResult{string(data), truncated}, nil
}

type snapshotsInput struct {
	archiveInput
	pageInput
}

type snapshotItem struct {
	Name       string `json:"name"`
	Generation int    `json:"generation"`
	Created    string `json:"created"`
}

func (a *archiveTools) listSnapshots(ctx context.Context, in snapshotsInput) (archivePage[snapshotItem], error) {
	var empty archivePage[snapshotItem]
	if err := in.validate(); err != nil {
		return empty, err
	}
	o, err := a.repository(ctx, in.Archive, true)
	if err != nil {
		return empty, err
	}
	idx, err := fs.OpenIndex(&o)
	if err != nil {
		return empty, err
	}
	items := []snapshotItem{}
	for _, s := range idx.Snapshots() {
		items = append(items, snapshotItem{s.Name, s.Generation, s.Created.Format(time.RFC3339Nano)})
	}
	return page(items, in.pageInput), nil
}

type diffInput struct {
	archiveInput
	pageInput
	Snapshot string `json:"snapshot" jsonschema:"Snapshot to use as the baseline."`
	Right    string `json:"right,omitempty" jsonschema:"Second snapshot. Omit to compare against the live tree."`
}

type diffItem struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

func (a *archiveTools) diffSnapshot(ctx context.Context, in diffInput) (archivePage[diffItem], error) {
	out := archivePage[diffItem]{Entries: []diffItem{}}
	if err := in.validate(); err != nil {
		return out, err
	}
	if in.Snapshot == "" {
		return out, errors.New("specify a baseline snapshot")
	}
	o, err := a.repository(ctx, in.Archive, true)
	if err != nil {
		return out, err
	}
	o.Snapshot = in.Snapshot
	left, right, err := fs.ComparisonViews(o, in.Right)
	if err != nil {
		return out, err
	}
	err = left.Diff(right, func(d fs.Difference) error {
		if out.Total >= in.Offset && len(out.Entries) < in.Limit {
			out.Entries = append(out.Entries, diffItem{d.Path, d.Kind})
		}
		out.Total++
		return nil
	})
	if out.Total-in.Offset > in.Limit {
		out.NextOffset = in.Offset + in.Limit
	}
	return out, err
}
