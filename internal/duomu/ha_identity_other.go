//go:build !darwin

package duomu

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// The time on this machine, with the time it slept.
const haClock = unix.CLOCK_BOOTTIME

func machineID() (string, error) {
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b)), nil
		}
	}
	name, err := os.Hostname() // not every container has one of them
	return "host " + name, err
}
