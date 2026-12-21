package fs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/tarutil"
)

func isTarSource(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, ".tar") || strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz")
}

type tarMember struct {
	// The first pass retains only imported metadata and a digest of the
	// physical header, including extended records. Never retain PAX maps.
	headerSum [sha256.Size]byte
	kind      byte
	linkname  string
	symlink   *Symlink
	name      string
	target    *tarMember // hard-link target in this tar, never a host path
	file      *RegularFile
	include   bool
	needed    bool // regular-file data needed by this member or a hard link
}

func tarRegular(h *tar.Header) bool {
	return h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeRegA || h.Typeflag == tar.TypeGNUSparse
}

func tarPath(name string, directory bool) (string, error) {
	return tarutil.Path(name, directory)
}

func tarStats(h *tar.Header) FileStats {
	owner, group := h.Uname, h.Gname
	if owner == "" {
		owner = strconv.Itoa(h.Uid)
	}
	if group == "" {
		group = strconv.Itoa(h.Gid)
	}
	size := h.Size
	if h.Typeflag == tar.TypeSymlink {
		size = int64(len(h.Linkname))
	}
	return FileStats{Owner: owner, Group: group, Size: strconv.FormatInt(size, 10), size: size,
		Mode: h.FileInfo().Mode(), MTime: h.ModTime}
}

func (sb *Superblock) tarIgnored(name string, patterns map[string]*ignorePatterns) bool {
	if sb.tombstones.covers(name) {
		return true
	}
	if len(patterns) == 0 {
		return false
	}
	var inherited *ignorePatterns
	dir := "."
	for _, component := range strings.Split(name, "/") {
		if rules := patterns[dir]; rules != nil {
			level := *rules
			level.prev = inherited
			inherited = &level
		}
		dir = path.Join(dir, component)
		if inherited.match(component, dir, sb) {
			return true
		}
	}
	return false
}

type mergeSourceReader struct {
	io.Reader
	sb            *Superblock
	phase, member string
	scanned       uint64
	nextReport    uint64
	headerHash    hash.Hash
}

func (r *mergeSourceReader) progress() {
	if r.member != "" {
		r.sb.mergeEvent(progress.Event{Phase: "tar_scan", Section: r.phase, Path: r.member, Bytes: r.scanned})
		r.nextReport = r.scanned + BlockSize
	}
}

func (r *mergeSourceReader) Read(p []byte) (int, error) {
	if err := r.sb.options.ctx().Err(); err != nil {
		return 0, err
	}
	n, err := r.Reader.Read(p)
	if r.headerHash != nil {
		r.headerHash.Write(p[:n])
	}
	r.scanned += uint64(n)
	if r.scanned >= r.nextReport {
		r.progress()
	}
	return n, err
}

// Read through all members and the gzip trailer, including ignored data. Tar
// EOF alone can precede the gzip checksum; Close does not validate that checksum.
func (sb *Superblock) readTar(input io.Reader, compressed bool, phase string, checkHeaders bool, visit func(*tar.Header, *tar.Reader, [sha256.Size]byte) error) error {
	if compressed {
		gz, err := gzip.NewReader(input)
		if err != nil {
			return err
		}
		defer gz.Close()
		input = gz
	}
	scan := &mergeSourceReader{Reader: input, sb: sb, phase: phase}
	reader := tar.NewReader(scan)
	var digest hash.Hash
	if checkHeaders {
		digest = sha256.New()
	}
	var sum [sha256.Size]byte
	for {
		// Each previous payload was drained. Next consumes the inter-member
		// padding and all header records, including GNU and PAX extensions.
		if digest != nil {
			digest.Reset()
			scan.headerHash = digest
		}
		header, err := reader.Next()
		scan.headerHash = nil
		if digest != nil {
			digest.Sum(sum[:0])
		}
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, scan)
			return err
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeXGlobalHeader {
			scan.member = header.Name
			scan.progress()
		}
		if err := visit(header, reader, sum); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return fmt.Errorf("%s: %w", header.Name, err)
		}
		scan.member = ""
	}
}

func (sb *Superblock) mergeTar(filename string) (changes, failures int, resultErr error) {
	source, err := os.Open(filename)
	if err != nil {
		return 0, 1, err
	}
	defer source.Close()
	defer func() {
		if resultErr != nil {
			failures++
			resultErr = fmt.Errorf("tar source %s: %w", filename, resultErr)
		}
	}()
	compressed := !strings.HasSuffix(strings.ToLower(filename), ".tar")
	if sb.options.SinglePass {
		n, err := sb.mergeTarSinglePass(source, compressed)
		return n, 0, err
	}
	members, err := sb.scanTar(source, compressed, nil)
	if err != nil {
		return 0, 0, err
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return 0, 0, err
	}
	// An excluded payload can belong to a later hard link. Once it has
	// been staged, defer checkpoints until the aliases have been resolved.
	pendingAliases := false
	index := 0
	err = sb.readTar(source, compressed, "Reading", true, func(h *tar.Header, data *tar.Reader, sum [sha256.Size]byte) error {
		if index >= len(members) || sum != members[index].headerSum {
			return errors.New("tar source changed between validation and import")
		}
		member := members[index]
		index++
		var n int
		var err error
		switch {
		case tarRegular(h):
			if member.include {
				n, err = sb.mergeRegularEntry(member.file, func() (*Blob, error) { return member.file.blobifyReader(sb, data) })
			} else if member.needed {
				// An included hard link may refer to a file excluded by name.
				pendingAliases = true
				var blob *Blob
				blob, err = member.file.blobifyReader(sb, data)
				if err == nil {
					member.file.BlobID = blob.ID
				}
			}
		case !member.include, h.Typeflag == tar.TypeDir, h.Typeflag == tar.TypeLink, h.Typeflag == tar.TypeXGlobalHeader:
		case h.Typeflag == tar.TypeSymlink:
			n, err = sb.mergeSymlinkEntry(&Symlink{Path: member.name, Target: h.Linkname, FileStats: tarStats(h)})
		default:
			sb.mergeEvent(progress.Event{Phase: "unsupported_member", Level: "warning", Path: h.Name, Detail: string(h.Typeflag)})
		}
		changes += n
		if err != nil {
			return fmt.Errorf("%s: %w", member.name, err)
		}
		if pendingAliases {
			return nil
		}
		return sb.maybeWrite()
	})
	if err != nil {
		return changes, 0, err
	}
	if index != len(members) {
		return changes, 0, errors.New("tar source changed between validation and import")
	}
	for _, member := range members {
		if err := sb.options.ctx().Err(); err != nil {
			return changes, 0, err
		}
		if member.kind != tar.TypeLink || !member.include {
			continue
		}
		n, err := sb.mergeRegularEntry(member.file, func() (*Blob, error) {
			blob := sb.Blobs[member.target.file.BlobID]
			if blob == nil {
				return nil, fmt.Errorf("missing data for hard-link target %q", member.linkname)
			}
			return blob, nil
		})
		if n != 0 {
			sb.mergeEvent(progress.Event{Phase: "hardlink", Path: member.name, Target: member.target.name})
		}
		changes += n
		if err != nil {
			return changes, 0, err
		}
		if !pendingAliases {
			if err := sb.maybeWrite(); err != nil {
				return changes, 0, err
			}
		}
	}
	return changes + sb.selectTarContents(members), 0, nil
}

