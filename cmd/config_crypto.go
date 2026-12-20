package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/argon2"
	"golang.org/x/term"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Version 1 uses a single random salt per file and a fresh GCM nonce per
// field. KDF costs are fixed by the version, never supplied by the input.
const (
	encryptedPrefix = "ENC[v1:"
	saltSize        = 16
	nonceSize       = 12
	tagSize         = 16
)

type passwordPrompt func(label string) ([]byte, error)

func configPasswordPrompt(cmd *cobra.Command) passwordPrompt {
	return terminalPasswordPrompt(cmd, "configuration")
}

func terminalPasswordPrompt(cmd *cobra.Command, subject string) passwordPrompt {
	return func(label string) ([]byte, error) {
		in, ok := cmd.InOrStdin().(*os.File)
		if !ok || !term.IsTerminal(int(in.Fd())) {
			return nil, fmt.Errorf("%s password required but stdin is not a terminal", subject)
		}
		fd := int(in.Fd())
		state, err := term.GetState(fd)
		if err != nil {
			return nil, err
		}
		// A terminating signal bypasses ReadPassword's deferred terminal
		// restore. Restore echo before exiting on an interrupted prompt.
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer close(interrupt)
		defer signal.Stop(interrupt)
		go func() {
			if sig, ok := <-interrupt; ok {
				_ = term.Restore(fd, state)
				fmt.Fprintln(cmd.ErrOrStderr())
				os.Exit(128 + int(sig.(syscall.Signal)))
			}
		}()
		writePrompt(cmd, label)
		password, err := term.ReadPassword(fd)
		if progressMode != "json" {
			fmt.Fprintln(cmd.ErrOrStderr())
		}
		if err != nil {
			clear(password)
			return nil, fmt.Errorf("reading %s password: %w", subject, err)
		}
		if len(password) == 0 {
			return nil, fmt.Errorf("%s password cannot be empty", subject)
		}
		return password, nil
	}
}

// A key belongs to one invocation. Only the derived cipher is cached, never
// the password. The SDK may retrieve credentials from a separate goroutine.
type configKey struct {
	prompt passwordPrompt
	once   sync.Once
	salt   []byte
	aead   cipher.AEAD
	err    error
}

func (k *configKey) unlock(salt []byte, create bool) error {
	k.once.Do(func() {
		k.salt = bytes.Clone(salt)
		k.err = k.derive(create)
	})
	if k.err != nil {
		return k.err
	}
	if !bytes.Equal(k.salt, salt) {
		return errors.New("encrypted configuration fields have inconsistent salts")
	}
	return nil
}

func (k *configKey) derive(create bool) error {
	label := "Configuration password: "
	if create {
		label = "New configuration password: "
	}
	password, err := k.prompt(label)
	if err != nil {
		return err
	}
	defer clear(password)
	if create {
		again, err := k.prompt("Confirm configuration password: ")
		if err != nil {
			return err
		}
		match := bytes.Equal(password, again)
		clear(again)
		if !match {
			return errors.New("configuration passwords do not match")
		}
	}
	// RFC 9106 section 4, second recommended Argon2id profile.
	key := argon2.IDKey(password, k.salt, 3, 64*1024, 4, 32)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	k.aead, err = cipher.NewGCM(block)
	return err
}

func isEncrypted(value string) bool { return strings.HasPrefix(value, "ENC[") }

// Inspecting the envelope requires neither a password nor the plaintext.
func parseEncrypted(value string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(value, encryptedPrefix)
	if !ok || !strings.HasSuffix(encoded, "]") {
		return nil, errors.New("invalid or unsupported encrypted configuration field")
	}
	payload, err := base64.RawStdEncoding.Strict().DecodeString(strings.TrimSuffix(encoded, "]"))
	if err != nil || len(payload) <= saltSize+nonceSize+tagSize {
		return nil, errors.New("malformed encrypted configuration field")
	}
	return payload, nil
}

// Bind ciphertext to its role so moving a credential to another bucket,
// command, configuration format or key cannot silently change its meaning.
type credentialPath struct {
	command, format, bucket string
}

func (p credentialPath) associatedData(field string) []byte {
	return []byte(strings.Join([]string{"erwtensoep", encryptedPrefix, p.command, p.format, p.bucket, field}, "\x00"))
}

func (k *configKey) seal(value string, aad []byte) (string, error) {
	payload := make([]byte, saltSize+nonceSize)
	copy(payload, k.salt)
	nonce := payload[saltSize:]
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload = k.aead.Seal(payload, nonce, []byte(value), aad)
	return encryptedPrefix + base64.RawStdEncoding.EncodeToString(payload) + "]", nil
}

func (k *configKey) open(value string, aad []byte) (string, error) {
	if !isEncrypted(value) {
		return value, nil
	}
	payload, err := parseEncrypted(value)
	if err != nil {
		return "", err
	}
	if err := k.unlock(payload[:saltSize], false); err != nil {
		return "", err
	}
	nonce := payload[saltSize : saltSize+nonceSize]
	plain, err := k.aead.Open(nil, nonce, payload[saltSize+nonceSize:], aad)
	if err != nil {
		return "", errors.New("incorrect configuration password or damaged encrypted field")
	}
	defer clear(plain)
	return string(plain), nil
}

func (k *configKey) deferPair(path credentialPath, pair *storage.S3Credentials) {
	if pair == nil || (!isEncrypted(pair.AccessKey) && !isEncrypted(pair.SecretKey)) {
		return
	}
	original := *pair
	*pair = storage.S3Credentials{Load: func() (storage.S3Credentials, error) {
		if err := validateCredentials(original); err != nil {
			return storage.S3Credentials{}, err
		}
		access, err := k.open(original.AccessKey, path.associatedData("access-key"))
		if err != nil {
			return storage.S3Credentials{}, err
		}
		secret, err := k.open(original.SecretKey, path.associatedData("secret-key"))
		if err != nil {
			return storage.S3Credentials{}, err
		}
		return storage.S3Credentials{AccessKey: access, SecretKey: secret}, nil
	}}
}

func (cfg *config) deferEncryptedCredentials(command string, key *configKey) {
	for name, bucket := range cfg.S3Buckets {
		key.deferPair(credentialPath{command, "s3-buckets", name}, bucket.Credentials)
	}
	for name, pair := range cfg.S3Credentials {
		key.deferPair(credentialPath{command, "s3-credentials", name}, &pair)
		cfg.S3Credentials[name] = pair
	}
}
