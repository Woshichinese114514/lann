package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultsValid(t *testing.T) {
	c := Defaults()
	if err := c.Validate(); err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	if c.Network.Port != DefaultPort || c.Network.Group != DefaultGroup {
		t.Fatalf("unexpected defaults: %+v", c.Network)
	}
	c.Notify.Backend = BackendAndroid
	if err := c.Validate(); err != nil {
		t.Fatalf("backend %q rejected: %v", BackendAndroid, err)
	}
}

func TestLoadPartialAndUnknownField(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(`{"name":"box","network":{"port":50000},"discovery":{"heartbeat":"10s"},"security":{"dedupe_ttl":"1m"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, path, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if path != p || c.Name != "box" || c.Network.Port != 50000 {
		t.Fatalf("unexpected: %s %+v", path, c)
	}
	// Defaults survive partial JSON.
	if c.Network.Group != DefaultGroup || c.Security.Mode != ModeAuto {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"bogus":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(p); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown field should fail, got %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"port", func(c *Config) { c.Network.Port = 0 }, "port"},
		{"group", func(c *Config) { c.Network.Group = "10.0.0.1" }, "multicast"},
		{"group6", func(c *Config) { c.Network.Group = "ff02::1" }, "multicast"},
		{"maxframe", func(c *Config) { c.Network.MaxFrame = 9000 }, "max_frame"},
		{"heartbeat", func(c *Config) { c.Discovery.Heartbeat = Duration{} }, "heartbeat"},
		{"dedupe", func(c *Config) { c.Security.DedupeTTL = Duration{time.Second} }, "dedupe_ttl"},
		{"mode", func(c *Config) { c.Security.Mode = "maybe" }, "security.mode"},
		{"backend", func(c *Config) { c.Notify.Backend = "pigeon" }, "notify.backend"},
		{"exec", func(c *Config) { c.Notify.Backend = BackendExec }, "notify.exec"},
		{"peer", func(c *Config) { c.Peers = []string{"not-an-ip"} }, "peer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Defaults()
			tc.mod(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestParsePeer(t *testing.T) {
	ap, err := ParsePeer("192.168.1.5", 47890)
	if err != nil || ap.Port() != 47890 {
		t.Fatalf("default port: %v %v", ap, err)
	}
	ap, err = ParsePeer("192.168.1.5:1234", 47890)
	if err != nil || ap.Port() != 1234 {
		t.Fatalf("explicit port: %v %v", ap, err)
	}
	if _, err := ParsePeer("example.com:1234", 47890); err == nil {
		t.Fatal("hostname accepted")
	}
	if _, err := ParsePeer("::1", 47890); err == nil {
		t.Fatal("ipv6 accepted")
	}
}

func TestDurationJSON(t *testing.T) {
	c := Defaults()
	b, err := jsonMarshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"30s"`) {
		t.Fatalf("duration not rendered as string: %s", b)
	}
	var decoded Config
	if err := jsonUnmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Discovery.Heartbeat.Duration != 30*time.Second {
		t.Fatalf("roundtrip mismatch: %v", decoded.Discovery.Heartbeat)
	}
}
