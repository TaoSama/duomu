//go:build darwin

package duomu

import (
	"context"
	"os/exec"
	"time"
)

const powerCheckTimeout = 3 * time.Second

func platformNodeDialPaused(ctx context.Context) bool {
	qctx, cancel := context.WithTimeout(ctx, powerCheckTimeout)
	defer cancel()
	out, err := exec.CommandContext(qctx, "/usr/sbin/ioreg", "-r", "-d", "1", "-c", "IOPMrootDomain").Output()
	if err != nil || !isDarwinClamshellSleep(string(out)) {
		return false
	}
	pmOut, err := exec.CommandContext(qctx, "/usr/bin/pmset", "-g", "systemstate").Output()
	if err != nil {
		return false
	}
	return isDarwinDarkWakeState(string(pmOut))
}
