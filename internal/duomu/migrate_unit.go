package duomu

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const systemdMigrateDropInName = "99-duomu-migrate.conf"

func serviceMigrateBreakerPath(dataDir, role string) string {
	if dataDir == "" || role == "" {
		return ""
	}
	return filepath.Join(dataDir, ".duomu-service-migrate-failed-"+role)
}

func serviceReadyPath(dataDir, role string) string {
	if dataDir == "" || role == "" {
		return ""
	}
	return filepath.Join(dataDir, ".duomu-ready-"+role)
}

func markServiceReady(dataDir, role string) {
	p := serviceReadyPath(dataDir, role)
	if p == "" {
		return
	}
	_ = atomicWriteFile(p, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
}

func clearServiceReady(dataDir, role string) {
	if p := serviceReadyPath(dataDir, role); p != "" {
		_ = os.Remove(p)
	}
}

func verifyCandidateBinary(bin string) error {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return fmt.Errorf("empty executable path")
	}
	if !strings.Contains(bin, "/") {
		resolved, err := exec.LookPath(bin)
		if err != nil {
			return fmt.Errorf("lookup %q: %w", bin, err)
		}
		bin = resolved
	}
	fi, err := os.Stat(bin)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", bin)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", bin)
	}
	return nil
}

func extractSystemdExecStartBinary(unitContent string) string {
	section := ""
	for _, line := range strings.Split(strings.ReplaceAll(unitContent, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")
			continue
		}
		if section != "Service" || !strings.HasPrefix(trimmed, "ExecStart=") {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(trimmed, "ExecStart="))
		if val == "" {
			continue
		}
		prefixEnd := 0
		for prefixEnd < len(val) && strings.ContainsRune("-@+!:", rune(val[prefixEnd])) {
			prefixEnd++
		}
		rest := val[prefixEnd:]
		if strings.HasPrefix(rest, `"`) {
			if end := strings.IndexByte(rest[1:], '"'); end >= 0 {
				return rest[1 : 1+end]
			}
		}
		if split := strings.IndexAny(rest, " \t"); split >= 0 {
			return rest[:split]
		}
		return rest
	}
	return ""
}

