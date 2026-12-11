package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"lann/internal/config"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/state"
	"lann/internal/transport"
	"lann/internal/version"
)

//go:embed webui/index.html
var webIndexHTML []byte

//go:embed webui/app.js
var webAppJS []byte

//go:embed webui/style.css
var webStyleCSS []byte

type webServer struct {
	cfg      config.Config
	cfgPath  string
	nodeID   proto.SenderID
	fw       []string
	self     string
	logPath  string
	stateDir string
	log      *slog.Logger

	mu      sync.Mutex
	listen  *exec.Cmd
	done    chan struct{}
	started time.Time
	lastErr string
}

type listenStatus struct {
	Running   bool   `json:"running"`
	PID       int    `json:"pid,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	LogPath   string `json:"log_path"`
	Error     string `json:"error,omitempty"`
}

func cmdWeb(args []string) int {
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	var cf commonFlags
	cf.register(fs)
	addr := fs.String("addr", "127.0.0.1:8787", "HTTP listen address (use 0.0.0.0:8787 for LAN access)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, path, err := config.Load(cf.configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	cf.apply(&cfg)
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	log, closeLog, err := newLogger(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	defer closeLog()
	nodeID, err := resolveNodeID(cfg, cf.stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	stateDir, err := state.Dir(cf.stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitUsage
	}
	s := &webServer{
		cfg:      cfg,
		cfgPath:  path,
		nodeID:   nodeID,
		fw:       cf.forwarded(),
		self:     self,
		logPath:  filepath.Join(stateDir, "web-listen.log"),
		stateDir: stateDir,
		log:      log,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("POST /api/send", s.handleSend)
	mux.HandleFunc("POST /api/discover", s.handleDiscover)
	mux.HandleFunc("POST /api/doctor", s.handleDoctor)
	mux.HandleFunc("POST /api/listen/start", s.handleListenStart)
	mux.HandleFunc("POST /api/listen/stop", s.handleListenStop)
	mux.HandleFunc("GET /api/listen/logs", s.handleListenLogs)
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(webAppJS)
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(webStyleCSS)
	})

	hs := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		s.stopListener()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdownCtx)
	}()

	if host := hostOf(*addr); host != "" && host != "127.0.0.1" && host != "::1" && host != "localhost" {
		fmt.Printf("warning: lann web has no authentication and is binding %s; only do this on a trusted network\n", *addr)
	}
	fmt.Printf("lann web listening on http://%s\n", *addr)
	fmt.Printf("config: %s  node: %s  log: %s\n", path, nodeID.Hex(), s.logPath)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "web:", err)
		return exitTransport
	}
	return exitOK
}

func hostOf(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return h
}

func (s *webServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(webIndexHTML)
}

func (s *webServer) securityLabel() string {
	_, require, _, err := resolveSigner(s.cfg, s.log)
	if err != nil {
		return "config error"
	}
	if require {
		if s.cfg.Security.Mode == config.ModeRequire {
			return "hmac (required)"
		}
		return "hmac"
	}
	if s.cfg.Security.Mode == config.ModeOff {
		return "off"
	}
	return "open (no key)"
}

func (s *webServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	ifaces, _ := transport.SelectInterfaces(s.cfg.Network.Interfaces, s.cfg.Network.ExcludeInterfaces)
	type ifaceView struct {
		Name    string `json:"name"`
		IPv4    string `json:"ipv4"`
		Virtual bool   `json:"virtual"`
	}
	views := make([]ifaceView, 0, len(ifaces))
	for _, i := range ifaces {
		views = append(views, ifaceView{Name: i.Name, IPv4: i.IPv4.String(), Virtual: i.Virtual})
	}
	backend := s.cfg.Notify.Backend
	if backend == "" {
		backend = "auto"
	}
	notifierName := backend
	if n, err := notifier.New(backend, notifier.ExecRunner{Timeout: 10 * time.Second}, s.cfg.Notify.Exec, s.log); err == nil {
		notifierName = n.Name()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":        s.cfg.Name,
		"node_id":     s.nodeID.Hex(),
		"version":     version.Version,
		"config_path": s.cfgPath,
		"port":        s.cfg.Network.Port,
		"group":       s.cfg.Network.Group,
		"security":    s.securityLabel(),
		"notifier":    notifierName,
		"interfaces":  views,
		"peers_hint":  s.cfg.Peers,
		"listen":      s.listenStatus(),
	})
}

type webSendReq struct {
	To          string  `json:"to"`
	Title       string  `json:"title"`
	Body        string  `json:"body"`
	Level       string  `json:"level"`
	Repeat      int     `json:"repeat"`
	Rate        float64 `json:"rate"`
	WaitSeconds float64 `json:"wait_seconds"`
}

func (s *webServer) handleSend(w http.ResponseWriter, r *http.Request) {
	if !originOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	var req webSendReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.To) == "" || (strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target and title/body are required"})
		return
	}
	if req.Level == "" {
		req.Level = "info"
	}
	if req.Repeat < 1 || req.Repeat > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repeat must be 1-1000"})
		return
	}
	if req.Rate < 0 || req.Rate > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "rate must be 0-1000"})
		return
	}
	if req.WaitSeconds < 0 || req.WaitSeconds > 60 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "wait must be 0-60 seconds"})
		return
	}
	args := []string{"send", "--to", req.To, "--level", req.Level,
		"--wait", strconv.FormatFloat(req.WaitSeconds, 'f', -1, 64) + "s",
		"--json", "--log-level", "error"}
	if req.Title != "" {
		args = append(args, "--title", req.Title)
	}
	if req.Body != "" {
		args = append(args, "--body", req.Body)
	}
	if req.Repeat > 1 {
		args = append(args, "--repeat", strconv.Itoa(req.Repeat))
		if req.Rate > 0 {
			args = append(args, "--rate", strconv.FormatFloat(req.Rate, 'f', -1, 64))
		}
	}
	args = append(args, s.fw...)
	args = append(args, s.clientArgs()...)
	timeout := 30*time.Second + time.Duration(req.Repeat)*time.Duration(req.WaitSeconds*float64(time.Second))
	if req.Rate > 0 {
		timeout += time.Duration(float64(req.Repeat)/req.Rate*float64(time.Second)) + time.Second
	}
	code, stdout, stderr := s.runCLI(r.Context(), timeout, args...)
	var parsed any
	_ = json.Unmarshal([]byte(stdout), &parsed)
	writeJSON(w, http.StatusOK, map[string]any{
		"exit_code": code,
		"stdout":    stdout,
		"stderr":    stderr,
		"result":    parsed,
	})
}

func (s *webServer) handleDiscover(w http.ResponseWriter, r *http.Request) {
	if !originOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	var req struct {
		TimeoutSeconds float64 `json:"timeout_seconds"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	if req.TimeoutSeconds <= 0 || req.TimeoutSeconds > 10 {
		req.TimeoutSeconds = 3
	}
	timeout := time.Duration(req.TimeoutSeconds*float64(time.Second)) + 5*time.Second
	args := append([]string{
		"discover", "--json", "--log-level", "error",
		"--timeout", strconv.FormatFloat(req.TimeoutSeconds, 'f', -1, 64) + "s",
	}, s.fw...)
	args = append(args, s.clientArgs()...)
	code, stdout, stderr := s.runCLI(r.Context(), timeout, args...)
	var parsed any
	_ = json.Unmarshal([]byte(stdout), &parsed)
	writeJSON(w, http.StatusOK, map[string]any{
		"exit_code": code,
		"stderr":    stderr,
		"result":    parsed,
	})
}

