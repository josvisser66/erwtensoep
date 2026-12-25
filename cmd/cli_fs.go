package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"josvisser.nl/erwtensoep/internal/fs"
)

var errArchiveNotExist = errors.New("no such file or directory")

type archiveNode struct {
	path  string
	entry fs.Entry      // nil for inferred directories
	index *archiveIndex // directories load children on demand
}

func (n *archiveNode) isDir() bool { return n.entry == nil }

// entryPaths returns the literal index paths represented by this node.
// A directory includes hidden descendants and excludes a same-named file.
func (n *archiveNode) entryPaths() []string {
	if !n.isDir() {
		return []string{n.entry.GetPath()}
	}
	if n.path == "/" {
		return n.index.names
	}
	return n.index.sb.PathEntries(strings.TrimPrefix(n.path, "/"), true)
}

func (n *archiveNode) stats() *fs.FileStats {
	if n.isDir() {
		return &fs.FileStats{Mode: os.ModeDir | 0555, Size: "0", Owner: "-", Group: "-"}
	}
	return n.entry.GetFileStats()
}

// The sorted slice shares path strings with the index. A prefix search
// finds a directory without allocating nodes for its descendants.
type archiveIndex struct {
	sb    *fs.Superblock
	names []string
}

func archiveTree(sb *fs.Superblock) *archiveIndex {
	index := &archiveIndex{sb: sb, names: make([]string, 0, len(sb.Entries))}
	for name, versions := range sb.Entries {
		if len(versions) != 0 {
			index.names = append(index.names, filepath.ToSlash(name))
		}
	}
	sort.Strings(index.names)
	return index
}

// A bare name prefers the exact file. A trailing slash requests only
// the inferred directory, including where both exist at one path.
func (index *archiveIndex) lookup(key string) *archiveNode {
	if key == "/" {
		return &archiveNode{path: key, index: index}
	}
	name := strings.TrimPrefix(key, "/")
	if !strings.HasSuffix(name, "/") {
		if _, entry := index.sb.Entries[filepath.FromSlash(name)].Latest(); entry != nil {
			return &archiveNode{path: key, entry: entry}
		}
		name += "/"
	}
	i := sort.SearchStrings(index.names, name)
	if i < len(index.names) && strings.HasPrefix(index.names[i], name) {
		return &archiveNode{path: strings.TrimSuffix(key, "/"), index: index}
	}
	return nil
}

func (n *archiveNode) children() []*archiveNode {
	if !n.isDir() {
		return nil
	}
	index := n.index
	prefix := strings.TrimPrefix(directoryKey(n.path), "/")
	var children []*archiveNode
	for i := sort.SearchStrings(index.names, prefix); i < len(index.names); {
		name := index.names[i]
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			break
		}
		base, _, dir := strings.Cut(rest, "/")
		if dir {
			child := prefix + base
			children = append(children, &archiveNode{path: "/" + child, index: index})
			// Jump over the entire subtree. '0' immediately follows '/' in byte order.
			i += sort.SearchStrings(index.names[i:], child+"0")
		} else {
			if _, entry := index.sb.Entries[filepath.FromSlash(name)].Latest(); entry != nil {
				children = append(children, &archiveNode{path: "/" + name, entry: entry})
			}
			i++
		}
	}
	// A directory's slash may sort after punctuation in a sibling's name.
	sort.Slice(children, func(i, j int) bool {
		a, b := children[i], children[j]
		if a.path == b.path {
			return !a.isDir() && b.isDir()
		}
		return a.path < b.path
	})
	return children
}

func directoryKey(p string) string { return strings.TrimRight(p, "/") + "/" }

func (s *archiveShell) resolveDirectory(name string) (*archiveNode, error) {
	return s.resolvePath(name, true, true, nil)
}

// Resolve existing parent directories, including directory links, for a new
// entry or tombstone. The final component is literal and may be absent.
func (s *archiveShell) resolveEntryPath(operand string) (string, error) {
	dir, tail := path.Split(operand)
	if tail == "" || tail == "." || tail == ".." {
		return "", fmt.Errorf("%q: specify a name below the archive root", operand)
	}
	for {
		if dir == "" {
			dir = "."
		}
		parent, err := s.resolveDirectory(dir)
		if err == nil {
			return strings.TrimPrefix(path.Join(parent.path, tail), "/"), nil
		}
		if !errors.Is(err, errArchiveNotExist) {
			return "", err
		}
		// Keep a missing suffix literal, without cleaning across .. or a link.
		prefix, base := path.Split(strings.TrimRight(dir, "/"))
		if base == "" || base == "." || base == ".." {
			return "", err
		}
		dir, tail = prefix, base+"/"+tail
	}
}

func (s *archiveShell) absolute(name string) string {
	if !path.IsAbs(name) {
		name = s.cwd + "/" + name
	}
	return path.Clean(name)
}

// Resolve component by component so file/.. is an error, and symlink targets
// (including absolute targets) are always interpreted inside the archive.
func (s *archiveShell) resolve(name string, followFinal bool) (*archiveNode, error) {
	return s.resolveWithSelection(name, followFinal, nil)
}

func (s *archiveShell) resolveWithSelection(name string, followFinal bool, selectNode func(*archiveNode, bool) (*archiveNode, error)) (*archiveNode, error) {
	return s.resolvePath(name, followFinal, false, selectNode)
}

func (s *archiveShell) resolvePath(name string, followFinal, directoryOnly bool, selectNode func(*archiveNode, bool) (*archiveNode, error)) (*archiveNode, error) {
	if name == "" {
		return nil, fmt.Errorf("empty path")
	}
	pending := name
	if !path.IsAbs(pending) {
		pending = s.cwd + "/" + pending
	}
	parts := strings.Split(pending, "/")
	current := s.nodes.lookup("/")
	links := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if !current.isDir() {
			return nil, fmt.Errorf("%s: not a directory", name)
		}
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			current = s.nodes.lookup(directoryKey(path.Dir(current.path)))
			continue
		}
		n := s.nodes.lookup(path.Join(current.path, part))
		if len(parts) > 0 || directoryOnly {
			// A slash or another component explicitly requests traversal of
			// the directory, even when a file occupies its bare name.
			if dir := s.nodes.lookup(directoryKey(path.Join(current.path, part))); dir != nil {
				n = dir
			}
		}
		if n == nil {
			return nil, fmt.Errorf("%s: %w", name, errArchiveNotExist)
		}
		if selectNode != nil {
			var err error
			n, err = selectNode(n, len(parts) == 0)
			if err != nil {
				return nil, err
			}
		}
		if link, ok := n.entry.(*fs.Symlink); ok && (followFinal || len(parts) > 0) {
			links++
			if links > 40 {
				return nil, fmt.Errorf("%s: too many levels of symbolic links", name)
			}
			if link.Target == "" {
				return nil, fmt.Errorf("%s: empty symbolic link target", name)
			}
			if path.IsAbs(link.Target) {
				current = s.nodes.lookup("/")
			}
			parts = append(strings.Split(link.Target, "/"), parts...)
			continue
		}
		current = n
	}
	if directoryOnly && !current.isDir() {
		return nil, fmt.Errorf("%s: not a directory", name)
	}
	return current, nil
}

func nodeTime(n *archiveNode) time.Time { return n.stats().MTime }
