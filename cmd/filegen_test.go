package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

// The capture tool writes these records from lstat/readlink and the source
// bytes. It has no dependency on the repository, its index, or its hash code.
type filegenMetadata struct {
	Mtime  int64
	Mode   os.FileMode
	Size   int64
	SHA256 string
	Target string
}

type filegenRecord struct {
	filegenMetadata
	Blocks []string
}

type filegenHistory map[string][]filegenRecord

func (h filegenHistory) observe(t *testing.T, manifest string) int {
	t.Helper()
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint map[string]filegenRecord
	if err := json.Unmarshal(data, &checkpoint); err != nil {
		t.Fatal(err)
	}
	added := 0
	for name, record := range checkpoint {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name {
			t.Fatalf("invalid manifest path %q", name)
		}
		if !slices.ContainsFunc(h[name], func(old filegenRecord) bool { return old.filegenMetadata == record.filegenMetadata }) {
			h[name] = append(h[name], record)
			slices.SortFunc(h[name], func(a, b filegenRecord) int { return cmp.Compare(b.Mtime, a.Mtime) })
			added++
		}
	}
	return added
}

type filegenCLI struct {
	bin, location, endpoint string
	env                     []string
}

func (c filegenCLI) run(t *testing.T, input string, success bool, args ...string) string {
	t.Helper()
	flags := []string{"-a", c.location}
	if c.endpoint != "" {
		flags = append(flags, "--endpoint-url", c.endpoint, "--region", "test-region-1")
	}
	cmd := exec.Command(c.bin, append(flags, args...)...)
	cmd.Stdin, cmd.Env = strings.NewReader(input), c.env
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	if (err == nil) != success {
		t.Fatalf("%q: %v\n%s", args, err, out)
	}
	return string(out)
}

func (c filegenCLI) expect(t *testing.T, success bool, message string, args ...string) {
	t.Helper()
	if out := c.run(t, "", success, args...); !strings.Contains(out, message) {
		t.Fatalf("%q: missing %q\n%s", args, message, out)
	}
}

func filegenRead(path string, info os.FileInfo) (filegenMetadata, error) {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		return filegenMetadata{Target: target}, err
	}
	if !info.Mode().IsRegular() {
		return filegenMetadata{}, fmt.Errorf("%s: unexpected restored type %s", path, info.Mode())
	}
	f, err := os.Open(path)
	if err != nil {
		return filegenMetadata{}, err
	}
	defer f.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, f)
	return filegenMetadata{SHA256: fmt.Sprintf("%x", digest.Sum(nil)), Size: size, Mode: info.Mode().Perm(), Mtime: info.ModTime().Unix()}, err
}

