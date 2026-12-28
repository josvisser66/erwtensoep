package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/lease"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"

	"josvisser.nl/erwtensoep/internal/testutil/azuretest"
)

func TestAzureStorageAzurite(t *testing.T) {
	s := azuretest.Start(t)
	open := func(prefix string, c AzureCredentials) *AzureBackend {
		t.Helper()
		b, err := NewAzureBackend(azuretest.URL+prefix, AzureOptions{Accounts: map[string]AzureAccount{
			azuretest.Account: {Server: &s.Endpoint, Credentials: &c},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	key := AzureCredentials{AccountKey: s.Key}
	b, other := open("work", key), open("work", key)
	ctx := context.Background()
	lock, err := b.LockWriter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := RequireEmptyDestination(b); err != nil {
		t.Fatal(err)
	}
	if _, err := other.LockWriter(ctx); !errors.Is(err, ErrWriterBusy) {
		t.Fatalf("concurrent lock: %v", err)
	}
	if err := lock.Check(); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishIndex(azureIndexKey, []byte("original"), false, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishIndex(azureIndexKey, []byte("unexpected"), false, ""); err == nil {
		t.Fatal("overwrote existing index")
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err = b.LockWriter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := ListWriterClaims(ctx, AsReadOnly(other)); err != nil || len(l) != 2 {
		t.Fatalf("leases %v: %v", l, err)
	}
	r, err := b.GetBlob(azureIndexKey)
	if err != nil {
		t.Fatal(err)
	}
	etag := ETag(r)
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil || etag == "" || string(data) != "original" {
		t.Fatalf("read: %v", err)
	}
	if err := b.PublishIndex(azureIndexKey, []byte("next"), true, etag); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishIndex(azureIndexKey, []byte("stale"), true, etag); err == nil {
		t.Fatal("accepted stale ETag")
	}
	if err := other.PutBlob(azureIndexKey, []byte("competing")); err == nil {
		t.Fatal("bypassed index lease")
	}

	keys := make([]string, 258)
	for i := range keys {
		keys[i] = fmt.Sprintf("blocks/%016x", i)
	}
	for _, i := range []int{0, 257} {
		if err := b.PutBlob(keys[i], []byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	sibling := open("work-other", key)
	if err := sibling.PutBlob(keys[0], []byte("keep")); err != nil {
		t.Fatal(err)
	}
	count := 0
	if err := b.ListBlobSizes("blocks/", func(k string, n int64) error {
		count++
		if n != 4 || k != keys[0] && k != keys[257] {
			t.Fatal(k, n)
		}
		return nil
	}); err != nil || count != 2 {
		t.Fatalf("list: %d, %v", count, err)
	}
	// A leased object causes a per-item failure even though Azure accepts
	// the outer batch. The unleased sibling may already have been deleted.
	name, err := b.objectKey(keys[0])
	if err != nil {
		t.Fatal(err)
	}
	held, err := acquireAzureLease(ctx, s.Client.NewBlobClient(name))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBatch([]string{keys[0], keys[257]}); err == nil {
		t.Fatal("ignored partial batch failure")
	}
	if _, err := held.ReleaseLease(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteBatch(keys); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 257} {
		if _, err := b.BlobSize(keys[i]); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("delete: %v", err)
		}
	}
	if n, err := sibling.BlobSize(keys[0]); err != nil || n != 4 {
		t.Fatalf("sibling: %d %v", n, err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}

	signed, err := s.Client.GetSASURL(sas.ContainerPermissions{Read: true, List: true}, time.Now().Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal("invalid fixture SAS")
	}
	reader := open("work", AzureCredentials{SASToken: "?" + u.RawQuery})
	if n, err := reader.BlobSize(azureIndexKey); err != nil || n != 4 {
		t.Fatalf("SAS read: %d %v", n, err)
	}
	if err := reader.PutBlob("forbidden", nil); err == nil || strings.Contains(err.Error(), "sig=") {
		t.Fatalf("SAS write: %v", err)
	}

	signed, err = s.Client.GetSASURL(sas.ContainerPermissions{Read: true, Write: true, Create: true, Delete: true, List: true}, time.Now().Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err = url.Parse(signed)
	if err != nil {
		t.Fatal("invalid fixture SAS")
	}
	writer := open("signed%20backup", AzureCredentials{SASToken: u.RawQuery})
	sasLock, err := writer.LockWriter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys[:2] {
		if err := writer.PutBlob(k, []byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.DeleteBatch(keys[:2]); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys[:2] {
		if found, err := BlobExists(writer, k); err != nil || found {
			t.Fatalf("SAS delete: %v %v", found, err)
		}
	}
	if err := sasLock.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err = b.LockWriter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := lease.NewBlobClient(s.Client.NewBlobClient("work/"+azureLockKey), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.BreakLease(ctx, &lease.BlobBreakOptions{BreakPeriod: new(int32)}); err != nil {
		t.Fatal(err)
	}
	if err := lock.Check(); err == nil {
		t.Fatal("lease loss went unnoticed")
	}
	if err := b.PutBlob("lost", nil); err == nil {
		t.Fatal("wrote after lease loss")
	}
	_ = lock.Release()
}

func TestAzureLocations(t *testing.T) {
	for _, raw := range []string{
		"azure://ab/files", "azure://account", "azure://Account/files", "azure://account/a--b",
		"azure://account/-files", "azure://account/a", "azure://user:private@account/files",
		"azure://account/files?sig=private", "azure://account/files#private", "azure://account/files//x",
		"azure://account/files/%2e%2e", "azure://account/files/../other", "azure://account/files/%2Fescape",
		"azure://account/files/%00", "azure://account/files/%09", "azure://account/files/a%5Cb",
	} {
		if _, err := ParseRepositoryLocation(raw, "auto"); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("URL validation failed for %q: %v", raw, err)
		}
	}
	root := "azure://account/files"
	if _, err := ParseRepositoryLocation(root, "s3"); err == nil {
		t.Fatal("accepted conflicting backend")
	}
	if _, err := ParseRepositoryLocation("local", "azure"); err == nil {
		t.Fatal("accepted local path")
	}
	open := func(raw string) *AzureBackend {
		t.Helper()
		loc, err := ParseRepositoryLocation(raw, "auto")
		if err != nil {
			t.Fatal(err)
		}
		b, err := loc.Open(S3Options{}, AzureOptions{}, TarOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return b.(*AzureBackend)
	}
	b := open(root + "/work%20copy/")
	if b.account != "account" || b.container != "files" || b.prefix != "work copy/" {
		t.Fatal("incorrect location")
	}
	if !Conditional(b) || !Durable(b) || !UsesBatches(b) {
		t.Fatal("missing transaction capabilities")
	}
	if _, ok := Claims(b); ok {
		t.Fatal("Azure treated as S3")
	}
	for _, dst := range []string{root, root + "/work%20copy", root + "/work%20copy/sub"} {
		if err := CheckMigrationRoots(open(dst), AsReadOnly(b)); err == nil {
			t.Fatalf("overlap %s", dst)
		}
	}
	if err := CheckMigrationRoots(open(root+"/work%20copy2"), AsReadOnly(b)); err != nil {
		t.Fatal(err)
	}
	if got := (AzureAccount{}).Endpoint(b.account); got != "https://account.blob.core.windows.net" {
		t.Fatal(got)
	}
	for _, k := range []string{"../other", "a/../b", azureLockKey, "/root"} {
		if _, err := b.objectKey(k); err == nil {
			t.Fatalf("accepted invalid key: %q", k)
		}
	}
	for _, tier := range []string{"Hot", "Cool", "Cold"} {
		a := AzureAccount{Tier: &tier}
		if a.Validate("account") != nil || string(*a.dataTier()) != tier {
			t.Fatalf("tier %q", tier)
		}
	}
}

// Exercise the SDK and the request conditions even without Azurite.
func TestAzureRequests(t *testing.T) {
	const secret = "synthetic-test-signature"
	t.Setenv("TEST_AZURE_SAS", "?sp=rwdl&sig="+secret)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("sig") != secret {
			t.Error("missing SAS")
		}
		key, ok := strings.CutPrefix(r.URL.Path, "/files/root/")
		if r.Method == "GET" && r.URL.Path == "/files" && q.Get("comp") == "list" {
			prefix := q.Get("prefix")
			if prefix != "root/blocks/" {
				t.Errorf("list prefix: %q", prefix)
			}
			marker, suffix := "next", "0001"
			if q.Get("marker") == "next" {
				marker, suffix = "", "0002"
			}
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<EnumerationResults><Blobs><Blob><Name>%s0000/0000/0000/%s</Name><Properties><Content-Length>3</Content-Length></Properties></Blob></Blobs><NextMarker>%s</NextMarker></EnumerationResults>`, prefix, suffix, marker)
			return
		}
		if !ok {
			t.Errorf("out of scope %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		switch r.Method {
		case http.MethodHead:
			code := "BlobNotFound"
			if key == "container" {
				code = "ContainerNotFound"
			}
			w.Header().Set("x-ms-error-code", code)
			w.WriteHeader(404)
		case http.MethodGet:
			w.Header().Set("x-ms-error-code", "AuthorizationFailure")
			w.WriteHeader(403)
			fmt.Fprint(w, secret)
		case http.MethodPut:
			tier := r.Header.Get("x-ms-access-tier")
			switch key {
			case "blocks/0000/0000/0000/0001":
				if tier != "Cool" {
					t.Errorf("block tier: %q", tier)
				}
			case azureIndexKey:
				if tier != "" {
					t.Error("tier on index")
				}
				if r.Header.Get("If-Match") == `"old"` {
					w.Header().Set("x-ms-error-code", "ConditionNotMet")
					w.WriteHeader(412)
					return
				}
				if r.Header.Get("If-None-Match") != "*" {
					t.Error("missing conditional create")
				}
			default:
				t.Errorf("unexpected blob %q", key)
			}
			w.WriteHeader(201)
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	tier := "cool"
	b, err := NewAzureBackend("azure://account/files/root", AzureOptions{Accounts: map[string]AzureAccount{
		"account": {Server: &server.URL, Tier: &tier, Credentials: &AzureCredentials{SASToken: "$TEST_AZURE_SAS"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := BlobExists(b, "missing"); err != nil || found {
		t.Fatalf("missing blob %t %v", found, err)
	}
	if _, err := BlobExists(b, "container"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing container treated as empty")
	}
	if _, err := b.GetBlob("denied"); err == nil || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), secret) {
		t.Fatalf("download: %v", err)
	}
	if err := b.PutBlob("blocks/0000000000000001", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishIndex(azureIndexKey, nil, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishIndex(azureIndexKey, nil, true, `"old"`); err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("conditional update: %v", err)
	}
	if err := b.PublishIndex(azureIndexKey, nil, true, ""); err == nil {
		t.Fatal("published without ETag")
	}
	if err := b.DeleteBatch([]string{"first", "../sibling"}); err == nil {
		t.Fatal("accepted invalid batch")
	}
	var n int
	if err := b.ListBlobSizes("blocks", func(k string, size int64) error {
		n++
		if k != fmt.Sprintf("blocks/%016x", n) || size != 3 {
			t.Errorf("list: %q %d", k, size)
		}
		return nil
	}); err != nil || n != 2 {
		t.Fatalf("pages: %d %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WithContext(ctx, b).PutBlob(azureIndexKey, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
