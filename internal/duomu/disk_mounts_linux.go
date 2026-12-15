package duomu

import (
	"os"
	"strings"
)

func diskMountPoints() (map[string]bool, error) {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseDiskMountPoints(string(raw)), nil
}

func parseDiskMountPoints(mountinfo string) map[string]bool {
	points := make(map[string]bool)
	for line := range strings.Lines(mountinfo) {
		fields := strings.Fields(line)
		if len(fields) >= 5 {
			points[unescapeMount(fields[4])] = true
		}
	}
	return points
}
