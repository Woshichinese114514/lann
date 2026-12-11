package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lann/internal/clock"
	"lann/internal/config"
	"lann/internal/engine"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/security"
	"lann/internal/state"
	"lann/internal/transport"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type commonFlags struct {
	configPath  string
	port        int
	group       string
	interfaces  stringList
	peers       stringList
	keyFile     string
	stateDir    string
	logLevel    string
	logFormat   string
	logFile     string
	noMulticast bool
}

func (f *commonFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.configPath, "config", "", "config file path (default: user config dir/lann/config.json)")
	fs.IntVar(&f.port, "port", 0, "UDP port (default 47890)")
	fs.StringVar(&f.group, "group", "", "multicast group (default 239.255.42.99)")
	fs.Var(&f.interfaces, "interface", "network interface to use (repeatable)")
	fs.Var(&f.peers, "peer", "static peer ip[:port] (repeatable)")
	fs.StringVar(&f.keyFile, "key-file", "", "pre-shared HMAC key file")
	fs.StringVar(&f.stateDir, "state-dir", "", "state directory (node id)")
	fs.StringVar(&f.logLevel, "log-level", "", "debug|info|warn|error")
	fs.StringVar(&f.logFormat, "log-format", "", "text|json")
	fs.StringVar(&f.logFile, "log-file", "", "append logs to this file")
	fs.BoolVar(&f.noMulticast, "no-multicast", false, "disable multicast discovery (static peers only)")
}

func (f *commonFlags) apply(cfg *config.Config) {
	if f.port != 0 {
		cfg.Network.Port = f.port
	}
	if f.group != "" {
		cfg.Network.Group = f.group
	}
	if len(f.interfaces) > 0 {
		cfg.Network.Interfaces = append([]string(nil), f.interfaces...)
	}
	if len(f.peers) > 0 {
		cfg.Peers = append(cfg.Peers, f.peers...)
	}
	if f.keyFile != "" {
		cfg.Security.KeyFile = f.keyFile
	}
	if f.logLevel != "" {
		cfg.Log.Level = f.logLevel
	}
	if f.logFormat != "" {
		cfg.Log.Format = f.logFormat
	}
	if f.logFile != "" {
		cfg.Log.File = f.logFile
	}
}

type env struct {
	cfg         config.Config
	cfgPath     string
	log         *slog.Logger
	closeLog    func()
	signer      security.Signer
	requireSign bool
	nodeID      proto.SenderID
	keyPath     string
	transport   *transport.UDPTransport
}

// Close releases the socket and log file.
func (e *env) Close() {
	if e.transport != nil {
		_ = e.transport.Close()
	}
	if e.closeLog != nil {
		e.closeLog()
	}
}

