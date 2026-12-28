package storage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func writerFixture(t *testing.T) (*s3test.Server, *S3Backend) {
	t.Helper()
	s3Environment(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	server := s3test.New(t)
	b, err := NewS3Backend("s3://bucket/test", server.URL, "region")
	if err != nil {
		t.Fatal(err)
	}
	return server, b
}

func onlyClaim(t *testing.T, b Backend) WriterClaim {
	t.Helper()
	claims, err := ListWriterClaims(context.Background(), AsReadOnly(b))
	if err != nil || len(claims) != 1 {
		t.Fatalf("writer claims: %+v %v", claims, err)
	}
	return claims[0]
}

func TestS3WriterProcessExit(t *testing.T) {
	const env = "ERWTENSOEP_TEST_WRITER_ENDPOINT"
	if endpoint := os.Getenv(env); endpoint != "" {
		b, err := NewS3Backend("s3://bucket/test", endpoint, "region")
		if err != nil {
			t.Fatal(err)
		}
		ctx := WriterContext(context.Background(), "merge", true)
		// Start with a heartbeat old enough to avoid a minute-long sleep.
		lock, err := b.lockWriter(ctx, time.Now().UTC().Add(-2*staleAfter))
		if err != nil {
			t.Fatal(err)
		}
		if err := b.PutBlob("blocks/0123456789abcdef", []byte("staged")); err != nil {
			t.Fatal(err)
		}
		if err := lock.Check(); err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // leave the remote claim, lose the local flock
	}
	server, b := writerFixture(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestS3WriterProcessExit$")
	cmd.Env = append(os.Environ(), env+"="+server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	c := onlyClaim(t, b)
	if c.Status != "stale" || c.Operation != "merge" || c.PID != cmd.Process.Pid || c.Hostname == "" || c.ProcessStart == "" || c.BootID == "" || c.Machine == "" {
		t.Fatalf("expected stale local writer, got %+v", c)
	}
	before := server.Snapshot()
	if _, err := b.LockWriter(context.Background()); !errors.Is(err, ErrWriterBusy) || !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatalf("unrequested recovery: %v", err)
	}
	ctx := WriterContext(context.Background(), "recover", true)
	// Even a verified stale claim stays in place if another claim is
	// unverifiable. Resume only after the operator clears the old token.
	legacy := strings.Repeat("f", 32)
	server.Put("test/"+writerPrefix+legacy, []byte(legacy))
	mixed := server.Snapshot()
	if _, err := b.LockWriter(ctx); !errors.Is(err, ErrWriterBusy) || !reflect.DeepEqual(mixed, server.Snapshot()) {
		t.Fatalf("partially cleared competing claims: %v", err)
	}
	if err := b.ReleaseAbandonedWriter(legacy); err != nil {
		t.Fatal(err)
	}
	server.Fail("DELETE", "test/"+writerPrefix+c.ID, "AccessDenied", http.StatusForbidden)
	if _, err := b.LockWriter(ctx); err == nil || !reflect.DeepEqual(before, server.Snapshot()) {
		t.Fatalf("failed claim deletion did not preserve the archive: %v", err)
	}
	server.Fail("DELETE", "test/"+writerPrefix+c.ID, "", 0)
	lock, err := b.LockWriter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(lock.Reclaimed) != 1 || lock.Reclaimed[0] != c.ID {
		t.Fatalf("wrong claim recovery: %v", lock.Reclaimed)
	}
	if current := onlyClaim(t, b); current.ID == c.ID || current.Status != "active" || current.Operation != "recover" {
		t.Fatalf("unexpected takeover: %+v", current)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if len(server.Snapshot()) != 1 {
		t.Fatal("leaked writer claims or touched data")
	}
}

func TestS3WriterHeartbeat(t *testing.T) {
	server, b := writerFixture(t)
	ctx := WriterContext(context.Background(), "merge_repo", true)
	lock, err := b.lockWriter(ctx, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	c := onlyClaim(t, b)
	if c.Status != "active" {
		t.Fatalf("old heartbeat displaced a live writer: %+v", c)
	}
	if _, err := b.LockWriter(ctx); !errors.Is(err, ErrWriterBusy) {
		t.Fatalf("took live lock: %v", err)
	}
	stop := b.startHeartbeat(c, 100*time.Millisecond)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for !onlyClaim(t, b).Heartbeat.After(c.Heartbeat) {
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not advance")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := lock.Check(); err != nil {
		t.Fatal(err)
	}
	var conditional bool
	for _, r := range server.Requests() {
		if r.Method == "PUT" && strings.HasSuffix(r.Path, c.ID) && r.IfMatch != "" {
			conditional = true
		}
	}
	if !conditional {
		t.Fatal("unconditional heartbeat")
	}
	server.Fail("PUT", "test/"+writerPrefix+c.ID, "NotImplemented", http.StatusNotImplemented)
	requests := len(server.Requests())
	if err := b.heartbeat(c); !errors.Is(err, ErrConditionsUnsupported) {
		t.Fatalf("unsupported conditional heartbeat: %v", err)
	}
	for _, r := range server.Requests()[requests:] {
		if r.Method == "PUT" && r.IfMatch == "" {
			t.Fatal("fell back to an unconditional heartbeat")
		}
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := b.heartbeat(c); !errors.Is(err, os.ErrNotExist) || len(server.Snapshot()) != 0 {
		t.Fatalf("recreated a released claim: %v", err)
	}
}

func TestS3WriterStaleEvidence(t *testing.T) {
	for _, tc := range []struct{ mode, status string }{
		{"previous boot", "stale"}, {"reused pid", "stale"}, {"live", "active"},
		{"foreign", "remote"}, {"recent", "recent"}, {"future", "recent"},
		{"missing receipt", "unknown"}, {"symlink", "unknown"}, {"dirty", "unconfirmed"}, {"missing boot", "unknown"},
		{"changed owner", "unknown"}, {"legacy", "legacy"}, {"malformed", "invalid"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			server, b := writerFixture(t)
			c := newWriterClaim(strings.Repeat("a", 32), "merge", time.Now().UTC().Add(-time.Hour))
			c.ProcessStart = "old-pid-instance"
			switch tc.mode {
			case "previous boot":
				c.BootID = scopedID(c.ID, "previous")
				c.ProcessStart, _ = processStart(c.PID)
			case "live":
				c.ProcessStart, _ = processStart(c.PID)
			case "foreign":
				c.Machine = scopedID(c.ID, "other-machine")
			case "recent":
				c.Heartbeat = time.Now().UTC()
			case "future":
				c.Heartbeat = time.Now().UTC().Add(time.Hour)
			case "missing boot":
				c.BootID = ""
			}
			dir, err := b.localWriterLock(false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode != "missing receipt" {
				r, err := newReceipt(dir, c)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.begin(); err != nil {
					t.Fatal(err)
				}
				r.end(tc.mode != "dirty")
				r.file.Close()
				if tc.mode == "symlink" {
					path := filepath.Join(dir.Name(), c.ID)
					if err := os.Rename(path, path+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(path+".old", path); err != nil {
						t.Fatal(err)
					}
				}
			}
			dir.Close()
			if tc.mode == "changed owner" {
				c.Hostname = "changed"
			}
			data, _ := json.Marshal(c)
			switch tc.mode {
			case "legacy":
				data = []byte(c.ID)
			case "malformed":
				data = []byte("{")
			}
			server.Put("test/"+writerPrefix+c.ID, data)
			before := server.Snapshot()
			if got := onlyClaim(t, b); got.Status != tc.status {
				t.Fatalf("want %s got %+v", tc.status, got)
			}
			lock, err := b.LockWriter(WriterContext(context.Background(), "merge", true))
			if tc.status == "stale" {
				if err != nil {
					t.Fatal(err)
				}
				if err := lock.Release(); err != nil || len(server.Snapshot()) != 0 {
					t.Fatalf("cleanup: %v", err)
				}
			} else if !errors.Is(err, ErrWriterBusy) || !reflect.DeepEqual(before, server.Snapshot()) {
				t.Fatalf("unsafe takeover of %s: %v", tc.status, err)
			}
		})
	}
}

func TestWriterTracksS3Mutation(t *testing.T) {
	s3Environment(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	server := s3test.New(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "superblock.json.gz") {
			close(started)
			<-release
		}
		server.Config.Handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	b, err := NewS3Backend("s3://bucket/test", proxy.URL, "region")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := b.LockWriter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	claim := onlyClaim(t, b)
	dir, _ := b.writerDirectory()
	state := func() byte {
		data, err := os.ReadFile(filepath.Join(dir, claim.ID))
		if err != nil || len(data) != 65 {
			t.Fatalf("receipt: %v", err)
		}
		return data[0]
	}
	if state() != '+' {
		t.Fatal("claim creation still pending")
	}
	done := make(chan error, 1)
	go func() { done <- b.PublishIndex("superblock.json.gz", []byte("test"), false, "") }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("publication failed: %v", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("publication did not start")
	}
	during := state()
	close(release)
	if err := <-done; err != nil || during != '?' || state() != '+' {
		t.Fatalf("untracked publication: %c %v", during, err)
	}
}
