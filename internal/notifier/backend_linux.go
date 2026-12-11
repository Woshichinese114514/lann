//go:build linux

package notifier

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
)

// notifySend drives the freedesktop notify-send command.
type notifySend struct {
	runner Runner
}

func (n *notifySend) Notify(ctx context.Context, msg Notification) error {
	urgency := "normal"
	switch msg.Level {
	case "error":
		urgency = "critical"
	case "warn":
		urgency = "normal"
	case "info":
		urgency = "low"
	}
	args := []string{
		"--app-name=lann",
		"--urgency=" + urgency,
		"--expire-time=8000",
		"--print-id",
	}
	if strings.TrimSpace(msg.Title) == "" {
		args = append(args, msg.Body)
	} else {
		args = append(args, msg.Title)
		if msg.Body != "" {
			args = append(args, msg.Body)
		}
	}
	return n.runner.Run(ctx, RunOpts{Name: "notify-send", Args: args})
}

func (n *notifySend) Name() string { return "notify-send" }

// platformBackends returns the automatic backend chain for Linux. The dsh-go
// phone bridge (Android) wins when reachable, then notify-send, then log.
func platformBackends(r Runner, log *slog.Logger) []Notifier {
	out := make([]Notifier, 0, 2)
	if ok, detail := AndroidBridgeStatus(); ok {
		out = append(out, &androidBridge{log: log})
	} else {
		log.Debug("notifier: android bridge unavailable", "detail", detail)
	}
	if _, err := exec.LookPath("notify-send"); err == nil {
		out = append(out, &notifySend{runner: r})
	} else {
		log.Debug("notifier: notify-send not found, falling back to log")
	}
	return out
}

func newNamed(name string, r Runner, log *slog.Logger) (Notifier, error) {
	switch name {
	case "notify-send":
		if _, err := exec.LookPath("notify-send"); err != nil {
			return nil, fmt.Errorf("notifier: notify-send not available: %w", err)
		}
		return &notifySend{runner: r}, nil
	case "toast":
		return nil, fmt.Errorf("notifier: the toast backend is only available on Windows")
	case "android":
		return newAndroidBridge(log)
	default:
		return nil, fmt.Errorf("notifier: unknown backend %q", name)
	}
}
