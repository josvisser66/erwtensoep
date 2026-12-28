package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/storage"
)

func newConfigEncryptCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "encrypt",
		Short: "Password-protect literal S3 and Azure credentials in ~/.erwtensoep.json",
		Long: "Encrypt S3 keys, Azure account keys and SAS tokens in all accounts and command\n" +
			"sections of ~/.erwtensoep.json. Leave $NAME references unchanged.\n" +
			"Use --config-password-file FILE or ERWTENSOEP_CONFIG_PASSWORD for unattended\n" +
			"use. Otherwise enter the password in a terminal and confirm a new one.\n" +
			"When adding keys to an encrypted file, supply its existing password.\n" +
			"Only commands that use encrypted keys need to unlock them.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := configPath()
			if err != nil {
				return err
			}
			count, err := encryptConfigFile(path, configPassword(cmd))
			if err != nil {
				return fmt.Errorf("encrypt ~/.erwtensoep.json: %w", err)
			}
			if count == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No plaintext credentials to encrypt. Configuration unchanged.")
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Encrypted %d credential fields in ~/.erwtensoep.json.\n", count)
			}
			return nil
		},
	}
}

type configSecret struct {
	start, end int64
	value      string
	aad        []byte
}

// Both the current and legacy layouts may also occur in command sections.
// JSON field names are case-insensitive, but bucket and account names are exact.
func secretPath(path []string) (credentialPath, string, error) {
	var p credentialPath
	// Match encoding/json's Unicode case folding for struct fields. Simple
	// lowercasing can miss a credential the ordinary loader would accept.
	field := path[len(path)-1]
	switch {
	case strings.EqualFold(field, "account-key"):
		field = "account-key"
	case strings.EqualFold(field, "sas-token"):
		field = "sas-token"
	case strings.EqualFold(field, "access-key"):
		field = "access-key"
	case strings.EqualFold(field, "secret-key"):
		field = "secret-key"
	default:
		return p, "", nil
	}
	if !strings.EqualFold(path[0], "s3-buckets") && !strings.EqualFold(path[0], "s3-credentials") {
		for command := range (&config{}).sections() {
			if strings.EqualFold(path[0], command) {
				p.command, path = command, path[1:]
				break
			}
		}
	}
	switch {
	case len(path) == 4 && strings.EqualFold(path[0], "azure-accounts") && strings.EqualFold(path[2], "credentials"):
		p.format = "azure-accounts"
	case len(path) == 4 && strings.EqualFold(path[0], "s3-buckets") && strings.EqualFold(path[2], "credentials"):
		p.format = "s3-buckets"
	case len(path) == 3 && strings.EqualFold(path[0], "s3-credentials"):
		p.format = "s3-credentials"
	default:
		return p, "", errors.New("unexpected credential location in configuration")
	}
	p.bucket = path[1]
	return p, field, nil
}

func encryptConfig(data []byte, password storage.Password) ([]byte, int, error) {
	var plain, protected []configSecret
	_, err := decodeConfigFields(data, func(path []string, value string, start, end int64) error {
		p, field, err := secretPath(path)
		if err != nil || field == "" {
			return err
		}
		if strings.HasPrefix(value, "$") || value == "" {
			return nil
		}
		start += int64(bytes.IndexByte(data[start:end], '"'))
		item := configSecret{start, end, value, p.associatedData(field)}
		if isEncrypted(value) {
			if _, err := parseEncrypted(value); err != nil {
				return err
			}
			protected = append(protected, item)
		} else {
			plain = append(plain, item)
		}
		return nil
	})
	if err != nil || len(plain) == 0 {
		return nil, 0, err
	}

	key := &configKey{password: password}
	if len(protected) == 0 {
		salt := make([]byte, saltSize)
		if _, err := rand.Read(salt); err != nil {
			return nil, 0, err
		}
		if err := key.unlock(salt, true); err != nil {
			return nil, 0, err
		}
	} else {
		// Authenticate the existing password before protecting new values.
		// Existing ciphertext stays byte-for-byte intact.
		for _, item := range protected {
			if _, err := key.open(item.value, item.aad); err != nil {
				return nil, 0, err
			}
		}
	}

	var output bytes.Buffer
	var offset int64
	for _, item := range plain {
		encoded, err := key.seal(item.value, item.aad)
		if err != nil {
			return nil, 0, err
		}
		output.Write(data[offset:item.start])
		fmt.Fprintf(&output, "%q", encoded)
		offset = item.end
	}
	output.Write(data[offset:])
	return output.Bytes(), len(plain), nil
}

func encryptConfigFile(path string, password storage.Password) (int, error) {
	// Preserve dotfile symlinks by replacing their target in its own directory.
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("configuration must be a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	defer clear(data)
	encrypted, count, err := encryptConfig(data, password)
	if err != nil || count == 0 {
		return 0, err
	}
	// Only encrypted output is ever written to the temporary file (mode 0600).
	tmp, err := os.CreateTemp(filepath.Dir(path), ".erwtensoep-config-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(encrypted)
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return 0, err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	defer clear(current)
	if !bytes.Equal(current, data) {
		return 0, errors.New("configuration changed during encryption, please retry")
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, err
	}
	return count, nil
}
