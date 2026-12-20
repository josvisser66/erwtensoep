package fs

import (
	"fmt"
	"hash/crc64"
	"os"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
)

type Symlink struct {
	FileStats
	Target string `json:"target"`
	Path   string `json:"path"`
}

func (sl *Symlink) isEntry()                 {}
func (sl *Symlink) GetFileStats() *FileStats { return &sl.FileStats }
func (sl *Symlink) GetPath() string          { return sl.Path }

func (sl *Symlink) hash() string {
	h := crc64.New(crc64.MakeTable(crc64.ECMA))

	h.Write([]byte("symlink"))
	h.Write([]byte(sl.Path))
	sl.FileStats.hash(h)
	// Include target so different symlink destinations are distinct versions.
	h.Write([]byte(sl.Target))

	return fmt.Sprintf("%016x", h.Sum64())
}

func (sb *Superblock) mergeSymlink(fullPath string, info os.FileInfo, relativePath string) (int, error) {
	target, err := os.Readlink(fullPath)
	if err != nil {
		return 0, err
	}
	if !archiveformat.ValidTarget(target) {
		return 0, fmt.Errorf("invalid symlink target for %q", relativePath)
	}
	sl := &Symlink{
		FileStats: newFileStats(info),
		Target:    target,
		Path:      relativePath,
	}
	return sb.mergeSymlinkEntry(sl)
}

func (sb *Superblock) mergeSymlinkEntry(sl *Symlink) (int, error) {
	h := entryID(sb.Version, sl)
	entries := sb.Entries[sl.Path]

	if _, ok := entries[h]; ok {
		return 0, nil
	}

	sb.mergeEvent(progress.Event{Phase: "symlink", Path: sl.Path, Target: sl.Target})
	if err := (&mergeStage{dst: sb}).stageDescriptor(sb.entriesDir, h, sl); err != nil {
		return 0, err
	}
	sb.addEntry(h, sl)
	return 1, nil
}
