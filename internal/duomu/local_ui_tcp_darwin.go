//go:build darwin

package duomu

import (
	"syscall"
	"time"
)

const darwinTCPRxtConnDropTime = 0x80 // TCP_RXT_CONNDROPTIME

func setLocalUITCPTimeout(timeout time.Duration) func(network, address string, c syscall.RawConn) error {
	secs := int((timeout + time.Second - 1) / time.Second)
	if secs <= 0 {
		return nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var sockErr error
		if err := c.Control(func(fd uintptr) {
			sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, darwinTCPRxtConnDropTime, secs)
		}); err != nil {
			return err
		}
		_ = sockErr
		return nil
	}
}
