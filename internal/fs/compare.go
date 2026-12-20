package fs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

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
	return compareArchives(left, right, options, compareRunBytes)
}

func compareArchives(left, right string, options CompareOptions, runBytes int) (*CompareReport, error) {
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
	scan := func(source storage.ArchiveWalker, side string, files *int64, members *compareIndex) (string, error) {
		var count, size int64
		progress := func() {
			options.Events.Emit(p.Event{Operation: "compare", Phase: "scan", Section: side, Count: count, Bytes: uint64(size)})
			if options.Progress != nil {
				options.Progress(side, count, size)
			}
		}
		progress()
		if err := ctx.Err(); err != nil {
			return "", err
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
			return members.add(object.Name, member)
		})
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := members.finish(func(name string) error { return issue("duplicate", side, name, "multiple members have this path") }); err != nil {
			return "", err
		}
		progress()
		return prefix, nil
	}
	leftMembers := &compareIndex{ctx: ctx, limit: runBytes}
	rightMembers := &compareIndex{ctx: ctx, limit: runBytes}
	defer leftMembers.close()
	defer rightMembers.close()
	if r.LeftPrefix, err = scan(leftSource, "left", &r.LeftFiles, leftMembers); err != nil {
		return nil, fmt.Errorf("left archive: %w", err)
	}
	if r.RightPrefix, err = scan(rightSource, "right", &r.RightFiles, rightMembers); err != nil {
		return nil, fmt.Errorf("right archive: %w", err)
	}
	l, err := leftMembers.cursor(nil)
	if err != nil {
		return nil, err
	}
	rightCursor, err := rightMembers.cursor(nil)
	if err != nil {
		return nil, err
	}
	a, haveA, err := l.next()
	if err != nil {
		return nil, err
	}
	b, haveB, err := rightCursor.next()
	for err == nil && (haveA || haveB) {
		switch {
		case !haveB || haveA && a.name < b.name:
			if err = issue("left only", "", a.name, "absent from right archive"); err == nil {
				a, haveA, err = l.next()
			}
		case !haveA || b.name < a.name:
			if err = issue("right only", "", b.name, "absent from left archive"); err == nil {
				b, haveB, err = rightCursor.next()
			}
		default:
			if detail := compareDetail(a.archiveFingerprint, b.archiveFingerprint, options.Shallow); detail != "" {
				if err = issue("different", "", a.name, detail); err != nil {
					return nil, err
				}
			} else {
				r.Matched++
			}
			a, haveA, err = l.next()
			if err == nil {
				b, haveB, err = rightCursor.next()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r, nil
}

func compareDetail(a, b archiveFingerprint, shallow bool) string {
	switch {
	case a.kind != b.kind:
		return fmt.Sprintf("file type: left %s, right %s", compareType(a.kind), compareType(b.kind))
	case a.kind == storage.ArchiveUnsupported:
		return "unsupported file type"
	case a.kind == storage.ArchiveSymlink:
		if a.link != b.link {
			return fmt.Sprintf("symlink target: left %q, right %q", a.link, b.link)
		}
	case a.size != b.size:
		return fmt.Sprintf("size: left %d bytes, right %d bytes", a.size, b.size)
	case !shallow && a.sum != b.sum:
		return "contents differ (SHA-256)"
	}
	return ""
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

func resolveCompareLinks(ctx context.Context, members map[string]archiveFingerprint) error {
	for name, member := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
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
