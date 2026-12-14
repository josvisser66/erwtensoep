package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Materialize the POSIX checkpoints produced by tools/filegen-corpus.py.
// macOS bsdtar can normalize Unicode names on extraction. Use the original
// header names so that directory and tar inputs exercise identical path bytes.
func filegenTree(t *testing.T, filename string) string {
	t.Helper()
	root := t.TempDir()
	archive, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	gz, err := gzip.NewReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	r := tar.NewReader(gz)
	// The writer emits directories before their children and the regular
	// target before a hard link. Never create anything through a symlink.
	types := map[string]byte{".": tar.TypeDir}
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Clean(h.Name)
		if name == "." && h.Typeflag == tar.TypeDir {
			continue
		}
		_, seen := types[name]
		if !filepath.IsLocal(name) || seen || types[filepath.Dir(name)] != tar.TypeDir {
			t.Fatalf("invalid checkpoint path %q", h.Name)
		}
		p := filepath.Join(root, name)
		types[name] = h.Typeflag
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.Mkdir(p, 0700)
		case tar.TypeFifo:
			err = unix.Mkfifo(p, 0600)
		case tar.TypeSymlink:
			err = os.Symlink(h.Linkname, p)
		case tar.TypeLink:
			target := filepath.Clean(h.Linkname)
			if types[target] != tar.TypeReg {
				t.Fatalf("invalid checkpoint hard link %q -> %q", name, target)
			}
			err = os.Link(filepath.Join(root, target), p)
		case tar.TypeReg:
			err = filegenExtractFile(p, r, h.FileInfo().Mode())
		default:
			err = fmt.Errorf("unsupported checkpoint type %q", h.Typeflag)
		}
		if err != nil {
			t.Fatalf("creating %q: %v", name, err)
		}
		if h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeSymlink {
			stamp := unix.NsecToTimespec(h.ModTime.UnixNano())
			if err := unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{stamp, stamp}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Read the gzip checksum, also for a tar that ends before its gzip stream.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		t.Fatal(err)
	}
	return root
}

func filegenExtractFile(path string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}
