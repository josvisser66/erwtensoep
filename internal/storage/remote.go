package storage

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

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

func remoteObjectKey(prefix, key string) (string, error) {
	if key == "" || path.IsAbs(key) || path.Clean(key) != key || key == "." || key == ".." ||
		strings.HasPrefix(key, "../") || strings.ContainsAny(key, "\\\x00") {
		return "", pathInvalid("key", key)
	}
	if section, hash, ok := splitFanoutKey(key); ok {
		key = filepath.ToSlash(fanoutPath(section, hash))
	}
	return prefix + key, nil
}

func canonicalRemoteObject(physical string) (string, bool) {
	section, suffix, _ := strings.Cut(physical, "/")
	if !archiveSection(section) {
		return physical, true
	}
	hash, ok := hashFromFanout(suffix)
	return section + "/" + hash, ok
}

type remoteLister interface {
	listPhysical(string, func(string, *int64) error) error
}

func listRemoteObjects(b remoteLister, prefix string, fn func(string, *int64) error) error {
	if prefix == "." {
		prefix = ""
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		if _, err := remoteObjectKey("", prefix); err != nil {
			return err
		}
		prefix += "/"
	}
	return b.listPhysical(prefix, func(physical string, size *int64) error {
		if key, ok := canonicalRemoteObject(physical); ok {
			return fn(key, size)
		}
		return nil
	})
}

func listRemoteKeys(b remoteLister, prefix string, fn func(string) error) error {
	var keys []string
	if err := listRemoteObjects(b, prefix, func(key string, _ *int64) error {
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

func inspectRemoteArchive(b remoteLister) (*Inventory, error) {
	result := &Inventory{}
	for _, section := range []string{"blocks/", "blobs/", "entries/"} {
		if err := b.listPhysical(section, func(physical string, _ *int64) error {
			if key, ok := canonicalRemoteObject(physical); ok {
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
