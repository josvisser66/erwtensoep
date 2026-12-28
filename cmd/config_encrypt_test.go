package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func testPasswords(values ...string) storage.Password {
	return promptedPassword(func(string) ([]byte, error) {
		if len(values) == 0 {
			return nil, errors.New("unexpected password prompt")
		}
		password := values[0]
		values = values[1:]
		return []byte(password), nil
	}, "configuration", "Configuration")
}

func TestEncryptConfigRoundTrip(t *testing.T) {
	const password = "test passphrase"
	// Include escaped Unicode, quotes, mixed key casing and a large integer.
	plain := []byte(`{
	"max-size":9223372036854775807,
	"s3-buckets":{"one":{"credentials":{"access-key" : "test-id", "secret-key":"a\u2603\"b"}}},
	"s3-credentials":{"two":{"access-key":"test-id","secret-key":"$UNCHANGED"}},
	"compare":{"s3-buckets":{"one":{"credentials":{"ACCESS-KEY":"new-id","secret-key":"new-secret"}}}},
	"l\u017f":{"s3-credentials":{"two":{"access-key":"$KEEP","\u017fecret-key":"old-secret"}}}
}`)
	enc, count, err := encryptConfig(plain, testPasswords(password, password))
	if err != nil || count != 6 || bytes.Count(enc, []byte(encryptedPrefix)) != count {
		t.Fatalf("encrypted %d fields: %v", count, err)
	}
	for _, sensitive := range []string{"test-id", "new-id", "old-secret", "new-secret", "2603", password} {
		if bytes.Contains(enc, []byte(sensitive)) {
			t.Fatal("literal credential or password left in encrypted output")
		}
	}
	if !bytes.Contains(enc, []byte(`"max-size":9223372036854775807,`)) ||
		!bytes.Contains(enc, []byte(`"secret-key":"$UNCHANGED"`)) || !bytes.Contains(enc, []byte(`"access-key":"$KEEP"`)) {
		t.Fatal("encryption changed unrelated fields or environment references")
	}
	cfg, err := decodeConfig(enc)
	if err != nil {
		t.Fatal(err)
	}
	one := cfg.S3Buckets["one"].Credentials
	two := cfg.S3Credentials["two"]
	if one.AccessKey == two.AccessKey {
		t.Fatal("equal plaintexts produced identical ciphertext")
	}
	key := &configKey{password: testPasswords(password)}
	aad := credentialPath{"", "s3-buckets", "one"}.associatedData("access-key")
	if _, err := key.open(two.AccessKey, aad); err == nil {
		t.Fatal("accepted a key moved between buckets")
	}
	if _, err := key.open(one.SecretKey, aad); err == nil {
		t.Fatal("accepted a secret as an access key")
	}
	if _, err := key.open(cfg.Compare.S3Buckets["one"].Credentials.AccessKey, aad); err == nil {
		t.Fatal("accepted a key moved between command sections")
	}
	payload, err := parseEncrypted(one.AccessKey)
	if err != nil {
		t.Fatal(err)
	}
	payload[len(payload)-1] ^= 1
	tampered := encryptedPrefix + base64.RawStdEncoding.EncodeToString(payload) + "]"
	if _, err := key.open(tampered, aad); err == nil {
		t.Fatal("accepted tampered credential")
	}
	t.Setenv("UNCHANGED", "env-secret")
	t.Setenv("KEEP", "env-key")
	cfg.deferEncryptedCredentials("", key)
	cfg.Compare.deferEncryptedCredentials("compare", key)
	cfg.Ls.deferEncryptedCredentials("ls", key)
	for _, tc := range []struct {
		entry      storage.S3Credentials
		id, secret string
	}{
		{*one, "test-id", "a☃\"b"},
		{cfg.S3Credentials["two"], "test-id", "$UNCHANGED"},
		{*cfg.Compare.S3Buckets["one"].Credentials, "new-id", "new-secret"},
		{cfg.Ls.S3Credentials["two"], "$KEEP", "old-secret"},
	} {
		got, err := tc.entry.Load()
		if err != nil || got.AccessKey != tc.id || got.SecretKey != tc.secret {
			t.Fatalf("credential round trip failed: %v", err)
		}
	}
}

func TestConfigEncryptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".erwtensoep.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const plain = `{"s3-credentials":{"bucket":{"access-key":"example-id","secret-key":"$TEST_SECRET"}}}`
	write(plain)
	if _, err := encryptConfigFile(path, testPasswords("first", "second")); err == nil || read() != plain {
		t.Fatal("mismatched passwords changed the file")
	}
	if _, err := encryptConfigFile(path, func(bool) ([]byte, error) {
		write("{}")
		return []byte("test"), nil
	}); err == nil || read() != "{}" {
		t.Fatal("overwrote a concurrent edit")
	}
	write(plain)
	if n, err := encryptConfigFile(path, testPasswords("test", "test")); n != 1 || err != nil {
		t.Fatalf("first encryption: %d, %v", n, err)
	}
	first := read()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("encrypted file is not private")
	}
	if n, err := encryptConfigFile(path, testPasswords()); n != 0 || err != nil || read() != first {
		t.Fatalf("repeated encryption: %d, %v", n, err)
	}
	mixed := strings.Replace(first, "$TEST_SECRET", "additional-secret", 1)
	write(mixed)
	if _, err := encryptConfigFile(path, testPasswords("wrong")); err == nil || read() != mixed {
		t.Fatal("wrong password changed an existing encrypted configuration")
	}
	if n, err := encryptConfigFile(path, testPasswords("test")); n != 1 || err != nil {
		t.Fatalf("incremental encryption: %d, %v", n, err)
	}
	final := read()
	if !strings.HasPrefix(final, strings.Split(first, "$TEST_SECRET")[0]) || strings.Count(final, encryptedPrefix) != 2 {
		t.Fatal("existing ciphertext was replaced or new field was not encrypted")
	}
	for _, invalid := range []string{`{"s3-credentials":`, strings.Replace(plain, "example-id", "ENC[v1:bad]", 1)} {
		write(invalid)
		if _, err := encryptConfigFile(path, testPasswords()); err == nil || read() != invalid {
			t.Fatal("invalid configuration was rewritten")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("temporary file or backup left behind")
	}
}

func TestConfigPasswordSources(t *testing.T) {
	t.Parallel()
	bin, home, src := repositoryTestBinary(t), t.TempDir(), t.TempDir()
	server := s3test.NewForBucket(t, "backups", "private-id")
	const pass, wrong = "  private-config password  ", "private-wrong"
	configPath := filepath.Join(home, ".erwtensoep.json")
	plain := fmt.Sprintf(`{"archive-dir":"s3://backups/home","s3-buckets":{"backups":{
		"server":%q,"credentials":{"access-key":"private-id","secret-key":"private-secret"}}}}`, server.URL)
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	readConfig := func() string {
		t.Helper()
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	run := func(env, problem string, args ...string) string {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Dir = home
		c.Env = []string{"HOME=" + home, "XDG_CACHE_HOME=" + home, "ERWTENSOEP_CONFIG_PASSWORD=" + env}
		out, err := c.CombinedOutput()
		for _, secret := range []string{"private-", encryptedPrefix, "Configuration password: "} {
			if bytes.Contains(out, []byte(secret)) {
				t.Fatal("credential, password or interactive prompt in output")
			}
		}
		if (err != nil) != (problem != "") || !strings.Contains(string(out), problem) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}

	write(configPath, plain)
	run("", "ERWTENSOEP_CONFIG_PASSWORD cannot be empty", "config", "encrypt")
	run(pass, "nonempty path", "--config-password-file=", "config", "encrypt")
	run(pass, "configuration password file", "config", "encrypt", "--config-password-file", "missing")
	if readConfig() != plain {
		t.Fatal("failed password selection modified configuration")
	}
	run(pass, "", "config", "encrypt")
	encrypted := readConfig()
	if strings.Count(encrypted, encryptedPrefix) != 2 || strings.Contains(encrypted, "private-") {
		t.Fatal("environment-based encryption left plaintext in the configuration")
	}

	// Unused credentials and inspection must not touch either source.
	run("", "", "config", "encrypt", "--config-password-file", "missing")
	run("", "", "config", "--check", "--config-password-file", "missing")
	run("", "", "-a", "memory://", "--config-password-file", "missing", "ls")
	run(wrong, "incorrect configuration password", "ls")
	write(filepath.Join(home, "config.pass"), wrong+"\n")
	run(pass, "incorrect configuration password", "--config-password-file", "config.pass", "ls")
	run(pass, "configuration password file", "--config-password-file", "missing", "ls")
	if len(server.Requests()) != 0 {
		t.Fatal("contacted S3 before successful unlock")
	}

	// The file wins even with a conflicting environment variable. Preserve
	// spaces around the password, removing only the line ending.
	write(filepath.Join(home, "config.pass"), pass+"\r\n")
	write(filepath.Join(home, "repo.pass"), "private-repository\n")
	write(filepath.Join(src, "saved"), "some data")
	run(wrong, "", "--config-password-file", "config.pass", "--password-file", "repo.pass", "merge", "--encrypt", src)
	if out := run(pass, "", "ls", "--password-file", "repo.pass"); !strings.Contains(out, "saved") {
		t.Fatalf("failed to read encrypted S3 archive: %s", out)
	}
	run(pass, "repository password required", "ls")

	// A fresh file encrypted with the file flag also unlocks via the environment.
	write(configPath, plain)
	run(wrong, "", "config", "encrypt", "--config-password-file", "config.pass")
	if strings.Count(readConfig(), encryptedPrefix) != 2 {
		t.Fatal("file-based encryption did not protect both keys")
	}
	run(pass, "", "recover", "--list-locks")
}

func TestPasswordFileContents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.pass")
	full := strings.Repeat("a", 64<<10)
	for _, tc := range []struct{ data, want, problem string }{
		{"", "", "empty"}, {"\r\n", "", "empty"}, {" secret \n", " secret ", ""},
		{"secret\r\n", "secret", ""}, {"secret\n\n", "secret\n", ""},
		{full, full, ""}, {full + "x", "", "64 KiB"},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readPasswordFile(path, "configuration")
		if string(got) != tc.want || (err != nil) != (tc.problem != "") || err != nil && !strings.Contains(err.Error(), tc.problem) {
			t.Fatalf("password file of length %d returned %d bytes, error %v", len(tc.data), len(got), err)
		}
	}
}

