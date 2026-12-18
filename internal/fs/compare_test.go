package fs

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func writeVerifyFile(t *testing.T, root, name, data string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestComparePhysicalRepository(t *testing.T) {
	// Intentionally invalid index/object contents: comparison must not require
	// loading the superblock, recognizing a fanout layout, or decoding objects.
	files := map[string]string{
		"superblock.json":             "legacy index",
		"superblock.json.gz":          "current index",
		"superblock.json.gz.fsck.bak": "backup",
		"blocks/0000/1111/2222/3333":  "block data",
		"blobs/0000/1111/2222/3333":   "blob data",
		"entries/0000/1111/2222/3333": "entry data",
		"blocks/unindexed/odd-layout": "unindexed data",
		"empty":                       "",
	}
	root := t.TempDir()
	for name, data := range files {
		writeVerifyFile(t, root, name, data)
	}
	if err := os.MkdirAll(filepath.Join(root, "empty-directory"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"./", "renamed-repository/", "./renamed-repository/"} {
		for _, suffix := range []string{".tar", ".tar.gz", ".tgz"} {
			for _, shallow := range []bool{false, true} {
				t.Run(prefix+suffix+map[bool]string{false: "/full", true: "/shallow"}[shallow], func(t *testing.T) {
					entries := []tarTestEntry{{header: tar.Header{Name: prefix, Typeflag: tar.TypeDir}}}
					for name, data := range files {
						entries = append(entries, tarFile(prefix+name, data))
					}
					report, err := CompareArchives(root, writeTestTar(t, suffix, entries), CompareOptions{Shallow: shallow})
					if err != nil || !report.Equal() || report.Matched != int64(len(files)) {
						t.Fatalf("report=%+v, err=%v", report, err)
					}
				})
			}
		}
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
			t.Fatalf("modified %q: %q, %v", name, got, err)
		}
	}
}

func TestCompareDifferencesBothDirections(t *testing.T) {
	root := t.TempDir()
	for name, data := range map[string]string{"blocks/only-local": "local", "same": "same", "changed": "AAAA", "size": "longer", "file-dir": "file", "type": "file"} {
		writeVerifyFile(t, root, name, data)
	}
	if err := os.Mkdir(filepath.Join(root, "dir-file"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("old-target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	filename := writeTestTar(t, ".tar", []tarTestEntry{
		tarFile("blocks/only-tar", "tar"), tarFile("same", "same"), tarFile("changed", "BBBB"), tarFile("size", "short"),
		tarLink("link", "new-target", tar.TypeSymlink), tarLink("type", "target", tar.TypeSymlink),
		tarFile("dir-file", "file"), {header: tar.Header{Name: "file-dir/", Typeflag: tar.TypeDir}},
	})
	for _, shallow := range []bool{false, true} {
		var issues []CompareIssue
		report, err := CompareArchives(root, filename, CompareOptions{Shallow: shallow, Issue: func(i CompareIssue) error {
			issues = append(issues, i)
			return nil
		}})
		wantDifferent := int64(4)
		if shallow {
			wantDifferent--
		}
		if err != nil || report.Equal() || report.LeftOnly != 2 || report.RightOnly != 2 || report.Different != wantDifferent {
			t.Fatalf("shallow=%v report=%+v issues=%+v err=%v", shallow, report, issues, err)
		}
		if len(issues) != int(report.LeftOnly+report.RightOnly+report.Different) {
			t.Fatalf("missing issue callbacks: %+v", issues)
		}
	}
}

func TestCompareLinksAndNoSymlinkTraversal(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"target", "forward", "backward", "chain"} {
		writeVerifyFile(t, root, name, "payload")
	}
	outside := t.TempDir()
	writeVerifyFile(t, outside, "file", "secret")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	filename := writeTestTar(t, ".tar", []tarTestEntry{
		{header: tar.Header{Name: "repo/", Typeflag: tar.TypeDir}},
		tarLink("repo/forward", "repo/target", tar.TypeLink), tarFile("repo/target", "payload"),
		tarLink("repo/backward", "repo/target", tar.TypeLink), tarLink("repo/chain", "repo/forward", tar.TypeLink),
		tarLink("repo/link", outside, tar.TypeSymlink), tarFile("repo/link/file", "secret"),
	})
	report, err := CompareArchives(root, filename, CompareOptions{})
	if err != nil || report.Matched != 5 || report.RightOnly != 1 || report.LeftOnly != 0 || report.Different != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestCompareRejectsInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []tarTestEntry
		want    string
	}{
		{"absolute", []tarTestEntry{tarFile("/file", "data")}, "unsafe"},
		{"parent", []tarTestEntry{tarFile("repo/../file", "data")}, "unsafe"},
		{"outside prefix", []tarTestEntry{tarFile("repo/file", "data"), tarFile("other/file", "data")}, "outside prefix"},
		{"link traversal", []tarTestEntry{tarLink("link", "../file", tar.TypeLink)}, "unsafe"},
		{"missing target", []tarTestEntry{tarLink("link", "missing", tar.TypeLink)}, "not a regular tar member"},
		{"cyclic target", []tarTestEntry{tarLink("one", "two", tar.TypeLink), tarLink("two", "one", tar.TypeLink)}, "cyclic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, filename := t.TempDir(), writeTestTar(t, ".tar", tc.entries)
			for _, pair := range [][2]string{{root, filename}, {filename, root}} {
				_, err := CompareArchives(pair[0], pair[1], CompareOptions{})
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q, got %v", tc.want, err)
				}
			}
		})
	}
}

