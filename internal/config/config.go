// Package config loads, merges and validates lann configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Defaults used when the config file omits a value.
const (
	DefaultPort       = 47890
	DefaultGroup      = "239.255.42.99"
	DefaultMaxFrame   = 1472
	DefaultHeartbeat  = 30 * time.Second
	DefaultPeerTTL    = 90 * time.Second
	DefaultProbeCount = 3
	DefaultProbeEvery = 500 * time.Millisecond
	DefaultReplay     = 5 * time.Minute
	DefaultDedupeTTL  = 10 * time.Minute
)

// Security modes.
const (
	ModeAuto    = "auto"
	ModeRequire = "require"
	ModeOff     = "off"
)

// Notify backends. macOS has no adapter in this build; it falls back to log
// until a platform backend is added behind the notifier interface.
const (
	BackendAuto       = "auto"
	BackendLog        = "log"
	BackendExec       = "exec"
	BackendNotifySend = "notify-send"
	BackendToast      = "toast"
	// BackendAndroid posts to the Android notification shade through the
	// dsh-go phone bridge (Linux / Android proot hosts only).
	BackendAndroid = "android"
)

// Config is the on-disk configuration.
type Config struct {
	Name      string    `json:"name"`
	NodeID    string    `json:"node_id,omitempty"`
	Network   Network   `json:"network"`
	Discovery Discovery `json:"discovery"`
	Security  Security  `json:"security"`
	Notify    Notify    `json:"notify"`
	Peers     []string  `json:"peers,omitempty"`
	Log       Log       `json:"log"`
}

// Network holds transport settings.
type Network struct {
	Port              int      `json:"port"`
	Group             string   `json:"group"`
	MaxFrame          int      `json:"max_frame"`
	Interfaces        []string `json:"interfaces,omitempty"`
	ExcludeInterfaces []string `json:"exclude_interfaces,omitempty"`
	MulticastTTL      int      `json:"multicast_ttl"`
}

// Discovery holds peer discovery timing.
type Discovery struct {
	Heartbeat     Duration `json:"heartbeat"`
	PeerTTL       Duration `json:"peer_ttl"`
	ProbeCount    int      `json:"probe_count"`
	ProbeInterval Duration `json:"probe_interval"`
}

// Security holds shared-secret and replay settings.
type Security struct {
	Mode         string   `json:"mode"`
	KeyFile      string   `json:"key_file"`
	ReplayWindow Duration `json:"replay_window"`
	DedupeTTL    Duration `json:"dedupe_ttl"`
}

// Notify holds notification backend settings.
type Notify struct {
	Backend  string `json:"backend"`
	MinLevel string `json:"min_level"`
	Exec     string `json:"exec"`
}

// Log holds logging settings.
type Log struct {
	Level  string `json:"level"`
	Format string `json:"format"`
	File   string `json:"file"`
}

// Duration is a time.Duration that marshals as a Go duration string.
type Duration struct {
	time.Duration
}

// UnmarshalJSON accepts "30s" or a number of seconds.
func (d *Duration) UnmarshalJSON(b []byte) error {
	if len(b) == 0 {
		return errors.New("config: empty duration")
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			d.Duration = 0
			return nil
		}
		v, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("config: duration %q: %w", s, err)
		}
		d.Duration = v
		return nil
	}
	var secs float64
	if err := json.Unmarshal(b, &secs); err != nil {
		return fmt.Errorf("config: duration: %w", err)
	}
	d.Duration = time.Duration(secs * float64(time.Second))
	return nil
}

// MarshalJSON renders the duration as a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Duration.String())
}

// Defaults returns the built-in configuration.
func Defaults() Config {
	host, _ := os.Hostname()
	if host == "" {
		host = "lann"
	}
	return Config{
		Name: host,
		Network: Network{
			Port:              DefaultPort,
			Group:             DefaultGroup,
			MaxFrame:          DefaultMaxFrame,
			ExcludeInterfaces: []string{"lo", "docker0", "veth*", "virbr*", "br-*"},
			MulticastTTL:      1,
		},
		Discovery: Discovery{
			Heartbeat:     Duration{DefaultHeartbeat},
			PeerTTL:       Duration{DefaultPeerTTL},
			ProbeCount:    DefaultProbeCount,
			ProbeInterval: Duration{DefaultProbeEvery},
		},
		Security: Security{
			Mode:         ModeAuto,
			ReplayWindow: Duration{DefaultReplay},
			DedupeTTL:    Duration{DefaultDedupeTTL},
		},
		Notify: Notify{Backend: BackendAuto, MinLevel: "info"},
		Log:    Log{Level: "info", Format: "text"},
	}
}

// DefaultDir returns the per-user config directory for lann.
func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("config: locate config dir: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "lann"), nil
}

// DefaultPath returns the default config file path.
func DefaultPath() (string, error) {
	dir, err := DefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Load reads path, applying defaults for missing fields. If path is empty the
// default path is used. A missing file yields defaults with no error.
func Load(path string) (Config, string, error) {
	cfg := Defaults()
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return cfg, "", err
		}
		path = p
	}
	b, err := os.ReadFile(path) //nolint:gosec // path is user supplied
	if err != nil {
		if os.IsNotExist(err) {
			ApplyEnv(&cfg)
			return cfg, path, nil
		}
		return cfg, path, fmt.Errorf("config: read %s: %w", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, path, fmt.Errorf("config: parse %s: %w", path, err)
	}
	ApplyEnv(&cfg)
	return cfg, path, nil
}

