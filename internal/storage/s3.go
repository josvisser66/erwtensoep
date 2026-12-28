package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// S3Backend stores the same relative object layout as LocalBackend under a
// bucket prefix. S3 keys have no real directories to create or prune.
type S3Backend struct {
	ctx           context.Context
	transactionID string
	client        *s3.Client
	http          *writerHTTP
	endpoint      string // Server-side copies require the same S3 service.
	bucket        string
	prefix        string // Empty at bucket root, otherwise ends in exactly one slash.
}

// ParseS3Archive rejects ambiguous locations instead of silently cleaning them
// into a different archive. A trailing slash and a bucket-root archive are valid.
func ParseS3Archive(location string) (bucket, prefix string, err error) {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "s3" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		strings.ContainsAny(location, "?#") || strings.ContainsAny(u.Host, ":\\") {
		return "", "", fmt.Errorf("archive must be s3://bucket/prefix without credentials, query, or fragment")
	}
	for _, c := range u.Host {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.') {
			return "", "", fmt.Errorf("invalid S3 bucket name")
		}
	}
	if strings.Contains(u.Path, "//") {
		return "", "", fmt.Errorf("S3 prefix must not contain empty components")
	}
	prefix = strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
	if prefix != "" && (path.IsAbs(prefix) || path.Clean(prefix) != prefix || prefix == "." || strings.HasPrefix(prefix, "../")) {
		return "", "", fmt.Errorf("S3 prefix must not contain empty, . or .. components")
	}
	for _, c := range prefix {
		if c == '\\' || c < 32 || c == 127 {
			return "", "", fmt.Errorf("S3 prefix must not contain backslashes or control characters")
		}
	}
	if prefix == ".." {
		return "", "", fmt.Errorf("S3 prefix must not contain .. components")
	}
	return u.Host, prefix, nil
}

// S3Options is copied for each side of compare. Explicit flags override the
// matching bucket's settings, which in turn override the configured defaults.
type S3Options struct {
	EndpointURL, Region              string
	OverrideEndpoint, OverrideRegion bool
	Buckets                          map[string]S3Bucket `json:"-"`
}

// S3Bucket applies to every prefix in one bucket. Each omitted field inherits
// its default independently, except that credentials are always a complete pair.
type S3Bucket struct {
	Server      *string        `json:"server"`
	Region      *string        `json:"region"`
	Credentials *S3Credentials `json:"credentials"`
}

// S3Credentials holds a literal or environment-backed key pair, or a loader
// for a protected pair that is only needed when signing a request.
type S3Credentials struct {
	AccessKey string `json:"access-key"`
	SecretKey string `json:"secret-key"`
	// Load defers protected credentials until the first signed request. The
	// AWS credentials cache shares the result across requests to this client.
	Load func() (S3Credentials, error) `json:"-"`
}

// Validate checks the same references as client creation, without exposing
// either the values or the environment variable names in a config report.
func (c S3Credentials) Validate() error {
	for _, key := range []struct{ field, value string }{
		{"access-key", c.AccessKey}, {"secret-key", c.SecretKey},
	} {
		if _, err := credentialValue(key.field, key.value); err != nil {
			if key.value == "" {
				return err
			}
			return fmt.Errorf("%s references a missing or empty environment variable", key.field)
		}
	}
	return nil
}

func credentialValue(field, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	name, reference := strings.CutPrefix(value, "$")
	if !reference {
		return value, nil
	}
	if name == "" {
		return "", fmt.Errorf("%s needs an environment variable name after $", field)
	}
	resolved := os.Getenv(name)
	if resolved == "" {
		return "", fmt.Errorf("%s references unset or empty environment variable %q", field, name)
	}
	return resolved, nil
}

