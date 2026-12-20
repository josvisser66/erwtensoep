package fs

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Check that blocks start reaching storage before the next header is read,
// without a seekable input or a second copy of the stream.
func TestMergeTarSinglePassStreamsBeforeEOF(t *testing.T) {
	sb, opts := newTarArchive(t)
	opts.SuperblockWriteThreshold = 1
	payload := strings.Repeat("a", BlockSize)
	raw := tarTestBytes(t, []tarTestEntry{
		tarFile("skip", payload+"discard"), tarFile("keep", payload+"retain"),
		tarLink("alias", "keep", tar.TypeLink), tarFile(".erwtensoep", "skip\n.erwtensoep\n"),
	}, false)
	// Header, full block, seven-byte tail and its tar padding.
	firstEnd := 512 + BlockSize + 512
	reader := io.MultiReader(bytes.NewReader(raw[:firstEnd]), &checkTarStream{
		Reader: bytes.NewReader(raw[firstEnd:]),
		check: func() {
			if len(sb.Blocks)+len(sb.Blobs)+len(sb.Entries) != 0 {
				t.Fatal("published a partial source")
			}
			objects := snapshotObjects(t, opts.Storage)
			if len(objects) != 2 || objects[blobKey("blocks", checkHash([]byte(payload)))] == nil {
				t.Fatalf("expected only two staged blocks, got %d objects", len(objects))
			}
		},
	})
	if n, err := mergeTestStream(sb, reader, false); err != nil || n != 2 {
		t.Fatalf("single pass: %d, %v", n, err)
	}
	if len(sb.Blocks) != 2 || len(sb.Blobs) != 1 || len(sb.Entries) != 2 || sb.Entries["skip"] != nil {
		t.Fatal("unexpected retained objects")
	}
	if err := sb.Write(); err != nil {
		t.Fatal(err)
	}
	checkMergedRepo(t, *opts)
}

type checkTarStream struct {
	io.Reader
	check func()
}

func (r *checkTarStream) Read(p []byte) (int, error) {
	if r.check != nil {
		r.check()
		r.check = nil
	}
	return r.Reader.Read(p)
}

type tarWriteBackend struct {
	storage.Backend
	beforeWrite func(string) error
}

func (b *tarWriteBackend) PutBlob(key string, data []byte) error {
	if err := b.beforeWrite(key); err != nil {
		return err
	}
	return b.Backend.PutBlob(key, data)
}

func TestMergeTarSinglePassRollback(t *testing.T) {
	for _, failure := range []string{"interrupt", "entry write", "bad checksum", "bad link"} {
		t.Run(failure, func(t *testing.T) {
			sb, opts := newTarArchive(t)
			opts.SinglePass = true
			opts.SuperblockWriteThreshold = 1
			if _, _, err := sb.Merge(writeTestTar(t, ".tar", []tarTestEntry{tarFile("original", "existing")})); err != nil {
				t.Fatal(err)
			}
			if err := sb.Write(); err != nil {
				t.Fatal(err)
			}
			// A matching, unindexed block left by an earlier import is also
			// outside the set of objects that this operation may remove.
			newCheckFixture(t, opts.Storage).block("orphan")
			before := snapshotObjects(t, opts.Storage)
			beforeBytes := sb.bytesWritten
			var cancel context.CancelFunc
			opts.Context, cancel = context.WithCancel(context.Background())
			defer cancel()
			var writes int
			injected := errors.New("entry write failed")
			sb.storage = &tarWriteBackend{Backend: opts.Storage, beforeWrite: func(key string) error {
				writes++
				if key == sb.sbFile || key == sb.sbFile+".bak" {
					t.Fatal("wrote an index before the tar succeeded")
				}
				if failure == "interrupt" {
					cancel()
				}
				if failure == "entry write" && strings.HasPrefix(key, "entries/") {
					return injected
				}
				return nil
			}}
			entries := []tarTestEntry{tarFile("duplicate", "existing"), tarFile("reused", "orphan"), tarFile("new", "fresh")}
			if failure == "bad link" {
				entries = append(entries, tarLink("broken", "missing", tar.TypeLink))
			}
			raw := tarTestBytes(t, entries, true)
			if failure == "bad checksum" {
				raw[len(raw)-8] ^= 1
			}
			n, err := mergeTestStream(sb, shortTarReader{bytes.NewReader(raw)}, true)
			if err == nil || n != 0 || writes == 0 || (failure == "entry write" && !errors.Is(err, injected)) {
				t.Fatalf("expected failed import after staging, got %d changes, %d writes, %v", n, writes, err)
			}
			if len(sb.Entries) != 1 || sb.Entries["original"] == nil || len(sb.Blobs) != 1 || len(sb.Blocks) != 1 || sb.bytesWritten != beforeBytes {
				t.Fatal("failed source changed the working index or checkpoint count")
			}
			if !reflect.DeepEqual(before, snapshotObjects(t, opts.Storage)) {
				t.Fatal("failed source changed stored objects")
			}
		})
	}
}

func mergeTestStream(sb *Superblock, r io.Reader, compressed bool) (int, error) {
	n, _, err := sb.runMerge(func(w *Superblock) (int, int, error) {
		n, err := w.mergeTarSinglePass(r, compressed)
		return n, 0, err
	})
	return n, err
}
