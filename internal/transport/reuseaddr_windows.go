//go:build windows

package transport

import "syscall"

// reuseAddrControl is a no-op on Windows: SO_REUSEADDR has different semantics
// there and can silently allow two processes to share a port.
func reuseAddrControl(network, address string, c syscall.RawConn) error {
	return nil
}
