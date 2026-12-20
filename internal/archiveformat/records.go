package archiveformat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"hash/crc64"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"unicode/utf8"
)

const BlockSize = 1024 * 1024

func CheckBlock(id string, size uint32) error {
	if !ValidID(id) || size == 0 || size > BlockSize {
		return fmt.Errorf("invalid block ID %q or size %d", id, size)
	}
	return nil
}

func ValidPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsRune(name, 0)
}

// Targets are link text, so absolute paths and parent references are valid.
func ValidTarget(target string) bool {
	return target != "" && utf8.ValidString(target) && !strings.ContainsRune(target, 0)
}

func Size(value string) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", value)
	}
	return n, nil
}

type EntryKind uint8

const (
	RegularFile EntryKind = iota + 1
	Symlink
)

// ClassifyEntry checks the required fields before decoding into a concrete
// record. Missing and null fields must not silently become Go zero values.
func ClassifyEntry(raw json.RawMessage) (EntryKind, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return 0, err
	}
	for _, name := range []string{"path", "owner", "group", "size", "mode", "mtime"} {
		if fields[name] == nil || string(fields[name]) == "null" {
			return 0, fmt.Errorf("missing or null field %s", name)
		}
	}
	_, file := fields["blob_id"]
	_, link := fields["target"]
	if file == link {
		return 0, fmt.Errorf("entry must be either a regular file or a symlink")
	}
	if rev, present := fields["revision"]; present && (!file || string(rev) == "null") {
		return 0, fmt.Errorf("invalid entry revision")
	}
	if file {
		return RegularFile, nil
	}
	return Symlink, nil
}

// Object names are self-describing when scanning a repository without an
// index. Normal reads additionally require the enclosing index's version.
func IDVersion(id string) int {
	if len(id) == sha256.Size*2 {
		return SegmentedVersion
	}
	return Version
}

func ValidID(id string) bool {
	return ValidIDFor(IDVersion(id), id)
}

func ValidIDFor(version int, id string) bool {
	switch version {
	case Version:
		if len(id) != 16 {
			return false
		}
	case SegmentedVersion:
		if len(id) != sha256.Size*2 {
			return false
		}
	default:
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func NewHash(version int) hash.Hash {
	if version == SegmentedVersion {
		return sha256.New()
	}
	return crc64.New(crc64.MakeTable(crc64.ECMA))
}

func Digest(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

func BlockID(version int, data []byte) string {
	if version == SegmentedVersion {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	return fmt.Sprintf("%016x", crc64.Checksum(data, crc64.MakeTable(crc64.ECMA)))
}

// Check the identity and order of the blocks before reading their payloads.
func CheckBlockList(id string, blocks []string) error {
	version := IDVersion(id)
	h := NewHash(version)
	for _, blockID := range blocks {
		if !ValidIDFor(version, blockID) {
			return fmt.Errorf("invalid block ID %q", blockID)
		}
		_, _ = io.WriteString(h, blockID)
	}
	if actual := Digest(h); actual != id {
		return fmt.Errorf("block-list hash is %s, expected %s", actual, id)
	}
	return nil
}
