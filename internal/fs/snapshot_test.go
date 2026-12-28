package fs

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/archiveformat"
	"josvisser.nl/erwtensoep/internal/storage"
)

func testRepositoryPassword(password string) storage.Password {
	return func(bool) ([]byte, error) { return []byte(password), nil }
}

func snapshotFixture(t *testing.T, b storage.Backend, encrypted bool) (*Superblock, Options) {
	t.Helper()
	o := Options{Storage: b, ArchiveDir: t.TempDir(), MaxSize: math.MaxInt64, SuperblockWriteThreshold: math.MaxInt64, Workers: 3, Encrypt: encrypted}
	if encrypted {
		o.Password = testRepositoryPassword("archive secret")
	}
	sb, err := GetSuperblock(&o)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SelectVersion(1); err != nil {
		t.Fatal(err)
	}
	file := writeTestTar(t, ".tar", []tarTestEntry{
		tarFile("team/notes", "old version"), tarFile("team/notes", "new version"),
		tarFile("other", "new version"), tarLink("alias", "team/notes", tar.TypeSymlink),
	})
	if n, f, err := sb.Merge(file); err != nil || n != 4 || f != 0 {
		t.Fatalf("fixture %d/%d: %v", n, f, err)
	}
	return sb, o
}

func TestSnapshotRetentionAndReadOnly(t *testing.T) {
	t.Parallel()
	b := storage.NewMemoryBackend()
	sb, opts := snapshotFixture(t, b, false)
	orig, err := GetSuperblock(&opts)
	if err != nil {
		t.Fatal(err)
	}
	before := sb.objectKeys()
	gen := sb.Generation
	for _, name := range []string{"", "..", "x/y", "\\", "bad\nname", " bad", strings.Repeat("x", 256)} {
		if err := sb.CreateSnapshot(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if err := sb.CreateSnapshot("first"); err != nil {
		t.Fatal(err)
	}
	if err := orig.CreateSnapshot("stale"); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale writer: %v", err)
	}
	if err := sb.CreateSnapshot("first"); err == nil {
		t.Fatal("overwrote a snapshot")
	}
	if err := sb.DeleteSnapshot("missing"); err == nil {
		t.Fatal("accepted missing name")
	}
	if got := sb.Snapshots(); len(got) != 1 || got[0].Generation != gen || got[0].Created.IsZero() {
		t.Fatalf("catalog: %+v", got)
	}
	if !maps.Equal(before, sb.objectKeys()) {
		t.Fatal("snapshot changed the live object graph")
	}
	if err := sb.MovePath("team/notes", "renamed", false); err != nil {
		t.Fatal(err)
	}
	if err := sb.CreateSnapshot("second"); err != nil {
		t.Fatal(err)
	}
	// Moving back to an earlier name must reuse the pinned descriptor.
	if err := sb.MovePath("other", "renamed-other", false); err != nil {
		t.Fatal(err)
	}
	if err := sb.MovePath("renamed-other", "other", false); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Remove([]string{"*"}); err != nil {
		t.Fatal(err)
	}
	if len(sb.Entries) != 0 {
		t.Fatalf("live entries: %v", sb.Entries)
	}
	checkMergedRepo(t, opts)
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	history := opts
	history.Snapshot = "first"
	view, err := GetSuperblock(&history)
	if err != nil {
		t.Fatal(err)
	}
	if !view.ReadOnly() || view.Generation != gen || len(view.Entries["team/notes"]) != 2 || len(view.Entries) != 3 {
		t.Fatalf("historical view: %+v", view.Snapshots())
	}
	if _, err := view.RemovePaths([]string{"other"}); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatalf("snapshot write: %v", err)
	}
	if err := view.DeleteSnapshot("first"); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatalf("snapshot deletion from view: %v", err)
	}
	out := t.TempDir()
	if _, err := view.Restore([]string{"team/notes"}, out); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(out, "team/notes")); err != nil || string(data) != "new version" {
		t.Fatalf("restore: %q %v", data, err)
	}
	if err := RebuildSuperblock(&opts); err != nil {
		t.Fatal(err)
	}
	candidate, err := readRawObject(b, "rebuilt_superblock.json")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := archiveformat.DecodeIndex(bytes.NewReader(candidate), true)
	if err != nil || len(idx.Segments) != 1 || idx.Segments[snapshotSlot] == "" {
		t.Fatalf("candidate resurrected live paths or lost snapshots: %+v %v", idx, err)
	}
	if err := sb.DeleteSnapshot("first"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenIndex(&history); err == nil {
		t.Fatal("deleted snapshot still resolves")
	}
	history.Snapshot = "second"
	view, err = GetSuperblock(&history)
	if err != nil || len(view.Entries["renamed"]) != 2 {
		t.Fatalf("second snapshot: %v", err)
	}
	if err := view.Verify(false); err != nil {
		t.Fatal(err)
	}
	if err := sb.DeleteSnapshot("second"); err != nil {
		t.Fatal(err)
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	checkMergedRepo(t, opts)
	for key := range before {
		if exists, err := storage.BlobExists(b, key); err != nil || exists {
			t.Fatalf("last release left %s: %v", key, err)
		}
	}
}

func TestSnapshotPublicationAndDamage(t *testing.T) {
	t.Parallel()
	b := &failingRemovalBackend{Backend: storage.NewMemoryBackend()}
	sb, o := snapshotFixture(t, b, false)
	before := snapshotObjects(t, b)
	// The backup is intentionally durable before the attempted root publish.
	before[sb.sbFile+".bak"] = before[sb.sbFile]
	b.writeErr = errors.New("publication failed")
	if err := sb.CreateSnapshot("bad"); !errors.Is(err, b.writeErr) {
		t.Fatalf("create: %v", err)
	}
	if len(sb.Snapshots()) != 0 || !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatal("failed creation changed storage")
	}
	b.writeErr = nil
	if err := sb.CreateSnapshot("safe"); err != nil {
		t.Fatal(err)
	}
	if n, err := sb.RemovePaths([]string{"team/notes", "other", "alias"}); n != 3 || err != nil {
		t.Fatalf("remove: %d %v", n, err)
	}
	b.writeErr = errors.New("cannot publish deletion")
	if err := sb.DeleteSnapshot("safe"); !errors.Is(err, b.writeErr) {
		t.Fatalf("delete: %v", err)
	}
	if err := sb.Verify(false); err != nil {
		t.Fatal(err)
	}
	b.writeErr = nil
	if err := b.DeleteBlob("blocks/" + archiveformat.BlockID(1, []byte("old version"))); err != nil {
		t.Fatal(err)
	}
	if err := sb.Verify(false); !errors.Is(err, ErrVerification) {
		t.Fatalf("lost historical block undetected: %v", err)
	}
	report, err := CheckArchive(&o, nil)
	if err != nil || len(report.Issues) == 0 || report.Repair() == nil {
		t.Fatalf("damaged history silently repaired: %v", err)
	}
	if err := b.DeleteBlob(catalogPrefix + sb.segments[snapshotSlot]); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSuperblock(&o); err == nil {
		t.Fatal("ignored missing snapshot catalog")
	}
	if _, err := CheckArchive(&o, nil); err == nil {
		t.Fatal("accepted missing catalog during repair")
	}
}