// Consume one matching version. Versions with equal timestamps may tie in
// either order, but every distinct saved version must be returned exactly once.
func filegenCheckRestore(t *testing.T, out string, names []string, remaining filegenHistory) {
	t.Helper()
	pending := make(map[string]bool, len(names))
	dirs := map[string]bool{".": true}
	for _, name := range names {
		pending[name] = true
		for p := filepath.Dir(name); p != "."; p = filepath.Dir(p) {
			dirs[p] = true
		}
	}
	err := filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(out, path)
		if err != nil {
			return err
		}
		if d.IsDir() && dirs[name] {
			return nil
		}
		if !pending[name] {
			return fmt.Errorf("unexpected restored path %q", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		got, err := filegenRead(path, info)
		if err != nil {
			return err
		}
		versions := remaining[name]
		for i, want := range versions {
			if want.Mtime != versions[0].Mtime {
				break
			}
			// Only the link target and regular-file permission bits are restored.
			want.Mode = want.Mode.Perm()
			if want.Target != "" {
				want.Mtime = 0
			}
			if got == want.filegenMetadata {
				remaining[name] = slices.Delete(versions, i, i+1)
				delete(pending, name)
				return nil
			}
		}
		return fmt.Errorf("%q: restored %+v, expected newest remaining version %+v", name, got, versions[0])
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("missing restored paths: %v", pending)
	}
}

// Restore every ordinal version through the CLI, also exercising --latest.
// Separate depths because a saved file may be a directory in a later generation.
func (h filegenHistory) check(t *testing.T, c filegenCLI) {
	t.Helper()
	remaining := filegenHistory{}
	byDepth := map[int][]string{}
	blobs, blocks := map[string]bool{}, map[string]bool{}
	var regular, links int
	for name, records := range h {
		remaining[name] = slices.Clone(records)
		depth := strings.Count(name, "/")
		byDepth[depth] = append(byDepth[depth], name)
		for _, record := range records {
			if record.Target != "" {
				links++
			} else {
				regular++
				blobs[record.SHA256] = true
				for _, hash := range record.Blocks {
					blocks[hash] = true
				}
			}
		}
	}
	stats := c.run(t, "", true, "stats")
	assertStatsLine(t, stats, "Paths:", strconv.Itoa(len(h)))
	assertStatsLine(t, stats, "Versions:", fmt.Sprintf("%d (%d regular files, %d symlinks)", regular+links, regular, links))
	assertStatsLine(t, stats, "Unique file contents (blobs):", strconv.Itoa(len(blobs)))
	assertStatsLine(t, stats, "Unique data blocks:", strconv.Itoa(len(blocks)))
	for depth := 0; len(byDepth) > 0; depth++ {
		paths := byDepth[depth]
		delete(byDepth, depth)
		slices.Sort(paths)
		for rank := 1; len(paths) > 0; rank++ {
			out := t.TempDir()
			args := []string{"restore", "-o", out}
			var input strings.Builder
			if rank == 1 {
				args = append(args, "--latest", strings.Repeat("*/", depth)+"*")
			} else {
				args = append(args, "--")
				args = append(args, paths...)
				for range paths {
					fmt.Fprintln(&input, rank)
				}
			}
			c.run(t, input.String(), true, args...)
			filegenCheckRestore(t, out, paths, remaining)
			if err := os.RemoveAll(out); err != nil {
				t.Fatal(err)
			}
			paths = slices.DeleteFunc(paths, func(p string) bool { return len(remaining[p]) == 0 })
		}
	}
}

func TestFilegenRegression(t *testing.T) {
	bin := repositoryTestBinary(t)
	corpora := []string{"testdata/filegen/seed-7", "testdata/filegen/seed-42"}
	override := os.Getenv("ERWTENSOEP_FILEGEN_CORPUS")
	if override != "" {
		corpora = []string{override}
	}
	for _, corpus := range corpora {
		t.Run(filepath.Base(corpus), func(t *testing.T) {
			var capture struct {
				Seed   uint64
				Rounds int
			}
			data, err := os.ReadFile(filepath.Join(corpus, "corpus.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(data, &capture); err != nil || capture.Rounds < 1 {
				t.Fatalf("invalid corpus descriptor: %s (%v)", data, err)
			}
			t.Logf("filegen seed %d, %d rounds", capture.Seed, capture.Rounds)
			for _, backend := range []string{"local", "s3"} {
				for _, source := range []string{"directory", "tar.gz"} {
					t.Run(backend+"/"+source, func(t *testing.T) {
						runFilegenHistory(t, bin, corpus, backend, source, capture.Rounds)
					})
				}
			}
		})
	}
}

func runFilegenHistory(t *testing.T, bin, corpus, backend, sourceType string, rounds int) {
	c := filegenCLI{
		bin: bin, location: t.TempDir(),
		env: append(os.Environ(), "HOME="+t.TempDir(),
			"AWS_ACCESS_KEY_ID="+s3test.AccessKey, "AWS_SECRET_ACCESS_KEY="+s3test.SecretKey, "AWS_SESSION_TOKEN="),
	}
	var server *s3test.Server
	if backend == "s3" {
		server = s3test.New(t)
		c.location = "s3://bucket/filegen"
		c.endpoint = server.URL
	}
	history := filegenHistory{}
	for round := 1; round <= rounds; round++ {
		manifest := filepath.Join(corpus, fmt.Sprintf("round-%04d.json", round))
		t.Logf("checking checkpoint %s", manifest)
		source := strings.TrimSuffix(manifest, ".json") + ".tar.gz"
		if sourceType == "directory" {
			source = filegenTree(t, source)
		}
		added := history.observe(t, manifest)
		summary := fmt.Sprintf(": %d changes, 0 errors", added)
		before := filegenObjects(t, c, server)
		c.expect(t, true, summary, "merge", "--dry-run", source)
		if !maps.Equal(before, filegenObjects(t, c, server)) {
			t.Fatal("dry-run changed stored objects")
		}
		c.expect(t, true, summary, "merge", source)
		merged := filegenObjects(t, c, server)
		c.expect(t, true, ": 0 changes, 0 errors", "merge", source)
		if sourceType == "directory" {
			if err := os.RemoveAll(source); err != nil {
				t.Fatal(err)
			}
		}
		c.run(t, "", true, "verify")
		c.expect(t, true, "Archive is consistent", "fsck", "-n")
		history.check(t, c)
		if !maps.Equal(merged, filegenObjects(t, c, server)) {
			t.Fatal("repeat merge or read commands changed stored objects")
		}
	}
	if backend == "local" {
		frozen := c
		frozen.location = packRepositoryTestFixture(t, c.location, "repository/", false)
		c.expect(t, true, "Archives match", "compare", frozen.location)
		frozen.expect(t, false, "read-only", "rm", "controls/copy")
		history.check(t, frozen)
		// Same-size damage is invisible to shallow compare; full compare
		// must name the affected object. Both repositories are disposable.
		keys := slices.Sorted(maps.Keys(filegenObjects(t, c, nil)))
		index := slices.IndexFunc(keys, func(key string) bool { return strings.HasPrefix(key, "blocks/") })
		if index < 0 {
			t.Fatal("no stored blocks to check")
		}
		key := keys[index]
		path := filepath.Join(c.location, key)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[0] ^= 0xff
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		c.expect(t, true, "Archives match", "compare", "--shallow", frozen.location)
		c.expect(t, false, fmt.Sprintf("[different] %q", key), "compare", frozen.location)
		c.run(t, "", true, "verify", "--shallow")
		c.expect(t, false, "Corrupt blocks:", "verify")
		c.expect(t, false, "Check only", "fsck", "-n")
		data[0] ^= 0xff
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	filegenRecover(t, c, server, history)
}

func filegenObjects(t *testing.T, c filegenCLI, server *s3test.Server) map[string][sha256.Size]byte {
	t.Helper()
	objects := make(map[string][sha256.Size]byte)
	if server != nil {
		for key, data := range server.Snapshot() {
			objects[strings.TrimPrefix(key, "filegen/")] = sha256.Sum256(data)
		}
		return objects
	}
	err := filepath.WalkDir(c.location, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected repository object %q", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		key, err := filepath.Rel(c.location, path)
		if err != nil {
			return err
		}
		objects[key] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return objects
}

// Verify that deletion keeps the shared blocks and that both a rebuilt and a
// repaired index can still restore all the surviving versions.
func filegenRecover(t *testing.T, c filegenCLI, server *s3test.Server, h filegenHistory) {
	t.Helper()
	c.run(t, "yes\n", true, "rm", "--all-versions", "controls/copy")
	delete(h, "controls/copy")
	c.expect(t, true, "Archive is consistent", "fsck", "-n")
	c.run(t, "", true, "rebuild")
	write := func(key string, data []byte) {
		if server != nil {
			server.Put("filegen/"+key, data)
			return
		}
		if err := os.WriteFile(filepath.Join(c.location, key), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var rebuilt []byte
	if server != nil {
		rebuilt = server.Snapshot()["filegen/rebuilt_superblock.json"]
	} else {
		var err error
		rebuilt, err = os.ReadFile(filepath.Join(c.location, "rebuilt_superblock.json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(rebuilt) == 0 {
		t.Fatal("missing rebuilt index")
	}
	write("superblock.json.gz", rebuilt)
	h.check(t, c)
	write("superblock.json.gz", []byte("damaged filegen test index"))
	c.expect(t, false, "Check only", "fsck", "-n")
	c.expect(t, true, "Repair complete", "fsck", "-y")
	c.expect(t, true, "Archive is consistent", "fsck", "-n")
	h.check(t, c)
}
