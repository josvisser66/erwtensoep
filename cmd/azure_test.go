package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"

	"josvisser.nl/erwtensoep/internal/testutil/azuretest"
	"josvisser.nl/erwtensoep/internal/testutil/s3test"
)

func TestAzureConfig(t *testing.T) {
	l := startLifecycle(t)
	path := filepath.Join(l.home, ".erwtensoep.json")
	pw := filepath.Join(l.home, "config-pass")
	l.write(pw, "fixture")
	l.write(path, `{
      "repositories":{"work":{"url":"azure://example/backups/work"}},
      "azure-accounts":{"example":{"tier":"Cool","credentials":{"account-key":"test-only-key"}}},
      "ls":{"azure-accounts":{"example":{"credentials":{"sas-token":"?sig=test-only-sas"}}}}
    }`)
	for _, command := range []string{"merge", "ls"} {
		out := l.run("@work", 0, "config", command)
		if strings.Contains(out, "test-only") {
			t.Fatal("configuration exposed credentials")
		}
		l.contains(out, "Cool")
		l.contains(out, "azure://example/backups/work")
	}
	l.contains(l.run("@work", 0, "--config-password-file", pw, "config", "encrypt"), "Encrypted 2")
	l.run("@work", 0, "config", "--check")
	data := l.read(path)
	if strings.Contains(data, "test-only") {
		t.Fatal("unencrypted Azure credential")
	}
	cfg, err := decodeConfig([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	key := &configKey{password: testPasswords("fixture")}
	cfg.deferEncryptedCredentials("", key)
	cfg.Ls.deferEncryptedCredentials("ls", key)
	loaded, err := cfg.AzureAccounts["example"].Credentials.Load()
	if err != nil || loaded.AccountKey != "test-only-key" {
		t.Fatalf("load key: %v", err)
	}
	loaded, err = cfg.Ls.AzureAccounts["example"].Credentials.Load()
	if err != nil || loaded.SASToken != "?sig=test-only-sas" {
		t.Fatalf("load SAS: %v", err)
	}
	for _, account := range []string{
		`{"server":"http://example.org"}`,
		`{"server":"https://example.org?sig=test-only-sas"}`,
		`{"tier":"Archive"}`,
		`{"credentials":{"account-key":"$MISSING"}}`,
		`{"credentials":{"entra":true,"sas-token":"sig=test-only-sas"}}`,
		`{"credentials":{"account-key":"test-only-key","sas-token":"sig=test-only-sas"}}`,
	} {
		l.write(path, `{"azure-accounts":{"example":`+account+`}}`)
		out := l.run("azure://example/backups/work", 1, "config", "--check")
		l.contains(out, "azure-accounts")
		if strings.Contains(out, "test-only") {
			t.Fatal("exposed secret in validation error")
		}
	}
}

func TestAzureCLIAzurite(t *testing.T) {
	az, s3 := azuretest.Start(t), s3test.New(t)
	l := startLifecycle(t)
	l.write(filepath.Join(l.home, ".erwtensoep.json"), fmt.Sprintf(`{
        "repositories":{"work":{"url":%q}},
        "azure-accounts":{%q:{"server":%q,"credentials":{"account-key":%q}}},
        "s3-buckets":{"bucket":{"server":%q,"credentials":{"access-key":%q,"secret-key":%q}}}
    }`, azuretest.URL+"work", azuretest.Account, az.Endpoint, az.Key, s3.URL, s3test.AccessKey, s3test.SecretKey))
	src := t.TempDir()
	l.write(filepath.Join(src, "example.txt"), "saved")
	pw := filepath.Join(l.home, "password")
	l.write(pw, "test archive password")
	for _, v := range []string{"0", "1"} {
		root := azuretest.URL + "encrypted"
		var flags []string
		args := []string{"merge", "--archive-version", v}
		if v == "0" {
			flags = []string{"--password-file", pw}
			args = append(args, "--encrypt")
		} else {
			root = "@work"
		}
		run := func(args ...string) string { return l.run(root, 0, append(flags, args...)...) }
		run(append(args, src)...)
		if v == "1" {
			run("snapshot", "create", "before")
		}
		l.write(filepath.Join(src, "file"+v), "new data")
		run("merge", src)
		l.contains(run("ls"), "example.txt")
		run("verify")
		run("fsck", "-n")
		run("stats")
		run("recover")
		l.contains(run("--read-only", "recover", "--list-locks"), "No active Azure leases")
		l.restore(root, "saved", flags...)
	}
	preview := azuretest.URL + "preview"
	l.run(preview, 0, "replicate", "--dry-run", "@work")
	l.run(preview, 1, "--read-only", "merge", src)
	if _, err := az.Client.NewBlobClient("preview/.erwtensoep-azure-lock").GetProperties(context.Background(), nil); !bloberror.HasCode(err, bloberror.BlobNotFound) {
		t.Fatalf("read-only or preview acquired a lease: %v", err)
	}
	const bucket = "s3://bucket/from-azure"
	l.run(bucket, 0, "replicate", "@work")
	l.restore(bucket, "saved", "--snapshot", "before")
	dest := azuretest.URL + "from-s3"
	l.run(dest, 0, "replicate", bucket)
	l.run(dest, 0, "diff", "@work")
	l.restore(dest, "saved")
	l.run(dest, 0, "compare", dest)
	l.run(t.TempDir(), 0, "merge_repo", "@work")
	configPass := filepath.Join(l.home, "config-password")
	l.write(configPass, "config test password")
	l.run(dest, 0, "--config-password-file", configPass, "config", "encrypt")
	l.run(dest, 0, "--config-password-file", configPass, "diff", bucket)
}
