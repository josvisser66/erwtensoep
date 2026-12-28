package storage

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/tarutil"
)

type TarOptions struct {
	Context  context.Context
	Events   progress.Reporter
	Prefix   string // Empty detects an enclosing directory; "." means none.
	Progress func(paths, bytes int64)
}

// TarBackend indexes uncompressed tar headers and reads bounded object ranges
// on demand. It owns no long-lived file descriptors or extracted object files.
// The source must remain unchanged while the backend is in use.
type TarBackend struct {
	ctx      context.Context
	filename string
	info     os.FileInfo
	backing  *os.File             // ZIP container or unlinked decompressed tar, if any.
	members  map[string]tarObject // Physical paths relative to the repository root.
}

type tarObject struct {
	open         func() (io.ReadCloser, error)
	offset, size int64
	kind         byte
	link         string
}

// IsTarArchive recognizes the bare-path shorthand for an existing regular tar
// file. Missing paths and directories, including those ending in .tar, default
// to directory repositories. Compressed filenames select tar for its gzip diagnostic.
func IsTarArchive(location string) bool {
	name := strings.ToLower(location)
	if !strings.HasSuffix(name, ".tar") && !strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".tgz") {
		return false
	}
	info, err := os.Stat(location)
	return err == nil && info.Mode().IsRegular()
}

func NewTarBackend(filename string, options TarOptions) (*TarBackend, error) {
	if options.Context == nil {
		options.Context = context.Background()
	}
	if err := options.Context.Err(); err != nil {
		return nil, err
	}
	filename, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("tar repository %q is not a regular file", filename)
	}
	if info.Size() == 0 {
		return nil, errors.New("tar repository is empty")
	}
	source, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	info, err = source.Stat()
	if err != nil {
		return nil, err
	}
	var magic [2]byte
	if _, err := source.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if magic == [2]byte{0x1f, 0x8b} {
		return nil, errors.New("tar repositories require an uncompressed .tar file; decompress the tar container first or use tgz:///path/to/repo.tar.gz (stored objects remain compressed)")
	}
	b := &TarBackend{ctx: options.Context, filename: filename, info: info, members: make(map[string]tarObject)}
	return b.indexTar(source, options)
}

func (b *TarBackend) indexTar(source *os.File, options TarOptions) (*TarBackend, error) {
	var err error
	filename := b.filename
	prefix := options.Prefix
	if prefix != "" {
		prefix, err = tarutil.Path(prefix, true)
		if err != nil {
			return nil, err
		}
	}
	var count, bytes int64
	report := func() {
		options.Events.Emit(progress.Event{Operation: "index", Phase: "tar_index", Path: filename, Count: count, Bytes: uint64(bytes)})
		if options.Progress != nil {
			options.Progress(count, bytes)
		}
	}
	report()
	reader := tar.NewReader(source) // Keep Seek available to skip stored payloads.
	for {
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("index tar repository: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, err := tarutil.Path(h.Name, h.Typeflag == tar.TypeDir)
		if err != nil {
			return nil, err
		}
		if prefix == "" {
			prefix = tarutil.DetectPrefix(name, h.Typeflag == tar.TypeDir)
		}
		name, err = tarutil.StripPrefix(name, prefix)
		if err != nil {
			return nil, err
		}
		count++
		report()
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if name == "." {
			return nil, fmt.Errorf("tar member %q is a file at the repository root", h.Name)
		}
		if _, exists := b.members[name]; exists {
			return nil, fmt.Errorf("duplicate tar repository path %q", name)
		}
		// Sparse tar payloads are not contiguous logical file ranges.
		if h.Typeflag == tar.TypeGNUSparse {
			return nil, fmt.Errorf("sparse tar repository member %q is unsupported", name)
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return nil, fmt.Errorf("sparse tar repository member %q is unsupported", name)
			}
		}
		offset, err := source.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		object := tarObject{offset: offset, size: h.Size, kind: h.Typeflag}
		if object.kind == tar.TypeRegA {
			object.kind = tar.TypeReg
		}
		if object.kind == tar.TypeLink {
			target, err := tarutil.Path(h.Linkname, false)
			if err != nil {
				return nil, err
			}
			object.link, err = tarutil.StripPrefix(target, prefix)
			if err != nil {
				return nil, err
			}
		}
		b.members[name] = object
		bytes += h.Size
	}
	if err := tarutil.CheckPadding(ContextReader{b.ctx, source}, make([]byte, 256*1024)); err != nil {
		return nil, err
	}
	if err := b.resolveLinks(); err != nil {
		return nil, err
	}
	if err := b.unchanged(); err != nil {
		return nil, err
	}
	report()
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *TarBackend) resolveLinks() error {
	for name, member := range b.members {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if member.kind != tar.TypeLink {
			continue
		}
		var chain []string
		seen := make(map[string]bool)
		target := name
		for member.kind == tar.TypeLink {
			if seen[target] {
				return fmt.Errorf("tar hard link %q has a cyclic target", name)
			}
			seen[target] = true
			chain = append(chain, target)
			target = member.link
			member = b.members[target]
		}
		if member.kind != tar.TypeReg {
			return fmt.Errorf("tar hard link %q: target %q is not a regular member", name, target)
		}
		for _, alias := range chain {
			b.members[alias] = member
		}
	}
	return nil
}

