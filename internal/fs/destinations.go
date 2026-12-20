package fs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Compare existing ancestors by identity, including aliases, case-folded
// mount points and paths whose last components do not yet exist.
var errOverlap = errors.New("overlaps the source repository")

func rejectOverlap(name, protected string) error {
	if protected == "" {
		return nil
	}
	info, err := os.Stat(protected)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Resolve the deepest existing ancestor, including aliases directly
	// into a repository subdirectory.
	for p := name; ; p = filepath.Dir(p) {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			name = resolved
			break
		}
		if !errors.Is(err, os.ErrNotExist) || p == filepath.Dir(p) {
			return err
		}
	}
	for p := name; ; p = filepath.Dir(p) {
		st, err := os.Stat(p)
		if err == nil && os.SameFile(info, st) {
			return fmt.Errorf("output %q %w", name, errOverlap)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return nil
}

func (sb *Superblock) CheckOutput(name string) error {
	p, err := filepath.Abs(name)
	if err != nil {
		return err
	}
	if err := rejectOverlap(p, sb.options.localArchiveDir); err != nil {
		return err
	}
	return rejectOverlap(p, sb.options.repositoryFile)
}

// Probe ambiguous names on the destination volume. Never fold a name for
// publication or assume that every volume on a host uses the same rules.
func checkNames(out string, paths []string) error {
	names := make(map[string]string)
	var scratch string
	for _, p := range paths {
		parent := ""
		for _, part := range strings.Split(p, "/") {
			folded := parent + "/" + strings.ToLower(norm.NFD.String(part))
			old, ok := names[folded]
			if ok && old != part {
				if scratch == "" {
					var err error
					scratch, err = os.MkdirTemp(out, ".erwtensoep-names-*")
					if err != nil {
						return err
					}
					defer os.RemoveAll(scratch)
				}
				if err := os.Mkdir(filepath.Join(scratch, old), 0700); err != nil {
					return err
				}
				_, err := os.Stat(filepath.Join(scratch, part))
				if err == nil {
					return fmt.Errorf("restore name collision on this filesystem: %q and %q", old, part)
				}
				if !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err := os.Remove(filepath.Join(scratch, old)); err != nil {
					return err
				}
			}
			names[folded] = part
			parent = folded
		}
	}
	return nil
}

func isOverlap(err error) bool { return errors.Is(err, errOverlap) }