func (s *webServer) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if !originOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	args := append([]string{"doctor", "--json", "--log-level", "error"}, s.fw...)
	args = append(args, s.clientArgs()...)
	code, stdout, stderr := s.runCLI(r.Context(), 40*time.Second, args...)
	var parsed any
	_ = json.Unmarshal([]byte(stdout), &parsed)
	writeJSON(w, http.StatusOK, map[string]any{
		"exit_code": code,
		"stderr":    stderr,
		"result":    parsed,
	})
}

func (s *webServer) handleListenStart(w http.ResponseWriter, r *http.Request) {
	if !originOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	status, err := s.startListener()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "listen": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"listen": status})
}

func (s *webServer) handleListenStop(w http.ResponseWriter, r *http.Request) {
	if !originOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	s.stopListener()
	writeJSON(w, http.StatusOK, map[string]any{"listen": s.listenStatus()})
}

func (s *webServer) handleListenLogs(w http.ResponseWriter, r *http.Request) {
	lines := 40
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			lines = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"log_path": s.logPath,
		"lines":    tailLines(s.logPath, lines),
		"listen":   s.listenStatus(),
	})
}

func (s *webServer) startListener() (listenStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listen != nil && s.isRunningLocked() {
		return s.listenStatusLocked(), errors.New("listener is already running")
	}
	if err := os.MkdirAll(filepath.Dir(s.logPath), 0o700); err != nil {
		return s.listenStatusLocked(), err
	}
	f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return s.listenStatusLocked(), err
	}
	defer f.Close()
	args := append([]string{"listen", "--log-level", "info", "--log-file", s.logPath}, s.fw...)
	cmd := exec.Command(s.self, args...)
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		return s.listenStatusLocked(), err
	}
	done := make(chan struct{})
	s.listen, s.done, s.started, s.lastErr = cmd, done, time.Now(), ""
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		if err != nil {
			s.lastErr = err.Error()
		}
		s.mu.Unlock()
		close(done)
	}()
	return s.listenStatusLocked(), nil
}

