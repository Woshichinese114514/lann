//go:build linux

package notifier

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeNotify is one notification received by the fake bridge.
type fakeNotify struct {
	Title string
	Text  string
}

// fakeBridge is a minimal stand-in for the dsh-go phone bridge: unix abstract
// socket, one handshake line, then newline-delimited MCP JSON-RPC.
type fakeBridge struct {
	ln          net.Listener
	configPath  string
	expectToken string
	isError     bool
	errorText   string
	closeAfter  int // close the connection after N tools/call responses (0 = never)

	mu       sync.Mutex
	conns    int
	calls    int
	notifies []fakeNotify
}

func newFakeBridge(t *testing.T, isError bool, errorText string, closeAfter int) *fakeBridge {
	t.Helper()
	name := fmt.Sprintf("lann-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := net.Listen("unix", "\x00"+name)
	if err != nil {
		t.Fatalf("listen on abstract socket: %v", err)
	}
	f := &fakeBridge{ln: ln, expectToken: "test-token", isError: isError, errorText: errorText, closeAfter: closeAfter}
	f.configPath = filepath.Join(t.TempDir(), "bridge.json")
	cfg := map[string]any{"v": 1, "abstract": name, "tcpPort": nil, "token": f.expectToken}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(f.configPath, b, 0o600); err != nil {
		t.Fatalf("write bridge config: %v", err)
	}
	t.Setenv(BridgeConfigEnv, f.configPath)
	go f.serve()
	t.Cleanup(func() { _ = f.ln.Close() })
	return f
}

func (f *fakeBridge) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns++
		f.mu.Unlock()
		go f.handle(conn)
	}
}