func credentialsForBucket(bucket string, entry *S3Credentials) (aws.Credentials, error) {
	if entry == nil {
		accessKey, secretKey := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
		if accessKey == "" || secretKey == "" {
			return aws.Credentials{}, fmt.Errorf("configure credentials for bucket %q under s3-buckets or set both AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY", bucket)
		}
		return aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey,
			SessionToken: os.Getenv("AWS_SESSION_TOKEN"), Source: "Environment"}, nil
	}

	// A bucket's credentials are a pair. Never mix in an unrelated AWS key
	// or session token from the process environment.
	accessKey, err := credentialValue("access-key", entry.AccessKey)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("S3 credentials for bucket %q: %w", bucket, err)
	}
	secretKey, err := credentialValue("secret-key", entry.SecretKey)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("S3 credentials for bucket %q: %w", bucket, err)
	}
	return aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey, Source: "s3-credentials"}, nil
}

// NewS3Backend opens a repository using the standard AWS environment variables.
func NewS3Backend(location, endpoint, region string) (*S3Backend, error) {
	return newS3Backend(location, S3Options{EndpointURL: endpoint, Region: region})
}

// ServerRegion resolves the connection settings without reading credentials
// or opening a client. An empty bucket selects the shared defaults.
func (options S3Options) ServerRegion(bucket string) (endpoint, region string) {
	settings := options.Buckets[bucket]
	endpoint, region = options.EndpointURL, options.Region
	if settings.Server != nil && !options.OverrideEndpoint {
		endpoint = *settings.Server
	}
	if settings.Region != nil && !options.OverrideRegion {
		region = *settings.Region
	}
	if region == "" {
		region = os.Getenv("AWS_REGION")
	}
	if region == "" {
		region = os.Getenv("AWS_DEFAULT_REGION")
	}
	if region == "" {
		region = "us-east-1"
	}
	return endpoint, region
}

// ValidateS3Endpoint never includes the supplied URL in an error.
func ValidateS3Endpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint, "#") || (u.Path != "" && u.Path != "/") {
		return errors.New("expected an http(s) service URL without credentials, bucket, path, query, or fragment")
	}
	return nil
}

func newS3Backend(location string, options S3Options) (*S3Backend, error) {
	bucket, prefix, err := ParseS3Archive(location)
	if err != nil {
		return nil, err
	}
	endpoint, region := options.ServerRegion(bucket)
	if endpoint == "" {
		return nil, fmt.Errorf("S3 endpoint required for bucket %q (set server under s3-buckets, endpoint_url or --endpoint-url)", bucket)
	}
	if err := ValidateS3Endpoint(endpoint); err != nil {
		return nil, fmt.Errorf("S3 server (endpoint_url) for bucket %q: %w", bucket, err)
	}
	entry := options.Buckets[bucket].Credentials
	var provider aws.CredentialsProviderFunc
	if entry != nil && entry.Load != nil {
		provider = func(context.Context) (aws.Credentials, error) {
			keys, err := entry.Load()
			if err != nil {
				return aws.Credentials{}, err
			}
			return credentialsForBucket(bucket, &keys)
		}
	} else {
		creds, err := credentialsForBucket(bucket, entry)
		if err != nil {
			return nil, err
		}
		provider = func(context.Context) (aws.Credentials, error) { return creds, nil }
	}
	endpoint = strings.TrimSuffix(endpoint, "/")
	transport := &writerHTTP{Client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // Require the configured provider endpoint.
	}}}
	client := s3.New(s3.Options{
		Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: aws.NewCredentialsCache(provider),
		// Avoid optional aws-chunked/checksum extensions unsupported by some
		// S3 implementations. Archive gzip and content checks remain unchanged.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		RetryMaxAttempts:           3,
		HTTPClient:                 transport,
	})
	if prefix != "" {
		prefix += "/"
	}
	return &S3Backend{ctx: context.Background(), client: client, http: transport, endpoint: endpoint, bucket: bucket, prefix: prefix}, nil
}

