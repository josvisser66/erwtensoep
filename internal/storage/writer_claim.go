package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	writerPrefix      = ".erwtensoep-writers/"
	heartbeatInterval = 30 * time.Second
	staleAfter        = 2 * heartbeatInterval
)

// WriterClaim is public lock information, even for encrypted archives.
// Machine and boot identifiers are scoped to the random claim token.
type WriterClaim struct {
	Version      int       `json:"version"`
	ID           string    `json:"id"`
	Hostname     string    `json:"hostname"`
	Machine      string    `json:"machine"`
	BootID       string    `json:"boot_id"`
	PID          int       `json:"pid"`
	ProcessStart string    `json:"process_start"`
	Operation    string    `json:"operation"`
	Created      time.Time `json:"created"`
	Heartbeat    time.Time `json:"heartbeat"`
	Status       string    `json:"-"`
}

type writerContextKey struct{}
type writerOptions struct {
	operation string
	recover   bool
}

// WriterContext labels claims and restricts automatic takeover to callers
// that will resolve any pending journal under the same lock.
func WriterContext(ctx context.Context, operation string, recover bool) context.Context {
	return context.WithValue(ctx, writerContextKey{}, writerOptions{operation, recover})
}

var hostIDs = sync.OnceValues(systemIDs)

func scopedID(token, value string) string {
	if value == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token+"\x00"+value)))
}

func newWriterClaim(token, operation string, now time.Time) WriterClaim {
	machine, boot := hostIDs()
	name, _ := os.Hostname()
	start, err := processStart(os.Getpid())
	if err != nil {
		start = ""
	}
	if operation == "" {
		operation = "write"
	}
	return WriterClaim{Version: 1, ID: token, Hostname: name, Machine: scopedID(token, machine), BootID: scopedID(token, boot),
		PID: os.Getpid(), ProcessStart: start, Operation: operation, Created: now, Heartbeat: now}
}

func (c WriterClaim) fingerprint() string {
	c.Heartbeat = time.Time{}
	data, _ := json.Marshal(c)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func validToken(token string) bool {
	raw, err := hex.DecodeString(token)
	return err == nil && len(raw) == 16 && token == strings.ToLower(token)
}

func (b *S3Backend) readWriter(token string) (WriterClaim, string, error) {
	invalid := WriterClaim{ID: token, Status: "invalid"}
	if !validToken(token) {
		return invalid, "", nil
	}
	r, err := b.GetBlob(writerPrefix + token)
	if err != nil {
		return WriterClaim{}, "", fmt.Errorf("read S3 writer %s: %w", token, err)
	}
	etag := ETag(r)
	data, err := io.ReadAll(io.LimitReader(r, 4097))
	if err = errors.Join(err, r.Close()); err != nil {
		return WriterClaim{}, "", err
	}
	if string(data) == token {
		return WriterClaim{ID: token, Status: "legacy"}, etag, nil
	}
	var c WriterClaim
	if len(data) > 4096 || json.Unmarshal(data, &c) != nil || c.Version != 1 || c.ID != token ||
		c.PID <= 0 || c.PID > 1<<31-1 || c.Operation == "" || c.Created.IsZero() || c.Heartbeat.Before(c.Created) {
		return invalid, etag, nil
	}
	return c, etag, nil
}

func (c WriterClaim) status(dir *os.File, now time.Time) string {
	if c.Status != "" {
		return c.Status
	}
	machine, boot := hostIDs()
	if machine == "" || boot == "" || c.Machine == "" || c.BootID == "" || c.ProcessStart == "" {
		return "unknown"
	}
	if c.Machine != scopedID(c.ID, machine) {
		return "remote"
	}
	if c.BootID == scopedID(c.ID, boot) {
		start, err := processStart(c.PID)
		switch {
		case err == nil && start == c.ProcessStart:
			return "active"
		case err != nil && !errors.Is(unix.Kill(c.PID, 0), unix.ESRCH):
			return "unknown"
		}
	}
	// A new boot, a reused PID or a definitively absent process is
	// necessary but insufficient. Require local evidence of an idle writer.
	if dir == nil {
		return "unknown"
	}
	marker, err := readReceipt(dir, c)
	if err != nil {
		return "unknown"
	}
	if marker != '+' {
		return "unconfirmed"
	}
	if now.Sub(c.Heartbeat) < staleAfter {
		return "recent"
	}
	return "stale"
}

func (b *S3Backend) writerTokens(except string) ([]string, bool, error) {
	var tokens []string
	var found bool
	err := b.listPhysical(writerPrefix, func(key string, _ *int64) error {
		token := strings.TrimPrefix(key, writerPrefix)
		if except != "" && token == except {
			found = true
		} else {
			tokens = append(tokens, token)
		}
		return nil
	})
	sort.Strings(tokens)
	return tokens, found, err
}

// ListWriterClaims never creates a local lock directory, acquires a writer
// claim or opens the encrypted index. Disappearing claims are harmless.
func ListWriterClaims(ctx context.Context, backend Backend) ([]WriterClaim, error) {
	if ro, ok := backend.(*readOnlyBackend); ok {
		backend = ro.Backend
	}
	if azure, ok := physical(backend).(*AzureBackend); ok {
		return azure.listLeases(ctx)
	}
	s3, ok := physical(backend).(*S3Backend)
	if !ok {
		return nil, errors.New("--list-locks only applies to S3 or Azure repositories")
	}
	b := *s3
	b.ctx = ctx
	tokens, _, err := b.writerTokens("")
	if err != nil {
		return nil, err
	}
	var claims []WriterClaim
	for _, token := range tokens {
		c, _, err := b.readWriter(token)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		dir, _ := b.localWriterLock(true)
		c.Status = c.status(dir, time.Now())
		if dir != nil {
			dir.Close()
		}
		claims = append(claims, c)
	}
	return claims, nil
}
