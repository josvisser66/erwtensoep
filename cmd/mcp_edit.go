package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/fs"
)

type linkFileInput struct {
	archiveInput
	linkRequest
}

func (a *archiveTools) linkFile(ctx context.Context, in linkFileInput) (archiveItem, error) {
	sb, err := a.writable(ctx, in.Archive)
	if err != nil {
		return archiveItem{}, err
	}
	if err := linkArchiveVersions(sb, []linkRequest{in.linkRequest}, "latest"); err != nil {
		return archiveItem{}, err
	}
	return describeArchiveItem(in.Destination, sb.Entries[in.Destination]), nil
}

type linkFilesInput struct {
	archiveInput
	Links []linkRequest `json:"links" jsonschema:"Nonempty array of links. Each destination must be new. Sources may repeat."`
}

type linkFilesResult struct {
	Links      int `json:"links"`
	Generation int `json:"generation"`
}

func (a *archiveTools) linkFiles(ctx context.Context, in linkFilesInput) (linkFilesResult, error) {
	sb, err := a.writable(ctx, in.Archive)
	if err != nil {
		return linkFilesResult{}, err
	}
	if err := linkArchiveVersions(sb, in.Links, "latest"); err != nil {
		return linkFilesResult{}, err
	}
	return linkFilesResult{Links: len(in.Links), Generation: sb.Generation}, nil
}

type previewInput struct {
	archiveInput
	Moves          []fs.PathMove `json:"moves" jsonschema:"Literal archive paths. Destination includes the new name. Set directory on each directory move."`
	BeforeSnapshot string        `json:"before_snapshot,omitempty" jsonschema:"Optional new snapshot name. Defaults to codex-before-gN for version 1. Version 0 cannot save snapshots."`
}

type moveResult struct {
	Archive        string `json:"archive"`
	ArchiveVersion int    `json:"archive_version"`
	Generation     int    `json:"generation"`
	Paths          int    `json:"paths"`
	Versions       int    `json:"versions"`
	BeforeSnapshot string `json:"before_snapshot"`
	PreviewID      string `json:"preview_id,omitempty"`
	Applied        bool   `json:"applied"`
}

type movePreview struct {
	result moveResult
	plan   *fs.MovePlan
}

func (a *archiveTools) previewMoves(ctx context.Context, in previewInput) (moveResult, error) {
	if len(in.Moves) > 500 {
		return moveResult{}, errors.New("split the batch into at most 500 moves per preview")
	}
	if in.Archive == "" {
		in.Archive = a.base.ArchiveDir
	}
	sb, err := a.writable(ctx, in.Archive)
	if err != nil {
		return moveResult{}, err
	}
	name := in.BeforeSnapshot
	if name == "" && sb.Version == archiveformat.SegmentedVersion {
		name = fmt.Sprintf("codex-before-g%d", sb.Generation)
	}
	plan, err := sb.PlanMoves(in.Moves, name)
	if err != nil {
		return moveResult{}, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return moveResult{}, err
	}
	result := moveResult{
		Archive: in.Archive, ArchiveVersion: sb.Version, Generation: sb.Generation,
		Paths: plan.Paths, Versions: plan.Versions, BeforeSnapshot: name, PreviewID: fmt.Sprintf("%x", id),
	}
	// Bound session state and never retain an open archive between requests.
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.previews) == 8 {
		a.previews = slices.Delete(a.previews, 0, 1)
	}
	a.previews = append(a.previews, movePreview{result, plan})
	return result, nil
}

type applyInput struct {
	PreviewID string `json:"preview_id" jsonschema:"One-use ID returned by preview_moves in this server session."`
}

func (a *archiveTools) applyMoves(ctx context.Context, in applyInput) (moveResult, error) {
	a.mu.Lock()
	i := slices.IndexFunc(a.previews, func(p movePreview) bool { return p.result.PreviewID == in.PreviewID })
	if i < 0 {
		a.mu.Unlock()
		return moveResult{}, errors.New("unknown, expired or used preview ID; run preview_moves again")
	}
	p := a.previews[i]
	a.previews = slices.Delete(a.previews, i, i+1)
	a.mu.Unlock()

	sb, err := a.writable(ctx, p.result.Archive)
	if err != nil {
		return moveResult{}, err
	}
	if err := sb.ApplyMoves(p.plan); err != nil {
		return moveResult{}, err
	}
	p.result.Generation, p.result.Applied, p.result.PreviewID = sb.Generation, true, ""
	return p.result, nil
}

type snapshotInput struct {
	archiveInput
	Name string `json:"name"`
}

type deleteSnapshotInput struct {
	snapshotInput
	Generation int  `json:"generation" jsonschema:"The snapshot's saved generation from list_snapshots."`
	Confirm    bool `json:"confirm" jsonschema:"Set true only when the user authorized deletion of this snapshot."`
}

type snapshotResult struct {
	Name       string `json:"name"`
	Generation int    `json:"generation"`
	Deleted    bool   `json:"deleted"`
}

func (a *archiveTools) createSnapshot(ctx context.Context, in snapshotInput) (snapshotResult, error) {
	sb, err := a.writable(ctx, in.Archive)
	if err != nil {
		return snapshotResult{}, err
	}
	gen := sb.Generation
	if err := sb.CreateSnapshot(in.Name); err != nil {
		return snapshotResult{}, err
	}
	return snapshotResult{Name: in.Name, Generation: gen}, nil
}

func (a *archiveTools) deleteSnapshot(ctx context.Context, in deleteSnapshotInput) (snapshotResult, error) {
	if !in.Confirm {
		return snapshotResult{}, errors.New("snapshot deletion requires confirmation")
	}
	sb, err := a.writable(ctx, in.Archive)
	if err != nil {
		return snapshotResult{}, err
	}
	for _, snapshot := range sb.Snapshots() {
		if snapshot.Name == in.Name && snapshot.Generation == in.Generation {
			if err := sb.DeleteSnapshot(in.Name); err != nil {
				return snapshotResult{}, err
			}
			return snapshotResult{Name: in.Name, Generation: in.Generation, Deleted: true}, nil
		}
	}
	return snapshotResult{}, errors.New("no snapshot matches the name and generation; check list_snapshots")
}