var (
	plistProgramArgsRE = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>.*?<string>([^<]+)</string>`)
	plistProgramRE     = regexp.MustCompile(`(?s)<key>Program</key>\s*<string>([^<]+)</string>`)
)

func extractLaunchdProgramBinary(plistContent string) string {
	for _, re := range []*regexp.Regexp{plistProgramArgsRE, plistProgramRE} {
		if m := re.FindStringSubmatch(plistContent); len(m) == 2 {
			r := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")
			return strings.TrimSpace(r.Replace(m[1]))
		}
	}
	return ""
}

func serviceMigrateBreakerTripped(dataDir, role string) (string, bool) {
	p := serviceMigrateBreakerPath(dataDir, role)
	if p == "" {
		return "", false
	}
	if _, err := os.Stat(p); err == nil {
		return p, true
	}
	return p, false
}

// detectSystemdServiceState determines whether the current process (selfPID)
// is the MainPID of oldUnit or newUnit. Child processes sharing a service's
// cgroup (e.g. herdr or worker panes running a test node) have a different PID
// and always resolve to serviceNotManaged so they never touch production units.
func detectSystemdServiceState(oldUnit, newUnit, cgroupContent string, selfPID int, showProp func(unit, prop string) (string, error)) serviceMigrationState {
	activeUnit := parseSystemdCgroupUnit(cgroupContent)
	if activeUnit == "" {
		return serviceNotManaged
	}
	wantPID := strconv.Itoa(selfPID)
	if activeUnit == newUnit {
		if mainPID, err := showProp(newUnit, "MainPID"); err == nil && mainPID == wantPID {
			return serviceMigrated
		}
		return serviceNotManaged
	}
	if activeUnit != oldUnit {
		return serviceNotManaged
	}
	mainPID, err := showProp(oldUnit, "MainPID")
	if err != nil || mainPID != wantPID {
		return serviceNotManaged
	}
	return servicePending
}

// launchctlPrintMatchesPID reports whether `launchctl print` output lists
// selfPID as the service's active process ("pid = <selfPID>").
func launchctlPrintMatchesPID(output string, selfPID int) bool {
	want := fmt.Sprintf("pid = %d", selfPID)
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// detectLaunchdServiceState verifies via launchctl print that selfPID is the
// actual managed process of oldLabel or newLabel. Inherited XPC_SERVICE_NAME
// values in child processes (herdr / worker panes) fail the PID check and
// return serviceNotManaged.
func detectLaunchdServiceState(oldLabel, newLabel, xpc string, selfPID int, printLabel func(label string) (string, error)) serviceMigrationState {
	if xpc == newLabel {
		if out, err := printLabel(newLabel); err == nil && launchctlPrintMatchesPID(out, selfPID) {
			return serviceMigrated
		}
		return serviceNotManaged
	}
	if xpc != "" && xpc != oldLabel {
		return serviceNotManaged
	}
	out, err := printLabel(oldLabel)
	if err != nil || !launchctlPrintMatchesPID(out, selfPID) {
		return serviceNotManaged
	}
	return servicePending
}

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
// safely without killing other processes in the old cgroup. It starts the new
// unit without enabling it first, waits for application readiness (live MainPID
// matching readyPath), only then enables the new unit and disables the old one.
// On failure, it revokes new-unit autostart, trips breakerPath, and restores
// the legacy unit.
func systemdMigrateScript(oldUnit, newUnit, oldDropInDir, breakerPath, readyPath string) string {
	tempDropIn := filepath.Join(oldDropInDir, systemdMigrateDropInName)
	clearBreaker := ""
	tripBreaker := ""
	if breakerPath != "" {
		clearBreaker = fmt.Sprintf("rm -f %s; ", shellSingleQuote(breakerPath))
		tripBreaker = fmt.Sprintf("mkdir -p %s; printf 'failed\\n' > %s; ",
			shellSingleQuote(filepath.Dir(breakerPath)),
			shellSingleQuote(breakerPath),
		)
	}
	return fmt.Sprintf(
		"systemctl --user stop %s || true; "+
			"rm -f %s %s; "+
			"rmdir %s 2>/dev/null || true; "+
			"systemctl --user daemon-reload; "+
			"ready=0; "+
			"if systemctl --user start %s; then "+
			"i=0; "+
			"while [ \"$i\" -lt \"${DUOMU_MIGRATE_READY_CHECKS:-40}\" ]; do "+
			"state=$(systemctl --user show %s -p ActiveState --value 2>/dev/null || true); "+
			"pid=$(systemctl --user show %s -p MainPID --value 2>/dev/null || true); "+
			"if [ \"$state\" = \"failed\" ]; then break; fi; "+
			"if [ \"$state\" = \"active\" ] && [ -n \"$pid\" ] && [ \"$pid\" != \"0\" ] && [ -f %s ] && [ \"$(cat %s 2>/dev/null)\" = \"$pid\" ]; then "+
			"ready=1; break; "+
			"fi; "+
			"i=$((i + 1)); "+
			"sleep \"${DUOMU_MIGRATE_READY_INTERVAL:-0.5}\"; "+
			"done; "+
			"fi; "+
			"if [ \"$ready\" = \"1\" ] && systemctl --user enable %s; then "+
			"%s"+
			"systemctl --user disable %s || true; "+
			"else "+
			"systemctl --user disable --now %s 2>/dev/null || systemctl --user stop %s 2>/dev/null || true; "+
			"rm -f %s; "+
			"%s"+
			"systemctl --user enable --now %s 2>/dev/null || systemctl --user start %s || true; "+
			"exit 1; "+
			"fi",
		shellSingleQuote(oldUnit),
		shellSingleQuote(tempDropIn),
		shellSingleQuote(readyPath),
		shellSingleQuote(oldDropInDir),
		shellSingleQuote(newUnit),
		shellSingleQuote(newUnit),
		shellSingleQuote(newUnit),
		shellSingleQuote(readyPath),
		shellSingleQuote(readyPath),
		shellSingleQuote(newUnit),
		clearBreaker,
		shellSingleQuote(oldUnit),
		shellSingleQuote(newUnit),
		shellSingleQuote(newUnit),
		shellSingleQuote(readyPath),
		tripBreaker,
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
// that verifies com.duomu.<role> is actually running and ready (live launchd
// PID matching readyPath) before disabling com.collie.<role>. On failure, it
// boots out the new service, moves newPlist aside so reboot does not launch it,
// trips breakerPath, and restores com.collie.<role>.
func launchdMigrateHelperPlist(uid, role, oldPlist, newPlist, helperPlist, breakerPath, readyPath string) string {
	helperLabel := "com.duomu.migrate." + role
	oldDomain := fmt.Sprintf("gui/%s/com.collie.%s", uid, role)
	newDomain := fmt.Sprintf("gui/%s/com.duomu.%s", uid, role)
	helperDomain := fmt.Sprintf("gui/%s/%s", uid, helperLabel)
	guiDomain := fmt.Sprintf("gui/%s", uid)

	clearBreaker := ""
	tripBreaker := ""
	if breakerPath != "" {
		clearBreaker = fmt.Sprintf("rm -f %s; ", shellSingleQuote(breakerPath))
		tripBreaker = fmt.Sprintf("mkdir -p %s; printf 'failed\\n' > %s; ",
			shellSingleQuote(filepath.Dir(breakerPath)),
			shellSingleQuote(breakerPath),
		)
	}

	script := fmt.Sprintf(
		"sleep \"${DUOMU_MIGRATE_START_DELAY:-2}\"; "+
			"ready=0; "+
			"check_ready() { "+
			"out=$(launchctl print %s 2>/dev/null) || return 1; "+
			"pid=$(printf '%%s\\n' \"$out\" | awk '/^[[:space:]]*pid = [0-9]+[[:space:]]*$/ { print $3; exit }'); "+
			"[ -n \"$pid\" ] && [ -f %s ] && [ \"$(cat %s 2>/dev/null)\" = \"$pid\" ]; "+
			"}; "+
			"if check_ready; then "+
			"launchctl bootout %s 2>/dev/null || true; "+
			"mv -f %s %s 2>/dev/null || true; "+
			"%s"+
			"else "+
			"launchctl bootout %s 2>/dev/null || true; "+
			"launchctl bootout %s 2>/dev/null || true; "+
			"rm -f %s; "+
			"if launchctl bootstrap %s %s; then "+
			"i=0; "+
			"while [ \"$i\" -lt \"${DUOMU_MIGRATE_READY_CHECKS:-40}\" ]; do "+
			"if check_ready; then ready=1; break; fi; "+
			"i=$((i + 1)); "+
			"sleep \"${DUOMU_MIGRATE_READY_INTERVAL:-0.5}\"; "+
			"done; "+
			"fi; "+
			"if [ \"$ready\" = \"1\" ]; then "+
			"mv -f %s %s 2>/dev/null || true; "+
			"%s"+
			"else "+
			"launchctl bootout %s 2>/dev/null || true; "+
			"mv -f %s %s 2>/dev/null || rm -f %s 2>/dev/null || true; "+
			"rm -f %s; "+
			"%s"+
			"launchctl bootstrap %s %s 2>/dev/null || true; "+
			"fi; "+
			"fi; "+
			"rm -f %s; "+
			"launchctl bootout %s 2>/dev/null || true",
		shellSingleQuote(newDomain),
		shellSingleQuote(readyPath),
		shellSingleQuote(readyPath),
		shellSingleQuote(oldDomain),
		shellSingleQuote(oldPlist),
		shellSingleQuote(oldPlist+".migrated"),
		clearBreaker,
		shellSingleQuote(newDomain),
		shellSingleQuote(oldDomain),
		shellSingleQuote(readyPath),
		shellSingleQuote(guiDomain),
		shellSingleQuote(newPlist),
		shellSingleQuote(oldPlist),
		shellSingleQuote(oldPlist+".migrated"),
		clearBreaker,
		shellSingleQuote(newDomain),
		shellSingleQuote(newPlist),
		shellSingleQuote(newPlist+".failed"),
		shellSingleQuote(newPlist),
		shellSingleQuote(readyPath),
		tripBreaker,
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
