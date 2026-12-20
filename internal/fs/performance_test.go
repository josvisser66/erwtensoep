package fs

import (
	"archive/tar"
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

// Many generations and paths often point at one large file. A shallow
// check needs object names only, so no large payload fixture is necessary.
func sharedIndex(b *testing.B, paths, blocks int) *Superblock {
	b.Helper()
	backend := storage.NewMemoryBackend()
	sb := newSuperblock(&Options{Storage: backend})
	blob := &Blob{Size: strconv.Itoa(blocks), size: int64(blocks)}
	for i := range blocks {
		id := fmt.Sprintf("%016x", i)
		sb.Blocks[id] = &Block{ID: id, Size: 1}
		blob.Blocks = append(blob.Blocks, id)
		if err := backend.PutBlob("blocks/"+id, nil); err != nil {
			b.Fatal(err)
		}
	}
	blob.ID = checkHash([]byte(strings.Join(blob.Blocks, "")))
	sb.Blobs[blob.ID] = blob
	if err := backend.PutBlob("blobs/"+blob.ID, nil); err != nil {
		b.Fatal(err)
	}
	for i := range paths {
		path := fmt.Sprintf("files/%08d", i)
		file := &RegularFile{Path: path, BlobID: blob.ID, FileStats: FileStats{Size: blob.Size, size: blob.size}}
		id := file.hash()
		sb.Entries[path] = Versions{id: file}
		if err := backend.PutBlob("entries/"+id, nil); err != nil {
			b.Fatal(err)
		}
	}
	return sb
}

func BenchmarkVerifyShared(b *testing.B) {
	sb := sharedIndex(b, 10000, 1024)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := sb.Verify(true); err != nil {
			b.Fatal(err)
		}
	}
}
func BenchmarkRemovePreview(b *testing.B) {
	sb := sharedIndex(b, 10000, 1024)
	sb.options.DryRun = true
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if n, err := sb.RemovePaths([]string{"files/00000000"}); err != nil || n != 1 {
			b.Fatalf("%d: %v", n, err)
		}
	}
}
func benchmarkTar(b *testing.B, files int) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := range files {
		if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("files/%08d", files-i), Typeflag: tar.TypeReg, Mode: 0600}); err != nil {
			b.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}
func BenchmarkTarScan(b *testing.B) {
	data := benchmarkTar(b, 10000)
	sb := newSuperblock(&Options{MaxSize: math.MaxInt64})
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := sb.scanTar(bytes.NewReader(data), false, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompareTar(b *testing.B) {
	file := filepath.Join(b.TempDir(), "input.tar")
	if err := os.WriteFile(file, benchmarkTar(b, 40000), 0600); err != nil {
		b.Fatal(err)
	}
	options := CompareOptions{Shallow: true, Left: storage.ArchiveWalkOptions{TarPrefix: "."}, Right: storage.ArchiveWalkOptions{TarPrefix: "."}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r, err := CompareArchives(file, file, options)
		if err != nil || !r.Equal() || r.Matched != 40000 {
			b.Fatalf("%+v: %v", r, err)
		}
	}
}

func BenchmarkBlockProcessing(b *testing.B) {
	data := bytes.Repeat([]byte("abcd"), BlockSize/4)
	for _, dedup := range []bool{false, true} {
		b.Run(fmt.Sprintf("dedup=%t", dedup), func(b *testing.B) {
			sb := newSuperblock(&Options{Storage: storage.NewMemoryBackend()})
			file := &RegularFile{FileStats: FileStats{size: BlockSize, Size: strconv.Itoa(BlockSize)}}
			id := checkHash(data)
			if dedup {
				sb.Blocks[id] = &Block{ID: id, Size: BlockSize}
			}
			b.SetBytes(BlockSize)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := file.readBlob(sb, bytes.NewReader(data), sb.Blocks); err != nil {
					b.Fatal(err)
				}
				if !dedup {
					delete(sb.Blocks, id)
					if err := sb.storage.DeleteBlob("blocks/" + id); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func BenchmarkStatsS3(b *testing.B) {
	b.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	b.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	b.Setenv("AWS_SESSION_TOKEN", "")
	server := s3test.New(b)
	remote, err := storage.NewS3Backend("s3://bucket/test", server.URL, "test-region-1")
	if err != nil {
		b.Fatal(err)
	}
	sb := sharedIndex(b, 1000, 20)
	sb.storage = remote
	for id := range sb.Blocks {
		if err := remote.PutBlob("blocks/"+id, []byte("x")); err != nil {
			b.Fatal(err)
		}
	}
	start := len(server.Requests())
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if stats, err := sb.Stats(); err != nil || stats.StoredBytes != 20 {
			b.Fatalf("%+v: %v", stats, err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(len(server.Requests())-start)/float64(b.N), "requests/op")
}

func BenchmarkLargeIndex(b *testing.B) {
	sb := sharedIndex(b, 10000, 1024)
	data, err := sb.encodeIndex()
	if err != nil {
		b.Fatal(err)
	}
	if err := sb.storage.PutBlob(sb.sbFile, data); err != nil {
		b.Fatal(err)
	}
	b.Run("load", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := loadSuperblock(sb.options); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("save", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := sb.encodeIndex(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
