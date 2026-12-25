package fs

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
)

type firstBlockStore struct {
	storage.Backend
	reads []string
}

func (s *firstBlockStore) GetBlob(key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, "blocks/") {
		s.reads = append(s.reads, key)
	}
	return s.Backend.GetBlob(key)
}

func TestReadFirstBlock(t *testing.T) {
	// This fixture has a short, repeated, non-final block. Reading up to
	// BlockSize from the file stream would incorrectly fetch it twice.
	src, dst := migrationSource(t), migrationDestination(t)
	if _, err := MigrateRepository(dst, *src.opts); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []Options{*src.opts, dst} {
		store := &firstBlockStore{Backend: opts.Storage}
		opts.Storage, opts.ReadOnly = store, true
		idx, err := OpenIndex(&opts)
		if err != nil {
			t.Fatal(err)
		}
		v, err := idx.Lookup("a/two")
		if err != nil {
			t.Fatal(err)
		}
		_, entry := v.Latest()
		file := entry.(*RegularFile)
		got, err := idx.ReadFirstBlock(file)
		if err != nil || string(got) != "ab" || len(store.reads) != 1 {
			t.Fatalf("first block %q, reads %v, error %v", got, store.reads, err)
		}
		if err := store.PutBlob(store.reads[0], []byte("broken")); err != nil {
			t.Fatal(err)
		}
		if data, err := idx.ReadFirstBlock(file); err == nil || data != nil {
			t.Fatalf("corrupt block exposed %q, error %v", data, err)
		}
	}
}

type trackedBackend struct {
	storage.Backend
	opens, closes int
}

func (b *trackedBackend) GetBlob(key string) (io.ReadCloser, error) {
	r, err := b.Backend.GetBlob(key)
	if err != nil {
		return nil, err
	}
	b.opens++
	return &trackedReader{ReadCloser: r, backend: b}, nil
}

type trackedReader struct {
	io.ReadCloser
	backend *trackedBackend
}

func (r *trackedReader) Close() error {
	r.backend.closes++
	return r.ReadCloser.Close()
}

func TestOpenRegularFileStreamsAndClosesBlocks(t *testing.T) {
	backend := &trackedBackend{Backend: storage.NewMemoryBackend()}
	sb := newSuperblock(&Options{Storage: backend})
	first, second := bytes.Repeat([]byte("a"), BlockSize), []byte("last block\x00\xff")
	for id, data := range map[string][]byte{"first": first, "second": second} {
		if err := sb.dataWrite(sb.blocksDir, id, data); err != nil {
			t.Fatal(err)
		}
	}
	sb.Blobs["file"] = &Blob{Blocks: []string{"first", "second"}}
	file := &RegularFile{BlobID: "file"}
	r, err := sb.OpenRegularFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if backend.opens != 0 {
		t.Fatal("opened blocks before the first read")
	}
	prefix := make([]byte, 7)
	if _, err := io.ReadFull(r, prefix); err != nil {
		t.Fatal(err)
	}
	if backend.opens != 1 {
		t.Fatalf("opened %d blocks for a partial read", backend.opens)
	}
	if err := r.Close(); err != nil || backend.closes != 1 {
		t.Fatalf("early close: closed %d blocks, err %v", backend.closes, err)
	}
	if _, err := r.Read(prefix); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
	if err := r.Close(); err != nil || backend.closes != 1 {
		t.Fatalf("repeated close: closed %d blocks, err %v", backend.closes, err)
	}
	r, err = sb.OpenRegularFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, append(first, second...)) {
		t.Fatalf("streamed data mismatch: length %d, err %v", len(got), err)
	}
	if err := r.Close(); err != nil || backend.opens != backend.closes {
		t.Fatalf("open/close imbalance: %d/%d, err %v", backend.opens, backend.closes, err)
	}
}

func TestOpenRegularFileEmptyMissingAndCorrupt(t *testing.T) {
	backend := &trackedBackend{Backend: storage.NewMemoryBackend()}
	sb := newSuperblock(&Options{Storage: backend})
	if _, err := sb.OpenRegularFile(&RegularFile{BlobID: "missing"}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing blob: %v", err)
	}
	sb.Blobs["empty"] = &Blob{}
	sb.Blobs["missing-block"] = &Blob{Blocks: []string{"missing"}}
	sb.Blobs["bad-header"] = &Blob{Blocks: []string{"bad"}}
	sb.Blobs["truncated"] = &Blob{Blocks: []string{"truncated"}}
	if err := backend.PutBlob("blocks/bad", []byte("not gzip")); err != nil {
		t.Fatal(err)
	}
	if err := sb.dataWrite(sb.blocksDir, "truncated", []byte("data")); err != nil {
		t.Fatal(err)
	}
	raw, err := backend.Backend.GetBlob("blocks/truncated")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(raw)
	if err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if err := backend.PutBlob("blocks/truncated", data[:len(data)-4]); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"empty", "missing-block", "bad-header", "truncated"} {
		t.Run(id, func(t *testing.T) {
			r, err := sb.OpenRegularFile(&RegularFile{BlobID: id})
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(r)
			r.Close()
			if id == "empty" {
				if err != nil || len(data) != 0 {
					t.Fatalf("empty file: %q, %v", data, err)
				}
			} else if err == nil {
				t.Fatal("expected read error")
			}
			if backend.opens != backend.closes {
				t.Fatalf("leaked block reader: %d opens, %d closes", backend.opens, backend.closes)
			}
		})
	}
}

func TestOpenRegularFileAtSkipsEarlierBlocks(t *testing.T) {
	backend := &trackedBackend{Backend: storage.NewMemoryBackend()}
	sb := newSuperblock(&Options{Storage: backend})
	file := &RegularFile{BlobID: "file"}
	sb.Blobs["file"] = &Blob{Blocks: []string{"earlier", "last"}}
	sb.Blocks["earlier"] = &Block{Size: 10}
	sb.Blocks["last"] = &Block{Size: 4}
	if err := sb.dataWrite(sb.blocksDir, "last", []byte("last")); err != nil {
		t.Fatal(err)
	}
	for offset, want := range map[int64]string{10: "last", 11: "ast", 14: ""} {
		r, err := sb.OpenRegularFileAt(file, offset)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err := errors.Join(err, r.Close()); err != nil || string(got) != want {
			t.Fatalf("offset %d: %q, %v", offset, got, err)
		}
	}
	for _, offset := range []int64{-1, 15} {
		if _, err := sb.OpenRegularFileAt(file, offset); err == nil {
			t.Fatalf("accepted offset %d", offset)
		}
	}
	if backend.opens != 2 || backend.closes != 2 {
		t.Fatalf("range reads opened/closed %d/%d blocks", backend.opens, backend.closes)
	}
}