func TestSnapshotMissingManifestStopsRepair(t *testing.T) {
	t.Parallel()
	b := storage.NewMemoryBackend()
	sb, o := snapshotFixture(t, b, false)
	if err := sb.CreateSnapshot("saved"); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.RemovePaths([]string{"other"}); err != nil {
		t.Fatal(err)
	}
	for _, damage := range []string{"missing", "corrupt"} {
		if damage == "missing" {
			if err := b.DeleteBlob(sb.sbFile); err != nil {
				t.Fatal(err)
			}
		} else if err := b.PutBlob(sb.sbFile, []byte("bad manifest")); err != nil {
			t.Fatal(err)
		}
		before := snapshotObjects(t, b)
		if _, err := CheckArchive(&o, nil); err == nil {
			t.Errorf("%s root allowed fsck to reimport historical paths", damage)
		}
		if err := RebuildSuperblock(&o); err == nil {
			t.Errorf("%s root allowed rebuild", damage)
		}
		if !reflect.DeepEqual(before, snapshotObjects(t, b)) {
			t.Fatal("changed stored history")
		}
	}
}

func TestSnapshotSharedDamageBlocksRepair(t *testing.T) {
	t.Parallel()
	b := storage.NewMemoryBackend()
	sb, o := snapshotFixture(t, b, false)
	if err := sb.CreateSnapshot("saved"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBlob("blocks/" + archiveformat.BlockID(1, []byte("new version"))); err != nil {
		t.Fatal(err)
	}
	before := snapshotObjects(t, b)
	report, err := CheckArchive(&o, nil)
	if err != nil || len(report.Issues) == 0 || report.Repair() == nil {
		t.Fatalf("unsafe repair of damaged shared block: %v", err)
	}
	if !reflect.DeepEqual(before, snapshotObjects(t, b)) {
		t.Fatal("repair damaged shared snapshot")
	}
}

func TestEncryptedRepositoryMissingHeader(t *testing.T) {
	b := storage.NewMemoryBackend()
	sb, o := snapshotFixture(t, b, true)
	// Without the root or key, individual objects must still stop a repair.
	for _, key := range []string{storage.EncryptionHeader, sb.sbFile} {
		if err := b.DeleteBlob(key); err != nil {
			t.Fatal(err)
		}
	}
	o.Storage, o.Encrypt, o.Password = b, false, nil
	if _, err := CheckArchive(&o, nil); !errors.Is(err, storage.ErrEncrypted) {
		t.Fatalf("unsafe scan of ciphertext: %v", err)
	}
}

func TestEncryptedRepositoryRecovery(t *testing.T) {
	for _, kind := range []string{"local", "s3"} {
		t.Run(kind, func(t *testing.T) {
			var b storage.Backend
			if kind == "local" {
				b = storage.NewLocalBackend(t.TempDir())
			} else {
				_, b = transactionS3(t)
			}
			sb, o := snapshotFixture(t, b, true)
			if err := sb.CreateSnapshot("historical"); err != nil {
				t.Fatal(err)
			}
			if _, err := sb.RemovePaths([]string{"other"}); err != nil {
				t.Fatal(err)
			}
			checkMergedRepo(t, o)
			tx, err := sb.beginTransaction(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range []string{"temporary one", "temporary two"} {
				id := archiveformat.BlockID(1, []byte(v))
				if _, err := tx.work.storeBlock(id, []byte(v)); err != nil {
					t.Fatal(err)
				}
			}
			// Stop before publishing a staged snapshot catalog as well.
			staged := catalogPrefix + indexDigest([]byte("unpublished catalog"))
			if err := tx.track(staged); err != nil {
				t.Fatal(err)
			}
			if err := tx.work.storage.PutBlob(staged, []byte("unpublished catalog")); err != nil {
				t.Fatal(err)
			}
			raw, err := readRawObject(b, storage.JournalKey)
			if err != nil || !bytes.HasPrefix(raw, []byte(storage.CipherMagic)) || bytes.Contains(raw, []byte("blocks/")) {
				t.Fatalf("journal not sealed: %v", err)
			}
			if kind == "s3" {
				page, err := readRawObject(b, tx.plan.batchKey(1))
				if err != nil || !bytes.HasPrefix(page, []byte(storage.CipherMagic)) || bytes.Contains(page, []byte("blocks/")) {
					t.Fatalf("journal batch not sealed: %v", err)
				}
			}
			if err := tx.lock.Release(); err != nil {
				t.Fatal(err)
			}
			o.Storage = b
			if n, err := Recover(&o, ""); err != nil || n != 3 {
				t.Fatalf("recover: %d %v", n, err)
			}
			o.Storage = b
			if exists, err := storage.BlobExists(b, staged); err != nil || exists {
				t.Fatalf("staged catalog was not rolled back: %v", err)
			}
			o.Snapshot = "historical"
			view, err := GetSuperblock(&o)
			if err != nil {
				t.Fatal(err)
			}
			if err := view.Verify(false); err != nil {
				t.Fatal(err)
			}
			_, entry := view.Entries["other"].Latest()
			r, err := view.OpenRegularFile(entry.(*RegularFile))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if err = errors.Join(err, r.Close()); err != nil || string(got) != "new version" {
				t.Fatalf("snapshot payload: %q %v", got, err)
			}
		})
	}
}

func TestEncryptedTransfersAndAuthentication(t *testing.T) {
	raw := storage.NewMemoryBackend()
	sb, opts := snapshotFixture(t, raw, true)
	if err := sb.CreateSnapshot("secret name"); err != nil {
		t.Fatal(err)
	}
	for key, data := range snapshotObjects(t, raw) {
		if !bytes.HasPrefix(data, []byte(storage.CipherMagic)) || bytes.Contains(data, []byte("team/notes")) || bytes.Contains(data, []byte("new version")) || bytes.Contains(data, []byte("secret name")) {
			t.Fatalf("unprotected %q", key)
		}
	}
	opts.Storage = raw
	header, err := readRawObject(raw, storage.EncryptionHeader)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.PutBlob(storage.EncryptionHeader, header[:len(header)-1]); err != nil {
		t.Fatal(err)
	}
	check := opts
	if _, err := GetSuperblock(&check); !errors.Is(err, storage.ErrAuthentication) {
		t.Fatalf("accepted damaged header: %v", err)
	}
	if err := raw.PutBlob(storage.EncryptionHeader, header); err != nil {
		t.Fatal(err)
	}
	wrong := opts
	wrong.Password = testRepositoryPassword("different")
	if _, err := GetSuperblock(&wrong); !errors.Is(err, storage.ErrAuthentication) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := CheckArchive(&wrong, nil); !errors.Is(err, storage.ErrAuthentication) {
		t.Fatalf("unsafe fsck: %v", err)
	}
	dst := migrationDestination(t)
	target := dst.Storage
	dst.Encrypt = true
	dst.Password = testRepositoryPassword("different")
	report, err := MergeRepositories(dst, opts, false, nil)
	if err != nil || report.Copied != 2 || report.Linked != 0 || report.ServerCopied != 0 {
		t.Fatalf("re-encryption: %+v %v", report, err)
	}
	checkMergedRepo(t, dst)
	first := "blocks/" + archiveformat.BlockID(1, []byte("old version"))
	second := "blocks/" + archiveformat.BlockID(1, []byte("new version"))
	a, _ := readRawObject(raw, first)
	b, _ := readRawObject(target, first)
	if len(a) == 0 || len(b) == 0 || bytes.Equal(a, b) {
		t.Fatal("ciphertext reused across repositories")
	}
	if err := raw.PutBlob(second, a); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.storage.GetBlob(second); !errors.Is(err, storage.ErrAuthentication) {
		t.Fatalf("accepted swapped objects: %v", err)
	}
	if err := sb.Verify(false); !errors.Is(err, ErrVerification) {
		t.Fatalf("tampering not detected: %v", err)
	}
	root, _ := readRawObject(raw, sb.sbFile)
	root[len(root)-1] ^= 1
	if err := raw.PutBlob(sb.sbFile, root); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSuperblock(&opts); !errors.Is(err, storage.ErrAuthentication) {
		t.Fatalf("tampered root: %v", err)
	}
}