func (b *S3Backend) objectKey(key string) (string, error) {
	if key == "" || path.IsAbs(key) || path.Clean(key) != key || key == "." || key == ".." ||
		strings.HasPrefix(key, "../") || strings.ContainsAny(key, "\\\x00") {
		return "", pathInvalid("key", key)
	}
	if section, hash, ok := splitFanoutKey(key); ok {
		key = filepath.ToSlash(fanoutPath(section, hash))
	}
	return b.prefix + key, nil
}

func s3ObjectError(op, key string, err error) error {
	if err == nil {
		return nil
	}
	var api smithy.APIError
	var response *smithyhttp.ResponseError
	code := ""
	if errors.As(err, &api) {
		code = api.ErrorCode()
	}
	// A missing bucket is a setup error, not a missing archive object.
	if code != "NoSuchBucket" && (code == "NoSuchKey" || code == "NotFound" ||
		(errors.As(err, &response) && response.HTTPStatusCode() == http.StatusNotFound)) {
		err = os.ErrNotExist
	}
	return &os.PathError{Op: op, Path: key, Err: err}
}

func (b *S3Backend) GetBlob(key string) (io.ReadCloser, error) {
	object, err := b.objectKey(key)
	if err != nil {
		return nil, err
	}
	result, err := b.client.GetObject(b.ctx, &s3.GetObjectInput{Bucket: &b.bucket, Key: &object})
	if err != nil {
		return nil, s3ObjectError("get", key, err)
	}
	return &versionedReader{result.Body, aws.ToString(result.ETag)}, nil
}

func (b *S3Backend) PutBlob(key string, data []byte) error {
	object, err := b.objectKey(key)
	if err != nil {
		return err
	}
	_, err = b.client.PutObject(b.ctx, &s3.PutObjectInput{
		Bucket: &b.bucket, Key: &object, Body: bytes.NewReader(data), Metadata: b.metadataFor(key), ContentLength: aws.Int64(int64(len(data))),
	})
	return s3ObjectError("put", key, err)
}

func (b *S3Backend) DeleteBlob(key string) error {
	object, err := b.objectKey(key)
	if err != nil {
		return err
	}
	_, err = b.client.DeleteObject(b.ctx, &s3.DeleteObjectInput{Bucket: &b.bucket, Key: &object})
	return s3ObjectError("delete", key, err)
}

func (b *S3Backend) head(key string) (*s3.HeadObjectOutput, error) {
	object, err := b.objectKey(key)
	if err != nil {
		return nil, err
	}
	result, err := b.client.HeadObject(b.ctx, &s3.HeadObjectInput{Bucket: &b.bucket, Key: &object})
	return result, s3ObjectError("stat", key, err)
}

