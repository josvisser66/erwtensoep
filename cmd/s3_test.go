package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestS3FlagsConfigAndBackendSelection(t *testing.T) {
	previousOptions := options
	t.Cleanup(func() { options = previousOptions })
	t.Setenv("AWS_ACCESS_KEY_ID", s3test.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3test.SecretKey)
	cmd := &cobra.Command{Use: "fsck"}
	cmd.SetGlobalNormalizationFunc(rootCmd.GlobalNormalizationFunc())
	addArchiveDirFlag(cmd)
	addBackendFlag(cmd)
	if err := cmd.ParseFlags(nil); err != nil {
		t.Fatal(err)
	}
	uri, endpoint, region := "s3://bucket/archive", "https://example.com", "region-1"
	applyConfigSection(cmd, &config{ArchiveDir: &uri, EndpointURL: &endpoint, Region: &region})
	if options.ArchiveDir != uri || options.S3.EndpointURL != endpoint || options.S3.Region != region {
		t.Fatal("S3 configuration was not applied")
	}
	if err := cmd.PersistentFlags().Set("endpoint_url", "https://override.example.com"); err != nil {
		t.Fatal(err)
	}
	applyConfigSection(cmd, &config{EndpointURL: &endpoint})
	if options.S3.EndpointURL != "https://override.example.com" {
		t.Fatal("configuration replaced an explicit endpoint alias flag")
	}
	for _, name := range []string{"auto", "s3", "local"} {
		options.StorageBackend = name
		if err := configureRepository(cmd); err != nil {
			t.Fatal(err)
		}
		if _, ok := options.Storage.(*storage.S3Backend); !ok {
			t.Fatalf("S3 URI did not select S3 with backend %s", name)
		}
	}
	options.StorageBackend = "memory"
	if err := configureRepository(cmd); err == nil {
		t.Fatal("memory backend accepted S3 URL")
	}
	options.StorageBackend = "s3"
	options.ArchiveDir = filepath.Join(t.TempDir(), "missing")
	if err := configureRepository(cmd); err == nil || !strings.Contains(err.Error(), "s3://") {
		t.Fatalf("S3 selector accepted local location: %v", err)
	}
	if _, err := os.Stat(options.ArchiveDir); !os.IsNotExist(err) {
		t.Fatal("S3 selector created a local directory")
	}
}