func buildEnv(f *commonFlags, ephemeral bool) (*env, error) {
	cfg, path, err := config.Load(f.configPath)
	if err != nil {
		return nil, err
	}
	f.apply(&cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	log, closeLog, err := newLogger(cfg)
	if err != nil {
		return nil, err
	}
	e := &env{cfg: cfg, cfgPath: path, log: log, closeLog: closeLog}
	nodeID, err := resolveNodeID(cfg, f.stateDir)
	if err != nil {
		closeLog()
		return nil, err
	}
	e.nodeID = nodeID
	signer, require, keyPath, err := resolveSigner(cfg, log)
	if err != nil {
		closeLog()
		return nil, err
	}
	e.signer, e.requireSign, e.keyPath = signer, require, keyPath
	group, err := netip.ParseAddr(cfg.Network.Group)
	if err != nil {
		closeLog()
		return nil, err
	}
	bindPort := cfg.Network.Port
	if ephemeral {
		bindPort = 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tr, err := transport.Open(ctx, transport.Options{
		Port:             bindPort,
		MulticastPort:    cfg.Network.Port,
		Group:            group,
		MaxFrame:         cfg.Network.MaxFrame,
		Interfaces:       cfg.Network.Interfaces,
		Exclude:          cfg.Network.ExcludeInterfaces,
		MulticastTTL:     cfg.Network.MulticastTTL,
		DisableMulticast: f.noMulticast,
	}, log)
	if err != nil {
		closeLog()
		return nil, err
	}
	e.transport = tr
	return e, nil
}

func newLogger(cfg config.Config) (*slog.Logger, func(), error) {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.Log.Level) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	var w io.Writer = os.Stderr
	closeFn := func() {}
	if cfg.Log.File != "" {
		f, err := os.OpenFile(cfg.Log.File, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, nil, fmt.Errorf("log: open %s: %w", cfg.Log.File, err)
		}
		w = f
		closeFn = func() { _ = f.Close() }
	}
	var h slog.Handler
	if cfg.Log.Format == "json" {
		h = slog.NewJSONHandler(w, opts)
	} else {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(h), closeFn, nil
}

func resolveNodeID(cfg config.Config, stateDir string) (proto.SenderID, error) {
	if cfg.NodeID != "" {
		return proto.ParseSenderID(cfg.NodeID)
	}
	dir, err := state.Dir(stateDir)
	if err != nil {
		return proto.SenderID{}, err
	}
	return state.LoadOrCreateNodeID(dir)
}

func defaultKeyPath() string {
	dir, err := config.DefaultDir()
	if err != nil {
		return "key"
	}
	return filepath.Join(dir, "key")
}

func resolveSigner(cfg config.Config, log *slog.Logger) (security.Signer, bool, string, error) {
	if cfg.Security.Mode == config.ModeOff {
		log.Warn("security mode off: frames are neither signed nor verified")
		return nil, false, "", nil
	}
	keyPath := cfg.Security.KeyFile
	if keyPath == "" {
		keyPath = defaultKeyPath()
	}
	if abs, err := filepath.Abs(keyPath); err == nil {
		keyPath = abs
	}
	key, err := security.LoadKeyFile(keyPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if cfg.Security.Mode == config.ModeRequire {
				return nil, false, keyPath, fmt.Errorf("security: mode=require but key file %s is missing", keyPath)
			}
			log.Warn("no pre-shared key found; running without signatures",
				"path", keyPath,
				"hint", "create one with: head -c 32 /dev/urandom | base64 > "+keyPath)
			return nil, false, keyPath, nil
		}
		return nil, false, keyPath, err
	}
	if st, statErr := os.Stat(keyPath); statErr == nil && st.Mode().Perm()&0o077 != 0 {
		log.Warn("key file is accessible by other users", "path", keyPath, "mode", st.Mode().Perm().String())
	}
	return security.NewHMACSigner(key), true, keyPath, nil
}

func (e *env) buildNotifier(backend, execCmd string) (notifier.Notifier, error) {
	if backend == "" {
		backend = e.cfg.Notify.Backend
	}
	if execCmd == "" {
		execCmd = e.cfg.Notify.Exec
	}
	return notifier.New(backend, notifier.ExecRunner{Timeout: 15 * time.Second}, execCmd, e.log)
}

func (e *env) newEngine(n notifier.Notifier, ackWait time.Duration, multicast bool) (*engine.Engine, error) {
	peers, err := e.cfg.PeerAddrs()
	if err != nil {
		return nil, err
	}
	opts := engine.Options{
		SenderID:      e.nodeID,
		NodeName:      e.cfg.Name,
		ListenPort:    e.transport.Port(),
		Multicast:     multicast,
		RequireSign:   e.requireSign,
		DedupeTTL:     e.cfg.Security.DedupeTTL.Duration,
		ReplayWindow:  e.cfg.Security.ReplayWindow.Duration,
		Heartbeat:     e.cfg.Discovery.Heartbeat.Duration,
		PeerTTL:       e.cfg.Discovery.PeerTTL.Duration,
		ProbeCount:    e.cfg.Discovery.ProbeCount,
		ProbeInterval: e.cfg.Discovery.ProbeInterval.Duration,
		StaticPeers:   peers,
		AckWait:       ackWait,
		MinLevel:      e.cfg.Notify.MinLevel,
		MaxFrame:      e.cfg.Network.MaxFrame,
	}
	return engine.New(engine.Deps{
		Transport: e.transport,
		Codec:     proto.JSONCodec{},
		Signer:    e.signer,
		Notifier:  n,
		Clock:     clock.Real{},
		Log:       e.log,
	}, opts), nil
}

func (e *env) securityLabel() string {
	switch {
	case e.requireSign && e.cfg.Security.Mode == config.ModeRequire:
		return "hmac-required"
	case e.requireSign:
		return "hmac"
	case e.cfg.Security.Mode == config.ModeOff:
		return "off"
	default:
		return "open (no key)"
	}
}

func ifaceNames(infos []transport.IfaceInfo) string {
	names := make([]string, 0, len(infos))
	for _, i := range infos {
		flag := ""
		if i.Joined {
			flag = "*"
		}
		names = append(names, i.Name+flag)
	}
	return strings.Join(names, ",")
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func exitCodeFor(err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, engine.ErrNoAck):
		return exitNoAck
	case errors.Is(err, engine.ErrNotifyFailed):
		return exitNotify
	case errors.Is(err, engine.ErrBadSignature), errors.Is(err, engine.ErrUnsigned):
		return exitSecurity
	default:
		return exitTransport
	}
}

// localInterfaces lists every interface for doctor/debug output.
func localInterfaces() []map[string]any {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(ifaces))
	for _, ni := range ifaces {
		addrs, _ := ni.Addrs()
		v4 := make([]string, 0, 1)
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok && ip.Unmap().Is4() && !ip.Unmap().IsUnspecified() {
					v4 = append(v4, ip.Unmap().String())
				}
			}
		}
		out = append(out, map[string]any{
			"name":      ni.Name,
			"index":     ni.Index,
			"up":        ni.Flags&net.FlagUp != 0,
			"loopback":  ni.Flags&net.FlagLoopback != 0,
			"multicast": ni.Flags&net.FlagMulticast != 0,
			"virtual":   transport.IsVirtual(ni.Name),
			"ipv4":      v4,
		})
	}
	return out
}
