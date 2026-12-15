package duomu

import (
	"errors"
	"fmt"
)

var (
	// errExtVersionFault marks a health failure confirmed to be the new
	// version's own program failing after it was delivered and launched.
	// Package download/install failures, timeouts, transport errors and
	// disconnects stay unmarked: they say nothing about the version being
	// bad and must never blacklist it. Its text is the historical
	// health-error prefix so records and the API keep the same wording.
	errExtVersionFault = errors.New("新版本启动失败")
	// errExtStartTimeout is the real return of waitExtensionHealth when the
	// wanted manifest never reaches a running state in the start window.
	errExtStartTimeout = errors.New("新版本启动健康检查超时")
)

// rollbackShouldBlockUpdate isolates the rejected version only when the new
// version itself failed and the previous version was configured and became
// healthy again. Any transport/offline/timeout failure or failed restore
// leaves the version retryable.
func rollbackShouldBlockUpdate(healthErr, rollbackErr error) bool {
	return errors.Is(healthErr, errExtVersionFault) && rollbackErr == nil
}

// extProcFailedHealthError turns a terminal extFailed state into the health
// error. A state carrying a crash snapshot means the version's own program
// was launched and exited on its own (the existing exit classification);
// that is a confirmed version fault and wraps errExtVersionFault. An
// extFailed state without a snapshot never reached a running program —
// package download/install, a missing command or fork/exec failure — which is
// delivery/environment trouble and stays unmarked so it cannot blacklist the
// version. Both branches keep the historical error wording.
func extProcFailedHealthError(proc extProcState) error {
	if proc.LastCrash == nil {
		return fmt.Errorf("新版本启动失败：%s", proc.Error)
	}
	return fmt.Errorf("%w：%s", errExtVersionFault, proc.Error)
}
