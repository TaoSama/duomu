package duomu

import (
	"path/filepath"
	"strings"
)

// Match credential directories anywhere under the scan roots, including other
// homes nested in the current user's workspace. Inherit privacy below a match.
func privateDiskPath(path string) bool {
	parent, name := filepath.Split(path)
	switch strings.ToLower(name) {
	case ".ssh", ".gnupg", ".credentials", ".aws", ".kube", ".password-store",
		".azure", ".oci", ".docker", ".tailscale", ".netrc", ".git-credentials",
		".npmrc", ".pypirc", "keychains", "keyrings":
		return true
	case "op", "1password", "gcloud", "gh", "rclone", "sops", "age":
		return strings.EqualFold(filepath.Base(filepath.Clean(parent)), ".config")
	default:
		return false
	}
}

type diskScanMounts struct {
	home, realHome, homeMount string
	points                    map[string]bool
}

func (m diskScanMounts) path(path string) string {
	if m.home == m.realHome {
		return path
	}
	if path == m.home {
		return m.realHome
	}
	if rel, inside := strings.CutPrefix(path, m.home+string(filepath.Separator)); inside {
		return m.realHome + string(filepath.Separator) + rel
	}
	return path
}

func (m diskScanMounts) contains(path string) bool {
	return m.points[m.path(path)]
}

func (m diskScanMounts) volume(path string) string {
	for path = m.path(path); ; path = filepath.Dir(path) {
		if m.points[path] || filepath.Dir(path) == path {
			return path
		}
	}
}
