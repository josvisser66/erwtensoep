package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestConfigCommand(t *testing.T) {
	bin, home := repositoryTestBinary(t), t.TempDir()
	path := filepath.Join(home, ".erwtensoep.json")
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantErr string, args ...string) (string, string) {
		t.Helper()
		c := exec.Command(bin, append([]string{"config"}, args...)...)
		c.Dir = home
		c.Env = []string{"HOME=" + home, "AWS_ACCESS_KEY_ID=private-default-id",
			"AWS_SECRET_ACCESS_KEY=private-default-secret", "AWS_SESSION_TOKEN=private-token",
			"AWS_DEFAULT_REGION=default-region", "CONFIG_KEY=private-from-env"}
		var out, errOut bytes.Buffer
		c.Stdout, c.Stderr = &out, &errOut
		c.Stdin = strings.NewReader("yes\n")
		err := c.Run()
		for _, secret := range []string{"private-", "$CONFIG_KEY", "$MISSING_KEY"} {
			if strings.Contains(out.String()+errOut.String(), secret) {
				t.Fatal("credential or reference leaked in output")
			}
		}
		if (err != nil) != (wantErr != "") || !strings.Contains(errOut.String(), wantErr) || (err != nil && out.Len() > 0) {
			t.Fatalf("config %v: %v, stdout %q, stderr %q", args, err, out.String(), errOut.String())
		}
		return out.String(), errOut.String()
	}
	report := func(args ...string) map[string]any {
		t.Helper()
		out, stderr := run("", args...)
		var got map[string]any
		dec := json.NewDecoder(strings.NewReader(out))
		dec.UseNumber()
		if !json.Valid([]byte(out)) || dec.Decode(&got) != nil || stderr != "" {
			t.Fatalf("expected JSON report, got %q, stderr %q", out, stderr)
		}
		return got
	}

	out, stderr := run("")
	if !json.Valid([]byte(out)) || !strings.Contains(stderr, "defaults") || !strings.Contains(out, "9223372036854775807") {
		t.Fatalf("missing file: %q %q", out, stderr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("config created a file")
	}
	server := s3test.New(t)
	config := fmt.Sprintf(`{
		"archive-dir":"@main", "min-size":5, "shallow":true,"workers":4,
		"repositories":{
			"main":{"url":"missing","read-only":true},
			"snapshot":{"url":"tar:///does-not-exist.tar"},
			"remote":{"url":"s3://bucket/site"}
		},
		"endpoint_url":%q,
		"s3-credentials":{"legacy":{"access-key":"private-old","secret-key":"private-old-secret"}},
		"s3-buckets":{
			"bucket":{"region":"bucket-region","credentials":{"access-key":"private-id","secret-key":"$CONFIG_KEY"}},
			"other":{"server":"https://example.org"}
		},
		"merge":{"min-size":0, "max-size":99, "dry-run":true, "auto-recover":false},
		"verify":{"shallow":false,"workers":8},
		"cli":{"archive-dir":"@snapshot"},
		"compare":{"archive-dir":"@remote","s3-buckets":{"bucket":{"region":"other-region"}}}
	}`, server.URL)
	write(config)
	all := report()
	if all["verify"].(map[string]any)["workers"] != json.Number("8") || report("merge_repo")["workers"] != json.Number("4") || report("merge")["workers"] != json.Number("4") || report("compare")["workers"] != nil {
		t.Fatal(all)
	}
	if all["archive-dir"] != "@main" || all["resolved-backend"] != "local" || all["read-only"] != true ||
		all["region"] != "default-region" || all["verify"].(map[string]any)["shallow"] != false {
		t.Fatal(all)
	}
	merge := report("merge", "--read-only=false")
	if merge["auto-recover"] != false || report("merge_repo")["auto-recover"] != true || report("verify")["auto-recover"] != nil {
		t.Fatal("incorrect auto-recover defaults or scope", all)
	}
	if merge["min-size"] != json.Number("0") || merge["max-size"] != json.Number("99") || merge["dry-run"] != true ||
		merge["sb-write-threshold"] != json.Number("1000000000") || merge["read-only"] != false || merge["shallow"] != nil {
		t.Fatal(merge)
	}
	if v := report("cli", "--read-only=false"); v["resolved-backend"] != "tar" || v["read-only"] != true {
		t.Fatal(v)
	}
	compare := report("compare")
	if compare["region"] != "other-region" || compare["endpoint_url"] != server.URL || compare["shallow"] != true || compare["read-only"] != true {
		t.Fatal(compare)
	}
	buckets := compare["s3-buckets"].(map[string]any)
	for _, name := range []string{"bucket", "legacy"} {
		b := buckets[name].(map[string]any)
		keys := b["credentials"].(map[string]any)
		if keys["access-key"] != "[redacted]" || keys["secret-key"] != "[redacted]" || b["server"] != server.URL {
			t.Fatal(b)
		}
	}
	if buckets["other"].(map[string]any)["credentials"] != "AWS environment" {
		t.Fatal(buckets)
	}
	overridden := report("merge", "-a", "@remote", "--endpoint_url", "https://override.test", "--region=override")
	if overridden["resolved-archive"] != "s3://bucket/site" || overridden["endpoint_url"] != "https://override.test" || overridden["region"] != "override" {
		t.Fatal(overridden)
	}
	if out, _ := run("", "--check"); !strings.Contains(out, "valid") || strings.Contains(out, "bucket") {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(home, "missing")); !os.IsNotExist(err) || len(server.Requests()) != 0 {
		t.Fatal("config accessed storage")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != config {
		t.Fatal("config modified its input")
	}
	run("unknown command", "unknown")
	run("endpoint_url", "--endpoint-url=https://private-id:private-secret@host")

	// Compare treats bare regular files as tar inputs regardless of suffix.
	// Reporting the backend must work without reading a tar header.
	if err := os.WriteFile(filepath.Join(home, "packed.backup"), []byte("unindexed"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := report("compare", "-a", "packed.backup"); v["resolved-backend"] != "tar" {
		t.Fatal(v)
	}

	for _, tc := range []struct{ data, want string }{
		{`{"archive-dir": "private-invalid",}`, "JSON"},
		{`{} {}`, "unexpected data"},
		{`null`, "null"},
		{`{"merge":{"max-size":null}}`, "null"},
		{`{"read-only":false,"read-only":true}`, "duplicate field"},
		{`{"merge":{"min-szie":3}}`, "unknown field"},
		{`{"merge":{"dry-run":"private-typo"}}`, "wrong type"},
		{`{"ls":{"min-size":3}}`, "does not support"},
		{`{"workers":0}`, "workers"},
		{`{"merge":{"workers":65}}`, "workers"},
		{`{"compare":{"workers":2}}`, "does not support"},
		{`{"cli":{"ls":{}}}`, "nested"},
		{`{"merge":{"repositories":{}}}`, "top level"},
		{`{"storage-backend":"bad"}`, "storage-backend"},
		{`{"archive-dir":"file:///repo","storage-backend":"s3"}`, "incompatible"},
		{`{"archive-dir":"@missing"}`, "unknown repository"},
		{`{"repositories":{"bad":{"url":"@other"}}}`, "nested"},
		{`{"repositories":{"bad":{"url":"s3://private-user:private-secret@host"}}}`, "invalid repository"},
		{`{"compare":{"tar-prefix":"../oops"}}`, "tar-prefix"},
		{`{"merge":{"min-size":-1}}`, "nonnegative"},
		{`{"min-size":5,"merge":{"max-size":4}}`, "min-size exceeds"},
		{`{"archive-dir":"s3://bucket/site"}`, "requires a server"},
		{`{"endpoint_url":"https://private-user:private-secret@host"}`, "endpoint_url"},
		{`{"s3-buckets":{"bucket":{"server":"https://example.org/?key=private-token"}}}`, "server"},
		{`{"s3-buckets":{"s3://private-user:private-secret@host":{}}}`, "bucket name"},
		{`{"s3-buckets":{"foo":{"credentials":{"secret-key":"private-only"}}}}`, "access-key"},
		{`{"s3-credentials":{"foo":{"access-key":"private-only","secret-key":"$MISSING_KEY"}}}`, "secret-key"},
		{`{"compare":{"s3-buckets":{"foo":{"credentials":{"access-key":"private-only","secret-key":"$"}}}}}`, "secret-key"},
	} {
		write(tc.data)
		run(tc.want, "verify")
	}
}
