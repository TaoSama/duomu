//go:build !linux && !darwin

package duomu

import (
	"syscall"
	"time"
)

func setLocalUITCPTimeout(time.Duration) func(network, address string, c syscall.RawConn) error {
	return nil
}
