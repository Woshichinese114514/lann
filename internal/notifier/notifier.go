// Package notifier delivers notifications through per-platform adapters behind
// the Notifier interface.
package notifier

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Notification is the normalised, backend-independent notification.
type Notification struct {
	Title  string
	Body   string
	Level  string // info | warn | error
	Tag    string
	Sender string
	At     time.Time
}

// Notifier raises a system notification.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
	Name() string
}

// RunOpts describes one external command invocation.
type RunOpts struct {
	Name  string
	Args  []string
	Stdin []byte
	Env   map[string]string
}

// Runner executes external commands; tests inject a fake.
type Runner interface {
	Run(ctx context.Context, opts RunOpts) error
}

// ExecRunner runs commands with a timeout and captures stderr for errors.
type ExecRunner struct {
	Timeout time.Duration
}

// Run executes the command.
func (r ExecRunner) Run(ctx context.Context, opts RunOpts) error {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, opts.Name, opts.Args...)
	if len(opts.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(opts.Stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = os.Environ()
	for k, v := range opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("%s: %w", opts.Name, err)
		}
		return fmt.Errorf("%s: %w: %s", opts.Name, err, msg)
	}
	return nil
}

// Chain tries notifiers in order and succeeds when one of them succeeds.
type Chain struct {
	notifiers []Notifier
	log       *slog.Logger
}

// NewChain wraps notifiers, skipping nil entries.
func NewChain(log *slog.Logger, notifiers ...Notifier) *Chain {
	if log == nil {
		log = slog.Default()
	}
	out := make([]Notifier, 0, len(notifiers))
	for _, n := range notifiers {
		if n != nil {
			out = append(out, n)
		}
	}
	return &Chain{notifiers: out, log: log}
}

// Notify tries each backend until one succeeds.
func (c *Chain) Notify(ctx context.Context, n Notification) error {
	if c == nil || len(c.notifiers) == 0 {
		return errors.New("notifier: no backends configured")
	}
	var errs []error
	for _, backend := range c.notifiers {
		if err := backend.Notify(ctx, n); err != nil {
			c.log.Warn("notification backend failed", "backend", backend.Name(), "err", err)
			errs = append(errs, fmt.Errorf("%s: %w", backend.Name(), err))
			continue
		}
		return nil
	}
	return fmt.Errorf("notifier: all backends failed: %w", errors.Join(errs...))
}

// Name joins the backend names.
func (c *Chain) Name() string {
	names := make([]string, 0, len(c.notifiers))
	for _, n := range c.notifiers {
		names = append(names, n.Name())
	}
	return strings.Join(names, "+")
}

// Backends exposes the wrapped notifiers (for doctor output).
func (c *Chain) Backends() []Notifier { return c.notifiers }

// LevelAllowed reports whether level passes the minLevel filter.
func LevelAllowed(minLevel, level string) bool {
	rank := func(s string) int {
		switch s {
		case "error":
			return 3
		case "warn":
			return 2
		case "info", "":
			return 1
		default:
			return 1
		}
	}
	return rank(level) >= rank(minLevel)
}

// New builds a notifier for the configured backend name. Platform adapters are
// selected at build time.
func New(backend string, r Runner, execCommand string, log *slog.Logger) (Notifier, error) {
	if log == nil {
		log = slog.Default()
	}
	switch backend {
	case "", "auto":
		backends := platformBackends(r, log)
		backends = append(backends, NewLog(log))
		return NewChain(log, backends...), nil
	case "log":
		return NewLog(log), nil
	case "exec":
		if strings.TrimSpace(execCommand) == "" {
			return nil, errors.New("notifier: exec backend requires a command")
		}
		return NewExec(r, execCommand), nil
	case "notify-send", "toast", "android":
		n, err := newNamed(backend, r, log)
		if err != nil {
			return nil, err
		}
		return n, nil
	default:
		return nil, fmt.Errorf("notifier: unknown backend %q", backend)
	}
}
