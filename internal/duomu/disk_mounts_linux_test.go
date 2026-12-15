package duomu

import "testing"

func TestDiskScanParsesNestedMounts(t *testing.T) {
	points := parseDiskMountPoints(
		"22 1 8:1 / / rw - ext4 /dev/sda1 rw\n" +
			"45 22 0:70 / /home/alex/remote\\040disk rw - fuse remote rw\n" +
			"66 22 8:1 /local /home/alex/bind rw - ext4 /dev/sda1 rw\n")
	for _, path := range []string{"/", "/home/alex/remote disk", "/home/alex/bind"} {
		if !points[path] {
			t.Errorf("missing mount %q", path)
		}
	}
}
