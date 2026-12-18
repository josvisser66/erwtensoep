package storage

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryLocations(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "archives %20+#?.tar")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "repo.tar")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, selector, backend, path string }{
		{dir, "", "local", dir},
		{(&url.URL{Scheme: "file", Host: "localhost", Path: dir}).String(), "auto", "local", dir},
		{"./percent%20:?#", "local", "local", filepath.Join(cwd, "percent%20:?#")},
		{file, "auto", "tar", file},
		{file + ".tgz", "", "local", file + ".tgz"}, // missing tar-suffixed directory
		{"file://" + file, "", "local", file},
		{"TAR://localhost" + file + ".other", "local", "tar", file + ".other"},
		{file + ".other", "tar", "tar", file + ".other"},
		{"s3://bucket/a%20b", "local", "s3", "s3://bucket/a%20b"},
		{"memory://", "", "memory", "memory://"},
		{"unused", "memory", "memory", "memory://"},
	} {
		t.Run(tc.raw+" "+tc.selector, func(t *testing.T) {
			loc, err := ParseRepositoryLocation(tc.raw, tc.selector)
			if err != nil || loc.Backend != tc.backend || loc.Path != tc.path {
				t.Fatalf("got %+v, %v; want %s %q", loc, err, tc.backend, tc.path)
			}
		})
	}
}

func TestInvalidRepositoryLocations(t *testing.T) {
	for _, tc := range []struct{ raw, backend string }{
		{"", ""}, {"https://example.com/archive", ""}, {"file:relative", ""}, {"tar:/file", ""},
		{"file://", ""}, {"tar://remote/path", ""}, {"file://localhost:23/archive", ""},
		{"file:///bad%zz", ""}, {"file:///bad%00name", ""}, {"tar:///x?prefix=one", ""}, {"file:///x#", ""},
		{"file://user@localhost/x", ""}, {"memory://host", ""}, {"memory:///store", ""},
		{"s3:/bucket", ""}, {"s3://bucket/prefix#", ""}, {"file:///tmp/x", "tar"},
		{"tar:///tmp/x", "s3"}, {"s3://bucket/prefix", "memory"}, {"x", "s3"}, {"memory://", "invalid"},
	} {
		if _, err := ParseRepositoryLocation(tc.raw, tc.backend); err == nil {
			t.Errorf("accepted %q with backend %q", tc.raw, tc.backend)
		}
	}
}
