package storage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestS3BatchDeletion(t *testing.T) {
	s3Environment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !r.URL.Query().Has("delete") {
			t.Errorf("unexpected request %v", r.URL)
			w.WriteHeader(400)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(data), "repo/index/") {
			t.Errorf("body %q: %v", data, err)
		}
		w.Header().Set("Content-Type", "application/xml")
		if strings.Contains(string(data), "denied") {
			_, _ = io.WriteString(w, "<DeleteResult><Error><Key>repo/index/denied</Key><Code>AccessDenied</Code></Error></DeleteResult>")
			return
		}
		_, _ = io.WriteString(w, "<DeleteResult/>")
	}))
	defer server.Close()
	b, err := newS3Backend("s3://test-bucket/repo", S3Options{EndpointURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := BatchDeletion(AsReadOnly(b)); ok {
		t.Fatal("exposed a writer through the read-only wrapper")
	}
	if err := b.DeleteBatch([]string{"index/a", "index/b"}); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBatch([]string{"index/denied"}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatal(err)
	}
	if err := b.DeleteBatch(make([]string, 1001)); err == nil {
		t.Fatal("oversize batch")
	}
}
