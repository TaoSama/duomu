package duomu

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"unicode"
)

const codexShellEnvSetPrefix = "shell_environment_policy.set."

// codexPaneEnvArgs places per-thread Codex shell_environment_policy.set
// overrides for HERDR_PANE_ID, DUOMU_HOME/COLLIE_HOME, DUOMU_HUB_URL, and
// DUOMU_CALLER_TOKEN at Codex's top-level option position (strictly before any
// subcommand or `--`) so Codex 0.163+ threads running on a shared app-server
// daemon still receive their own pane identity, isolated home, and scoped
// server-bound caller credential instead of inheriting the daemon's environment.
//
// Leader capabilities (DUOMU_LEADER_CAPABILITY), master tokens, and standalone
// worker instance env vars stay off argv.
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

	cleaned := stripManagedCodexArgs(args, managed)
	return insertBeforeDoubleDash(cleaned, extra)
}

func insertBeforeDoubleDash(args, extra []string) []string {
	out := make([]string, 0, len(args)+len(extra))
	for i, w := range args {
		if w == "--" {
			out = append(out, extra...)
			return append(out, args[i:]...)
		}
		out = append(out, w)
	}
	return append(out, extra...)
}

func codexAllowedPaneEnv(paneID string, env map[string]string) [][2]string {
	var out [][2]string
	localPane, _ := split(strings.TrimSpace(paneID))
	if localPane != "" && !strings.ContainsFunc(localPane, unicode.IsControl) && !strings.ContainsFunc(localPane, unicode.IsSpace) {
		out = append(out, [2]string{"HERDR_PANE_ID", localPane})
	}
	// Preserve per-thread isolated home, hub URL, and scoped server-bound caller
	// token (including trailing spaces in paths) so shared Codex app-server
	// threads never lose their scoped credentials or fall back to hub master auth.
	for _, key := range []string{"DUOMU_HOME", "COLLIE_HOME", hubURLEnv, callerTokenEnv} {
		v := env[key]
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

func stripManagedCodexArgs(args []string, managed map[string]bool) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return append(out, args[i:]...)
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
	return out
}

// aliasLaunchLine formats the command typed into a pane for startThroughAlias.
// When launching Codex with injected shell_environment_policy.set overrides or
// --no-daemon through an alias whose expansion contains `--` or a conflicting
// override for a managed key, it expands the alias so they land at Codex's
// top-level option position strictly before the first `--`, with any spoofed
// override removed.
func aliasLaunchLine(herdrKind string, a *LauncherAlias, args []string) (string, error) {
	forwarded := aliasArgs(a, args)
	if herdrKind != "codex" {
		return shellLine(append([]string{a.Name}, forwarded...))
	}
	envOverrides, managed, restForwarded := splitCodexShellEnvArgs(forwarded)
	if len(envOverrides) == 0 {
		return shellLine(append([]string{a.Name}, forwarded...))
	}
	if !codexAliasNeedsRewrite(a.launchArgs(), managed) {
		ordered := make([]string, 0, 1+len(restForwarded)+len(envOverrides))
		ordered = append(ordered, a.Name)
		ordered = append(ordered, insertBeforeDoubleDash(restForwarded, envOverrides)...)
		return shellLine(ordered)
	}
	if line, ok, err := codexExpandedAliasLine(a, envOverrides, managed, restForwarded); ok || err != nil {
		return line, err
	}
	// The alias's "--" can't be rewritten: after it the flag would be a prompt.
	envOverrides = slices.DeleteFunc(envOverrides, func(w string) bool { return w == codexNoDaemonFlag })
	ordered := make([]string, 0, 1+len(restForwarded)+len(envOverrides))
	ordered = append(ordered, a.Name)
	ordered = append(ordered, insertBeforeDoubleDash(restForwarded, envOverrides)...)
	return shellLine(ordered)
}

func splitCodexShellEnvArgs(args []string) (overrides []string, managed map[string]bool, rest []string) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if w == codexNoDaemonFlag {
			overrides = append(overrides, w)
			continue
		}
		flag, val, inline := strings.Cut(w, "=")
		if flag == "-c" || flag == "--config" {
			cfgVal := val
			pair := []string{w}
			if !inline && i+1 < len(args) {
				cfgVal = args[i+1]
				pair = append(pair, args[i+1])
				i++
			}
			if key, ok := codexShellEnvSetKey(cfgVal); ok {
				ensureMap(&managed)
				managed[key] = true
				overrides = append(overrides, pair...)
				continue
			}
			rest = append(rest, pair...)
			continue
		}
		rest = append(rest, w)
	}
	return overrides, managed, rest
}

