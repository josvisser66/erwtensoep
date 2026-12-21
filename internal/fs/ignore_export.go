package fs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Keep ordinary path names readable, with one physical line per marker.
var escapeIgnorePath = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`)
var unescapeIgnorePath = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r")

// ExportTombstones adds missing anchored rules. Never follow a rules-file
// symlink, change an existing hard link's other names or write into storage.
func (sb *Superblock) ExportTombstones(dir string) (int, error) {
	name := filepath.Join(dir, ".erwtensoep")
	if err := sb.CheckOutput(name); err != nil {
		return 0, err
	}
	info, err := os.Lstat(name)
	var data []byte
	mode := os.FileMode(0600)
	if err == nil {
		if !info.Mode().IsRegular() {
			return 0, fmt.Errorf("%s is not a regular file", name)
		}
		mode = info.Mode().Perm()
		data, err = os.ReadFile(name)
		if err != nil {
			return 0, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}

	existing := parseIgnorePatterns("", strings.Split(string(data), "\n")).anchored
	var out bytes.Buffer
	out.Write(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		out.WriteByte('\n')
	}
	added := 0
	for _, p := range sb.Tombstones() {
		if !existing[p] {
			fmt.Fprintln(&out, "/"+escapeIgnorePath.Replace(p))
			added++
		}
	}
	if added == 0 || sb.options.DryRun {
		return added, nil
	}
	tmp, err := os.CreateTemp(dir, ".erwtensoep-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	_, err = out.WriteTo(tmp)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close(), sb.options.ctx().Err()); err != nil {
		return 0, err
	}
	if info == nil {
		// Do not replace a rules file that appeared while preparing the export.
		err = os.Link(tmp.Name(), name)
	} else {
		current, e := os.Lstat(name)
		if e != nil {
			return 0, e
		}
		if !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
			return 0, fmt.Errorf("%s changed during export", name)
		}
		err = os.Rename(tmp.Name(), name)
	}
	if err != nil {
		return 0, err
	}
	return added, nil
}
