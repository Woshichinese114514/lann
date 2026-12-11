//go:build !linux

package notifier

import (
	"fmt"
	"log/slog"
	"runtime"
)

// BridgeConfigPath returns an empty path: the phone bridge is a Linux feature.
func BridgeConfigPath() string { return "" }

// BridgeConfigExists reports false: the phone bridge is a Linux (Android proot)
// feature only.
func BridgeConfigExists() bool { return false }

// AndroidBridgeStatus reports the bridge is unavailable on this platform.
func AndroidBridgeStatus() (bool, string) {
	return false, "dsh-go phone bridge: not supported on " + runtime.GOOS
}

// newAndroidBridge returns a clear error instead of a silently unusable backend.
func newAndroidBridge(log *slog.Logger) (Notifier, error) {
	return nil, fmt.Errorf("notifier: the android backend requires Linux with the dsh-go phone bridge")
}