func (b *S3Backend) BlobExists(key string) (bool, error) {
	_, err := b.head(key)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (b *S3Backend) BlobSize(key string) (int64, error) {
	result, err := b.head(key)
	if err != nil {
		return 0, err
	}
	if result.ContentLength == nil || *result.ContentLength < 0 {
		return 0, fmt.Errorf("S3 object %s has no valid content length", key)
	}
	return *result.ContentLength, nil
}

// listPhysical returns exact physical keys relative to the archive prefix.
// Always retain the prefix's slash boundary: archive/ must not match archive-old/.
func (b *S3Backend) listPhysical(prefix string, fn func(string, *int64) error) error {
	requestPrefix := b.prefix + prefix
	input := &s3.ListObjectsV2Input{Bucket: &b.bucket, Prefix: &requestPrefix}
	tokens := make(map[string]bool)
	for {
		page, err := b.client.ListObjectsV2(b.ctx, input)
		if err != nil {
			return fmt.Errorf("list S3 archive: %w", err)
		}
		for _, object := range page.Contents {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			if object.Key == nil || !strings.HasPrefix(*object.Key, requestPrefix) {
				return fmt.Errorf("S3 listing returned an object outside the requested prefix")
			}
			if err := fn(strings.TrimPrefix(*object.Key, b.prefix), object.Size); err != nil {
				return err
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			return nil
		}
		token := aws.ToString(page.NextContinuationToken)
		if token == "" || tokens[token] {
			return fmt.Errorf("S3 listing returned an invalid continuation token")
		}
		tokens[token] = true
		input.ContinuationToken = &token
	}
}

func canonicalS3Object(physical string) (string, bool) {
	section, suffix, _ := strings.Cut(physical, "/")
	if !archiveSection(section) {
		return physical, true
	}
	hash, ok := hashFromFanout(suffix)
	return section + "/" + hash, ok
}

func (b *S3Backend) listObjects(prefix string, fn func(string, *int64) error) error {
	if prefix == "." {
		prefix = ""
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		if _, err := b.objectKey(prefix); err != nil {
			return err
		}
		prefix += "/"
	}
	return b.listPhysical(prefix, func(physical string, size *int64) error {
		if key, ok := canonicalS3Object(physical); ok {
			return fn(key, size)
		}
		return nil
	})
}

// Only cache a definite permission or capability failure. A timeout,
// throttling, a missing key, or an unrecognized error may affect one request.
func s3OperationUnavailable(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "AccessDenied", "Forbidden", "MethodNotAllowed", "NotImplemented", "UnsupportedOperation", "NotSupported":
			return true
		}
	}
	var resp *smithyhttp.ResponseError
	if errors.As(err, &resp) {
		switch resp.HTTPStatusCode() {
		case http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return true
		case http.StatusForbidden:
			return api == nil || api.ErrorCode() == "UnknownError" || api.ErrorCode() == ""
		}
	}
	return false
}

func (b *S3Backend) ListBlobSizes(prefix string, fn func(string, int64) error) error {
	err := b.listObjects(prefix, func(key string, size *int64) error {
		if size == nil || *size < 0 {
			return fmt.Errorf("S3 object %s has no valid listing size", key)
		}
		return fn(key, *size)
	})
	// Some credentials allow HEAD on known keys but not ListBucket.
	if s3OperationUnavailable(err) {
		return fmt.Errorf("%w: %w", errors.ErrUnsupported, err)
	}
	return err
}

func (b *S3Backend) ListBlobs(prefix string, fn func(string) error) error {
	var keys []string
	if err := b.listObjects(prefix, func(key string, _ *int64) error {
		keys = append(keys, key)
		return nil
	}); err != nil {
		return err
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := fn(key); err != nil {
			return err
		}
	}
	return nil
}

func (b *S3Backend) InspectArchive() (*Inventory, error) {
	result := &Inventory{}
	for _, section := range []string{"blocks/", "blobs/", "entries/"} {
		if err := b.listPhysical(section, func(physical string, _ *int64) error {
			if key, ok := canonicalS3Object(physical); ok {
				result.Objects = append(result.Objects, key)
			} else {
				result.InvalidPaths = append(result.InvalidPaths, physical)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	sort.Strings(result.Objects)
	sort.Strings(result.InvalidPaths)
	return result, nil
}

func (b *S3Backend) RemoveInvalidArchivePath(name string) error {
	section, _, _ := strings.Cut(name, "/")
	if _, valid := canonicalS3Object(name); valid || !archiveSection(section) || !strings.Contains(name, "/") {
		return pathInvalid("repair", name)
	}
	// Do not path.Clean this name: S3 permits literal dot components and repeated
	// slashes. Delete precisely the invalid object returned by the inventory.
	object := b.prefix + name
	_, err := b.client.DeleteObject(b.ctx, &s3.DeleteObjectInput{Bucket: &b.bucket, Key: &object})
	return s3ObjectError("repair", name, err)
}

func (b *S3Backend) PruneEmptyArchiveDirs() (int, error) { return 0, nil }

var _ Backend = (*S3Backend)(nil)
var _ ArchiveInspector = (*S3Backend)(nil)
