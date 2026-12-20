package fs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestPruneCollectAndDamagedBackup(t *testing.T) {
	b := storage.NewMemoryBackend()
	sb, _ := snapshotFixture(t, b, false)
	if err := sb.CreateSnapshot("pinned"); err != nil {
		t.Fatal(err)
	}
	orphan := "blocks/" + strings.Repeat("a", 64)
	if err := b.PutBlob(orphan, []byte("unused")); err != nil {
		t.Fatal(err)
	}
	sb.options.DryRun = true
	plan, err := sb.Collect()
	if err != nil || plan.Objects == 0 || plan.Bytes < 6 {
		t.Fatal(plan, err)
	}
	if ok, _ := storage.BlobExists(b, orphan); !ok {
		t.Fatal("preview deleted orphan")
	}
	sb.options.DryRun = false
	if _, err := sb.Collect(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := storage.BlobExists(b, orphan); ok {
		t.Fatal("orphan remains")
	}
	if _, err := sb.Prune(Retention{KeepLast: 1, KeepSnapshots: -1}); err != nil {
		t.Fatal(err)
	}
	if len(sb.Entries["team/notes"]) != 1 {
		t.Fatal("live versions not pruned")
	}
	old, err := sb.snapshotView("pinned")
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Entries["team/notes"]) != 2 {
		t.Fatal("pruned snapshot history")
	}
	if err := old.Verify(false); err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob(indexFiles["previous"], []byte("bad")); err != nil {
		t.Fatal(err)
	}
	if err := b.PutBlob(orphan, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Collect(); err == nil {
		t.Fatal("collected with ambiguous backup")
	}
	if ok, _ := storage.BlobExists(b, orphan); !ok {
		t.Fatal("deleted before validating all roots")
	}
}

func TestReplicaEncryptedAndRepair(t *testing.T) {
	raw := storage.NewMemoryBackend()
	sb, src := snapshotFixture(t, raw, false)
	if err := sb.CreateSnapshot("retained"); err != nil {
		t.Fatal(err)
	}
	dst := Options{ArchiveDir: t.TempDir(), Storage: storage.NewMemoryBackend(), Password: testRepositoryPassword("destination password"), Encrypt: true}
	if _, err := Replicate(dst, src); err != nil {
		t.Fatal(err)
	}
	dst.Encrypt = false
	key := "index/" + sb.segments[slot("entries", "other")]
	data, err := readRawObject(dst.Storage, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte(storage.CipherMagic)) {
		t.Fatal("stored replica segment as plaintext")
	}
	if err := dst.Storage.PutBlob(key, []byte("bad")); err != nil {
		t.Fatal(err)
	}
	if r, err := Heal(dst, src); err != nil || r.Segments != 1 {
		t.Fatal(r, err)
	}
	for id := range sb.Blocks {
		key := "blocks/" + id
		if err := dst.Storage.DeleteBlob(key); err != nil {
			t.Fatal(err)
		}
		if err := raw.PutBlob(key, []byte("bad donor")); err != nil {
			t.Fatal(err)
		}
		if _, err := Heal(dst, src); err == nil {
			t.Fatal("accepted bad donor")
		}
		if ok, _ := storage.BlobExists(dst.Storage, key); ok {
			t.Fatal("copied broken donor")
		}
		break
	}
}

type countedIndexStore struct {
	storage.Backend
	reads int
}

func (c *countedIndexStore) GetBlob(k string) (io.ReadCloser, error) {
	if strings.HasPrefix(k, "index/") {
		c.reads++
	}
	return c.Backend.GetBlob(k)
}
func TestIndexCacheAndDirectoryHints(t *testing.T) {
	b := storage.NewMemoryBackend()
	sb, o := snapshotFixture(t, b, false)
	for i := range 6 {
		if err := sb.CreateSnapshot(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	c := &countedIndexStore{Backend: b}
	o.Storage = c
	idx, err := OpenIndex(&o)
	if err != nil {
		t.Fatal(err)
	}
	c.reads = 0
	for range 3 {
		count := 0
		if err := idx.List("team/", func(name string, v Versions) error { count++; return nil }); err != nil || count != 1 {
			t.Fatal(err, count)
		}
	}
	if c.reads != 1 {
		t.Fatalf("wanted one matching partition, read %d", c.reads)
	}
	c.reads = 0
	records, err := History(o, "team/notes")
	if err != nil || len(records) != 2 || len(records[0].Snapshots) != 6 || c.reads != 2 {
		t.Fatal(records, c.reads, err)
	}
	cache := newCache(&Options{CacheBytes: 3})
	cache.put("a", []byte("a"))
	cache.put("b", []byte("bb"))
	cache.lookup("a")
	cache.put("c", []byte("cc"))
	if cache.bytes != 3 || cache.lookup("b") != nil || cache.lookup("a") == nil {
		t.Fatal("cache eviction")
	}
	o.CacheBytes = -1
	idx, err = OpenIndex(&o)
	if err != nil {
		t.Fatal(err)
	}
	c.reads = 0
	for range 2 {
		if _, err := idx.Lookup("other"); err != nil {
			t.Fatal(err)
		}
	}
	if c.reads != 2 {
		t.Fatal("disabled cache retained data")
	}
}

func TestModelLifecycle(t *testing.T) {
	random := rand.New(rand.NewSource(20261219))
	for _, single := range []bool{false, true} {
		o := Options{ArchiveDir: t.TempDir(), Storage: storage.NewMemoryBackend(), MaxSize: math.MaxInt64, SinglePass: single, SuperblockWriteThreshold: math.MaxInt64}
		if err := Initialize(o, 1); err != nil {
			t.Fatal(err)
		}
		current := make(map[string]string)
		snapshots := map[string]map[string]string{}
		for step := range 26 {
			sb := openTransactionTest(t, &o)
			name := fmt.Sprintf("team/%d", random.Intn(4))
			switch step % 7 {
			case 2:
				id := fmt.Sprintf("snap-%d", step)
				if err := sb.CreateSnapshot(id); err != nil {
					t.Fatal(err)
				}
				snapshots[id] = maps.Clone(current)
			case 4:
				if current[name] != "" {
					if _, err := sb.RemovePaths([]string{name}); err != nil {
						t.Fatal(err)
					}
					delete(current, name)
				}
			case 6:
				if _, err := sb.Prune(Retention{KeepLast: 1, KeepSnapshots: -1}); err != nil {
					t.Fatal(err)
				}
				if _, err := sb.Collect(); err != nil {
					t.Fatal(err)
				}
			default:
				value := fmt.Sprintf("value-%d", random.Intn(3))
				src := writeTestTar(t, ".tar.gz", []tarTestEntry{tarFile(name, "value-0"), tarFile(name, "value-1"), tarFile(name, value)})
				if _, n, err := sb.Merge(src); err != nil || n != 0 {
					t.Fatal(n, err)
				}
				current[name] = value
			}
			check := func(snapshot string, want map[string]string) {
				o2 := o
				o2.Snapshot = snapshot
				view := openTransactionTest(t, &o2)
				if len(view.Entries) != len(want) {
					t.Fatalf("step %d %s: %v want %v", step, snapshot, view.Entries, want)
				}
				for path, expected := range want {
					_, e := view.Entries[path].Latest()
					var dst bytes.Buffer
					if e == nil {
						t.Fatalf("lost %s", path)
					}
					if err := view.writeContent(&dst, e.(*RegularFile)); err != nil || dst.String() != expected {
						t.Fatalf("single=%v step=%d snapshot=%q path=%q got %q want %q: %v", single, step, snapshot, path, dst.String(), expected, err)
					}
				}
			}
			check("", current)
			for id, tree := range snapshots {
				check(id, tree)
			}
		}
	}
}

// Simulate process death after publishing the new root and before retiring
// old data. A fresh process must finish deletion, never roll publication back.
type exitAfterPublication struct{ *storage.LocalBackend }

func (b exitAfterPublication) PutBlob(key string, data []byte) error {
	if err := b.LocalBackend.PutBlob(key, data); err != nil {
		return err
	}
	if key == indexFiles["active"] {
		os.Exit(42)
	}
	return nil
}
func TestExitAfterPublication(t *testing.T) {
	const env = "ERWTENSOEP_TEST_AFTER_PUBLISH"
	if root := os.Getenv(env); root != "" {
		sb := openTransactionTest(t, &Options{ArchiveDir: root, Storage: exitAfterPublication{storage.NewLocalBackend(root)}})
		_, err := sb.RemovePaths([]string{"team/notes"})
		t.Fatalf("child did not stop at publication: %v", err)
	}
	root := t.TempDir()
	_, o := snapshotFixture(t, storage.NewLocalBackend(root), false)
	c := exec.Command(os.Args[0], "-test.run=^TestExitAfterPublication$")
	c.Env = append(os.Environ(), env+"="+root)
	data, err := c.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("%v %s", err, data)
	}
	if n, err := Recover(&o, ""); err != nil || n == 0 {
		t.Fatalf("recovery: %v %d", err, n)
	}
	sb := openTransactionTest(t, &o)
	if sb.Entries["team/notes"] != nil {
		t.Fatal("resurrected removed entries")
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	if n, err := Recover(&o, ""); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDestinationNameCollisions(t *testing.T) {
	out := t.TempDir()
	for _, pair := range [][]string{{"Docs/file", "docs/file"}, {"café", "cafe\u0301"}} {
		a, b := strings.Split(pair[0], "/")[0], strings.Split(pair[1], "/")[0]
		if err := os.WriteFile(filepath.Join(out, a), nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(out, b))
		if got := checkNames(out, pair); (got != nil) != (err == nil) {
			t.Fatalf("%q stat=%v check=%v", pair, err, got)
		}
	}
}

func BenchmarkMillionPathDirectoryHints(b *testing.B) {
	sb := newSuperblock(&Options{Storage: storage.NewMemoryBackend()})
	v := Versions{"x": &RegularFile{}}
	for i := range 1_000_000 {
		sb.Entries[fmt.Sprintf("d/%04d/%d", i%1000, i)] = v
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if len(sb.directoryHints()) != 1001 {
			b.Fatal("bad directory masks")
		}
	}
}
func BenchmarkHundredSnapshotTraversal(b *testing.B) {
	sb := newSuperblock(&Options{Storage: storage.NewMemoryBackend()})
	sb.Version = 1
	sb.snapshots = make(map[string]snapshotRecord)
	now := time.Now()
	for i := range 100 {
		sb.snapshots[fmt.Sprint(i)] = snapshotRecord{1, now, now, map[string]string{}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		visits := 0
		if err := sb.visitSnapshots(func(*Superblock) { visits++ }); err != nil || visits != 1 {
			b.Fatal(err, visits)
		}
	}
}