func TestCompareDamagedStreams(t *testing.T) {
	entries := []tarTestEntry{tarFile("file", strings.Repeat("x", 4096))}
	valid := tarTestBytes(t, entries, false)
	badGzip := tarTestBytes(t, entries, true)
	badGzip[len(badGzip)-8] ^= 0xff
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"header", valid[:200]},
		{"payload", valid[:1000]},
		{"gzip checksum", badGzip},
		{"gzip truncated", badGzip[:len(badGzip)-6]},
		{"trailing data", append(bytes.Clone(valid), []byte("garbage")...)},
		{"concatenated", append(bytes.Clone(valid), valid...)},
	} {
		for _, shallow := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/full", true: "/shallow"}[shallow], func(t *testing.T) {
				filename := filepath.Join(t.TempDir(), "input") // Compression sniffed, not inferred from extension.
				if err := os.WriteFile(filename, tc.data, 0600); err != nil {
					t.Fatal(err)
				}
				root := t.TempDir()
				for _, pair := range [][2]string{{root, filename}, {filename, root}} {
					if report, err := CompareArchives(pair[0], pair[1], CompareOptions{Shallow: shallow}); err == nil {
						t.Fatalf("damaged stream accepted: %+v", report)
					}
				}
			})
		}
	}
}

func TestCompareDuplicatesUnsupportedAndOutputErrors(t *testing.T) {
	root := t.TempDir()
	writeVerifyFile(t, root, "file", "data")
	filename := writeTestTar(t, ".tar", []tarTestEntry{tarFile("file", "data"), tarFile("./file", "data"), tarLink("fifo", "", tar.TypeFifo)})
	report, err := CompareArchives(root, filename, CompareOptions{})
	if err != nil || report.Equal() || report.InvalidMembers != 2 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	failure := errors.New("output failed")
	if _, err := CompareArchives(root, filename, CompareOptions{Issue: func(CompareIssue) error { return failure }}); !errors.Is(err, failure) {
		t.Fatalf("lost output error: %v", err)
	}
}

