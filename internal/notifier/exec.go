package notifier

import (
	"context"
	"runtime"
)

// ExecNotifier runs a user supplied command for each notification, passing the
// fields through environment variables.
type ExecNotifier struct {
	runner  Runner
	command string
}

// NewExec returns an exec-backed notifier.
func NewExec(r Runner, command string) *ExecNotifier {
	if r == nil {
		r = ExecRunner{}
	}
	return &ExecNotifier{runner: r, command: command}
}

// Notify runs the command.
func (e *ExecNotifier) Notify(ctx context.Context, n Notification) error {
	return e.runner.Run(ctx, RunOpts{
		Name: shellName(),
		Args: shellArgs(e.command),
		Env: map[string]string{
			"LANN_TITLE":  n.Title,
			"LANN_BODY":   n.Body,
			"LANN_LEVEL":  n.Level,
			"LANN_TAG":    n.Tag,
			"LANN_SENDER": n.Sender,
		},
	})
}

// Name returns the backend name.
func (e *ExecNotifier) Name() string { return "exec" }

func shellName() string {
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "sh"
}

func shellArgs(command string) []string {
	if runtime.GOOS == "windows" {
		return []string{"/C", command}
	}
	return []string{"-c", command}
}
