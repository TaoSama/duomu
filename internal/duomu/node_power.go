package duomu

import (
	"context"
	"strings"
	"time"
)

const darkwakePollInterval = 15 * time.Second

// nodeDialPaused reports whether this host should hold off dialing the hub
// (e.g. a laptop waking briefly for DarkWake while its lid is closed).
// Replaced in tests.
var nodeDialPaused = platformNodeDialPaused

// isDarwinClamshellSleep parses `ioreg -r -d 1 -c IOPMrootDomain` output and
// reports whether the lid is closed, closing the lid causes sleep, and system
// sleep is not disabled. Docked clamshell mode (AppleClamshellCausesSleep=No),
// desktop Macs (omitting clamshell keys), and `pmset disablesleep 1`
// (SleepDisabled=Yes) all return false.
func isDarwinClamshellSleep(out string) bool {
	var closed, causesSleep, sleepDisabled bool
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimLeft(raw, " \t|")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		truthy := strings.EqualFold(val, "Yes") || strings.EqualFold(val, "true")
		switch key {
		case `"AppleClamshellState"`:
			closed = truthy
		case `"AppleClamshellCausesSleep"`:
			causesSleep = truthy
		case `"SleepDisabled"`:
			sleepDisabled = truthy
		}
	}
	return closed && causesSleep && !sleepDisabled
}

// isDarwinDarkWakeState parses `pmset -g systemstate` output and reports
// whether the system is in DarkWake (the capabilities line is present and
// omits Graphics). Missing or unrecognized output fails open (false).
func isDarwinDarkWakeState(out string) bool {
	const prefix = "Current System Capabilities are:"
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		for _, capName := range strings.Fields(line[len(prefix):]) {
			if strings.EqualFold(capName, "Graphics") {
				return false
			}
		}
		return true
	}
	return false
}

// waitForDialResume blocks while the host is in clamshell DarkWake, polling
// every poll interval until the host wakes or ctx is canceled. It returns true
// when dialing should proceed.
func waitForDialResume(ctx context.Context, poll time.Duration, onPause, onResume func()) bool {
	paused := false
	for ctx.Err() == nil {
		if !nodeDialPaused(ctx) {
			if paused && onResume != nil {
				onResume()
			}
			return true
		}
		if !paused {
			paused = true
			if onPause != nil {
				onPause()
			}
		}
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
	return false
}
