//go:build darwin

package duomu

import (
	"context"
	"os/exec"
	"time"
)

const ioregTimeout = 3 * time.Second

func platformNodeDialPaused(ctx context.Context) bool {
	qctx, cancel := context.WithTimeout(ctx, ioregTimeout)
	defer cancel()
	out, err := exec.CommandContext(qctx, "/usr/sbin/ioreg", "-r", "-d", "1", "-c", "IOPMrootDomain").Output()
	if err != nil {
		return false
	}
	return isDarwinClamshellSleep(string(out))
}
