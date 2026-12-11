//go:build !linux && !windows

package notifier

import (
	"fmt"
	"log/slog"
)

// macOS and other platforms use the log fallback until a platform adapter is
// added behind the Notifier interface.
func platformBackends(r Runner, log *slog.Logger) []Notifier {
	log.Debug("notifier: no platform backend for this OS, using log fallback")
	return nil
}

func newNamed(name string, r Runner, log *slog.Logger) (Notifier, error) {
	if name == "android" {
		return newAndroidBridge(log)
	}
	return nil, fmt.Errorf("notifier: backend %q is not available on this platform", name)
}