// Both modes validate the whole stream, collect rules regardless of member
// order and resolve hard links identically. Single-pass imports also consume
// candidate files here, before we know which paths will be retained.
func (sb *Superblock) scanTar(input io.Reader, compressed bool, stage func(*RegularFile, io.Reader) error) ([]*tarMember, error) {
	var members []*tarMember
	seen := make(map[string]*tarMember)
	pending := make(map[string][]*tarMember)
	patterns := make(map[string]*ignorePatterns)
	phase := "Validating"
	if stage != nil {
		phase = "Streaming"
	}
	err := sb.readTar(input, compressed, phase, stage == nil, func(h *tar.Header, data *tar.Reader, sum [sha256.Size]byte) error {
		member := &tarMember{kind: h.Typeflag, headerSum: sum}
		members = append(members, member)
		if h.Typeflag == tar.TypeXGlobalHeader {
			return nil
		}
		name, err := tarPath(h.Name, h.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		member.name = name
		if tarRegular(h) || h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			if !archiveformat.ValidPath(name) || !utf8.ValidString(h.Uname) || !utf8.ValidString(h.Gname) {
				return fmt.Errorf("%q: invalid archive path or ownership metadata", name)
			}
		}
		if h.Typeflag == tar.TypeSymlink && !archiveformat.ValidTarget(h.Linkname) {
			return fmt.Errorf("%s: invalid symlink target", name)
		}
		if stage != nil && h.Typeflag == tar.TypeSymlink {
			member.symlink = &Symlink{Path: name, Target: h.Linkname, FileStats: tarStats(h)}
		}
		if h.Typeflag == tar.TypeLink {
			member.linkname = h.Linkname
			member.file = &RegularFile{Path: name, FileStats: tarStats(h)}
			target, err := tarPath(h.Linkname, false)
			if err != nil {
				return fmt.Errorf("%s: hard link: %w", name, err)
			}
			if previous := seen[target]; previous != nil {
				member.target = previous
			} else {
				pending[target] = append(pending[target], member)
			}
		}
		seen[name] = member
		for _, link := range pending[name] {
			link.target = member
		}
		delete(pending, name)
		if !tarRegular(h) {
			return nil
		}
		member.file = &RegularFile{Path: name, FileStats: tarStats(h)}
		var payload io.Reader = data
		if path.Base(name) == ".erwtensoep" {
			contents, err := io.ReadAll(data)
			if err != nil {
				return err
			}
			dir := path.Dir(name)
			patterns[dir] = parseIgnorePatterns(dir, strings.Split(string(contents), "\n"))
			payload = bytes.NewReader(contents)
		}
		if stage != nil && h.Size >= sb.options.MinSize && h.Size <= sb.options.MaxSize {
			if err := stage(member.file, payload); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		member.include = member.name != "" && !sb.tarIgnored(member.name, patterns)
		if member.file != nil && member.kind != tar.TypeLink {
			member.needed = member.include && member.file.size >= sb.options.MinSize && member.file.size <= sb.options.MaxSize
		}
	}
	for _, member := range members {
		if err := sb.options.ctx().Err(); err != nil {
			return nil, err
		}
		if member.kind != tar.TypeLink || !member.include {
			continue
		}
		target := member
		visited := make(map[*tarMember]bool)
		for target != nil && target.kind == tar.TypeLink {
			if visited[target] {
				return nil, fmt.Errorf("%s: cyclic tar hard link", member.name)
			}
			visited[target] = true
			target = target.target
		}
		if target == nil || target.file == nil {
			return nil, fmt.Errorf("%s: hard-link target %q is not a regular file in this tar", member.name, member.linkname)
		}
		member.target = target
		member.file.Mode &^= os.ModeType
		member.file.Size, member.file.size = target.file.Size, target.file.size
		alreadySaved, err := sb.resolveFileVersion(member.file, nil)
		if err != nil {
			return nil, err
		}
		if !alreadySaved && member.file.size >= sb.options.MinSize && member.file.size <= sb.options.MaxSize {
			target.needed = true
		}
	}
	return members, nil
}