func (s *webServer) stopListener() {
	s.mu.Lock()
	cmd, done := s.listen, s.done
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
	s.mu.Lock()
	s.listen, s.done = nil, nil
	s.mu.Unlock()
}

func (s *webServer) isRunningLocked() bool {
	if s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *webServer) listenStatus() listenStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listenStatusLocked()
}

func (s *webServer) listenStatusLocked() listenStatus {
	st := listenStatus{LogPath: s.logPath}
	if s.listen != nil && s.listen.Process != nil && s.isRunningLocked() {
		st.Running = true
		st.PID = s.listen.Process.Pid
		st.StartedAt = s.started.Format(time.RFC3339)
	}
	if !st.Running {
		st.Error = s.lastErr
	}
	return st
}

func (s *webServer) runCLI(parent context.Context, timeout time.Duration, args ...string) (int, string, string) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.self, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return -1, stdout.String(), stderr.String() + "timeout"
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), stdout.String(), stderr.String()
		}
		return -1, stdout.String(), stderr.String() + err.Error()
	}
	return 0, stdout.String(), stderr.String()
}

// clientArgs forces a separate state dir for one-shot client commands so the
// web listener and the web sender do not share a node id (which would make the
// listener drop the sender's frames as its own echo). Last flag wins, so this
// must be appended after the forwarded flags.
func (s *webServer) clientArgs() []string {
	return []string{"--state-dir", filepath.Join(s.stateDir, "client")}
}

func (f *commonFlags) forwarded() []string {
	var out []string
	if f.configPath != "" {
		out = append(out, "--config", f.configPath)
	}
	if f.port != 0 {
		out = append(out, "--port", strconv.Itoa(f.port))
	}
	if f.group != "" {
		out = append(out, "--group", f.group)
	}
	for _, i := range f.interfaces {
		out = append(out, "--interface", i)
	}
	for _, p := range f.peers {
		out = append(out, "--peer", p)
	}
	if f.keyFile != "" {
		out = append(out, "--key-file", f.keyFile)
	}
	if f.stateDir != "" {
		out = append(out, "--state-dir", f.stateDir)
	}
	if f.noMulticast {
		out = append(out, "--no-multicast")
	}
	return out
}

func originOK(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func tailLines(path string, n int) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if len(b) > 256<<10 {
		b = b[len(b)-256<<10:]
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
