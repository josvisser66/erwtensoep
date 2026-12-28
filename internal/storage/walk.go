package storage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"josvisser.nl/erwtensoep/internal/tarutil"
)

type ArchiveObjectType uint8

const (
	ArchiveRegular ArchiveObjectType = iota
	ArchiveDirectory
	ArchiveSymlink
	ArchiveHardlink
	ArchiveUnsupported
)

// ArchiveObject describes a literal storage path, without canonical key mapping
// or filtering out unindexed/invalid objects. Open is valid during the callback
// only; callers must close its reader before returning. It never follows links.
type ArchiveObject struct {
	Name     string
	Type     ArchiveObjectType
	Size     int64
	Linkname string
	Detail   string
	Open     func() (io.ReadCloser, error)
}

// ArchiveWalker provides a read-only physical inventory, including metadata and
// a streaming payload reader. The returned prefix is nonempty only for tar.
type ArchiveWalker interface {
	WalkArchive(func(ArchiveObject) error) (prefix string, err error)
}

type ArchiveWalkOptions struct {
	Context            context.Context
	Backend, TarPrefix string
	S3                 S3Options
	Azure              AzureOptions
}

// ComparisonBackend preserves compare's shorthand for a bare regular file
// of any suffix. An explicit file:// URL always selects a directory.
func (loc RepositoryLocation) ComparisonBackend(info os.FileInfo) string {
	if loc.Backend == "local" && loc.barePath && info != nil && info.Mode().IsRegular() {
		return "tar"
	}
	return loc.Backend
}

// OpenArchiveWalker validates a comparison source without creating storage or
// loading its superblock. Explicit file URLs select directories. Bare regular
// files retain the comparison shorthand for plain or gzip tars of any suffix.
func OpenArchiveWalker(location string, options ArchiveWalkOptions) (ArchiveWalker, error) {
	if options.Context == nil {
		options.Context = context.Background()
	}
	if err := options.Context.Err(); err != nil {
		return nil, err
	}
	loc, err := ParseRepositoryLocation(location, options.Backend)
	if err != nil {
		return nil, err
	}
	switch loc.Backend {
	case "memory":
		return nil, errors.New("compare needs stored objects; memory repositories last for a single invocation")
	case "s3", "azure":
		b, err := loc.Open(options.S3, options.Azure, TarOptions{})
		if err != nil {
			return nil, err
		}
		return AsReadOnly(WithContext(options.Context, b)).(ArchiveWalker), nil
	}
	name := loc.Path
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if loc.ComparisonBackend(info) == "local" {
		if !info.IsDir() {
			return nil, fmt.Errorf("archive %q is not a directory", name)
		}
		return AsReadOnly(WithContext(options.Context, NewLocalBackend(name))).(ArchiveWalker), nil
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("archive %q must be a directory or a regular tar file", location)
	}
	if info.Size() == 0 {
		return nil, errors.New("tar input is empty")
	}
	if options.TarPrefix != "" {
		if _, err := tarutil.Path(options.TarPrefix, true); err != nil {
			return nil, err
		}
	}
	if loc.Backend == "zip" {
		return &zipWalker{loc.Path, TarOptions{Context: options.Context, Prefix: options.TarPrefix}}, nil
	}
	return &tarArchiveWalker{ctx: options.Context, filename: name, prefix: options.TarPrefix}, nil
}

func (b *LocalBackend) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	root, err := filepath.EvalSymlinks(b.root)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("archive %q is not a directory", b.root)
	}
	err = filepath.WalkDir(root, func(full string, d os.DirEntry, err error) error {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		object := ArchiveObject{Name: filepath.ToSlash(rel)}
		if d.IsDir() {
			object.Type = ArchiveDirectory
			return visit(object)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode().IsRegular():
			object.Type, object.Size = ArchiveRegular, info.Size()
			object.Open = func() (io.ReadCloser, error) { return os.Open(full) }
		case info.Mode()&os.ModeSymlink != 0:
			object.Type = ArchiveSymlink
			object.Linkname, err = os.Readlink(full)
			if err != nil {
				return err
			}
		default:
			object.Type, object.Detail = ArchiveUnsupported, "filesystem type "+info.Mode().Type().String()
		}
		return visit(object)
	})
	return "", err
}

