package storage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type backendTarMember struct {
	name, data, link string
	kind             byte
}

func backendTarBytes(t *testing.T, members ...backendTarMember) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, m := range members {
		if m.kind == 0 {
			m.kind = tar.TypeReg
		}
		h := &tar.Header{Name: m.name, Typeflag: m.kind, Size: int64(len(m.data)), Linkname: m.link, Mode: 0600}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func writeBackendTar(t *testing.T, data []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "repo.tar")
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestTarBackendReadListInspectAndReadOnly(t *testing.T) {
	for _, prefix := range []string{"./", "renamed/"} {
		t.Run(prefix, func(t *testing.T) {
			data := backendTarBytes(t,
				backendTarMember{name: prefix, kind: tar.TypeDir},
				backendTarMember{name: prefix + "superblock.json.gz", data: "index"},
				backendTarMember{name: prefix + "blocks/0000/1111/2222/3333", data: "abc"},
				backendTarMember{name: prefix + "blocks/0000/1111/2222/4444", link: prefix + "blocks/0000/1111/2222/5555", kind: tar.TypeLink},
				backendTarMember{name: prefix + "blocks/0000/1111/2222/5555", link: prefix + "blocks/0000/1111/2222/3333", kind: tar.TypeLink},
				backendTarMember{name: prefix + "blobs/0000/1111/2222/3333", data: "descriptor"},
				backendTarMember{name: prefix + "entries/0000/1111/2222/3333", link: "/outside", kind: tar.TypeSymlink},
				backendTarMember{name: prefix + "blocks/invalid", data: "odd layout"},
				backendTarMember{name: prefix + "blocks-old/file", data: "unrelated"},
			)
			filename := writeBackendTar(t, data)
			b, err := NewTarBackend(filename, TarOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !IsReadOnly(b) {
				t.Fatal("tar backend is writable")
			}
			for _, key := range []string{"blocks/0000111122223333", "blocks/0000111122224444", "blocks/0000111122225555"} {
				r, err := b.GetBlob(key)
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(r)
				if err := errors.Join(err, r.Close()); err != nil || string(got) != "abc" {
					t.Fatalf("%s: %q, %v", key, got, err)
				}
				if n, err := BlobSize(b, key); err != nil || n != 3 {
					t.Fatalf("size %d, %v", n, err)
				}
			}
			// Concurrent readers have independent offsets and cannot read padding or the next member.
			r1, err := b.GetBlob("superblock.json.gz")
			if err != nil {
				t.Fatal(err)
			}
			defer r1.Close()
			r2, err := b.GetBlob("blobs/0000111122223333")
			if err != nil {
				t.Fatal(err)
			}
			defer r2.Close()
			one := make([]byte, 1)
			if _, err := io.ReadFull(r1, one); err != nil {
				t.Fatal(err)
			}
			second, err := io.ReadAll(r2)
			if err != nil || string(second) != "descriptor" {
				t.Fatalf("second: %q %v", second, err)
			}
			first, err := io.ReadAll(r1)
			if err != nil || string(one)+string(first) != "index" {
				t.Fatalf("first: %q %v", first, err)
			}
			var keys []string
			if err := b.ListBlobs("blocks/", func(k string) error { keys = append(keys, k); return nil }); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(keys, []string{"blocks/0000111122223333", "blocks/0000111122224444", "blocks/0000111122225555"}) {
				t.Fatal(keys)
			}
			inventory, err := b.InspectArchive()
			if err != nil || len(inventory.Objects) != 4 || !reflect.DeepEqual(inventory.InvalidPaths, []string{"blocks/invalid", "entries/0000/1111/2222/3333"}) {
				t.Fatalf("%+v %v", inventory, err)
			}
			if _, err := b.GetBlob("entries/0000111122223333"); err == nil {
				t.Fatal("followed symlink")
			}
			if _, err := b.GetBlob("missing"); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for _, key := range []string{"../outside", "/outside", "a/../outside", "a\\b"} {
				if _, err := b.GetBlob(key); !errors.Is(err, os.ErrInvalid) {
					t.Fatalf("unsafe key %q: %v", key, err)
				}
			}
			for _, err := range []error{b.PutBlob("new", []byte("x")), b.DeleteBlob("superblock.json.gz"), b.RemoveInvalidArchivePath("blocks/invalid")} {
				if !errors.Is(err, ErrReadOnly) {
					t.Fatal(err)
				}
			}
			if _, err := b.PruneEmptyArchiveDirs(); !errors.Is(err, ErrReadOnly) {
				t.Fatal(err)
			}
			if after, err := os.ReadFile(filename); err != nil || !bytes.Equal(after, data) {
				t.Fatal("changed tar", err)
			}
		})
	}
}

func TestTarBackendRejectsMalformedAndChangedSources(t *testing.T) {
	valid := backendTarBytes(t, backendTarMember{name: "file", data: strings.Repeat("x", 2048)})
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write(valid)
	_ = gz.Close()
	for name, data := range map[string][]byte{
		"empty": nil, "truncated header": valid[:200], "truncated payload": valid[:900],
		"gzip": compressed.Bytes(), "trailing data": append(bytes.Clone(valid), 'x'),
		"absolute":          backendTarBytes(t, backendTarMember{name: "/file"}),
		"parent":            backendTarBytes(t, backendTarMember{name: "repo/../file"}),
		"outside prefix":    backendTarBytes(t, backendTarMember{name: "repo/file"}, backendTarMember{name: "other/file"}),
		"duplicate":         backendTarBytes(t, backendTarMember{name: "file"}, backendTarMember{name: "./file"}),
		"missing hard link": backendTarBytes(t, backendTarMember{name: "link", kind: tar.TypeLink, link: "missing"}),
		"cyclic hard link":  backendTarBytes(t, backendTarMember{name: "link", kind: tar.TypeLink, link: "link"}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewTarBackend(writeBackendTar(t, data), TarOptions{}); err == nil {
				t.Fatal("accepted invalid tar")
			}
		})
	}
	filename := writeBackendTar(t, valid)
	b, err := NewTarBackend(filename, TarOptions{})
	if err != nil {
		t.Fatal(err)
	}
	replacement := filename + ".new"
	if err := os.WriteFile(replacement, valid, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, b.info.ModTime(), b.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, filename); err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetBlob("file"); err == nil || !strings.Contains(err.Error(), "changed since indexing") {
		t.Fatal(err)
	}
	if err := b.ListBlobs("", func(string) error { return nil }); err == nil {
		t.Fatal("listed replaced tar")
	}
}

func TestTarBackendExplicitPrefixAndSelection(t *testing.T) {
	filename := writeBackendTar(t, backendTarBytes(t, backendTarMember{name: "outer/inner/file", data: "data"}))
	b, err := NewTarBackend(filename, TarOptions{Prefix: "outer/inner"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := b.BlobSize("file"); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	if !IsTarArchive(filename) || !IsTarArchive(filename+".gz") || IsTarArchive("s3://bucket/file.tar") {
		t.Fatal("wrong backend selection")
	}
	directory := filepath.Join(t.TempDir(), "directory.tar")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if IsTarArchive(directory) {
		t.Fatal("directory selected tar storage")
	}
}
