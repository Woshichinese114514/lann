//go:build !windows

package transport

import "syscall"

// reuseAddrControl enables SO_REUSEADDR so a restart does not fail with
// "address already in use" while a previous socket lingers.
func reuseAddrControl(network, address string, c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
