package archiveformat

import (
	"strings"
	"testing"
)

func TestDecodeIndexRefusesInvalidTombstones(t *testing.T) {
	const start = `{"version":1,"generation":1,"last_update":"2026-12-01T00:00:00Z","segments":{},"tombstones":`
	for _, field := range []string{`null`, `[42]`, `[""]`, `["../x"]`, `["/"]`, `["a/"]`, `["a","a"]`, `["b","a"]`, `[],"tombstones":[]`} {
		if idx, err := DecodeIndex(strings.NewReader(start+field+"}"), false); err == nil || idx != nil {
			t.Errorf("accepted invalid markers %s", field)
		}
	}
}

func TestDecodeIndexPreservesUsableSections(t *testing.T) {
	// The header may follow a damaged section. Keep the good sibling record
	// available to fsck even when a version group has the wrong JSON type.
	data := `{"entries":{"bad":42,"good":{"id":{"path":"good"}}},"blobs":{},"blocks":{},
         "generation":12,"last_update":"2025-01-01T00:00:00Z","version":0}`
	idx, err := DecodeIndex(strings.NewReader(data), false)
	if err != nil || len(idx.Problems) != 1 || idx.Problems[0].Field != "entries" {
		t.Fatalf("expected a repairable entries section: %+v, %v", idx, err)
	}
	if idx.Generation != 12 || idx.LastUpdate.Year() != 2025 || string(idx.Entries["good"]["id"]) != `{"path":"good"}` {
		t.Fatalf("lost usable metadata: %+v", idx)
	}
}

func TestDecodeIndexRefusesAmbiguousOrUnsupportedVersions(t *testing.T) {
	for _, data := range []string{
		`{"version":2,"broken":`, `{"version":0,"version":1}`, `{"version":18446744073709551616}`,
		`{"entries":[],"version":1}`, `{"version":1} {}`,
	} {
		idx, err := DecodeIndex(strings.NewReader(data), false)
		if err == nil || idx != nil || !strings.Contains(err.Error(), "version") {
			t.Errorf("%s: expected a fatal version error, got %+v, %v", data, idx, err)
		}
	}
}

func TestDecodeIndexRequiresCompleteHeader(t *testing.T) {
	const valid = `{"version":0,"generation":0,"last_update":"2025-12-31T00:00:00Z","blocks":{},"blobs":{},"entries":{}}`
	if idx, err := DecodeIndex(strings.NewReader(valid), false); err != nil || len(idx.Problems) != 0 {
		t.Fatalf("valid index: %+v, %v", idx, err)
	}
	for _, field := range []string{"version", "generation", "last_update", "blocks", "blobs", "entries"} {
		for _, bad := range []string{"null", "false", "[]"} {
			marker := `"` + field + `":`
			data := strings.Replace(valid, marker, marker+bad+`,"ignored":`, 1)
			idx, err := DecodeIndex(strings.NewReader(data), false)
			if err != nil || len(idx.Problems) != 1 || idx.Problems[0].Field != field {
				t.Errorf("%s: expected repairable field %q, got %+v, %v", data, field, idx, err)
			}
		}
	}
}

func TestSegmentManifestFormat(t *testing.T) {
	const header = `{"version":1,"generation":2,"last_update":"2026-01-02T00:00:00Z",`
	record := `"entries/a":"` + strings.Repeat("a", 64) + `"`
	valid := header + `"segments":{` + record + `}}`
	idx, err := DecodeIndex(strings.NewReader(valid), false)
	if err != nil || idx.Version != 1 || len(idx.Problems) != 0 || len(idx.Segments) != 1 {
		t.Fatalf("%+v %v", idx, err)
	}
	for _, bad := range []string{
		header + `"segments":null}`,
		header + `"segments":{},"blobs":{}}`,
		header + `"segments":{` + record + "," + record + `}}`,
		header + `"segments":{"entries/a":"../unexpected"}}`,
		strings.Replace(valid, `"version":1`, `"version":0`, 1),
	} {
		if _, err := DecodeIndex(strings.NewReader(bad), false); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
