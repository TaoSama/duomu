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

func allowDarkwakeEnv() bool {
	switch strings.ToLower(strings.TrimSpace(duomuEnv("ALLOW_DARKWAKE"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// isDarwinClamshellSleep parses `ioreg -r -d 1 -c IOPMrootDomain` output and
// reports whether the lid is closed AND closing the lid causes sleep. Docked
// clamshell mode (external display + power) sets AppleClamshellCausesSleep=No
// and desktop Macs omit both keys, so neither is paused.
func isDarwinClamshellSleep(out string) bool {
	var closed, causesSleep bool
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimLeft(raw, " \t|")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch key {
		case `"AppleClamshellState"`:
			closed = strings.EqualFold(val, "Yes") || strings.EqualFold(val, "true")
		case `"AppleClamshellCausesSleep"`:
			causesSleep = strings.EqualFold(val, "Yes") || strings.EqualFold(val, "true")
		}
	}
	return closed && causesSleep
}

// waitForDialResume blocks while the host is in clamshell sleep / DarkWake
// (unless allowDarkwake is true), polling every poll interval until the host
// wakes or ctx is canceled. It returns true when dialing should proceed.
func waitForDialResume(ctx context.Context, allowDarkwake bool, poll time.Duration, onPause, onResume func()) bool {
	if allowDarkwake {
		return ctx.Err() == nil
	}
	if poll <= 0 {
		poll = darkwakePollInterval
	}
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
