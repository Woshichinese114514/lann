//go:build windows

package notifier

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
)

// toastNotifier drives a PowerShell WinRT toast. The payload is passed through
// environment variables so user text never becomes part of the command line.
type toastNotifier struct {
	runner Runner
}

func (n *toastNotifier) Notify(ctx context.Context, msg Notification) error {
	return n.runner.Run(ctx, RunOpts{
		Name: "powershell.exe",
		Args: []string{
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy", "Bypass",
			"-Command", "-",
		},
		Stdin: []byte(ToastScript()),
		Env: map[string]string{
			"LANN_TITLE": xmlEscape(msg.Title),
			"LANN_BODY":  xmlEscape(msg.Body),
			"LANN_LEVEL": msg.Level,
		},
	})
}

func (n *toastNotifier) Name() string { return "toast" }

// platformBackends returns the automatic backend chain for Windows.
func platformBackends(r Runner, log *slog.Logger) []Notifier {
	out := make([]Notifier, 0, 1)
	if _, err := exec.LookPath("powershell.exe"); err == nil {
		out = append(out, &toastNotifier{runner: r})
	} else {
		log.Debug("notifier: powershell.exe not found, falling back to log")
	}
	return out
}

func newNamed(name string, r Runner, log *slog.Logger) (Notifier, error) {
	switch name {
	case "toast":
		if _, err := exec.LookPath("powershell.exe"); err != nil {
			return nil, fmt.Errorf("notifier: powershell.exe not available: %w", err)
		}
		return &toastNotifier{runner: r}, nil
	case "notify-send":
		return nil, fmt.Errorf("notifier: the notify-send backend is only available on Linux")
	case "android":
		return newAndroidBridge(log)
	default:
		return nil, fmt.Errorf("notifier: unknown backend %q", name)
	}
}
