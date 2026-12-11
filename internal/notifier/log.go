package notifier

import (
	"context"
	"log/slog"
)

// LogNotifier writes notifications to the structured log. It is the final
// fallback everywhere, and the only backend on headless hosts.
type LogNotifier struct {
	log *slog.Logger
}

// NewLog returns a log-backed notifier.
func NewLog(log *slog.Logger) *LogNotifier {
	if log == nil {
		log = slog.Default()
	}
	return &LogNotifier{log: log}
}

// Notify logs the notification.
func (l *LogNotifier) Notify(ctx context.Context, n Notification) error {
	l.log.Info("notification",
		"title", n.Title,
		"body", n.Body,
		"level", n.Level,
		"sender", n.Sender,
		"tag", n.Tag,
	)
	return nil
}

// Name returns the backend name.
func (l *LogNotifier) Name() string { return "log" }
