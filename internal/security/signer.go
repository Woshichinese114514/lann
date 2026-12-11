// Package security implements HMAC signing, replay protection and deduplication.
package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Signer produces and verifies frame tags.
type Signer interface {
	Sign(header, payload []byte) []byte
	Verify(header, payload, tag []byte) bool
	Enabled() bool
}

// HMACSigner signs frames with HMAC-SHA256 using a pre-shared key.
type HMACSigner struct {
	key []byte
}

// NewHMACSigner returns a signer for key, or nil when key is empty.
func NewHMACSigner(key []byte) *HMACSigner {
	if len(key) == 0 {
		return nil
	}
	cp := append([]byte(nil), key...)
	return &HMACSigner{key: cp}
}

// Enabled reports whether the signer has a usable key.
func (s *HMACSigner) Enabled() bool { return s != nil && len(s.key) > 0 }

// Sign returns HMAC-SHA256(header || payload).
func (s *HMACSigner) Sign(header, payload []byte) []byte {
	if !s.Enabled() {
		return nil
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(header)
	mac.Write(payload)
	return mac.Sum(nil)
}

// Verify checks tag in constant time.
func (s *HMACSigner) Verify(header, payload, tag []byte) bool {
	if !s.Enabled() || len(tag) != sha256.Size {
		return false
	}
	want := s.Sign(header, payload)
	return hmac.Equal(want, tag)
}

// NoopSigner accepts everything and signs nothing. It is only used for tests.
type NoopSigner struct{}

// Sign returns nil.
func (NoopSigner) Sign(header, payload []byte) []byte { return nil }

// Verify accepts any tag.
func (NoopSigner) Verify(header, payload, tag []byte) bool { return true }

// Enabled reports false.
func (NoopSigner) Enabled() bool { return false }

// ErrEmptyKey is returned when a key string or file carries no material.
var ErrEmptyKey = errors.New("security: empty key")

// ParseKey accepts hex, base64 or raw text keys of at least 16 bytes.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, ErrEmptyKey
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) >= 16 {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) >= 16 {
		return b, nil
	}
	if len(s) < 16 {
		return nil, fmt.Errorf("security: key must be at least 16 bytes (got %d)", len(s))
	}
	return []byte(s), nil
}

// LoadKeyFile reads and parses a pre-shared key file.
func LoadKeyFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is user supplied
	if err != nil {
		return nil, fmt.Errorf("security: read key file %s: %w", path, err)
	}
	return ParseKey(string(b))
}
