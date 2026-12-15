package duomu

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const systemdMigrateDropInName = "99-duomu-migrate.conf"

// parseSystemdCgroupUnit extracts the active systemd *.service unit name from
// /proc/self/cgroup (supporting both cgroup v2 "0::..." and cgroup v1 hybrid
// "N:name=systemd:...").
func parseSystemdCgroupUnit(cgroupContent string) string {
	for _, line := range strings.Split(cgroupContent, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		subsys, cgPath := parts[1], parts[2]
		if subsys != "" && subsys != "name=systemd" {
			continue
		}
		segs := strings.Split(cgPath, "/")
		for i := len(segs) - 1; i >= 0; i-- {
			seg := segs[i]
			if strings.HasSuffix(seg, ".service") && !strings.HasPrefix(seg, "user@") {
				return seg
			}
		}
	}
	return ""
}

var collieEnvKeyRE = regexp.MustCompile(`\bCOLLIE_([A-Z0-9_]+)=`)

func rewriteCollieEnvKeys(line string) string {
	return collieEnvKeyRE.ReplaceAllString(line, "DUOMU_$1=")
}

// rewriteExecStartBinary replaces a trailing /collie binary path in a systemd
// ExecStart= line with /duomu while preserving quoting, prefixes, and arguments.
func rewriteExecStartBinary(line, fallbackExe string) string {
	idx := strings.IndexByte(line, '=')
	if idx < 0 {
		return line
	}
	key := line[:idx+1]
	val := strings.TrimSpace(line[idx+1:])
	if val == "" {
		return line
	}
	// Preserve optional systemd ExecStart prefixes (-, @, +, !, :).
	prefixEnd := 0
	for prefixEnd < len(val) && strings.ContainsRune("-@+!:", rune(val[prefixEnd])) {
		prefixEnd++
	}
	prefix := val[:prefixEnd]
	rest := val[prefixEnd:]

	if strings.HasPrefix(rest, `"`) {
		end := strings.IndexByte(rest[1:], '"')
		if end >= 0 {
			binPath := rest[1 : 1+end]
			if filepath.Base(binPath) == "collie" {
				binPath = filepath.Join(filepath.Dir(binPath), "duomu")
				return key + prefix + `"` + binPath + `"` + rest[2+end:]
			}
			return line
		}
	}

	split := strings.IndexAny(rest, " \t")
	var binPath, tail string
	if split < 0 {
		binPath = rest
	} else {
		binPath, tail = rest[:split], rest[split:]
	}
	if filepath.Base(binPath) == "collie" {
		if strings.Contains(binPath, "/") {
			binPath = filepath.Join(filepath.Dir(binPath), "duomu")
		} else if fallbackExe != "" && filepath.Base(fallbackExe) == "duomu" {
			binPath = fallbackExe
		} else {
			binPath = "duomu"
		}
		return key + prefix + binPath + tail
	}
	return line
}

// transformSystemdUnit converts a collie-<role>.service unit file into a
// duomu-<role>.service unit file, preserving all ExecStart arguments, ensuring
// KillMode=process, and upgrading COLLIE_* Environment keys to DUOMU_*.
func transformSystemdUnit(oldContent, role, exe string) string {
	lines := strings.Split(strings.ReplaceAll(oldContent, "\r\n", "\n"), "\n")
	var out []string
	section := ""
	hasKillMode := false
	insertedKillMode := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if section == "Service" && !hasKillMode && !insertedKillMode {
				out = append(out, "KillMode=process")
				insertedKillMode = true
			}
			section = strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")
			out = append(out, line)
			continue
		}
		switch section {
		case "Unit":
			if strings.HasPrefix(trimmed, "Description=") {
				desc := strings.TrimPrefix(trimmed, "Description=")
				desc = strings.ReplaceAll(desc, "Collie", "Duomu")
				desc = strings.ReplaceAll(desc, "collie", "duomu")
				out = append(out, "Description="+desc)
				continue
			}
		case "Service":
			if strings.HasPrefix(trimmed, "ExecStart=") {
				out = append(out, rewriteExecStartBinary(line, exe))
				continue
			}
			if strings.HasPrefix(trimmed, "Environment=") {
				out = append(out, rewriteCollieEnvKeys(line))
				continue
			}
			if strings.HasPrefix(trimmed, "KillMode=") {
				out = append(out, "KillMode=process")
				hasKillMode = true
				continue
			}
		}
		out = append(out, line)
	}
	if section == "Service" && !hasKillMode && !insertedKillMode {
		out = append(out, "KillMode=process")
	}
	res := strings.Join(out, "\n")
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

