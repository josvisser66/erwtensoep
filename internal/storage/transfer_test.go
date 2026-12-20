package storage

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestS3CopyFailureScope(t *testing.T) {
	s3Environment(t)
	for _, tc := range []struct {
		code   string
		status int
		second BlockTransfer
	}{
		{"SlowDown", 503, BlockServerCopied},
		{"InternalError", 500, BlockServerCopied},
		{"InvalidRequest", 400, BlockServerCopied},
		{"AccessDenied", 403, BlockCopied},
		{"NotImplemented", 501, BlockCopied},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := s3test.New(t)
			src, err := NewS3Backend("s3://bucket/src", server.URL, "test-region-1")
			if err != nil {
				t.Fatal(err)
			}
			dst, err := NewS3Backend("s3://bucket/dst", server.URL, "test-region-1")
			if err != nil {
				t.Fatal(err)
			}
			// Exercise the decision after the SDK gives up without retry delays.
			opts := dst.client.Options()
			opts.Retryer = aws.NopRetryer{}
			dst.client = s3.New(opts)
			copier := NewBlockCopier(dst, AsReadOnly(src), false)
			for i, key := range []string{"blocks/0123456789abcdef", "blocks/abcdef0123456789"} {
				source, _ := src.objectKey(key)
				target, _ := dst.objectKey(key)
				server.Put(source, []byte(key))
				want := tc.second
				if i == 0 {
					server.Fail("COPY", target, tc.code, tc.status)
					want = BlockCopied
				}
				method, err := copier.Copy(key)
				if err != nil || method != want || string(server.Snapshot()[target]) != key {
					t.Fatalf("copy %d: method %d, want %d, err %v", i, method, want, err)
				}
			}
		})
	}
}
