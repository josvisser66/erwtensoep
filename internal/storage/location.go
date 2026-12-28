package storage

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// RepositoryLocation selects the backend and carries its native location.
// Path is absolute for local directories and packed files. Object stores retain their URLs.
type RepositoryLocation struct {
	Backend  string
	Path     string
	barePath bool
}

var schemePrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// ValidBackend also accepts the implicit automatic selector.
func ValidBackend(backend string) bool {
	switch strings.ToLower(backend) {
	case "", "auto", "local", "tar", "zip", "tgz", "s3", "azure", "memory":
		return true
	}
	return false
}

// ParseRepositoryLocation is shared by ordinary commands and both sides of
// compare. Only URLs are percent-decoded. Bare paths default to directories;
// an existing tar filename and explicit legacy backend selectors are supported.
func ParseRepositoryLocation(raw, backend string) (RepositoryLocation, error) {
	var loc RepositoryLocation
	if raw == "" {
		return loc, errors.New("archive-dir is required")
	}
	backend = strings.ToLower(backend)
	if !ValidBackend(backend) {
		return loc, fmt.Errorf("unknown storage backend %q", backend)
	}

	prefix := schemePrefix.FindString(raw)
	scheme := strings.ToLower(strings.TrimSuffix(prefix, ":"))
	switch scheme {
	case "file", "tar", "zip", "tgz", "s3", "azure", "memory":
		if !strings.HasPrefix(raw[len(prefix):], "//") {
			return loc, fmt.Errorf("use %s:// for a repository URL or ./ for a literal relative path", scheme)
		}
	case "":
		// Includes absolute paths, even when a component contains ://.
	default:
		if strings.HasPrefix(raw[len(prefix):], "//") {
			return loc, fmt.Errorf("unsupported archive URL scheme %q", scheme)
		}
		scheme = "" // A colon in an ordinary filename is literal.
	}

	if scheme == "" {
		switch backend {
		case "azure":
			return loc, errors.New("Azure storage requires an azure://account/container/prefix location")
		case "s3":
			return loc, errors.New("S3 storage requires an s3://bucket/prefix location")
		case "memory":
			return RepositoryLocation{Backend: "memory", Path: "memory://"}, nil
		}
		name, err := filepath.Abs(raw)
		if err != nil {
			return loc, err
		}
		kind := "local"
		if Packed(backend) {
			kind = backend
		} else if IsTarArchive(name) {
			kind = "tar"
		}
		return RepositoryLocation{Backend: kind, Path: name, barePath: true}, nil
	}

	kind := scheme
	if scheme == "file" {
		kind = "local"
	}
	// "local" was the default in older configurations and allows a URL
	// to select storage. Other explicit selectors must agree with the URL.
	if backend != "" && backend != "auto" && backend != "local" && backend != kind {
		return loc, fmt.Errorf("%s repository URL conflicts with storage backend %q", scheme, backend)
	}
	if scheme == "azure" {
		if _, _, _, err := ParseAzureArchive(raw); err != nil {
			return loc, err
		}
		return RepositoryLocation{Backend: kind, Path: raw}, nil
	}
	if scheme == "s3" {
		if _, _, err := ParseS3Archive(raw); err != nil {
			return loc, err
		}
		return RepositoryLocation{Backend: kind, Path: raw}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || strings.ContainsAny(raw, "?#") || strings.ContainsRune(u.Path, 0) {
		return loc, fmt.Errorf("invalid %s repository URL; credentials, query and fragment are unsupported", scheme)
	}
	if scheme == "memory" {
		if u.Host != "" || (u.Path != "" && u.Path != "/") {
			return loc, errors.New("use memory:// for a temporary in-memory repository")
		}
		return RepositoryLocation{Backend: kind, Path: "memory://"}, nil
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return loc, fmt.Errorf("%s repository URLs require an empty host or localhost", scheme)
	}
	name := filepath.FromSlash(u.Path)
	if !filepath.IsAbs(name) {
		return loc, fmt.Errorf("%s repository URLs require an absolute path, e.g. %s:///path/to/archive", scheme, scheme)
	}
	return RepositoryLocation{Backend: kind, Path: filepath.Clean(name)}, nil
}

// Open creates the selected backend. A memory repository lasts for this open
// instance. S3 selects by bucket, Azure by account and tar uses prefix and progress.
func (loc RepositoryLocation) Open(s3Options S3Options, azureOptions AzureOptions, tarOptions TarOptions) (Backend, error) {
	switch loc.Backend {
	case "local":
		return NewLocalBackend(loc.Path), nil
	case "zip", "tgz":
		return openPacked(loc, tarOptions)
	case "tar":
		return NewTarBackend(loc.Path, tarOptions)
	case "azure":
		return NewAzureBackend(loc.Path, azureOptions)
	case "s3":
		return newS3Backend(loc.Path, s3Options)
	case "memory":
		return NewMemoryBackend(), nil
	default:
		return nil, fmt.Errorf("unknown storage backend %q", loc.Backend)
	}
}
