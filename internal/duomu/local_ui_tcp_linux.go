//go:build linux

package duomu

import (
	"syscall"
	"time"
)

const linuxTCPUserTimeout = 0x12 // TCP_USER_TIMEOUT

func setLocalUITCPTimeout(timeout time.Duration) func(network, address string, c syscall.RawConn) error {
	ms := int(timeout / time.Millisecond)
	if ms <= 0 {
		return nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var sockErr error
		if err := c.Control(func(fd uintptr) {
			sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, linuxTCPUserTimeout, ms)
		}); err != nil {
			return err
		}
		// Best-effort: non-TCP sockets ignore TCP_USER_TIMEOUT.
		_ = sockErr
		return nil
	}
}
