package storage

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"josvisser.nl/erwtensoep/internal/tarutil"
)

func Packed(kind string) bool { return kind == "tar" || kind == "tgz" || kind == "zip" }

// The owner may close a packed backend early. Context-scoped copies share
// this descriptor. Neither format ever extracts member names to disk.
func (b *TarBackend) Close() error {
	if b.backing != nil {
		return b.backing.Close()
	}
	return nil
}

func openPacked(loc RepositoryLocation, opts TarOptions) (out *TarBackend, result error) {
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	if err := opts.Context.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(loc.Path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("packed repository requires a regular file")
	}
	src, err := os.Open(loc.Path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if out == nil || out.backing != src {
			_ = src.Close()
		}
	}()
	b := &TarBackend{filename: loc.Path, info: info, ctx: opts.Context, members: make(map[string]tarObject)}
	if loc.Backend == "zip" {
		b.backing = src
		_, err = walkZip(src, info.Size(), opts, func(obj ArchiveObject) error {
			if _, ok := b.members[obj.Name]; ok {
				return fmt.Errorf("duplicate ZIP path %q", obj.Name)
			}
			member := tarObject{kind: tar.TypeReg, size: obj.Size, open: obj.Open}
			if obj.Type == ArchiveDirectory {
				member.kind = tar.TypeDir
			}
			b.members[obj.Name] = member
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		// Gzip is sequential. Spool privately once for seekable reads and check
		// the entire gzip trailer before making the first object visible.
		gz, err := gzip.NewReader(src)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		tmp, err := os.CreateTemp("", ".erwtensoep-tar-*")
		if err != nil {
			return nil, err
		}
		defer func() {
			if out == nil {
				_ = tmp.Close()
			}
		}()
		// Unlink before the first decompressed byte, including on a hard
		// process stop or a disk-full error partway through the stream.
		if err := os.Remove(tmp.Name()); err != nil {
			return nil, err
		}
		if _, err := io.Copy(tmp, ContextReader{opts.Context, gz}); err != nil {
			return nil, err
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		_, err = b.indexTar(tmp, opts)
		if err != nil {
			return nil, err
		}

		b.backing = tmp
	}
	if err := b.unchanged(); err != nil {
		return nil, err
	}
	if opts.Context.Done() != nil {
		context.AfterFunc(opts.Context, func() { _ = b.Close() })
	}
	return b, nil
}

type zipWalker struct {
	filename string
	options  TarOptions
}

func (w *zipWalker) WalkArchive(visit func(ArchiveObject) error) (string, error) {
	f, err := os.Open(w.filename)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	prefix, err := walkZip(f, info.Size(), w.options, visit)
	if err != nil {
		return "", err
	}
	return prefix, (&TarBackend{filename: w.filename, info: info}).unchanged()
}

func walkZip(src io.ReaderAt, size int64, opts TarOptions, visit func(ArchiveObject) error) (string, error) {
	z, err := zip.NewReader(src, size)
	if err != nil {
		return "", err
	}
	prefix := opts.Prefix
	if prefix != "" {
		prefix, err = tarutil.Path(prefix, true)
		if err != nil {
			return "", err
		}
	}
	for _, file := range z.File {
		if err := opts.Context.Err(); err != nil {
			return "", err
		}
		dir := file.FileInfo().IsDir()
		if !dir && !file.Mode().IsRegular() || file.UncompressedSize64 > math.MaxInt64 {
			return "", fmt.Errorf("unsupported ZIP member %q", file.Name)
		}
		name, err := tarutil.Path(file.Name, dir)
		if err != nil {
			return "", err
		}
		if prefix == "" {
			prefix = tarutil.DetectPrefix(name, dir)
		}
		name, err = tarutil.StripPrefix(name, prefix)
		if err != nil {
			return "", err
		}
		if name == "." && !dir {
			return "", fmt.Errorf("ZIP file at repository root %q", file.Name)
		}
		obj := ArchiveObject{Name: name, Size: int64(file.UncompressedSize64), Type: ArchiveRegular, Open: file.Open}
		if dir {
			obj.Type = ArchiveDirectory
			obj.Open = nil
		}
		if err := visit(obj); err != nil {
			return "", err
		}
	}
	return prefix, nil
}
