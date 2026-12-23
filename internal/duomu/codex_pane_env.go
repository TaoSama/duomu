package duomu

import (
	"encoding/json"
	"strings"
	"unicode"
)

const codexShellEnvSetPrefix = "shell_environment_policy.set."

// codexPaneEnvArgs appends per-thread Codex shell_environment_policy.set
// overrides for HERDR_PANE_ID (and local DUOMU_HOME/COLLIE_HOME when given)
// so Codex 0.163+ threads running on a shared app-server daemon still receive
// their own pane identity in tool commands instead of inheriting the daemon's
// pane-less environment.
//
// Only an explicit non-secret allowlist is emitted on argv: bearer capabilities
// (DUOMU_LEADER_CAPABILITY) and worker instance secrets stay in process env.
func codexPaneEnvArgs(herdrKind, paneID string, args []string, env map[string]string) []string {
	if herdrKind != "codex" {
		return args
	}
	overrides := codexAllowedPaneEnv(paneID, env)
	if len(overrides) == 0 {
		return args
	}

	managed := make(map[string]bool, len(overrides))
	extra := make([]string, 0, len(overrides)*2)
	for _, kv := range overrides {
		managed[kv[0]] = true
		encoded, err := json.Marshal(kv[1])
		if err != nil {
			continue
		}
		extra = append(extra, "-c", codexShellEnvSetPrefix+kv[0]+"="+string(encoded))
	}
	if len(extra) == 0 {
		return args
	}

	out := make([]string, 0, len(args)+len(extra))
	inserted := false
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			out = append(out, extra...)
			out = append(out, args[i:]...)
			inserted = true
			break
		}
		flag, val, inline := strings.Cut(w, "=")
		if flag == "-c" || flag == "--config" {
			cfgVal := val
			consumedNext := false
			if !inline && i+1 < len(args) {
				cfgVal = args[i+1]
				consumedNext = true
			}
			if key, ok := codexShellEnvSetKey(cfgVal); ok && managed[key] {
				if consumedNext {
					i++
				}
				continue
			}
		}
		out = append(out, w)
	}
	if !inserted {
		out = append(out, extra...)
	}
	return out
}

func codexAllowedPaneEnv(paneID string, env map[string]string) [][2]string {
	var out [][2]string
	localPane, _ := split(strings.TrimSpace(paneID))
	if localPane != "" && !strings.ContainsFunc(localPane, unicode.IsControl) && !strings.ContainsFunc(localPane, unicode.IsSpace) {
		out = append(out, [2]string{"HERDR_PANE_ID", localPane})
	}
	// Preserve local custom-home overrides for dev instances; never place
	// credentials, capabilities, or worker instance tokens on argv.
	for _, key := range []string{"DUOMU_HOME", "COLLIE_HOME"} {
		v := strings.TrimSpace(env[key])
		if v != "" && !strings.ContainsFunc(v, unicode.IsControl) {
			out = append(out, [2]string{key, v})
		}
	}
	return out
}

func codexShellEnvSetKey(cfg string) (string, bool) {
	k, _, ok := strings.Cut(cfg, "=")
	if !ok {
		return "", false
	}
	k = strings.TrimSpace(k)
	if !strings.HasPrefix(k, codexShellEnvSetPrefix) {
		return "", false
	}
	return strings.TrimPrefix(k, codexShellEnvSetPrefix), true
}