// transformSystemdDropIn preserves comments and non-brand env vars (such as
// proxy.conf) while rewriting COLLIE_*= keys inside Environment= lines.
func transformSystemdDropIn(oldContent string) string {
	lines := strings.Split(strings.ReplaceAll(oldContent, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "Environment=") {
			lines[i] = rewriteCollieEnvKeys(line)
		}
	}
	res := strings.Join(lines, "\n")
	if strings.HasSuffix(oldContent, "\n") && !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// systemdMigrateScript builds the out-of-process shell command executed by
// systemd-run to switch from collie-<role>.service to duomu-<role>.service
// safely without killing other processes in the old cgroup.
func systemdMigrateScript(oldUnit, newUnit, oldDropInDir string) string {
	tempDropIn := filepath.Join(oldDropInDir, systemdMigrateDropInName)
	return fmt.Sprintf(
		"systemctl --user stop %s || true; "+
			"rm -f %s; "+
			"rmdir %s 2>/dev/null || true; "+
			"systemctl --user daemon-reload; "+
			"if systemctl --user enable --now %s; then "+
			"systemctl --user disable %s || true; "+
			"else "+
			"systemctl --user start %s || true; "+
			"exit 1; "+
			"fi",
		shellSingleQuote(oldUnit),
		shellSingleQuote(tempDropIn),
		shellSingleQuote(oldDropInDir),
		shellSingleQuote(newUnit),
		shellSingleQuote(oldUnit),
		shellSingleQuote(oldUnit),
	)
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

// transformLaunchdPlist converts a com.collie.<role>.plist into a
// com.duomu.<role>.plist while preserving all arguments and custom env vars.
func transformLaunchdPlist(oldContent, role, exe string) string {
	out := oldContent
	out = strings.ReplaceAll(out, "<string>com.collie."+role+"</string>", "<string>com.duomu."+role+"</string>")
	out = strings.ReplaceAll(out, "/collie</string>", "/duomu</string>")
	out = strings.ReplaceAll(out, "collie-"+role+".log</string>", "duomu-"+role+".log</string>")
	out = strings.ReplaceAll(out, "<key>COLLIE_", "<key>DUOMU_")
	return out
}

// launchdMigrateHelperPlist builds an independent one-shot LaunchAgent plist
// that stops com.collie.<role>, bootstraps com.duomu.<role>, disables the old
// plist file so reboot does not launch duplicates, and cleans itself up.
func launchdMigrateHelperPlist(uid, role, oldPlist, newPlist, helperPlist string) string {
	helperLabel := "com.duomu.migrate." + role
	oldDomain := fmt.Sprintf("gui/%s/com.collie.%s", uid, role)
	helperDomain := fmt.Sprintf("gui/%s/%s", uid, helperLabel)
	guiDomain := fmt.Sprintf("gui/%s", uid)

	script := fmt.Sprintf(
		"sleep 2; "+
			"launchctl bootout %s 2>/dev/null || true; "+
			"if launchctl bootstrap %s %s; then "+
			"mv -f %s %s 2>/dev/null || true; "+
			"else "+
			"launchctl bootstrap %s %s 2>/dev/null || true; "+
			"fi; "+
			"rm -f %s; "+
			"launchctl bootout %s 2>/dev/null || true",
		shellSingleQuote(oldDomain),
		shellSingleQuote(guiDomain),
		shellSingleQuote(newPlist),
		shellSingleQuote(oldPlist),
		shellSingleQuote(oldPlist+".migrated"),
		shellSingleQuote(guiDomain),
		shellSingleQuote(oldPlist),
		shellSingleQuote(helperPlist),
		shellSingleQuote(helperDomain),
	)

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>-c</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><false/>
</dict>
</plist>
`, xmlEscape(helperLabel), xmlEscape(script))
}