func (f *fakeBridge) handle(conn net.Conn) {
	defer conn.Close() //nolint:errcheck // test server
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	if !sc.Scan() {
		return
	}
	var hs struct {
		DshPhone int    `json:"dshPhone"`
		Token    string `json:"token"`
	}
	if err := json.Unmarshal(sc.Bytes(), &hs); err != nil || hs.Token != f.expectToken {
		return
	}
	// The fake acknowledges the handshake with a line that carries no id so the
	// client must skip it while waiting for the initialize response.
	_ = json.NewEncoder(conn).Encode(map[string]any{"dshPhone": 1, "ok": true})
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			f.reply(conn, req.ID, map[string]any{
				"protocolVersion": bridgeProtocolVersion,
				"capabilities":    map[string]any{},
				"serverInfo":      map[string]any{"name": "fake", "version": "0"},
			}, false)
		case "notifications/initialized":
		case "tools/call":
			var p struct {
				Name      string `json:"name"`
				Arguments struct {
					Title string `json:"title"`
					Text  string `json:"text"`
				} `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.calls++
			f.notifies = append(f.notifies, fakeNotify{Title: p.Arguments.Title, Text: p.Arguments.Text})
			n := f.calls
			f.mu.Unlock()
			if p.Name != "notify" {
				f.reply(conn, req.ID, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "unknown tool"}}}, false)
				continue
			}
			f.reply(conn, req.ID, map[string]any{
				"isError": f.isError,
				"content": []map[string]any{{"type": "text", "text": errorOrOK(f.isError, f.errorText)}},
			}, false)
			if f.closeAfter > 0 && n >= f.closeAfter {
				return
			}
		}
	}
}

func (f *fakeBridge) reply(conn net.Conn, id json.RawMessage, result any, isErr bool) {
	resp := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if isErr {
		resp["error"] = result
	} else {
		resp["result"] = result
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

func errorOrOK(isErr bool, text string) string {
	if isErr {
		if text != "" {
			return text
		}
		return "tool failed"
	}
	return "已发通知"
}

func (f *fakeBridge) snapshot() (int, []fakeNotify) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeNotify, len(f.notifies))
	copy(out, f.notifies)
	return f.conns, out
}

func TestAndroidBridgeNotify(t *testing.T) {
	f := newFakeBridge(t, false, "", 0)
	n, err := New("android", nil, "", quietLogger())
	if err != nil {
		t.Fatalf("New(android): %v", err)
	}
	if n.Name() != "android" {
		t.Fatalf("Name() = %q", n.Name())
	}
	if err := n.Notify(context.Background(), Notification{Title: "T", Body: "B", Sender: "pc"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	_, got := f.snapshot()
	if len(got) != 1 {
		t.Fatalf("fake bridge got %d notifications", len(got))
	}
	if got[0].Title != "T" || got[0].Text != "B\n来自 pc" {
		t.Fatalf("payload = %+v", got[0])
	}
	// The connection is reused for the process lifetime.
	if err := n.Notify(context.Background(), Notification{Title: "T2", Body: "B2"}); err != nil {
		t.Fatalf("second Notify: %v", err)
	}
	if conns, _ := f.snapshot(); conns != 1 {
		t.Fatalf("expected a single persistent connection, got %d", conns)
	}
}

func TestAndroidBridgeToolError(t *testing.T) {
	f := newFakeBridge(t, true, "no notification permission", 0)
	n, err := New("android", nil, "", quietLogger())
	if err != nil {
		t.Fatalf("New(android): %v", err)
	}
	err = n.Notify(context.Background(), Notification{Title: "T"})
	if err == nil {
		t.Fatal("isError=true returned nil")
	}
	if !strings.Contains(err.Error(), "no notification permission") {
		t.Fatalf("error does not carry the tool message: %v", err)
	}
	if _, got := f.snapshot(); len(got) != 1 {
		t.Fatalf("fake bridge got %d notifications", len(got))
	}
}

func TestAndroidBridgeReconnects(t *testing.T) {
	f := newFakeBridge(t, false, "", 1)
	n, err := New("android", nil, "", quietLogger())
	if err != nil {
		t.Fatalf("New(android): %v", err)
	}
	if err := n.Notify(context.Background(), Notification{Title: "first"}); err != nil {
		t.Fatalf("first Notify: %v", err)
	}
	if err := n.Notify(context.Background(), Notification{Title: "second"}); err != nil {
		t.Fatalf("Notify after drop: %v", err)
	}
	conns, got := f.snapshot()
	if len(got) != 2 {
		t.Fatalf("fake bridge got %d notifications", len(got))
	}
	if conns != 2 {
		t.Fatalf("expected a reconnect (2 connections), got %d", conns)
	}
}

func TestAndroidBridgeRejectsBadToken(t *testing.T) {
	f := newFakeBridge(t, false, "", 0)
	// Rewrite the config with a token the bridge will not accept.
	cfg := map[string]any{"v": 1, "abstract": f.abstract(), "token": "wrong-token"}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(f.configPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := New("android", nil, "", quietLogger())
	if err != nil {
		t.Fatalf("New(android): %v", err)
	}
	if err := n.Notify(context.Background(), Notification{Title: "T"}); err == nil {
		t.Fatal("Notify succeeded with a rejected handshake token")
	}
	if _, got := f.snapshot(); len(got) != 0 {
		t.Fatalf("fake bridge received notifications despite bad token: %+v", got)
	}
}

func (f *fakeBridge) abstract() string {
	name := f.ln.Addr().String()
	return strings.TrimPrefix(name, "@")
}

func TestAndroidBackendMissingConfig(t *testing.T) {
	t.Setenv(BridgeConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	if _, err := New("android", nil, "", quietLogger()); err == nil {
		t.Fatal("New(android) accepted a missing bridge config")
	}
	if BridgeConfigExists() {
		t.Fatal("BridgeConfigExists reported true for a missing config")
	}
	if ok, detail := AndroidBridgeStatus(); ok || !strings.Contains(detail, "not found") {
		t.Fatalf("AndroidBridgeStatus = %v, %q", ok, detail)
	}
}

func TestAndroidBridgeStatusAndAutoChain(t *testing.T) {
	f := newFakeBridge(t, false, "", 0)
	if !BridgeConfigExists() {
		t.Fatal("BridgeConfigExists reported false for a valid config")
	}
	ok, detail := AndroidBridgeStatus()
	if !ok || !strings.Contains(detail, "connected") {
		t.Fatalf("AndroidBridgeStatus = %v, %q", ok, detail)
	}

	n, err := New("auto", nil, "", quietLogger())
	if err != nil {
		t.Fatalf("New(auto): %v", err)
	}
	chain, isChain := n.(*Chain)
	if !isChain {
		t.Fatalf("auto backend is %T, want *Chain", n)
	}
	backends := chain.Backends()
	if len(backends) == 0 || backends[0].Name() != "android" {
		names := make([]string, 0, len(backends))
		for _, b := range backends {
			names = append(names, b.Name())
		}
		t.Fatalf("auto chain order = %v, want android first", names)
	}
	if err := n.Notify(context.Background(), Notification{Title: "auto", Body: "via chain"}); err != nil {
		t.Fatalf("auto Notify: %v", err)
	}
	_, got := f.snapshot()
	if len(got) != 1 || got[0].Title != "auto" {
		t.Fatalf("auto chain did not deliver through the bridge: %+v", got)
	}
}

func TestBridgeMessageFormat(t *testing.T) {
	cases := []struct {
		name  string
		in    Notification
		title string
		text  string
	}{
		{"plain", Notification{Title: "T", Body: "B"}, "T", "B"},
		{"empty title", Notification{Body: "B"}, "lann", "B"},
		{"sender appended", Notification{Title: "T", Body: "B", Sender: "pc"}, "T", "B\n来自 pc"},
		{"sender only", Notification{Title: "T", Sender: "pc"}, "T", "pc"},
		{"empty body", Notification{Title: "T"}, "T", "T"},
	}
	for _, tc := range cases {
		title, text := bridgeMessage(tc.in)
		if title != tc.title || text != tc.text {
			t.Fatalf("%s: bridgeMessage = %q, %q; want %q, %q", tc.name, title, text, tc.title, tc.text)
		}
	}
}