func codexAliasNeedsRewrite(aliasBound []string, managed map[string]bool) bool {
	for i := 0; i < len(aliasBound); i++ {
		w := aliasBound[i]
		if w == "--" {
			return true
		}
		flag, val, inline := strings.Cut(w, "=")
		if flag == "-c" || flag == "--config" {
			cfgVal := val
			if !inline && i+1 < len(aliasBound) {
				cfgVal = aliasBound[i+1]
				i++
			}
			if key, ok := codexShellEnvSetKey(cfgVal); ok && managed[key] {
				return true
			}
		}
	}
	return false
}

func codexExpandedAliasLine(a *LauncherAlias, envOverrides []string, managed map[string]bool, restForwarded []string) (string, bool, error) {
	if a.Command == "" {
		bound := a.launchArgs()
		if len(bound) == 0 || slices.Contains(bound, hiddenVal) {
			return "", false, nil
		}
		combined := append(stripManagedCodexArgs(bound, managed), restForwarded...)
		words := make([]string, 0, 1+len(combined)+len(envOverrides))
		words = append(words, "codex")
		words = append(words, insertBeforeDoubleDash(combined, envOverrides)...)
		line, err := shellLine(words)
		return line, true, err
	}
	if strings.Contains(a.Command, hiddenVal) {
		return "", false, nil
	}
	words, err := shellSplit(a.Command)
	if err != nil {
		return "", false, nil
	}
	for _, w := range words {
		if w.expandShell || w.unquotedRedir {
			return "", false, nil
		}
	}
	segs, trailingOp := segmentsWithOps(words)
	if len(segs) == 0 || trailingOp != "" {
		return "", false, nil
	}

	var parts []string
	rewrote := false
	for _, seg := range segs {
		if seg.prevOp != "" {
			parts = append(parts, seg.prevOp)
		}
		cmdIdx, _, _, _, _ := commandAtWords(seg.words)
		if !rewrote && cmdIdx >= 0 && path.Base(seg.words[cmdIdx].text) == "codex" {
			segParts, err := formatAliasPrefixWords(seg.words[:cmdIdx])
			if err != nil {
				return "", true, err
			}
			rawBound := make([]string, len(seg.words[cmdIdx+1:]))
			for i, w := range seg.words[cmdIdx+1:] {
				rawBound[i] = w.text
			}
			combined := append(stripManagedCodexArgs(rawBound, managed), restForwarded...)
			tail := make([]string, 0, 1+len(combined)+len(envOverrides))
			tail = append(tail, seg.words[cmdIdx].text)
			tail = append(tail, insertBeforeDoubleDash(combined, envOverrides)...)
			tailLine, err := shellLine(tail)
			if err != nil {
				return "", true, err
			}
			parts = append(parts, segParts...)
			parts = append(parts, tailLine)
			rewrote = true
			continue
		}
		segParts, err := formatAliasPrefixWords(seg.words)
		if err != nil {
			return "", true, err
		}
		parts = append(parts, segParts...)
	}
	if !rewrote {
		return "", false, nil
	}
	return strings.Join(parts, " "), true, nil
}

func formatAliasPrefixWords(words []shWord) ([]string, error) {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if strings.ContainsFunc(w.text, unicode.IsControl) {
			return nil, shellControlErr(w.text)
		}
		if !w.quotedBeforeEq && assignRe.MatchString(w.text) {
			k, v, _ := strings.Cut(w.text, "=")
			out = append(out, k+"="+shellQuote(v))
			continue
		}
		out = append(out, shellQuote(w.text))
	}
	return out, nil
}

func shellControlErr(w string) error {
	_, err := shellLine([]string{w})
	return err
}