func TestComparePrefixAndEmpty(t *testing.T) {
	root := t.TempDir()
	writeVerifyFile(t, root, "unusual/file", "data")
	for _, tc := range []struct{ name, prefix string }{
		{"unusual/file", "."},
		{"outer/inner/unusual/file", "outer/inner/"},
		{"blocks/file", "blocks"},
	} {
		dir := root
		if tc.prefix == "blocks" {
			dir = t.TempDir()
			writeVerifyFile(t, dir, "file", "data")
		}
		report, err := CompareArchives(dir, writeTestTar(t, ".tar", []tarTestEntry{tarFile(tc.name, "data")}), CompareOptions{Right: storage.ArchiveWalkOptions{TarPrefix: tc.prefix}})
		if err != nil || !report.Equal() {
			t.Fatalf("%+v report=%+v err=%v", tc, report, err)
		}
	}
	emptyTar := writeTestTar(t, ".tar", nil)
	report, err := CompareArchives(t.TempDir(), emptyTar, CompareOptions{})
	if err != nil || !report.Equal() {
		t.Fatalf("empty repository report=%+v err=%v", report, err)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := CompareArchives(missing, emptyTar, CompareOptions{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing archive: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("verification created the archive")
	}
}

func TestCompareAllLocalFormats(t *testing.T) {
	files := map[string]string{
		"superblock.json":             "not a loadable index",
		"blocks/0123456789abcdef":     "misplaced flat object",
		"blocks/0123/4567/89ab/cdef":  "different canonical object",
		"blobs/odd-location":          "unindexed blob",
		"entries/0000/1111/2222/3333": "entry",
		"superblock.json.bak":         "backup", "empty": "",
	}
	var sources []string
	for i := 0; i < 2; i++ {
		root := t.TempDir()
		for name, data := range files {
			writeVerifyFile(t, root, name, data)
		}
		sources = append(sources, root)
	}
	for _, suffix := range []string{".tar", ".tar.gz", ".tgz"} {
		entries := []tarTestEntry{{header: tar.Header{Name: "wrapped/", Typeflag: tar.TypeDir}}}
		for name, data := range files {
			entries = append(entries, tarFile("wrapped/"+name, data))
		}
		sources = append(sources, writeTestTar(t, suffix, entries))
	}
	for _, left := range sources {
		for _, right := range sources {
			for _, shallow := range []bool{false, true} {
				report, err := CompareArchives(left, right, CompareOptions{Shallow: shallow})
				if err != nil || !report.Equal() || report.Matched != int64(len(files)) {
					t.Fatalf("%s vs %s shallow=%v: %+v, %v", left, right, shallow, report, err)
				}
			}
		}
	}
	writeVerifyFile(t, sources[0], "empty", "changed")
	writeVerifyFile(t, sources[0], "left-only", "x")
	if err := os.Remove(filepath.Join(sources[0], "superblock.json.bak")); err != nil {
		t.Fatal(err)
	}
	for _, right := range sources[1:] {
		forward, err := CompareArchives(sources[0], right, CompareOptions{})
		if err != nil || forward.LeftOnly != 1 || forward.RightOnly != 1 || forward.Different != 1 {
			t.Fatalf("forward %+v %v", forward, err)
		}
		backward, err := CompareArchives(right, sources[0], CompareOptions{})
		if err != nil || backward.LeftOnly != forward.RightOnly || backward.RightOnly != forward.LeftOnly || backward.Different != forward.Different || backward.Matched != forward.Matched {
			t.Fatalf("backward %+v %v", backward, err)
		}
	}
}

func TestCompareTwoTarPrefixesAndLinks(t *testing.T) {
	left := writeTestTar(t, ".tar.gz", []tarTestEntry{
		tarLink("first/inner/forward", "first/inner/target", tar.TypeLink),
		tarFile("first/inner/target", "payload"),
		tarLink("first/inner/link", "../../outside", tar.TypeSymlink),
	})
	right := writeTestTar(t, ".tgz", []tarTestEntry{
		tarFile("second/target", "payload"), tarLink("second/forward", "second/target", tar.TypeLink),
		tarLink("second/link", "../../outside", tar.TypeSymlink),
	})
	report, err := CompareArchives(left, right, CompareOptions{
		Left:  storage.ArchiveWalkOptions{TarPrefix: "first/inner"},
		Right: storage.ArchiveWalkOptions{TarPrefix: "second"},
	})
	if err != nil || !report.Equal() || report.Matched != 3 || report.LeftPrefix != "first/inner" || report.RightPrefix != "second" {
		t.Fatalf("%+v %v", report, err)
	}
	// Duplicates and unsupported members must also be reported on the left.
	bad := writeTestTar(t, ".tar", []tarTestEntry{tarFile("target", "payload"), tarFile("./target", "payload"), tarLink("fifo", "", tar.TypeFifo)})
	var issues []CompareIssue
	report, err = CompareArchives(bad, right, CompareOptions{Issue: func(issue CompareIssue) error { issues = append(issues, issue); return nil }})
	if err != nil || report.Equal() || report.InvalidMembers != 2 || issues[0].Side != "left" || issues[1].Side != "left" {
		t.Fatalf("%+v %+v %v", report, issues, err)
	}
}

func TestCompareValidatesBothLocationsBeforeScanning(t *testing.T) {
	called := false
	_, err := CompareArchives(t.TempDir(), filepath.Join(t.TempDir(), "missing.tar"), CompareOptions{Progress: func(string, int64, int64) { called = true }})
	if !errors.Is(err, os.ErrNotExist) || called {
		t.Fatalf("scan began before validating both inputs: %v, %v", called, err)
	}
}

func TestCompareS3PhysicalObjectsAndFailures(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	t.Setenv("AWS_SESSION_TOKEN", "")
	server := s3test.New(t)
	root := t.TempDir()
	files := map[string]string{"superblock.json": "index", "blocks/0123456789abcdef": "flat", "blocks/0123/4567/89ab/cdef": "fanout", "entries/invalid": "entry", "backup": "saved"}
	var entries []tarTestEntry
	for name, data := range files {
		writeVerifyFile(t, root, name, data)
		entries = append(entries, tarFile("repo/"+name, data))
		server.Put("first/"+name, []byte(data))
		server.Put("second/"+name, []byte(data))
	}
	server.Put("first-other/extra", []byte("outside requested prefix"))
	tarfile := writeTestTar(t, ".tar.gz", entries)
	endpoint := storage.ArchiveWalkOptions{S3: storage.S3Options{EndpointURL: server.URL, Region: "test-region-1"}}
	sources := []string{root, tarfile, "s3://bucket/first", "s3://bucket/second"}
	before := server.Snapshot()
	for _, left := range sources {
		for _, right := range sources {
			for _, shallow := range []bool{false, true} {
				start := len(server.Requests())
				report, err := CompareArchives(left, right, CompareOptions{Left: endpoint, Right: endpoint, Shallow: shallow})
				if err != nil || !report.Equal() || report.Matched != int64(len(files)) {
					t.Fatalf("%s vs %s shallow=%v: %+v %v", left, right, shallow, report, err)
				}
				for _, request := range server.Requests()[start:] {
					if request.Method != "GET" {
						t.Fatalf("comparison made a non-read request: %+v", request)
					}
					if shallow && !strings.Contains(request.Query, "list-type=2") {
						t.Fatalf("shallow comparison fetched payload: %+v", request)
					}
				}
			}
		}
	}
	if !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatal("comparison changed S3 objects")
	}
	// Preserve literal invalid S3 keys and include them in both directions.
	server.Put("first/blocks/odd//key", []byte("extra"))
	server.Put("first/blocks/../literal", []byte("extra"))
	server.Put("first/superblock.json", []byte("INDEX")) // Same size, different contents.
	report, err := CompareArchives(root, "s3://bucket/first", CompareOptions{Right: endpoint})
	if err != nil || report.RightOnly != 2 || report.Different != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	report, err = CompareArchives("s3://bucket/first", root, CompareOptions{Left: endpoint, Shallow: true})
	if err != nil || report.LeftOnly != 2 || report.Different != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	server.Fail("GET", "first/backup", "AccessDenied", 403)
	if report, err := CompareArchives(root, "s3://bucket/first", CompareOptions{Right: endpoint}); err == nil || report != nil {
		t.Fatalf("unreadable data counted as missing: %+v %v", report, err)
	}
}
