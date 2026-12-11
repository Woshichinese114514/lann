//go:build linux

package notifier

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// DefaultBridgeConfig is where the dsh-go app publishes the descriptor of its
// phone bridge (a unix abstract socket speaking newline-delimited JSON-RPC).
const DefaultBridgeConfig = "/var/lib/dsh-app/phone/bridge.json"

// BridgeConfigEnv overrides DefaultBridgeConfig. It is useful for tests and for
// hosts where the app stores the descriptor elsewhere.
const BridgeConfigEnv = "LANN_DSH_BRIDGE"

const (
	bridgeCallTimeout     = 5 * time.Second
	bridgeDialTimeout     = 2 * time.Second
	bridgeProtocolVersion = "2025-06-18"
	bridgeClientVersion   = "0.1.0"
)

// bridgeConfig is the on-disk descriptor written by the dsh-go app.
type bridgeConfig struct {
	Abstract string `json:"abstract"`
	Token    string `json:"token"`
}

// BridgeConfigPath returns the bridge descriptor path, honouring LANN_DSH_BRIDGE.
func BridgeConfigPath() string {
	if p := strings.TrimSpace(os.Getenv(BridgeConfigEnv)); p != "" {
		return p
	}
	return DefaultBridgeConfig
}

func loadBridgeConfig(path string) (bridgeConfig, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path is user supplied
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return bridgeConfig{}, fmt.Errorf("bridge config %s not found (start the dsh-go app)", path)
		}
		return bridgeConfig{}, fmt.Errorf("bridge config %s: %w", path, err)
	}
	var cfg bridgeConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return bridgeConfig{}, fmt.Errorf("bridge config %s: %w", path, err)
	}
	cfg.Abstract = strings.TrimSpace(cfg.Abstract)
	cfg.Token = strings.TrimSpace(cfg.Token)
	if cfg.Abstract == "" || cfg.Token == "" {
		return bridgeConfig{}, fmt.Errorf("bridge config %s: missing abstract socket or token", path)
	}
	return cfg, nil
}

// BridgeConfigExists reports whether the bridge descriptor is present and valid.
func BridgeConfigExists() bool {
	_, err := loadBridgeConfig(BridgeConfigPath())
	return err == nil
}

// AndroidBridgeStatus probes the dsh-go phone bridge without raising a
// notification. The detail is a short human-readable status for doctor output.
func AndroidBridgeStatus() (bool, string) {
	cfg, err := loadBridgeConfig(BridgeConfigPath())
	if err != nil {
		return false, "dsh-go phone bridge: " + err.Error()
	}
	// Dial only: proves the app's bridge socket is listening, costs one connect
	// and never blocks doctor for long.
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.Dial("unix", "\x00"+cfg.Abstract)
	if err != nil {
		return false, "dsh-go phone bridge: not connected, start the dsh-go app (" + err.Error() + ")"
	}
	_ = conn.Close()
	return true, "dsh-go phone bridge: connected"
}

// androidBridge posts notifications to the Android notification shade through
// the dsh-go app's phone bridge. One connection is kept for the process
// lifetime (the receive path is synchronous) and re-established on failure.
type androidBridge struct {
	log *slog.Logger

	mu     sync.Mutex
	conn   net.Conn
	r      *bufio.Reader
	nextID int64
}

func newAndroidBridge(log *slog.Logger) (*androidBridge, error) {
	if log == nil {
		log = slog.Default()
	}
	if _, err := loadBridgeConfig(BridgeConfigPath()); err != nil {
		return nil, fmt.Errorf("notifier: android backend: %w", err)
	}
	return &androidBridge{log: log}, nil
}

// Name returns the backend name.
func (b *androidBridge) Name() string { return "android" }

// errBridgeConn marks transport failures that are worth one reconnect retry.
// Tool-level errors (isError / JSON-RPC error) are not retried.
var errBridgeConn = errors.New("bridge connection failure")

// Notify sends one notification, reconnecting once if the bridge dropped.
func (b *androidBridge) Notify(ctx context.Context, n Notification) error {
	title, text := bridgeMessage(n)
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.sendLocked(ctx, title, text)
	if err == nil || ctx.Err() != nil || !errors.Is(err, errBridgeConn) {
		return err
	}
	b.log.Debug("android bridge: reconnecting", "err", err)
	b.closeLocked()
	if cerr := b.connectLocked(ctx); cerr != nil {
		return fmt.Errorf("notifier: android bridge: %w", cerr)
	}
	return b.sendLocked(ctx, title, text)
}

// bridgeMessage renders the phone notification title and text.
func bridgeMessage(n Notification) (title, text string) {
	title = strings.TrimSpace(n.Title)
	if title == "" {
		title = "lann"
	}
	text = n.Body
	if sender := strings.TrimSpace(n.Sender); sender != "" {
		if strings.TrimSpace(text) == "" {
			text = sender
		} else {
			text += "\n来自 " + sender
		}
	}
	if strings.TrimSpace(text) == "" {
		text = title
	}
	return title, text
}

