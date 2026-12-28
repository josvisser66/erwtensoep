package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/tarutil"
)

// Both command execution and inspection reject
// typos, duplicate keys and nulls that encoding/json would silently ignore.
func decodeConfig(data []byte) (*config, error) {
	return decodeConfigFields(data, nil)
}

// The optional visitor receives the original byte range for string values
// so encryption can preserve every unrelated byte, including large integers.
type configStringVisitor func(path []string, value string, start, end int64) error

func decodeConfigFields(data []byte, visit configStringVisitor) (*config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg config
	if err := dec.Decode(&cfg); err != nil {
		var syntax *json.SyntaxError
		var mismatch *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntax):
			return nil, fmt.Errorf("invalid JSON at byte %d", syntax.Offset)
		case errors.As(err, &mismatch):
			return nil, fmt.Errorf("wrong type for %q at byte %d (expected %s)", mismatch.Field, mismatch.Offset, mismatch.Type)
		case strings.HasPrefix(err.Error(), "json: unknown field ") && !strings.ContainsAny(err.Error(), "/@?#"):
			return nil, err
		default:
			return nil, errors.New("expected a complete JSON object")
		}
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the configuration object")
	}
	// The typed decode above guarantees that every collection is an object.
	keys := json.NewDecoder(bytes.NewReader(data))
	keys.UseNumber()
	if err := checkConfigKeys(keys, nil, visit); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func checkConfigKeys(dec *json.Decoder, path []string, visit configStringVisitor) error {
	start := dec.InputOffset()
	token, err := dec.Token()
	if err != nil || token == nil {
		return fmt.Errorf("unexpected null or invalid value at byte %d", dec.InputOffset())
	}
	if token != json.Delim('{') {
		if value, ok := token.(string); ok && visit != nil {
			// start points immediately after the key, before the colon.
			return visit(path, value, start, dec.InputOffset())
		}
		return nil
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invalid key at byte %d", dec.InputOffset())
		}
		name := key.(string)
		if seen[name] {
			return fmt.Errorf("duplicate field %q at byte %d", name, dec.InputOffset())
		}
		seen[name] = true
		if err := checkConfigKeys(dec, append(path, name), visit); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// Validate each definition even if it is unused or overridden. Never include
// credential values, URL contents or raw input lines in diagnostics.
func (cfg *config) validateSection(command string, aliases repositoryAliases) error {
	if command != "" {
		if cfg.Repositories != nil {
			return errors.New("repositories must be defined at the top level")
		}
		for _, sub := range cfg.sections() {
			if sub != nil {
				return errors.New("command sections cannot be nested")
			}
		}
		allowed := configDefaults(command)
		for key := range cfg.values() {
			if _, ok := allowed[key]; !ok {
				return fmt.Errorf("%s does not support %s", command, key)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Repositories)) {
		if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "@") {
			return errors.New("repositories requires nonempty names without a leading @")
		}
		repo, err := aliases.resolve("@" + name)
		if err != nil {
			return err
		}
		if _, err := storage.ParseRepositoryLocation(repo.URL, "auto"); err != nil || strings.ContainsRune(repo.URL, 0) {
			return fmt.Errorf("repositories.%q.url: invalid repository location", name)
		}
	}
	if cfg.CacheBytes != nil && *cfg.CacheBytes < -1 {
		return errors.New("index-cache-bytes must be -1 or nonnegative")
	}
	if cfg.StorageBackend != nil && !storage.ValidBackend(*cfg.StorageBackend) {
		return errors.New("storage-backend must be auto, local, tar, zip, tgz, s3, azure or memory")
	}
	if cfg.ArchiveDir != nil {
		if _, err := resolveConfigLocation(aliases, *cfg.ArchiveDir, "auto"); err != nil {
			return err
		}
	}
	if cfg.TarPrefix != nil && *cfg.TarPrefix != "" {
		if _, err := tarutil.Path(*cfg.TarPrefix, true); err != nil {
			return errors.New("tar-prefix must be relative and cannot contain ..")
		}
	}
	if (cfg.MinSize != nil && *cfg.MinSize < 0) || (cfg.MaxSize != nil && *cfg.MaxSize < 0) {
		return errors.New("min-size and max-size must be nonnegative")
	}
	if cfg.Workers != nil {
		if err := fs.ValidateWorkers(*cfg.Workers); err != nil {
			return err
		}
	}
	if cfg.ChangeDetection != nil {
		if err := fs.ValidateChangeDetection(*cfg.ChangeDetection); err != nil {
			return err
		}
	}
	if cfg.Overwrite != nil {
		if err := fs.ValidateOverwrite(*cfg.Overwrite); err != nil {
			return err
		}
	}
	if cfg.SBThreshold != nil && *cfg.SBThreshold < 0 {
		return errors.New("sb-write-threshold must be nonnegative")
	}
	if cfg.EndpointURL != nil {
		if err := storage.ValidateS3Endpoint(*cfg.EndpointURL); err != nil {
			return fmt.Errorf("endpoint_url: %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.AzureAccounts)) {
		account := cfg.AzureAccounts[name]
		if err := account.Validate(name); err != nil {
			return fmt.Errorf("azure-accounts: %w", err)
		}
		if c := account.Credentials; c != nil {
			for _, v := range []string{c.AccountKey, c.SASToken} {
				if isEncrypted(v) {
					if _, err := parseEncrypted(v); err != nil {
						return fmt.Errorf("azure-accounts: %w", err)
					}
				}
			}
		}
	}
	for _, bucket := range slices.Sorted(maps.Keys(cfg.S3Buckets)) {
		if err := validateBucket(bucket, cfg.S3Buckets[bucket]); err != nil {
			return fmt.Errorf("s3-buckets: %w", err)
		}
	}
	for _, bucket := range slices.Sorted(maps.Keys(cfg.S3Credentials)) {
		creds := cfg.S3Credentials[bucket]
		if err := validateBucket(bucket, storage.S3Bucket{Credentials: &creds}); err != nil {
			return fmt.Errorf("s3-credentials: %w", err)
		}
	}
	return nil
}

func validateBucket(name string, bucket storage.S3Bucket) error {
	if parsed, _, err := storage.ParseS3Archive("s3://" + name); err != nil || parsed != name {
		return errors.New("expected a bucket name without a scheme or prefix")
	}
	if bucket.Server != nil {
		if err := storage.ValidateS3Endpoint(*bucket.Server); err != nil {
			return fmt.Errorf("bucket %q server: %w", name, err)
		}
	}
	if c := bucket.Credentials; c != nil {
		if err := validateCredentials(*c); err != nil {
			return fmt.Errorf("bucket %q: %w", name, err)
		}
	}
	return nil
}

// Check both fields before asking for a password. A missing environment
// variable or malformed second field makes unlocking the first unnecessary.
func validateCredentials(c storage.S3Credentials) error {
	for _, value := range []string{c.AccessKey, c.SecretKey} {
		if isEncrypted(value) {
			if _, err := parseEncrypted(value); err != nil {
				return err
			}
		}
	}
	return c.Validate()
}
