package storage

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

type AzureOptions struct {
	Accounts map[string]AzureAccount `json:"-"`
}

type AzureAccount struct {
	Server      *string           `json:"server"`
	Tier        *string           `json:"tier"`
	Credentials *AzureCredentials `json:"credentials"`
}

type AzureCredentials struct {
	AccountKey string                           `json:"account-key"`
	SASToken   string                           `json:"sas-token"`
	Entra      bool                             `json:"entra"`
	Load       func() (AzureCredentials, error) `json:"-"`
}

var azureAccountName = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
var azureContainerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// ParseAzureArchive accepts a container root or a prefix with an optional
// trailing slash. Never clean ambiguous names into a different repository.
func ParseAzureArchive(raw string) (account, containerName, prefix string, err error) {
	u, err := url.Parse(raw)
	invalid := errors.New("expected azure://account/container[/prefix] without credentials, query or fragment")
	if err != nil || u.Scheme != "azure" || u.User != nil || !azureAccountName.MatchString(u.Host) ||
		strings.ContainsAny(raw, "?#") || strings.Contains(strings.ToLower(u.RawPath), "%2f") {
		return "", "", "", invalid
	}
	name := strings.TrimPrefix(u.Path, "/")
	containerName, prefix, _ = strings.Cut(name, "/")
	if !azureContainerName.MatchString(containerName) || strings.Contains(containerName, "--") ||
		strings.Contains(name, "//") || strings.Contains(name, "\\") ||
		!utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		path.Clean(name) != strings.TrimSuffix(name, "/") {
		return "", "", "", invalid
	}
	return u.Host, containerName, strings.TrimSuffix(prefix, "/"), nil
}

func (a AzureAccount) Endpoint(account string) string {
	if a.Server != nil {
		return strings.TrimSuffix(*a.Server, "/")
	}
	return "https://" + account + ".blob.core.windows.net"
}

func (a AzureAccount) Validate(account string) error {
	if !azureAccountName.MatchString(account) {
		return errors.New("invalid Azure storage account name")
	}
	u, err := url.Parse(a.Endpoint(account))
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(a.Endpoint(account), "?#") ||
		(u.Path != "" && u.Path != "/"+account) || u.RawPath != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"))) {
		return errors.New("expected an HTTPS Azure Blob service endpoint without credentials, query or fragment (HTTP only on loopback)")
	}
	if a.Tier != nil {
		switch strings.ToLower(*a.Tier) {
		case "hot", "cool", "cold":
		default:
			return errors.New("Azure tier must be Hot, Cool or Cold")
		}
	}
	if c := a.Credentials; c != nil && c.Load == nil {
		methods := 0
		if c.Entra {
			methods++
		}
		for _, v := range []string{c.AccountKey, c.SASToken} {
			if v == "" {
				continue
			}
			methods++
			if _, err := credentialValue("Azure credential", v); err != nil {
				return errors.New("Azure credential references a missing or empty environment variable")
			}
		}
		if methods != 1 {
			return errors.New("choose exactly one Azure credential: account-key, sas-token or entra=true")
		}
	}
	return nil
}

func (a AzureAccount) dataTier() *blob.AccessTier {
	if a.Tier == nil {
		return nil
	}
	t := blob.AccessTierHot
	switch strings.ToLower(*a.Tier) {
	case "cool":
		t = blob.AccessTierCool
	case "cold":
		t = blob.AccessTierCold
	}
	return &t
}

// Decrypt only the selected account and only when a request is needed.
// Keep SAS tokens out of archive URLs, diagnostics and redirected requests.
func (a AzureAccount) client(account, name string) (*container.Client, error) {
	endpoint := a.Endpoint(account) + "/" + name
	c := AzureCredentials{Entra: true}
	if a.Credentials != nil {
		c = *a.Credentials
		if c.Load != nil {
			var err error
			c, err = c.Load()
			if err != nil {
				return nil, err
			}
		}
	}
	opts := &container.ClientOptions{}
	opts.Transport = &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	opts.Retry.MaxRetries = 2
	switch {
	case c.AccountKey != "":
		key, err := credentialValue("account-key", c.AccountKey)
		if err != nil {
			return nil, errors.New("missing Azure account key")
		}
		credential, err := container.NewSharedKeyCredential(account, key)
		if err != nil {
			return nil, errors.New("invalid Azure account key")
		}
		client, err := container.NewClientWithSharedKeyCredential(endpoint, credential, opts)
		if err != nil {
			return nil, errors.New("cannot initialize Azure shared key client")
		}
		return client, nil
	case c.SASToken != "":
		token, err := credentialValue("sas-token", c.SASToken)
		token = strings.TrimPrefix(token, "?")
		q, parseErr := url.ParseQuery(token)
		if err != nil || parseErr != nil || q.Get("sig") == "" || strings.ContainsAny(token, "#?\r\n") {
			return nil, errors.New("invalid Azure SAS token")
		}
		client, err := container.NewClientWithNoCredential(endpoint+"?"+token, opts)
		if err != nil {
			return nil, errors.New("cannot initialize Azure SAS client")
		}
		return client, nil
	case c.Entra:
		if !strings.HasPrefix(endpoint, "https://") {
			return nil, errors.New("Microsoft Entra ID requires HTTPS")
		}
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err == nil {
			if client, err := container.NewClient(endpoint, cred, opts); err == nil {
				return client, nil
			}
		}
		return nil, fmt.Errorf("cannot initialize Microsoft Entra ID for Azure account %q", account)
	default:
		return nil, errors.New("missing Azure credentials")
	}
}