func TestS3BucketsFromConfig(t *testing.T) {
	bin, configDir := repositoryTestBinary(t), t.TempDir()
	first := s3test.NewForBucket(t, "first", "first-id")
	second := s3test.NewForBucket(t, "second", "second-id")
	config := fmt.Sprintf(`{
		"archive-dir": "@primary",
		"repositories": {
			"primary": {"url": "s3://first/a"},
			"offsite": {"url": "s3://second/b", "read-only": true}
		},
		"endpoint_url": "invalid-global-endpoint",
		"region": "global-region",
		"s3-buckets": {
			"first": {
				"server": %q, "region": "first-region",
				"credentials": {"access-key": "first-id", "secret-key": "first-secret"}
			},
			"second": {
				"server": %q, "region": "second-region",
				"credentials": {"access-key": "unused-id", "secret-key": "$UNAVAILABLE"}
			}
		},
		"compare": {
			"s3-buckets": {
				"second": {"credentials": {"access-key": "second-id", "secret-key": "$SECOND_SECRET"}}
			}
		}
	}`, first.URL, second.URL)
	if err := os.WriteFile(filepath.Join(configDir, ".erwtensoep.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(wantError bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HOME="+configDir, "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=",
			"AWS_SESSION_TOKEN=unrelated", "SECOND_SECRET=second-secret", "UNAVAILABLE=")
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantError || bytes.Contains(out, []byte("first-secret")) || bytes.Contains(out, []byte("second-secret")) {
			t.Fatalf("unexpected result or exposed credentials for %v: %v", args, err)
		}
		return string(out)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "test.txt"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "merge", src)
	if out := run(false, "ls"); !strings.Contains(out, "test.txt") {
		t.Fatal("configured S3 archive did not round trip")
	}
	if out := run(true, "-a", "@offsite", "merge", src); !strings.Contains(out, "read-only") || len(second.Requests()) != 0 {
		t.Fatal("read-only alias should reject merge before resolving credentials")
	}
	if out := run(true, "-a", "@offsite", "ls"); !strings.Contains(out, "UNAVAILABLE") || len(second.Requests()) != 0 {
		t.Fatal("missing secret should fail before contacting the second bucket")
	}
	for key, data := range first.Snapshot() {
		second.Put(strings.Replace(key, "a/", "b/", 1), data)
	}
	if out := run(false, "compare", "s3://second/b"); !strings.Contains(out, "Archives match") {
		t.Fatal("comparison did not use both configured buckets")
	}
	run(false, "compare", "@offsite", "@primary")
	checkRequests := func(server *s3test.Server, region string) {
		t.Helper()
		if len(server.Requests()) == 0 {
			t.Fatal("missing S3 requests")
		}
		for _, req := range server.Requests() {
			if req.Token != "" {
				t.Fatal("configured bucket inherited the environment session token")
			}
			if !strings.Contains(req.Authorization, "/"+region+"/s3/") {
				t.Fatalf("expected a request signed for %s", region)
			}
		}
	}
	checkRequests(first, "first-region")
	checkRequests(second, "second-region")

	// An explicit flag (including the underscore alias) wins over a bucket
	// setting, and the right-side overrides apply only to the right client.
	altFirst := s3test.NewForBucket(t, "first", "first-id")
	altSecond := s3test.NewForBucket(t, "second", "second-id")
	altFirst.Put("a/key", []byte("test"))
	altSecond.Put("b/key", []byte("test"))
	run(false, "compare", "s3://second/b", "--endpoint_url", altFirst.URL, "--region", "left-override",
		"--right-endpoint-url", altSecond.URL, "--right-region", "right-override")
	checkRequests(altFirst, "left-override")
	checkRequests(altSecond, "right-override")
	if out := run(true, "--endpoint-url=", "ls"); !strings.Contains(out, "endpoint_url") {
		t.Fatal("explicit empty endpoint should fail validation")
	}

	// Existing credentials-only files still work, including when migrating
	// one bucket at a time and overriding a single field for one command.
	legacy := fmt.Sprintf(`{
		"endpoint_url": %q, "region": "first-region",
		"s3-credentials": {
			"first": {"access-key": "first-id", "secret-key": "first-secret"},
			"second": {"access-key": "second-id", "secret-key": "$SECOND_SECRET"}
		},
		"s3-buckets": {"second": {"server": %q}},
		"compare": {"s3-buckets": {"second": {"region": "second-region"}}}
	}`, first.URL, second.URL)
	if err := os.WriteFile(filepath.Join(configDir, ".erwtensoep.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "compare", "s3://first/a", "s3://second/b")
	checkRequests(first, "first-region")
	checkRequests(second, "second-region")
}

func TestIntegrationS3Archive(t *testing.T) {
	server := s3test.New(t)
	bin := filepath.Join(t.TempDir(), "erwtensoep")
	build := exec.Command("go", "build", "-o", bin, "./cmd")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Never use real credentials, even when present in the test environment.
	env := append(os.Environ(), "HOME="+t.TempDir(), "AWS_ACCESS_KEY_ID="+s3test.AccessKey, "AWS_SECRET_ACCESS_KEY="+s3test.SecretKey,
		"AWS_SESSION_TOKEN=", "AWS_REGION=test-region-1", "AWS_DEFAULT_REGION=")
	uri := "s3://bucket/archives/work"
	missingEndpoint := exec.Command(bin, "-a", uri, "--endpoint-url=", "--storage-backend=auto", "stats")
	missingEndpoint.Env = env
	if out, err := missingEndpoint.CombinedOutput(); err == nil || !strings.Contains(string(out), "endpoint_url") {
		t.Fatalf("S3 without an endpoint: %v\n%s", err, out)
	}
	if len(server.Requests()) != 0 {
		t.Fatal("endpoint validation made an HTTP request")
	}
	for _, name := range []string{"hello", "recipe"} {
		command := exec.Command(bin, "-a", uri, "--endpoint-url=", name)
		command.Env = append(env, "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s required S3 credentials: %v\n%s", name, err, out)
		}
	}
	run := func(wantError bool, input string, args ...string) string {
		t.Helper()
		command := exec.Command(bin, append([]string{"-a", uri, "--endpoint_url", server.URL, "--storage-backend", "auto"}, args...)...)
		command.Env = env
		command.Stdin = strings.NewReader(input)
		out, err := command.CombinedOutput()
		if (err != nil) != wantError {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "documents"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"documents/notes.txt", "copy.txt"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("shared data\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run(false, "", "merge", "--dry-run", source)
	if len(server.Snapshot()) != 0 {
		t.Fatal("dry run wrote S3 objects")
	}
	run(false, "", "merge", "--dry-run=false", "--min-size=0", "--max-size=9223372036854775807", source)
	if out := run(false, "", "ls"); !strings.Contains(out, "documents/notes.txt") {
		t.Fatalf("listing: %s", out)
	}
	if out := run(false, "cat documents/notes.txt\nexit\n", "cli"); !strings.Contains(out, "shared data") {
		t.Fatalf("CLI read: %s", out)
	}
	// A metadata-only version shares the same blob. Removing just that newer
	// version must persist while leaving both the older entry and copy readable.
	notePath := filepath.Join(source, "documents/notes.txt")
	info, err := os.Stat(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(notePath, info.ModTime(), info.ModTime().Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Processing files without errors does not imply successful publication.
	const indexKey = "archives/work/superblock.json.gz"
	previous := server.Snapshot()[indexKey]
	server.Fail("CONDITIONAL", indexKey, "PreconditionFailed", 412)
	failed := run(true, "", "merge", source)
	reportedMergeLog(t, failed)
	if !strings.Contains(failed, "Merge failed for") || !strings.Contains(failed, "previous index still active") ||
		strings.Contains(failed, "Result for ") || !bytes.Equal(previous, server.Snapshot()[indexKey]) {
		t.Fatalf("misreported failed index update: %s", failed)
	}
	server.Fail("CONDITIONAL", indexKey, "", 0)
	run(false, "", "merge", "--dry-run=false", "--min-size=0", "--max-size=9223372036854775807", source)
	if out := run(false, "2\n", "ls", "documents/notes.txt"); !strings.Contains(out, "(2 versions)") {
		t.Fatalf("missing S3 version count: %s", out)
	}
	if out := run(false, "cat documents/notes.txt\n2\nexit\n", "cli"); !strings.Contains(out, "Choose version") || !strings.Contains(out, "shared data\n") {
		t.Fatalf("S3 selected version read: %s", out)
	}
	olderDestination := t.TempDir()
	run(false, "2\n", "restore", "-o", olderDestination, "documents/notes.txt")
	olderInfo, err := os.Stat(filepath.Join(olderDestination, "documents/notes.txt"))
	if err != nil || !olderInfo.ModTime().Equal(info.ModTime()) {
		t.Fatalf("S3 restore did not select older metadata: %v", err)
	}
	if out := run(false, "rm documents/notes.txt\n1\ncat documents/notes.txt\nexit\n", "cli"); !strings.Contains(out, "Remove versions (") || !strings.Contains(out, "shared data") {
		t.Fatalf("S3 partial version removal: %s", out)
	}
	if out := run(false, "", "ls", "documents/notes.txt"); strings.Contains(out, "(2 versions)") || !strings.Contains(out, "documents/notes.txt") {
		t.Fatalf("S3 partial version removal did not persist: %s", out)
	}
	if out := run(false, "", "stats"); !strings.Contains(out, "Stored blocks (gzip)") {
		t.Fatalf("stats: %s", out)
	}
	destination := t.TempDir()
	run(false, "", "restore", "-o", destination, "documents", "copy.txt")
	if data, err := os.ReadFile(filepath.Join(destination, "documents/notes.txt")); err != nil || string(data) != "shared data\n" {
		t.Fatalf("restore: %q, %v", data, err)
	}
	run(false, "", "verify", "--shallow=false")
	if out := run(false, "", "fsck", "-nv"); !strings.Contains(out, "Archive is consistent") || !strings.Contains(out, "100.0%") {
		t.Fatalf("fsck: %s", out)
	}
	original := server.Snapshot()["archives/work/superblock.json.gz"]
	run(false, "", "rebuild")
	if objects := server.Snapshot(); !bytes.Equal(objects["archives/work/superblock.json.gz"], original) || len(objects["archives/work/rebuilt_superblock.json"]) == 0 {
		t.Fatal("rebuild changed the active index or wrote no separate index")
	}
	// Removal must retain the shared blob until the remaining path is gone.
	run(false, "rm documents/notes.txt\nexit\n", "cli")
	run(false, "", "fsck", "-n")
	if out := run(false, "cat copy.txt\nexit\n", "cli"); !strings.Contains(out, "shared data") {
		t.Fatalf("shared data removed: %s", out)
	}
	// A corrupt block cascades through the blob and entry; fsck also removes
	// invalid object keys and folder markers, without touching nearby prefixes.
	for key := range server.Snapshot() {
		if strings.HasPrefix(key, "archives/work/blocks/") {
			server.Put(key, []byte("corrupt"))
		}
	}
	server.Put("archives/work/entries/bad", []byte("bad metadata"))
	server.Put("archives/work/blocks/empty/", nil)
	server.Put("archives/work-other/entries/bad", []byte("unrelated"))
	before := server.Snapshot()
	if out := run(true, "", "fsck", "-n"); !strings.Contains(out, "[corrupt]") || !strings.Contains(out, "[invalid layout]") {
		t.Fatalf("corruption report: %s", out)
	}
	if !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatal("check-only fsck modified S3 objects")
	}
	run(false, "", "fsck", "-y")
	run(false, "", "fsck", "-n")
	objects := server.Snapshot()
	if string(objects["archives/work-other/entries/bad"]) != "unrelated" || len(objects["archives/work/superblock.json.gz.fsck.bak"]) == 0 {
		t.Fatal("repair crossed prefix boundary or did not save an index backup")
	}
	rdr, err := gzip.NewReader(bytes.NewReader(objects["archives/work/superblock.json.gz"]))
	if err != nil {
		t.Fatal(err)
	}
	defer rdr.Close()
	var index fs.Superblock
	if err := json.NewDecoder(rdr).Decode(&index); err != nil || len(index.Entries) != 0 || len(index.Blobs) != 0 || len(index.Blocks) != 0 {
		t.Fatalf("repair did not remove damaged data: %+v, %v", &index, err)
	}
	// Access failures must not yield a destructive repair plan.
	server.Fail("GET", "archives/work/superblock.json.gz", "AccessDenied", 403)
	if out := run(true, "", "fsck", "-y"); !strings.Contains(out, "AccessDenied") {
		t.Fatalf("missing permission error: %s", out)
	}
	if !reflect.DeepEqual(objects, server.Snapshot()) {
		t.Fatal("permission failure modified archive")
	}
}