func TestConfigEncryptedCredentialsOnDemand(t *testing.T) {
	bin, home := repositoryTestBinary(t), t.TempDir()
	first := s3test.NewForBucket(t, "first", "private-one")
	second := s3test.NewForBucket(t, "second", "private-two")
	first.Put("work/object", []byte("contents"))
	second.Put("backup/object", []byte("contents"))
	plain := []byte(fmt.Sprintf(`{
		"archive-dir":"s3://first/work",
		"s3-buckets":{
			"first":{"server":%q,"credentials":{"access-key":"private-one","secret-key":"private-secret"}},
			"second":{"server":%q,"credentials":{"access-key":"$PUBLIC_ID","secret-key":"$PUBLIC_SECRET"}}
		},
		"compare":{"s3-credentials":{"second":{"access-key":"private-two","secret-key":"private-other"}}},
		"stats":{"s3-credentials":{"first":{"access-key":"$FIRST_ID","secret-key":"$PUBLIC_SECRET"}}}
	}`, first.URL, second.URL))
	path := filepath.Join(home, ".erwtensoep.json")
	run := func(wantError bool, want string, args ...string) {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Dir = home
		c.Env = []string{"HOME=" + home, "FIRST_ID=private-one", "PUBLIC_ID=private-two", "PUBLIC_SECRET=private-env"}
		c.Stdin = strings.NewReader("test password\n")
		out, err := c.CombinedOutput()
		for _, sensitive := range []string{"private-", "test password", encryptedPrefix, "Configuration password: "} {
			if bytes.Contains(out, []byte(sensitive)) {
				t.Fatal("credential leaked or password prompted on non-terminal stdin")
			}
		}
		if (err != nil) != wantError || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(path, plain, 0600); err != nil {
		t.Fatal(err)
	}
	run(true, "stdin is not a terminal", "config", "encrypt")
	if original, err := os.ReadFile(path); err != nil || !bytes.Equal(original, plain) {
		t.Fatal("failed encryption changed original file")
	}
	enc, _, err := encryptConfig(plain, testPasswords("test password", "test password"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, enc, 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "unchanged", "config", "encrypt")
	run(false, "[redacted]", "config")
	run(false, "valid", "config", "--check")
	run(false, "[redacted]", "config", "compare")
	run(false, "Hello", "hello")
	run(false, "", "-a", "memory://", "ls")
	run(true, "output directory", "restore", "missing")
	run(true, "read-only", "--read-only", "merge", "missing")
	run(true, "stdin is not a terminal", "ls")
	run(true, "stdin is not a terminal", "fsck", "--no")
	run(true, "stdin is not a terminal", "compare", "s3://second/backup")
	if len(first.Requests()) != 0 || len(second.Requests()) != 0 {
		t.Fatal("a request was sent without unlocking the selected credentials")
	}
	// Read commands now require an initialized repository.
	fixture := repositoryTestFixture(t)
	for _, server := range []*s3test.Server{first, second} {
		if err := filepath.WalkDir(fixture, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(fixture, path)
			if err != nil {
				return err
			}
			prefix := "backup/"
			if server == first {
				prefix = "work/"
			}
			server.Put(prefix+filepath.ToSlash(rel), data)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	run(false, "", "-a", "s3://second/backup", "ls")
	run(false, "Stored blocks", "stats") // Command credentials override the encrypted pair.

	// A malformed field is a validation error, but does not prevent an
	// unrelated operation from using its own credentials.
	bad := bytes.Replace(enc, []byte(`"secret-key":"`+encryptedPrefix), []byte(`"secret-key":"ENC[unknown:`), 1)
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	run(true, "unsupported encrypted", "config", "--check")
	run(true, "unsupported encrypted", "ls")
	run(false, "", "-a", "s3://second/backup", "ls")

	cfg, err := decodeConfig(enc)
	if err != nil {
		t.Fatal(err)
	}
	key := &configKey{password: testPasswords("test password")}
	cfg.deferEncryptedCredentials("", key)
	cfg.Compare.deferEncryptedCredentials("compare", key)
	var walk storage.ArchiveWalkOptions
	cfg.mergeBuckets(&walk.S3)
	cfg.Compare.mergeBuckets(&walk.S3)
	if key.aead != nil {
		t.Fatal("merging settings unlocked a credential")
	}
	result, err := fs.CompareArchives("s3://first/work", "s3://second/backup", fs.CompareOptions{Left: walk, Right: walk})
	if err != nil || !result.Equal() || result.Matched != int64(len(first.Snapshot())) {
		t.Fatalf("two buckets with one unlock: %v %v", result, err)
	}
}