func (b *androidBridge) connectLocked(ctx context.Context) error {
	cfg, err := loadBridgeConfig(BridgeConfigPath())
	if err != nil {
		return err
	}
	d := net.Dialer{Timeout: bridgeDialTimeout}
	conn, err := d.DialContext(ctx, "unix", "\x00"+cfg.Abstract)
	if err != nil {
		return fmt.Errorf("dial %s: %w", cfg.Abstract, err)
	}
	b.conn = conn
	b.r = bufio.NewReaderSize(conn, 64*1024)
	b.nextID = 1
	if err := conn.SetDeadline(bridgeDeadline(ctx)); err != nil {
		b.closeLocked()
		return err
	}
	handshake, err := json.Marshal(map[string]any{"dshPhone": 1, "token": cfg.Token})
	if err != nil {
		b.closeLocked()
		return err
	}
	if err := b.writeLineLocked(handshake); err != nil {
		b.closeLocked()
		return err
	}
	// initialize right after the handshake: the bridge reads both lines without
	// a settle pause (measured 4/4 on the real app).
	initParams := map[string]any{
		"protocolVersion": bridgeProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "lann", "version": bridgeClientVersion},
	}
	if _, _, err := b.callLocked(ctx, "initialize", initParams); err != nil {
		b.closeLocked()
		return err
	}
	if err := b.writeLineLocked([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); err != nil {
		b.closeLocked()
		return err
	}
	return nil
}

// sendLocked delivers one notify tool call over the persistent connection.
func (b *androidBridge) sendLocked(ctx context.Context, title, text string) error {
	if b.conn == nil {
		if err := b.connectLocked(ctx); err != nil {
			return err
		}
	}
	if err := b.conn.SetDeadline(bridgeDeadline(ctx)); err != nil {
		return fmt.Errorf("%w: %w", errBridgeConn, err)
	}
	params := map[string]any{
		"name":      "notify",
		"arguments": map[string]any{"title": title, "text": text},
	}
	res, rpcErr, err := b.callLocked(ctx, "tools/call", params)
	if err != nil {
		return err
	}
	if rpcErr != nil {
		return fmt.Errorf("notifier: android bridge: %w", rpcErr)
	}
	var call callResult
	if len(res) > 0 {
		if uerr := json.Unmarshal(res, &call); uerr != nil {
			return fmt.Errorf("notifier: android bridge: decode result: %w", uerr)
		}
	}
	if call.IsError {
		return fmt.Errorf("notifier: android bridge: %s", call.text())
	}
	return nil
}

// callLocked writes one JSON-RPC request and waits for its response.
func (b *androidBridge) callLocked(ctx context.Context, method string, params any) (json.RawMessage, *rpcError, error) {
	id := b.nextID
	b.nextID++
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	line, err := json.Marshal(req)
	if err != nil {
		return nil, nil, err
	}
	if err := b.conn.SetDeadline(bridgeDeadline(ctx)); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBridgeConn, err)
	}
	if err := b.writeLineLocked(line); err != nil {
		return nil, nil, fmt.Errorf("%w: write: %w", errBridgeConn, err)
	}
	res, rpcErr, rerr := b.readResultLocked(id)
	if rerr != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBridgeConn, rerr)
	}
	return res, rpcErr, nil
}

func (b *androidBridge) writeLineLocked(line []byte) error {
	buf := make([]byte, 0, len(line)+1)
	buf = append(buf, line...)
	buf = append(buf, '\n')
	_, err := b.conn.Write(buf)
	return err
}

// readResultLocked reads until the response to id arrives, skipping server
// notifications and unrelated lines.
func (b *androidBridge) readResultLocked(id int64) (json.RawMessage, *rpcError, error) {
	for {
		line, err := b.r.ReadBytes('\n')
		if err != nil {
			return nil, nil, fmt.Errorf("read: %w", err)
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		if len(resp.ID) == 0 || string(resp.ID) == "null" {
			continue
		}
		var gotID int64
		if err := json.Unmarshal(resp.ID, &gotID); err != nil {
			continue
		}
		if gotID != id {
			continue
		}
		if resp.Error != nil {
			return nil, resp.Error, nil
		}
		return resp.Result, nil, nil
	}
}

func (b *androidBridge) closeLocked() {
	if b.conn != nil {
		_ = b.conn.Close()
	}
	b.conn = nil
	b.r = nil
}

func bridgeDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(bridgeCallTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	return deadline
}

// rpcResponse is a JSON-RPC 2.0 response envelope.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// rpcError is a JSON-RPC 2.0 error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message) }

// callResult is the MCP tools/call result payload.
type callResult struct {
	IsError bool `json:"isError"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (r callResult) text() string {
	for _, c := range r.Content {
		if s := strings.TrimSpace(c.Text); s != "" {
			return s
		}
	}
	return "notify tool call failed"
}
