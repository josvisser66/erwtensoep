package fs

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"

	"josvisser.nl/erwtensoep/internal/archiveformat"
)

// Version 0 uses the historical metadata-only hash for an initial regular
// file version. Version 1 always binds the data, full time and entry kind.
// Each string has a byte length so adjacent fields are unambiguous.
func entryID(version int, e Entry) string {
	if version == archiveformat.Version {
		return e.hash()
	}
	h := sha256.New()
	number := func(n uint64) {
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], n)
		h.Write(buf[:])
	}
	field := func(s string) {
		number(uint64(len(s)))
		io.WriteString(h, s)
	}
	switch v := e.(type) {
	case *RegularFile:
		field("file")
		field(v.BlobID)
		number(uint64(v.Revision))
	case *Symlink:
		field("symlink")
		field(v.Target)
	}
	field(e.GetPath())
	st := e.GetFileStats()
	field(st.Owner)
	field(st.Group)
	field(st.Size)
	number(uint64(st.Mode))
	number(uint64(st.MTime.Unix()))
	number(uint64(st.MTime.Nanosecond()))
	return archiveformat.Digest(h)
}

func (sb *Superblock) observeObjectVersion(id string, known *bool) error {
	if !archiveformat.ValidID(id) {
		return nil
	} // handled by the record validator
	version := archiveformat.IDVersion(id)
	if *known && sb.Version != version {
		return fmt.Errorf("mixed archive versions: object %q is incompatible with version %d", id, sb.Version)
	}
	sb.Version = version
	*known = true
	return nil
}
