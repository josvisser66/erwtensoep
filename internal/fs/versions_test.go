package fs

import (
	"archive/tar"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/storage"
)

func TestSameSecondChanges(t *testing.T) {
	for _, source := range []string{"directory", "tar", "single-pass"} {
		for _, tc := range []struct {
			mode    string
			changes []int
			latest  string
		}{
			{"", []int{1, 1, 1, 0}, "delta"},
			{"content", []int{1, 1, 1, 0}, "delta"},
			{"precise", []int{1, 1, 0, 0}, "bravo"},
			{"fast", []int{1, 0, 0, 0}, "alpha"},
		} {
			t.Run(source+"/"+tc.mode, func(t *testing.T) {
				sb, opts := newTarArchive(t)
				opts.SinglePass = source == "single-pass"
				opts.ChangeDetection = tc.mode
				dir := t.TempDir()
				var firstID string
				count := 0
				for i, content := range []string{"alpha", "bravo", "delta", "delta"} {
					// The first two edits are 100 ms apart. The third preserves
					// even the nanoseconds. All have the same size and mode.
					stamp := time.Unix(1700000000, int64(min(i+1, 2))*100000000)
					src := dir
					if source == "directory" {
						file := filepath.Join(dir, "note")
						if err := os.WriteFile(file, []byte(content), 0600); err != nil {
							t.Fatal(err)
						}
						if err := os.Chtimes(file, stamp, stamp); err != nil {
							t.Fatal(err)
						}
					} else {
						item := tarFile("note", content)
						item.header.Format, item.header.ModTime = tar.FormatPAX, stamp
						src = writeTestTar(t, ".tar.gz", []tarTestEntry{item})
					}
					n, failures, err := sb.Merge(src)
					if err != nil || failures != 0 || n != tc.changes[i] {
						t.Fatalf("%s: changes=%d failures=%d err=%v", content, n, failures, err)
					}
					count += n
					if i == 0 {
						firstID = latestVersionID(sb.Entries["note"])
					}
					if n != 0 {
						if err := sb.Write(); err != nil {
							t.Fatal(err)
						}
					}
					sb, err = GetSuperblock(opts)
					if err != nil {
						t.Fatal(err)
					}
				}
				if len(sb.Entries["note"]) != count || len(sb.Blobs) != count || len(sb.Blocks) != count {
					t.Fatalf("unexpected version or object count: %d, %d, %d", len(sb.Entries["note"]), len(sb.Blobs), len(sb.Blocks))
				}
				out := t.TempDir()
				if _, err := sb.Restore([]string{"note"}, out); err != nil {
					t.Fatal(err)
				}
				assertRestoredText(t, out, "note", tc.latest)
				if _, err := sb.RestoreVersions(map[string]string{"note": firstID}, out); err != nil {
					t.Fatal(err)
				}
				assertRestoredText(t, out, "note", "alpha")
				checkMergedRepo(t, *opts)
			})
		}
	}
}

func assertRestoredText(t *testing.T, dir, name, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(data) != want {
		t.Fatalf("restore %s: got %q, want %q: %v", name, data, want, err)
	}
}

func TestRevisedHardLinksAndRepositoryOperations(t *testing.T) {
	for _, single := range []bool{false, true} {
		t.Run(fmt.Sprintf("single=%t", single), func(t *testing.T) {
			sb, opts := newTarArchive(t)
			opts.SinglePass = single
			for i, value := range []string{"alpha", "bravo", "bravo"} {
				filename := writeTestTar(t, ".tar", []tarTestEntry{
					tarLink("alias", "hidden", tar.TypeLink), tarFile("hidden", value),
					tarFile(".erwtensoep", "hidden\n.erwtensoep\n"),
				})
				n, failed, err := sb.Merge(filename)
				if err != nil || failed != 0 || n != []int{1, 1, 0}[i] {
					t.Fatalf("merge %d: %d, %d, %v", i, n, failed, err)
				}
			}
			if err := sb.Write(); err != nil {
				t.Fatal(err)
			}
			checkMergedRepo(t, *opts)
			dst := Options{ArchiveDir: t.TempDir(), Storage: storage.NewMemoryBackend()}
			for _, want := range []int{2, 0} {
				if report, err := MergeRepositories(dst, *opts, false, nil); err != nil || report.Entries != want {
					t.Fatalf("merge_repo: %+v, %v", report, err)
				}
			}
			sb, err := GetSuperblock(&dst)
			if err != nil {
				t.Fatal(err)
			}
			if err := sb.MovePath("alias", "renamed", false); err != nil {
				t.Fatal(err)
			}
			checkMergedRepo(t, dst)
			if err := RebuildSuperblock(&dst); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := readRawObject(dst.Storage, "rebuilt_superblock.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := dst.Storage.PutBlob("superblock.json.gz", rebuilt); err != nil {
				t.Fatal(err)
			}
			sb, err = GetSuperblock(&dst)
			if err != nil || len(sb.Entries["renamed"]) != 2 {
				t.Fatalf("lost revised version during rebuild: %v", err)
			}
			out := t.TempDir()
			if _, err := sb.Restore([]string{"renamed"}, out); err != nil {
				t.Fatal(err)
			}
			assertRestoredText(t, out, "renamed", "bravo")
		})
	}
}
