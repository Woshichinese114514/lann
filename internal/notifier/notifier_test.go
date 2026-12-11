package notifier

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

type fakeRunner struct {
	opts []RunOpts
	err  error
}

func (f *fakeRunner) Run(ctx context.Context, opts RunOpts) error {
	f.opts = append(f.opts, opts)
	return f.err
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestLevelAllowed(t *testing.T) {
	cases := []struct {
		min, level string
		want       bool
	}{
		{"info", "info", true},
		{"warn", "info", false},
		{"warn", "warn", true},
		{"error", "warn", false},
		{"error", "error", true},
		{"", "warn", true},
	}
	for _, tc := range cases {
		if got := LevelAllowed(tc.min, tc.level); got != tc.want {
			t.Fatalf("LevelAllowed(%q,%q)=%v want %v", tc.min, tc.level, got, tc.want)
		}
	}
}

func TestChainFallback(t *testing.T) {
	bad := &stubNotifier{name: "bad", err: errors.New("boom")}
	good := &stubNotifier{name: "good"}
	c := NewChain(quietLogger(), bad, good)
	if err := c.Notify(context.Background(), Notification{Title: "t"}); err != nil {
		t.Fatalf("chain failed despite fallback: %v", err)
	}
	if good.calls != 1 || bad.calls != 1 {
		t.Fatalf("unexpected call counts: %+v %+v", bad, good)
	}
	if err := NewChain(quietLogger(), bad).Notify(context.Background(), Notification{}); err == nil {
		t.Fatal("all-failing chain returned nil")
	}
}

func TestExecNotifierEnv(t *testing.T) {
	r := &fakeRunner{}
	n := NewExec(r, "notify-wrapper --flag")
	if err := n.Notify(context.Background(), Notification{Title: "T", Body: "B", Level: "warn", Tag: "tag", Sender: "pc"}); err != nil {
		t.Fatal(err)
	}
	if len(r.opts) != 1 {
		t.Fatalf("runner calls: %d", len(r.opts))
	}
	got := r.opts[0]
	if got.Env["LANN_TITLE"] != "T" || got.Env["LANN_BODY"] != "B" || got.Env["LANN_LEVEL"] != "warn" {
		t.Fatalf("env: %+v", got.Env)
	}
	if !strings.Contains(strings.Join(got.Args, " "), "notify-wrapper") {
		t.Fatalf("args: %+v", got.Args)
	}
}

func TestXMELEscape(t *testing.T) {
	got := xmlEscape(`a&b<c>d"e'f`)
	want := "a&amp;b&lt;c&gt;d&quot;e&apos;f"
	if got != want {
		t.Fatalf("escaped %q want %q", got, want)
	}
	script := ToastScript()
	for _, wantPart := range []string{"ToastNotificationManager", "env:LANN_TITLE", "Lann.Notify"} {
		if !strings.Contains(script, wantPart) {
			t.Fatalf("toast script missing %q", wantPart)
		}
	}
}

func TestNewSelectsLog(t *testing.T) {
	n, err := New("log", nil, "", quietLogger())
	if err != nil || n.Name() != "log" {
		t.Fatalf("log backend: %v %v", n, err)
	}
	if _, err := New("exec", nil, "  ", quietLogger()); err == nil {
		t.Fatal("empty exec command accepted")
	}
}

type stubNotifier struct {
	name  string
	err   error
	calls int
}

func (s *stubNotifier) Notify(ctx context.Context, n Notification) error {
	s.calls++
	return s.err
}

func (s *stubNotifier) Name() string { return s.name }
