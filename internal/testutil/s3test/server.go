// Package s3test provides an isolated S3 HTTP fixture for backend and CLI tests.
package s3test

import (
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const AccessKey = "erwtensoep-test-key"
const SecretKey = "erwtensoep-test-secret"

type Request struct {
	Method, Path, Query, Authorization, Token, Encoding, CopySource string
	IfMatch, IfNoneMatch                                            string
}

type Server struct {
	*httptest.Server
	bucket, accessKey string
	mu                sync.Mutex
	objects           map[string][]byte
	owners            map[string]string
	requests          []Request
	faults            map[string]fault
}

type fault struct {
	code   string
	status int
}

func New(t testing.TB) *Server {
	t.Helper()
	return NewForBucket(t, "bucket", AccessKey)
}

func NewForBucket(t testing.TB, bucket, accessKey string) *Server {
	t.Helper()
	s := &Server{owners: make(map[string]string), bucket: bucket, accessKey: accessKey, objects: make(map[string][]byte), faults: make(map[string]fault)}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) Put(key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = append([]byte(nil), data...)
	delete(s.owners, key)
}

func (s *Server) Snapshot() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[string][]byte)
	for key, data := range s.objects {
		result[key] = append([]byte(nil), data...)
	}
	return result
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) Fail(method, key, code string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.faults, method+" "+key)
		return
	}
	s.faults[method+" "+key] = fault{code, status}
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, Request{r.Method, r.URL.Path, r.URL.RawQuery,
		r.Header.Get("Authorization"), r.Header.Get("X-Amz-Security-Token"), r.Header.Get("Content-Encoding"),
		r.Header.Get("X-Amz-Copy-Source"), r.Header.Get("If-Match"), r.Header.Get("If-None-Match")})
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+s.accessKey+"/") {
		s3Error(w, "AccessDenied", http.StatusForbidden)
		return
	}
	root := "/" + s.bucket
	if r.URL.Path != root && !strings.HasPrefix(r.URL.Path, root+"/") {
		s3Error(w, "NoSuchBucket", http.StatusNotFound)
		return
	}
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, root), "/")
	if f, ok := s.faults[r.Method+" "+key]; ok {
		s3Error(w, f.code, f.status)
		return
	}
	if r.Method == http.MethodPost && key == "" && r.URL.Query().Has("delete") {
		var batch struct {
			Keys []string `xml:"Object>Key"`
		}
		if xml.NewDecoder(r.Body).Decode(&batch) != nil || len(batch.Keys) < 1 || len(batch.Keys) > 1000 {
			s3Error(w, "MalformedXML", http.StatusBadRequest)
			return
		}
		type failure struct{ Key, Code string }
		result := struct {
			XMLName xml.Name  `xml:"DeleteResult"`
			Errors  []failure `xml:"Error"`
		}{}
		for _, name := range batch.Keys {
			if f, ok := s.faults["DELETE "+name]; ok {
				result.Errors = append(result.Errors, failure{name, f.code})
				continue
			}
			delete(s.objects, name)
			delete(s.owners, name)
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(result)
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
		var keys []string
		for name := range s.objects {
			if strings.HasPrefix(name, r.URL.Query().Get("prefix")) {
				keys = append(keys, name)
			}
		}
		sort.Strings(keys)
		start := 0
		if token := r.URL.Query().Get("continuation-token"); token != "" {
			var err error
			start, err = strconv.Atoi(strings.TrimPrefix(token, "page+/="))
			if err != nil || start < 0 || start > len(keys) {
				s3Error(w, "InvalidToken", http.StatusBadRequest)
				return
			}
		}
		end := min(start+2, len(keys)) // Force pagination on small test archives.
		type object struct {
			Key  string
			Size int
		}
		result := struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           bool
			NextContinuationToken string `xml:",omitempty"`
			Contents              []object
		}{IsTruncated: end < len(keys)}
		if result.IsTruncated {
			result.NextContinuationToken = fmt.Sprintf("page+/=%d", end)
		}
		for _, name := range keys[start:end] {
			result.Contents = append(result.Contents, object{name, len(s.objects[name])})
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(result)
		return
	}
	const metadata = "X-Amz-Meta-Erwtensoep-Transaction"
	etag := func(data []byte) string { return fmt.Sprintf(`"%x"`, sha256.Sum256(data)) }
	switch r.Method {
	case http.MethodPut:
		match, none := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
		if match != "" || none != "" {
			if f, ok := s.faults["CONDITIONAL "+key]; ok {
				s3Error(w, f.code, f.status)
				return
			}
			previous, exists := s.objects[key]
			if (none == "*" && exists) || (match != "" && (!exists || match != etag(previous))) {
				s3Error(w, "PreconditionFailed", http.StatusPreconditionFailed)
				return
			}
		}
		if header := r.Header.Get("X-Amz-Copy-Source"); header != "" {
			if f, ok := s.faults["COPY "+key]; ok {
				s3Error(w, f.code, f.status)
				return
			}
			source, err := url.PathUnescape(header)
			data, ok := s.objects[strings.TrimPrefix(source, s.bucket+"/")]
			if err != nil || !strings.HasPrefix(source, s.bucket+"/") || !ok {
				s3Error(w, "NoSuchKey", http.StatusNotFound)
				return
			}
			s.objects[key] = append([]byte(nil), data...)
			s.owners[key] = r.Header.Get(metadata)
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, "<CopyObjectResult><ETag>test-etag</ETag></CopyObjectResult>")
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("Content-Encoding") == "aws-chunked" || r.ContentLength != int64(len(data)) {
			s3Error(w, "InvalidRequest", http.StatusBadRequest)
			return
		}
		s.objects[key] = data
		s.owners[key] = r.Header.Get(metadata)
		// Simulate a gateway reporting failure after storage accepted a PUT.
		if f, ok := s.faults["AFTER "+key]; ok {
			if unavailable, ok := s.faults["READBACK "+key]; ok {
				s.faults["GET "+key] = unavailable
			}
			s3Error(w, f.code, f.status)
			return
		}
		w.Header().Set("ETag", etag(data))
	case http.MethodDelete:
		delete(s.objects, key)
		delete(s.owners, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet, http.MethodHead:
		data, ok := s.objects[key]
		if !ok {
			s3Error(w, "NoSuchKey", http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", etag(data))
		if owner := s.owners[key]; owner != "" {
			w.Header().Set(metadata, owner)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	default:
		s3Error(w, "NotImplemented", http.StatusNotImplemented)
	}
}

func s3Error(w http.ResponseWriter, code string, status int) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(struct {
		XMLName xml.Name `xml:"Error"`
		Code    string
		Message string
	}{Code: code, Message: "test S3 error"})
}
