package fs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"os/user"
	"syscall"
	"time"
)

type FileStats struct {
	Owner string      `json:"owner"`
	Group string      `json:"group"`
	Size  string      `json:"size"` // string because of JSON encoding issues with large numbers
	size  int64       // cache for Size
	Mode  fs.FileMode `json:"mode"`  // is a small number
	MTime time.Time   `json:"mtime"` // will be encoded as a string
}

func (f *FileStats) String() string {
	//-rw-r--r--   1 josv  staff    96 Jan  1 10:38
	var b bytes.Buffer

	b.WriteString(f.Mode.String())
	b.WriteRune(' ')
	b.WriteString(fmt.Sprintf("%10s", f.Owner))
	b.WriteRune(' ')
	b.WriteString(fmt.Sprintf("%10s", f.Group))
	b.WriteRune(' ')
	b.WriteString(fmt.Sprintf("%10d", f.size))
	b.WriteRune(' ')
	b.WriteString(f.MTime.Format(time.RFC822))

	return b.String()
}

// SizeBytes returns the parsed original length of an archived entry.
func (f *FileStats) SizeBytes() int64 { return f.size }

func newFileStats(info os.FileInfo) FileStats {
	fs := FileStats{
		size:  info.Size(),
		Size:  fmt.Sprintf("%d", info.Size()),
		Mode:  info.Mode(),
		MTime: info.ModTime(),
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fs
	}

	if usr, err := user.LookupId(fmt.Sprintf("%d", stat.Uid)); err == nil {
		fs.Owner = usr.Username
	}

	if grp, err := user.LookupGroupId(fmt.Sprintf("%d", stat.Gid)); err == nil {
		fs.Group = grp.Name
	}

	return fs
}

func (fs *FileStats) hash(h hash.Hash64) {
	// Write a stable, endian-specific representation for reproducible hashes.
	h.Write([]byte(fs.Owner))
	h.Write([]byte(fs.Group))
	h.Write([]byte(fs.Size))
	b4 := make([]byte, 4)
	binary.LittleEndian.PutUint32(b4, uint32(fs.Mode))
	h.Write(b4)
	binary.LittleEndian.PutUint32(b4, uint32(fs.MTime.Unix()))
	h.Write(b4)
}
