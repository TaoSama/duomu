package duomu

import "golang.org/x/sys/unix"

// The time on this machine, with the time it slept.
const haClock = unix.CLOCK_MONOTONIC

func machineID() (string, error) { return unix.Sysctl("kern.uuid") }
