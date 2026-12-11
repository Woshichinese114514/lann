// Package state persists per-node identity.
package state

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"lann/internal/config"
	"lann/internal/proto"
)

const nodeIDFile = "node-id"

// Dir returns the state directory, creating it when needed.
func Dir(override string) (string, error) {
	dir := override
	if dir == "" {
		d, err := config.DefaultDir()
		if err != nil {
			return "", err
		}
		dir = d
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("state: create dir %s: %w", dir, err)
	}
	return dir, nil
}

// LoadOrCreateNodeID returns the persisted node id, generating one on first use.
func LoadOrCreateNodeID(dir string) (proto.SenderID, error) {
	var id proto.SenderID
	path := filepath.Join(dir, nodeIDFile)
	b, err := os.ReadFile(path) //nolint:gosec // path is derived from the state dir
	switch {
	case err == nil:
		parsed, perr := proto.ParseSenderID(strings.TrimSpace(string(b)))
		if perr != nil {
			return id, fmt.Errorf("state: %s: %w", path, perr)
		}
		return parsed, nil
	case !errors.Is(err, os.ErrNotExist):
		return id, fmt.Errorf("state: read %s: %w", path, err)
	}
	if _, err := rand.Read(id[:]); err != nil {
		return id, fmt.Errorf("state: generate node id: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(id.Hex()+"\n"), 0o600); err != nil {
		return id, fmt.Errorf("state: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return id, fmt.Errorf("state: rename %s: %w", path, err)
	}
	return id, nil
}