// ApplyEnv overlays a small set of environment variables.
func ApplyEnv(c *Config) {
	if v := os.Getenv("LANN_NAME"); v != "" {
		c.Name = v
	}
	if v := os.Getenv("LANN_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Network.Port = n
		}
	}
	if v := os.Getenv("LANN_GROUP"); v != "" {
		c.Network.Group = v
	}
	if v := os.Getenv("LANN_KEY_FILE"); v != "" {
		c.Security.KeyFile = v
	}
	if v := os.Getenv("LANN_LOG_LEVEL"); v != "" {
		c.Log.Level = v
	}
}

// Save writes the configuration as indented JSON.
func Save(path string, c Config) error {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return err
		}
		path = p
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("config: create dir: %w", err)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode: %w", err)
	}
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	return nil
}

// Validate normalises and checks the configuration.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("config: name must not be empty")
	}
	if c.Network.Port < 1 || c.Network.Port > 65535 {
		return fmt.Errorf("config: port %d out of range 1-65535", c.Network.Port)
	}
	group, err := netip.ParseAddr(strings.TrimSpace(c.Network.Group))
	if err != nil || !group.Is4() || !group.IsMulticast() {
		return fmt.Errorf("config: group %q is not an IPv4 multicast address", c.Network.Group)
	}
	c.Network.Group = group.String()
	if c.Network.MaxFrame < 512 || c.Network.MaxFrame > 1472 {
		return fmt.Errorf("config: max_frame %d out of range 512-1472", c.Network.MaxFrame)
	}
	if c.Network.MulticastTTL < 1 || c.Network.MulticastTTL > 255 {
		return fmt.Errorf("config: multicast_ttl %d out of range 1-255", c.Network.MulticastTTL)
	}
	if c.Discovery.Heartbeat.Duration <= 0 {
		return errors.New("config: discovery.heartbeat must be positive")
	}
	if c.Discovery.PeerTTL.Duration <= 0 {
		return errors.New("config: discovery.peer_ttl must be positive")
	}
	if c.Discovery.PeerTTL.Duration < c.Discovery.Heartbeat.Duration {
		return errors.New("config: discovery.peer_ttl must be >= heartbeat")
	}
	if c.Discovery.ProbeCount < 0 || c.Discovery.ProbeCount > 16 {
		return fmt.Errorf("config: discovery.probe_count %d out of range 0-16", c.Discovery.ProbeCount)
	}
	if c.Discovery.ProbeInterval.Duration <= 0 {
		return errors.New("config: discovery.probe_interval must be positive")
	}
	if c.Security.Mode != ModeAuto && c.Security.Mode != ModeRequire && c.Security.Mode != ModeOff {
		return fmt.Errorf("config: security.mode %q must be auto, require or off", c.Security.Mode)
	}
	if c.Security.ReplayWindow.Duration <= 0 {
		return errors.New("config: security.replay_window must be positive")
	}
	if c.Security.DedupeTTL.Duration < 2*c.Discovery.Heartbeat.Duration {
		return fmt.Errorf("config: security.dedupe_ttl (%s) must be >= 2 x heartbeat (%s)",
			c.Security.DedupeTTL.Duration, c.Discovery.Heartbeat.Duration)
	}
	switch c.Notify.Backend {
	case BackendAuto, BackendLog, BackendExec, BackendNotifySend, BackendToast, BackendAndroid:
	default:
		return fmt.Errorf("config: notify.backend %q is not supported", c.Notify.Backend)
	}
	switch c.Notify.MinLevel {
	case "", "info", "warn", "error":
	default:
		return fmt.Errorf("config: notify.min_level %q must be info, warn or error", c.Notify.MinLevel)
	}
	if c.Notify.Backend == BackendExec && strings.TrimSpace(c.Notify.Exec) == "" {
		return errors.New("config: notify.backend exec requires notify.exec")
	}
	switch c.Log.Level {
	case "", "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("config: log.level %q is not supported", c.Log.Level)
	}
	switch c.Log.Format {
	case "", "text", "json":
	default:
		return fmt.Errorf("config: log.format %q must be text or json", c.Log.Format)
	}
	if c.NodeID != "" {
		if len(c.NodeID) != 16 {
			return fmt.Errorf("config: node_id %q must be 16 hex characters", c.NodeID)
		}
		for _, r := range c.NodeID {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return fmt.Errorf("config: node_id %q must be hex", c.NodeID)
			}
		}
	}
	for _, p := range c.Peers {
		if _, err := ParsePeer(p, c.Network.Port); err != nil {
			return err
		}
	}
	return nil
}

// ParsePeer parses "host", "host:port" or "[v4]:port" into an address port.
// A missing port defaults to defPort.
func ParsePeer(s string, defPort int) (netip.AddrPort, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.AddrPort{}, errors.New("config: empty peer address")
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		host = s
		portStr = ""
	}
	port := defPort
	if portStr != "" {
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return netip.AddrPort{}, fmt.Errorf("config: peer %q has invalid port", s)
		}
		port = p
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("config: peer %q is not an IP address (v1 supports IPv4 only)", s)
	}
	if !addr.Is4() {
		return netip.AddrPort{}, fmt.Errorf("config: peer %q must be IPv4", s)
	}
	return netip.AddrPortFrom(addr, uint16(port)), nil
}

// PeerAddrs parses the configured static peers.
func (c *Config) PeerAddrs() ([]netip.AddrPort, error) {
	out := make([]netip.AddrPort, 0, len(c.Peers))
	seen := map[netip.AddrPort]bool{}
	for _, p := range c.Peers {
		ap, err := ParsePeer(p, c.Network.Port)
		if err != nil {
			return nil, err
		}
		if seen[ap] {
			continue
		}
		seen[ap] = true
		out = append(out, ap)
	}
	return out, nil
}
