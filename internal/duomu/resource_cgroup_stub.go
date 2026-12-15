//go:build !linux

package duomu

// applyLinuxContainerView is a no-op outside Linux: cgroup accounting and
// /proc loadavg suppression are Linux-only concepts.
func applyLinuxContainerView(_, _ string, _ int, _ *HostResourceSample) {}
