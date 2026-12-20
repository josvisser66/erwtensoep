// Package tarutil contains the path and framing rules shared by tar import,
// verification and repository storage. It never extracts tar members.
package tarutil

import (
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

func Path(name string, directory bool) (string, error) {
	if name == "" || path.IsAbs(name) || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("unsafe tar member path %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe tar member path %q", name)
		}
	}
	clean := path.Clean(name)
	if clean == "." && !directory {
		return "", fmt.Errorf("invalid tar file path %q", name)
	}
	return clean, nil
}

func DetectPrefix(name string, directory bool) string {
	first, _, nested := strings.Cut(name, "/")
	if name == "." || first == "index" || first == "erwtensoep.key" || first == "blocks" || first == "blobs" || first == "entries" || strings.HasPrefix(first, "superblock.") {
		return "."
	}
	if directory || nested {
		return first
	}
	return "."
}

func StripPrefix(name, prefix string) (string, error) {
	if prefix == "." {
		return name, nil
	}
	if name == prefix {
		return ".", nil
	}
	if strings.HasPrefix(name, prefix+"/") {
		return strings.TrimPrefix(name, prefix+"/"), nil
	}
	return "", fmt.Errorf("tar member %q is outside prefix %q (use --tar-prefix=. for unwrapped contents)", name, prefix)
}

// CheckPadding consumes all remaining padding and (when present) the gzip
// trailer. Nonzero data would hide a concatenated archive or trailing garbage.
func CheckPadding(input io.Reader, buf []byte) error {
	for {
		n, err := input.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return errors.New("non-padding data after tar end marker")
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tar trailer: %w", err)
		}
	}
}