func (b *TarBackend) unchanged() error {
	info, err := os.Stat(b.filename)
	if err != nil {
		return err
	}
	return b.checkInfo(info)
}

func (b *TarBackend) checkInfo(info os.FileInfo) error {
	if !os.SameFile(info, b.info) || info.Size() != b.info.Size() || !info.ModTime().Equal(b.info.ModTime()) {
		return errors.New("tar repository changed since indexing; reopen it")
	}
	return nil
}

func tarObjectPath(key string) (string, error) {
	if key == "" || path.IsAbs(key) || path.Clean(key) != key || key == "." || key == ".." || strings.HasPrefix(key, "../") || strings.ContainsAny(key, "\\\x00") {
		return "", pathInvalid("key", key)
	}
	if section, hash, ok := splitFanoutKey(key); ok {
		return filepath.ToSlash(fanoutPath(section, hash)), nil
	}
	return key, nil
}

func (b *TarBackend) object(key string) (tarObject, error) {
	physical, err := tarObjectPath(key)
	if err != nil {
		return tarObject{}, err
	}
	member, exists := b.members[physical]
	if !exists {
		return tarObject{}, pathNotExist("get", key)
	}
	if member.kind != tar.TypeReg {
		return tarObject{}, fmt.Errorf("tar repository object %q is not a regular file", key)
	}
	return member, nil
}

type tarObjectReader struct {
	*io.SectionReader
	file *os.File
}

func (r *tarObjectReader) Close() error { return r.file.Close() }

func (b *TarBackend) GetBlob(key string) (io.ReadCloser, error) {
	object, err := b.object(key)
	if err != nil {
		return nil, err
	}
	if b.backing != nil {
		if err := b.unchanged(); err != nil {
			return nil, err
		}
		if object.open != nil {
			return object.open()
		}
		return io.NopCloser(io.NewSectionReader(b.backing, object.offset, object.size)), nil
	}
	f, err := os.Open(b.filename)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = b.checkInfo(info)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &tarObjectReader{SectionReader: io.NewSectionReader(f, object.offset, object.size), file: f}, nil
}

func (b *TarBackend) BlobSize(key string) (int64, error) {
	object, err := b.object(key)
	return object.size, err
}

func (b *TarBackend) ListBlobs(prefix string, fn func(string) error) error {
	if err := b.unchanged(); err != nil {
		return err
	}
	if prefix == "." {
		prefix = ""
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		if _, err := tarObjectPath(prefix); err != nil {
			return err
		}
		prefix += "/"
	}
	var keys []string
	for physical, member := range b.members {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if !strings.HasPrefix(physical, prefix) || member.kind != tar.TypeReg {
			continue
		}
		if key, valid := canonicalRemoteObject(physical); valid {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := fn(key); err != nil {
			return err
		}
	}
	return nil
}

func (b *TarBackend) InspectArchive() (*Inventory, error) {
	if err := b.unchanged(); err != nil {
		return nil, err
	}
	result := &Inventory{}
	for physical, member := range b.members {
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
		section, _, _ := strings.Cut(physical, "/")
		if !archiveSection(section) {
			continue
		}
		if key, valid := canonicalRemoteObject(physical); valid && member.kind == tar.TypeReg {
			result.Objects = append(result.Objects, key)
		} else {
			result.InvalidPaths = append(result.InvalidPaths, physical)
		}
	}
	sort.Strings(result.Objects)
	sort.Strings(result.InvalidPaths)
	return result, nil
}

func (*TarBackend) ReadOnly() bool                        { return true }
func (*TarBackend) PutBlob(string, []byte) error          { return ErrReadOnly }
func (*TarBackend) DeleteBlob(string) error               { return ErrReadOnly }
func (*TarBackend) RemoveInvalidArchivePath(string) error { return ErrReadOnly }
func (*TarBackend) PruneEmptyArchiveDirs() (int, error)   { return 0, ErrReadOnly }

var _ Backend = (*TarBackend)(nil)
var _ ArchiveInspector = (*TarBackend)(nil)