type tarArchiveWalker struct {
	ctx              context.Context
	filename, prefix string
}

func (b *tarArchiveWalker) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	source, err := os.Open(b.filename)
	if err != nil {
		return "", err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("tar input %q is not a nonempty regular file", b.filename)
	}
	var magic [2]byte
	if _, err := source.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	var input io.Reader = source // Keep Seek for shallow plain-tar scans.
	if magic == [2]byte{0x1f, 0x8b} {
		gz, err := gzip.NewReader(source)
		if err != nil {
			return "", err
		}
		defer gz.Close()
		input = ContextReader{b.ctx, gz}
	}
	prefix := b.prefix
	if prefix != "" {
		prefix, err = tarutil.Path(prefix, true)
		if err != nil {
			return "", err
		}
	}
	reader := tar.NewReader(input)
	for {
		if err := b.ctx.Err(); err != nil {
			return "", err
		}
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read tar: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, err := tarutil.Path(h.Name, h.Typeflag == tar.TypeDir)
		if err != nil {
			return "", err
		}
		if prefix == "" {
			prefix = tarutil.DetectPrefix(name, h.Typeflag == tar.TypeDir)
		}
		name, err = tarutil.StripPrefix(name, prefix)
		if err != nil {
			return "", err
		}
		if name == "." && h.Typeflag != tar.TypeDir {
			return "", fmt.Errorf("tar member %q is a file at the repository root", h.Name)
		}
		object := ArchiveObject{Name: name, Size: h.Size, Linkname: h.Linkname}
		switch h.Typeflag {
		case tar.TypeDir:
			object.Type = ArchiveDirectory
		case tar.TypeReg, tar.TypeRegA, tar.TypeGNUSparse:
			object.Type = ArchiveRegular
			object.Open = func() (io.ReadCloser, error) { return io.NopCloser(reader), nil }
		case tar.TypeSymlink:
			object.Type = ArchiveSymlink
		case tar.TypeLink:
			object.Type = ArchiveHardlink
			target, err := tarutil.Path(h.Linkname, false)
			if err != nil {
				return "", err
			}
			object.Linkname, err = tarutil.StripPrefix(target, prefix)
			if err != nil {
				return "", err
			}
		default:
			object.Type, object.Detail = ArchiveUnsupported, fmt.Sprintf("tar member type %q", h.Typeflag)
		}
		if err := visit(object); err != nil {
			return "", err
		}
	}
	if err := tarutil.CheckPadding(ContextReader{b.ctx, input}, make([]byte, 256*1024)); err != nil {
		return "", err
	}
	after, err := source.Stat()
	if err != nil {
		return "", err
	}
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return "", errors.New("tar input changed while comparing")
	}
	if prefix == "" {
		prefix = "."
	}
	return prefix, nil
}

func (b *S3Backend) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	err := b.listPhysical("", func(name string, size *int64) error {
		if size == nil || *size < 0 {
			return fmt.Errorf("S3 object %q has no valid listed size", name)
		}
		object := ArchiveObject{Name: name, Type: ArchiveRegular, Size: *size}
		object.Open = func() (io.ReadCloser, error) {
			// Use the literal physical key, including misplaced objects. GetBlob
			// would normalize canonical fanout keys and omit those distinctions.
			key := b.prefix + name
			result, err := b.client.GetObject(b.ctx, &s3.GetObjectInput{Bucket: &b.bucket, Key: &key})
			if err != nil {
				return nil, s3ObjectError("get", name, err)
			}
			return result.Body, nil
		}
		return visit(object)
	})
	return "", err
}

func (b *readOnlyBackend) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	if walker, ok := b.Backend.(ArchiveWalker); ok {
		return walker.WalkArchive(visit)
	}
	return "", errors.New("storage backend does not support physical archive comparisons")
}
