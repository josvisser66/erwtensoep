package fs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sort"

	p "josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

type CompareOptions struct {
	Context     context.Context
	Events      p.Reporter
	Shallow     bool
	Left, Right storage.ArchiveWalkOptions
	Issue       func(CompareIssue) error
	Progress    func(side string, paths, bytes int64)
}

type CompareIssue struct {
	Kind, Path, Detail string
	Side               string // Left/right for duplicate or unsupported members.
}

type CompareReport struct {
	LeftPrefix, RightPrefix                        string
	LeftFiles, RightFiles, Matched                 int64
	LeftOnly, RightOnly, Different, InvalidMembers int64
}

func (r *CompareReport) Equal() bool {
	return r.LeftOnly+r.RightOnly+r.Different+r.InvalidMembers == 0
}

type archiveFingerprint struct {
	kind storage.ArchiveObjectType
	size int64
	sum  [sha256.Size]byte
	link string
}

// CompareArchives compares every physical file on both sides, independent of
// superblocks and storage layout validation. Neither source is ever written or
// extracted. Directories and filesystem metadata do not participate.
func CompareArchives(left, right string, options CompareOptions) (*CompareReport, error) {
	ctx := options.Context
	if ctx == nil {
		ctx = context.Background()
	}
	options.Left.Context, options.Right.Context = ctx, ctx
	// Validate both locations before starting a potentially large scan.
	leftSource, err := storage.OpenArchiveWalker(left, options.Left)
	if err != nil {
		return nil, fmt.Errorf("left archive: %w", err)
	}
	rightSource, err := storage.OpenArchiveWalker(right, options.Right)
	if err != nil {
		return nil, fmt.Errorf("right archive: %w", err)
	}
	r := &CompareReport{}
	issue := func(kind, side, name, detail string) error {
		switch kind {
		case "left only":
			r.LeftOnly++
		case "right only":
			r.RightOnly++
		case "different":
			r.Different++
		default:
			r.InvalidMembers++
		}
		if options.Issue != nil {
			return options.Issue(CompareIssue{Kind: kind, Side: side, Path: name, Detail: detail})
		}
		return nil
	}
	buf := make([]byte, 256*1024)
	scan := func(source storage.ArchiveWalker, side string, files *int64) (map[string]archiveFingerprint, string, error) {
		members := make(map[string]archiveFingerprint)
		var count, size int64
		progress := func() {
			options.Events.Emit(p.Event{Operation: "compare", Phase: "scan", Section: side, Count: count, Bytes: uint64(size)})
			if options.Progress != nil {
				options.Progress(side, count, size)
			}
		}
		progress()
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		prefix, err := source.WalkArchive(func(object storage.ArchiveObject) error {
			count++
			progress()
			if err := ctx.Err(); err != nil {
				return err
			}
			if object.Type == storage.ArchiveDirectory {
				return nil
			}
			*files++
			member := archiveFingerprint{kind: object.Type, size: object.Size, link: object.Linkname}
			switch object.Type {
			case storage.ArchiveRegular:
				size += object.Size
				if !options.Shallow {
					reader, err := object.Open()
					if err != nil {
						return err
					}
					hash := sha256.New()
					n, readErr := io.CopyBuffer(hash, storage.ContextReader{Context: ctx, Reader: reader}, buf)
					if err := errors.Join(readErr, reader.Close()); err != nil {
						return fmt.Errorf("%q: %w", object.Name, err)
					}
					if n != object.Size {
						return fmt.Errorf("%q changed size while comparing: expected %d bytes, read %d", object.Name, object.Size, n)
					}
					copy(member.sum[:], hash.Sum(nil))
				}
			case storage.ArchiveUnsupported:
				if err := issue("unsupported", side, object.Name, object.Detail); err != nil {
					return err
				}
			}
			if _, exists := members[object.Name]; exists {
				return issue("duplicate", side, object.Name, "multiple members have this path")
			}
			members[object.Name] = member
			return nil
		})
		if err != nil {
			return nil, "", err
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		if err := resolveCompareLinks(members); err != nil {
			return nil, "", err
		}
		progress()
		return members, prefix, nil
	}
	leftMembers, prefix, err := scan(leftSource, "left", &r.LeftFiles)
	if err != nil {
		return nil, fmt.Errorf("left archive: %w", err)
	}
	r.LeftPrefix = prefix
	rightMembers, prefix, err := scan(rightSource, "right", &r.RightFiles)
	if err != nil {
		return nil, fmt.Errorf("right archive: %w", err)
	}
	r.RightPrefix = prefix
	keys := make([]string, 0, len(leftMembers))
	for key := range leftMembers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a := leftMembers[key]
		b, exists := rightMembers[key]
		if !exists {
			if err := issue("left only", "", key, "absent from right archive"); err != nil {
				return nil, err
			}
			continue
		}
		delete(rightMembers, key)
		var detail string
		switch {
		case a.kind != b.kind:
			detail = fmt.Sprintf("file type: left %s, right %s", compareType(a.kind), compareType(b.kind))
		case a.kind == storage.ArchiveUnsupported:
			detail = "unsupported file type"
		case a.kind == storage.ArchiveSymlink:
			if a.link != b.link {
				detail = fmt.Sprintf("symlink target: left %q, right %q", a.link, b.link)
			}
		case a.size != b.size:
			detail = fmt.Sprintf("size: left %d bytes, right %d bytes", a.size, b.size)
		case !options.Shallow && a.sum != b.sum:
			detail = "contents differ (SHA-256)"
		}
		if detail != "" {
			if err := issue("different", "", key, detail); err != nil {
				return nil, err
			}
		} else {
			r.Matched++
		}
	}
	keys = keys[:0]
	for key := range rightMembers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := issue("right only", "", key, "absent from left archive"); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r, nil
}

func compareType(kind storage.ArchiveObjectType) string {
	switch kind {
	case storage.ArchiveRegular:
		return "regular file"
	case storage.ArchiveSymlink:
		return "symlink"
	default:
		return "unsupported"
	}
}

func resolveCompareLinks(members map[string]archiveFingerprint) error {
	for name, member := range members {
		if member.kind != storage.ArchiveHardlink {
			continue
		}
		var chain []string
		seen := make(map[string]bool)
		target := name
		for member.kind == storage.ArchiveHardlink {
			if seen[target] {
				return fmt.Errorf("tar hard link %q: cyclic target", name)
			}
			seen[target] = true
			chain = append(chain, target)
			target = member.link
			var exists bool
			member, exists = members[target]
			if !exists {
				return fmt.Errorf("tar hard link %q: target %q is not a regular tar member", name, target)
			}
		}
		if member.kind != storage.ArchiveRegular {
			return fmt.Errorf("tar hard link %q: target %q is not a regular tar member", name, target)
		}
		for _, alias := range chain {
			members[alias] = member
		}
	}
	return nil
}
