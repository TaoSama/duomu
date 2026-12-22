package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var routerProbeGeminiModel = regexp.MustCompile(`^gemini-[a-z0-9][a-z0-9.-]*$`)

const routerGeminiAPI = "https://generativelanguage.googleapis.com/v1beta/models/"

func isShellIdentStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

func isShellIdentPart(c byte) bool {
	return isShellIdentStart(c) || (c >= '0' && c <= '9')
}

// expandShellSimpleVars expands plain $VAR and ${VAR} references using lookup.
// Command substitutions, arithmetic, parameter operators (${a:-b}), special
// parameters ($1, $?, etc.), and unknown variables fail closed (ok = false).
func expandShellSimpleVars(s string, lookup func(string) (string, bool)) (expanded string, usedVar bool, ok bool) {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '`' {
			return "", false, false
		}
		if c != '$' {
			out.WriteByte(c)
			continue
		}
		if i+1 >= len(s) {
			return "", false, false
		}
		next := s[i+1]
		switch {
		case next == '(':
			return "", false, false
		case next == '{':
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				return "", false, false
			}
			name := s[i+2 : i+2+end]
			if !routerProbeEnvName.MatchString(name) {
				return "", false, false
			}
			val, exists := lookup(name)
			if !exists {
				return "", false, false
			}
			out.WriteString(val)
			usedVar = true
			i = i + 2 + end
		case isShellIdentStart(next):
			end := i + 2
			for end < len(s) && isShellIdentPart(s[end]) {
				end++
			}
			name := s[i+1 : end]
			val, exists := lookup(name)
			if !exists {
				return "", false, false
			}
			out.WriteString(val)
			usedVar = true
			i = end - 1
		default:
			return "", false, false
		}
	}
	return out.String(), usedVar, true
}

type agyResolvedShell struct {
	shellEnv          map[string]string
	shellUnset        map[string]bool
	shellUnresolvable map[string]bool
	childEnv          map[string]string
	childUnset        map[string]bool
	childUnresolvable map[string]bool
	envClear          bool
	shellHome         string
	childHome         string
	shellCwd          string
	childCwd          string
	cwdKnown          bool
	cwdExplicit       bool
	uncertain         bool
	includeOS         bool
	serverHome        string
}

func (rs *agyResolvedShell) lookupShell(name string) (string, bool) {
	if rs.shellUnresolvable[name] {
		return "", false
	}
	if v, ok := rs.shellEnv[name]; ok {
		return v, true
	}
	if rs.shellUnset[name] {
		return "", true
	}
	if name == "HOME" && rs.serverHome != "" {
		return rs.serverHome, true
	}
	if rs.includeOS {
		if v, ok := os.LookupEnv(name); ok {
			return v, true
		}
	}
	return "", false
}

func (rs *agyResolvedShell) expandWord(w shWord, allowTilde bool) (val string, expandedFromVar bool, ok bool) {
	if w.literalShell && shellOnly(w.text) {
		return "", false, false
	}
	raw := w.text
	tildeExpanded := false
	if allowTilde && !w.quotedLead && (raw == "~" || strings.HasPrefix(raw, "~/")) {
		if rs.shellUnresolvable["HOME"] || rs.shellHome == "" {
			return "", false, false
		}
		raw = expandTilde(raw, rs.shellHome)
		tildeExpanded = true
	} else if allowTilde && !w.quotedLead && strings.HasPrefix(raw, "~") {
		return "", false, false
	}
	if !w.literalShell && shellOnly(raw) {
		exp, usedVar, ok := expandShellSimpleVars(raw, rs.lookupShell)
		if !ok {
			return "", false, false
		}
		return exp, usedVar && !tildeExpanded, true
	}
	return raw, false, true
}

func (rs *agyResolvedShell) expandAssign(w shWord) (k, v string, ok bool) {
	var rawVal string
	var hasEq bool
	k, rawVal, hasEq = strings.Cut(w.text, "=")
	if !hasEq || !routerProbeEnvName.MatchString(k) {
		return "", "", false
	}
	valWord := shWord{
		text:         rawVal,
		quotedLead:   w.valQuotedLead,
		literalShell: w.literalShell,
	}
	expanded, _, ok := rs.expandWord(valWord, true)
	if !ok {
		return k, "", false
	}
	return k, expanded, true
}

func (rs *agyResolvedShell) childValue(key string) (value string, fromAlias bool) {
	if v, ok := rs.childEnv[key]; ok {
		return v, true
	}
	if rs.childUnset[key] || rs.envClear {
		return "", false
	}
	if key == "HOME" && rs.childHome != "" {
		return rs.childHome, false
	}
	if rs.includeOS {
		return os.Getenv(key), false
	}
	return "", false
}

func (rs *agyResolvedShell) hasChildUnresolvable(keys ...string) bool {
	for _, k := range keys {
		if rs.childUnresolvable[k] {
			return true
		}
	}
	return false
}

func evalAgyAliasShell(a *LauncherAlias, serverHome, initialCwd string, includeOS bool) agyResolvedShell {
	rs := agyResolvedShell{
		shellEnv:          map[string]string{},
		shellUnset:        map[string]bool{},
		shellUnresolvable: map[string]bool{},
		childEnv:          map[string]string{},
		childUnset:        map[string]bool{},
		childUnresolvable: map[string]bool{},
		shellHome:         serverHome,
		childHome:         serverHome,
		shellCwd:          initialCwd,
		childCwd:          initialCwd,
		cwdKnown:          initialCwd != "",
		includeOS:         includeOS,
		serverHome:        serverHome,
	}
	if a == nil {
		return rs
	}
	if a.rawShell == nil {
		// Synthetic LauncherAlias constructed without parseLauncher.
		for k, v := range a.rawEnv {
			w := shWord{text: k + "=" + v}
			if _, exp, ok := rs.expandAssign(w); ok {
				rs.childEnv[k] = exp
				if k == "HOME" {
					rs.childHome = exp
				}
			} else {
				rs.childUnresolvable[k] = true
			}
		}
		return rs
	}
	if a.rawShell.uncertain {
		rs.uncertain = true
	}
	for _, step := range a.rawShell.steps {
		switch step.kind {
		case aliasStepUnknown:
			rs.uncertain = true
		case aliasStepExport:
			type expItem struct {
				isAssign bool
				key      string
				val      string
				ok       bool
			}
			var items []expItem
			parsingOpts := true
			for _, w := range step.args {
				if parsingOpts {
					if w.text == "--" {
						parsingOpts = false
						continue
					}
					if w.text == "-p" {
						continue
					}
					if strings.HasPrefix(w.text, "-") {
						rs.uncertain = true
						continue
					}
					parsingOpts = false
				}
				if assignRe.MatchString(w.text) {
					k, v, ok := rs.expandAssign(w)
					items = append(items, expItem{isAssign: true, key: k, val: v, ok: ok})
				} else if routerProbeEnvName.MatchString(w.text) {
					items = append(items, expItem{isAssign: false, key: w.text, ok: true})
				} else {
					rs.uncertain = true
				}
			}
			for _, it := range items {
				if it.isAssign {
					if it.ok {
						rs.shellEnv[it.key] = it.val
						rs.childEnv[it.key] = it.val
						delete(rs.shellUnset, it.key)
						delete(rs.childUnset, it.key)
						delete(rs.shellUnresolvable, it.key)
						delete(rs.childUnresolvable, it.key)
						if it.key == "HOME" {
							rs.shellHome = it.val
							rs.childHome = it.val
						}
					} else {
						rs.shellUnresolvable[it.key] = true
						rs.childUnresolvable[it.key] = true
						delete(rs.shellEnv, it.key)
						delete(rs.childEnv, it.key)
					}
				} else {
					if rs.shellUnresolvable[it.key] {
						rs.childUnresolvable[it.key] = true
					} else if v, ok := rs.shellEnv[it.key]; ok {
						rs.childEnv[it.key] = v
						delete(rs.childUnset, it.key)
						delete(rs.childUnresolvable, it.key)
						if it.key == "HOME" {
							rs.childHome = v
						}
					}
				}
			}
		case aliasStepAssign:
			for _, w := range step.args {
				k, v, ok := rs.expandAssign(w)
				if ok {
					rs.shellEnv[k] = v
					delete(rs.shellUnset, k)
					delete(rs.shellUnresolvable, k)
					if k == "HOME" {
						rs.shellHome = v
					}
					_, alreadyChild := rs.childEnv[k]
					_, inOS := os.LookupEnv(k)
					if alreadyChild || k == "HOME" || (rs.includeOS && inOS && !rs.childUnset[k]) {
						rs.childEnv[k] = v
						delete(rs.childUnset, k)
						delete(rs.childUnresolvable, k)
						if k == "HOME" {
							rs.childHome = v
						}
					}
				} else {
					rs.shellUnresolvable[k] = true
					delete(rs.shellEnv, k)
					_, alreadyChild := rs.childEnv[k]
					_, inOS := os.LookupEnv(k)
					if alreadyChild || k == "HOME" || (rs.includeOS && inOS && !rs.childUnset[k]) {
						rs.childUnresolvable[k] = true
						delete(rs.childEnv, k)
					}
				}
			}
		case aliasStepUnset:
			parsingOpts := true
			for _, w := range step.args {
				if parsingOpts {
					if w.text == "--" {
						parsingOpts = false
						continue
					}
					if w.text == "-v" {
						continue
					}
					if strings.HasPrefix(w.text, "-") {
						rs.uncertain = true
						continue
					}
					parsingOpts = false
				}
				if !routerProbeEnvName.MatchString(w.text) {
					rs.uncertain = true
					continue
				}
				delete(rs.shellEnv, w.text)
				delete(rs.childEnv, w.text)
				delete(rs.shellUnresolvable, w.text)
				delete(rs.childUnresolvable, w.text)
				rs.shellUnset[w.text] = true
				rs.childUnset[w.text] = true
				if w.text == "HOME" {
					rs.shellHome = ""
					rs.childHome = ""
				}
			}
		case aliasStepCD:
			var targets []shWord
			parsingOpts := true
			for _, w := range step.args {
				if parsingOpts {
					if w.text == "--" {
						parsingOpts = false
						continue
					}
					if w.text == "-L" || w.text == "-P" {
						continue
					}
					if strings.HasPrefix(w.text, "-") && w.text != "-" {
						rs.uncertain = true
						continue
					}
					parsingOpts = false
				}
				targets = append(targets, w)
			}
			switch len(targets) {
			case 0:
				if rs.shellUnresolvable["HOME"] || rs.shellHome == "" {
					rs.cwdKnown = false
					rs.uncertain = true
				} else {
					rs.shellCwd = filepath.Clean(rs.shellHome)
					rs.childCwd = rs.shellCwd
					rs.cwdKnown = true
					rs.cwdExplicit = true
				}
			case 1:
				tw := targets[0]
				if tw.text == "-" {
					rs.cwdKnown = false
					rs.uncertain = true
					break
				}
				dir, fromVar, ok := rs.expandWord(tw, true)
				if !ok || strings.TrimSpace(dir) == "" || (strings.HasPrefix(dir, "~") && (tw.quotedLead || fromVar)) {
					rs.cwdKnown = false
					rs.uncertain = true
					break
				}
				if filepath.IsAbs(dir) {
					rs.shellCwd = filepath.Clean(dir)
					rs.childCwd = rs.shellCwd
					rs.cwdKnown = true
					rs.cwdExplicit = true
				} else if rs.cwdKnown {
					rs.shellCwd = filepath.Join(rs.shellCwd, dir)
					rs.childCwd = rs.shellCwd
					rs.cwdExplicit = true
				} else {
					rs.cwdKnown = false
				}
			default:
				rs.cwdKnown = false
				rs.uncertain = true
			}
		}
	}

	// Command-prefix assignments and `env` options expand against the pre-launch
	// shell context and modify only the child process environment/cwd.
	for _, op := range a.rawShell.prefixOps {
		switch op.kind {
		case aliasPrefixUncertain:
			rs.uncertain = true
		case aliasPrefixEnvClear:
			rs.envClear = true
			clear(rs.childEnv)
			clear(rs.childUnset)
			clear(rs.childUnresolvable)
			rs.childHome = ""
		case aliasPrefixEnvUnset:
			name, _, ok := rs.expandWord(op.word, false)
			if !ok || !routerProbeEnvName.MatchString(name) {
				rs.uncertain = true
				continue
			}
			delete(rs.childEnv, name)
			delete(rs.childUnresolvable, name)
			rs.childUnset[name] = true
			if name == "HOME" {
				rs.childHome = ""
			}
		case aliasPrefixEnvChdir:
			dir, fromVar, ok := rs.expandWord(op.word, !op.inline)
			if !ok || strings.TrimSpace(dir) == "" || (strings.HasPrefix(dir, "~") && (op.inline || op.word.quotedLead || fromVar)) {
				rs.cwdKnown = false
				rs.uncertain = true
				continue
			}
			if filepath.IsAbs(dir) {
				rs.childCwd = filepath.Clean(dir)
				rs.cwdKnown = true
				rs.cwdExplicit = true
			} else if rs.cwdKnown {
				rs.childCwd = filepath.Join(rs.childCwd, dir)
				rs.cwdExplicit = true
			} else {
				rs.cwdKnown = false
			}
		case aliasPrefixAssign:
			k, v, ok := rs.expandAssign(op.word)
			if ok {
				rs.childEnv[k] = v
				delete(rs.childUnset, k)
				delete(rs.childUnresolvable, k)
				if k == "HOME" {
					rs.childHome = v
				}
			} else {
				rs.childUnresolvable[k] = true
				delete(rs.childEnv, k)
			}
		}
	}
	return rs
}

func agyShellUnsupported(rs *agyResolvedShell) bool {
	if rs.uncertain || rs.hasChildUnresolvable("GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_CLOUD_PROJECT", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_BASE_URL") {
		return false
	}
	val := func(key string) string {
		v, _ := rs.childValue(key)
		return v
	}
	return strings.EqualFold(val("GOOGLE_GENAI_USE_VERTEXAI"), "true") ||
		val("GOOGLE_CLOUD_PROJECT") != "" ||
		val("GOOGLE_GEMINI_BASE_URL") != "" ||
		val("GOOGLE_GENAI_BASE_URL") != ""
}

func agyEnvUnsupported(a *LauncherAlias, includeOS bool) bool {
	rs := evalAgyAliasShell(a, "", "", includeOS)
	return agyShellUnsupported(&rs)
}

func agyModelPool(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return "gemini"
	}
	if strings.HasPrefix(m, "gemini") || strings.Contains(m, "orchestrator") ||
		strings.Contains(m, "neon") || strings.Contains(m, "carbon") ||
		strings.Contains(m, "helium") || strings.Contains(m, "hydrogen") {
		return "gemini"
	}
	if strings.HasPrefix(m, "claude") || strings.HasPrefix(m, "gpt") ||
		strings.Contains(m, "opus") || strings.Contains(m, "sonnet") ||
		strings.Contains(m, "haiku") || strings.Contains(m, "3p") ||
		strings.Contains(m, "partner") {
		return "partner"
	}
	return ""
}

type agyLaunchConfig struct {
	home        string
	settingsArg string
	model       string
	provider    string
	pool        string
	cwd         string
	cwdExplicit bool
	shell       agyResolvedShell
}

func readAgySettingsFile(path string) (model, provider string, found bool, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	var cfg struct {
		Model         string `json:"model"`
		ModelProvider string `json:"modelProvider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return "", "", true, err
	}
	return strings.TrimSpace(cfg.Model), strings.TrimSpace(cfg.ModelProvider), true, nil
}

func extractAgySettingsWord(args []string, argWords []shWord) (valWord shWord, inline, found bool) {
	wordAt := func(idx int) shWord {
		if idx < len(argWords) {
			return argWords[idx]
		}
		return shWord{text: args[idx]}
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if f, v, ok := strings.Cut(w, "="); ok && f == "--settings" {
			sw := wordAt(i)
			valWord = shWord{text: v, quotedLead: sw.valQuotedLead, literalShell: sw.literalShell}
			inline, found = true, true
			continue
		}
		if w == "--settings" && i+1 < len(args) {
			valWord = wordAt(i + 1)
			inline, found = false, true
			i++
		}
	}
	return valWord, inline, found
}

// resolveAgySettingsFromShell resolves an Antigravity --settings argument the
// same way a POSIX shell + agy process does: unquoted separate-word ~/...
// expands against the shell's HOME (before prefix HOME= assignments), $VAR
// expands against the pre-launch shell environment, relative paths resolve
// against the child's effective working directory (after any cd / env -C), and
// ambiguous forms fail closed.
func resolveAgySettingsFromShell(valWord shWord, inline bool, rs agyResolvedShell) (resolved string, isInlineJSON bool, err error) {
	val := valWord.text
	expandedFromVar := false
	if !valWord.literalShell && shellOnly(val) {
		exp, fromVar, ok := rs.expandWord(valWord, !inline)
		if !ok || strings.TrimSpace(exp) == "" {
			return "", false, errors.New("无法确认启动别名的额度试探配置")
		}
		val, expandedFromVar = exp, fromVar
	} else if valWord.literalShell && shellOnly(val) {
		if strings.HasPrefix(strings.TrimSpace(val), "{") {
			return val, true, nil
		}
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	} else if !inline && !valWord.quotedLead && (val == "~" || strings.HasPrefix(val, "~/")) {
		if rs.shellUnresolvable["HOME"] || rs.shellHome == "" {
			return "", false, errors.New("无法确认启动别名的额度试探配置")
		}
		val = expandTilde(val, rs.shellHome)
	}
	if strings.HasPrefix(strings.TrimSpace(val), "{") {
		return val, true, nil
	}
	if strings.TrimSpace(val) == "" {
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	if strings.HasPrefix(val, "~") {
		if inline || valWord.quotedLead || expandedFromVar {
			return "", false, errors.New("无法确认启动别名的额度试探配置")
		}
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	if filepath.IsAbs(val) {
		return filepath.Clean(val), false, nil
	}
	if !rs.cwdKnown || rs.childCwd == "" {
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	return filepath.Join(rs.childCwd, val), false, nil
}

func extractAgyModelWord(args []string, argWords []shWord) (valWord shWord, found bool) {
	wordAt := func(idx int) shWord {
		if idx < len(argWords) {
			return argWords[idx]
		}
		return shWord{text: args[idx]}
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if f, v, ok := strings.Cut(w, "="); ok && f == "--model" {
			sw := wordAt(i)
			valWord = shWord{text: v, quotedLead: sw.valQuotedLead, literalShell: sw.literalShell}
			found = true
			continue
		}
		if w == "--model" && i+1 < len(args) {
			valWord = wordAt(i + 1)
			found = true
			i++
		}
	}
	return valWord, found
}

func readAgySettingsOverlay(childHome, resolvedSettings string, isInlineJSON bool, variants []ModelOpt) (model, provider, settingsArg string, err error) {
	basePath := filepath.Join(agyRoot(childHome), "settings.json")
	model, provider, _, err = readAgySettingsFile(basePath)
	if err != nil {
		return "", "", "", errors.New("无法读取 Antigravity 启动设置")
	}
	if resolvedSettings != "" {
		var b []byte
		if isInlineJSON {
			b = []byte(resolvedSettings)
			settingsArg = resolvedSettings
		} else {
			b, err = os.ReadFile(resolvedSettings)
			if err != nil {
				return "", "", "", errors.New("无法读取 Antigravity 启动设置")
			}
			settingsArg = resolvedSettings
		}
		var ov struct {
			Model         string `json:"model"`
			ModelProvider string `json:"modelProvider"`
		}
		if err := json.Unmarshal(b, &ov); err != nil {
			return "", "", "", errors.New("无法读取 Antigravity 启动设置")
		}
		if m := strings.TrimSpace(ov.Model); m != "" {
			model = m
		}
		if p := strings.TrimSpace(ov.ModelProvider); p != "" {
			provider = p
		}
	}
	if model != "" {
		for _, v := range variants {
			if v.Label == model || v.ID == model {
				model = v.ID
				break
			}
		}
	}
	return model, provider, settingsArg, nil
}

func (s *Server) resolveAgyLaunchConfig(target routerTargetRef, rawArgs []string, a *LauncherAlias, rs agyResolvedShell) (agyLaunchConfig, error) {
	if rs.uncertain || rs.hasChildUnresolvable("HOME") || strings.TrimSpace(rs.childHome) == "" {
		return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
	}
	var argWords []shWord
	if a != nil && a.rawShell != nil {
		argWords = a.rawShell.argWords
	}
	var resolvedSettings string
	var isInlineJSON bool
	if valWord, inline, found := extractAgySettingsWord(rawArgs, argWords); found {
		var err error
		resolvedSettings, isInlineJSON, err = resolveAgySettingsFromShell(valWord, inline, rs)
		if err != nil {
			return agyLaunchConfig{}, err
		}
	}
	settingsModel, provider, settingsArg, err := readAgySettingsOverlay(rs.childHome, resolvedSettings, isInlineJSON, agyKnownVariants())
	if err != nil {
		return agyLaunchConfig{}, err
	}
	model := target.Model
	if model == "" {
		if mw, found := extractAgyModelWord(rawArgs, argWords); found && mw.text != "" {
			expanded, _, ok := rs.expandWord(mw, false)
			if !ok || strings.TrimSpace(expanded) == "" {
				return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
			}
			model = expanded
		}
	}
	if model == "" {
		model = settingsModel
	}
	model, _ = agySplit(model)
	pool := "gemini"
	if model != "" {
		pool = agyModelPool(model)
	}
	return agyLaunchConfig{
		home:        rs.childHome,
		settingsArg: settingsArg,
		model:       model,
		provider:    provider,
		pool:        pool,
		cwd:         rs.childCwd,
		cwdExplicit: rs.cwdExplicit,
		shell:       rs,
	}, nil
}

func (s *Server) probeRouterGemini(ctx context.Context, bin string, target routerTargetRef, rawArgs []string, a *LauncherAlias, cwd string) routerQuotaProbe {
	rs := evalAgyAliasShell(a, s.home, cwd, true)
	if rs.uncertain || rs.hasChildUnresolvable("HOME", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_CLOUD_PROJECT", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_BASE_URL", "GOOGLE_API_KEY", "GEMINI_API_KEY") {
		return routerQuotaProbe{Status: probeError, Reason: "无法确认启动别名的额度试探配置"}
	}
	// Vertex AI, Google Cloud Project, and custom Gemini gateways do not expose
	// an isolated zero-side-effect quota probe; let callers skip probing on restore.
	if agyShellUnsupported(&rs) {
		return routerQuotaProbe{Status: probeUnsupported}
	}

	cfg, err := s.resolveAgyLaunchConfig(target, rawArgs, a, rs)
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: err.Error()}
	}

	googleKey, googleFromAlias := rs.childValue("GOOGLE_API_KEY")
	geminiKey, geminiFromAlias := rs.childValue("GEMINI_API_KEY")
	apiKey := orStr(googleKey, geminiKey)
	fromAlias := (googleKey != "" && googleFromAlias) || (googleKey == "" && geminiKey != "" && geminiFromAlias)

	switch {
	case strings.EqualFold(cfg.provider, "gemini"):
		if apiKey == "" {
			return routerQuotaProbe{Status: probeError, Reason: "找不到 Antigravity 所需的 API Key"}
		}
		return probeGeminiModel(ctx, cfg.model, apiKey)
	case cfg.provider != "":
		return routerQuotaProbe{Status: probeUnsupported}
	case fromAlias && apiKey != "":
		return probeGeminiModel(ctx, cfg.model, apiKey)
	default:
		if cfg.pool == "" {
			return routerQuotaProbe{Status: probeError, Reason: "无法确认当前 Antigravity 模型所属额度池"}
		}
		return s.probeRouterAgyOAuth(ctx, bin, cfg)
	}
}

func probeGeminiModel(ctx context.Context, model, apiKey string) routerQuotaProbe {
	if !routerProbeGeminiModel.MatchString(model) {
		return routerQuotaProbe{Status: probeError, Reason: "此 Antigravity 模型无法通过 Gemini API 试探"}
	}
	client := subUsageHTTPClient(routerProbeTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return probeGeminiInference(ctx, client, model, apiKey, time.Now())
}

type agyUsageCLIBucket struct {
	ID                string   `json:"id"`
	BucketID          string   `json:"bucketId"`
	Name              string   `json:"name"`
	DisplayName       string   `json:"displayName"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	RemainingCamel    *float64 `json:"remainingFraction"`
	ResetTime         string   `json:"reset_time"`
	ResetCamel        string   `json:"resetTime"`
	Disabled          bool     `json:"disabled"`
}

type agyUsageCLIGroup struct {
	Name        string              `json:"name"`
	DisplayName string              `json:"displayName"`
	Description string              `json:"description"`
	Buckets     []agyUsageCLIBucket `json:"buckets"`
}

type agyUsageCLIEnvelope struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Command *struct {
		Name string `json:"name"`
		Data *struct {
			Groups *[]agyUsageCLIGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAgyUsageOutput(raw []byte) (*agyUsageCLIEnvelope, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var env agyUsageCLIEnvelope
	if json.Unmarshal(trimmed, &env) == nil && (env.Status != "" || env.Command != nil) {
		return &env, true
	}
	lines := strings.Split(string(trimmed), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var cand agyUsageCLIEnvelope
		if json.Unmarshal([]byte(line), &cand) == nil && (cand.Status != "" || cand.Command != nil) {
			return &cand, true
		}
	}
	return nil, false
}

func agyUsageEnvelopeToSummary(env *agyUsageCLIEnvelope) agyQuotaSummaryResp {
	var sr agyQuotaSummaryResp
	if env == nil || env.Command == nil || env.Command.Data == nil || env.Command.Data.Groups == nil {
		return sr
	}
	for _, g := range *env.Command.Data.Groups {
		sg := struct {
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
			Buckets     []struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			} `json:"buckets"`
		}{
			DisplayName: orStr(g.Name, g.DisplayName),
			Description: g.Description,
		}
		for _, b := range g.Buckets {
			rem := b.RemainingFraction
			if rem == nil {
				rem = b.RemainingCamel
			}
			if !validAgyFraction(rem) {
				rem = nil
			}
			sg.Buckets = append(sg.Buckets, struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			}{
				BucketID:          orStr(b.ID, b.BucketID),
				DisplayName:       orStr(b.Name, b.DisplayName),
				Window:            b.Window,
				RemainingFraction: rem,
				ResetTime:         orStr(b.ResetTime, b.ResetCamel),
				Disabled:          b.Disabled,
			})
		}
		sr.Groups = append(sr.Groups, sg)
	}
	return sr
}

// inspectAgyUsagePoolIncomplete checks whether the raw `agy usage --json`
// payload omitted expected structure or contains any non-disabled bucket for
// the target pool (or an unrecognized pool) whose remaining fraction or window
// type could not be parsed.
func inspectAgyUsagePoolIncomplete(env *agyUsageCLIEnvelope, pool string) bool {
	if env == nil || env.Command == nil || env.Command.Data == nil || env.Command.Data.Groups == nil {
		return true
	}
	if env.Command.Name != "" && !strings.EqualFold(env.Command.Name, "usage") {
		return true
	}
	groups := *env.Command.Data.Groups
	if len(groups) == 0 {
		return true
	}
	for _, g := range groups {
		gText := strings.ToLower(strings.TrimSpace(orStr(g.Name, g.DisplayName) + " " + g.Description))
		for _, b := range g.Buckets {
			if b.Disabled {
				continue
			}
			bid := strings.ToLower(strings.TrimSpace(orStr(b.ID, b.BucketID)))
			var scopedModel string
			switch {
			case strings.Contains(bid, "gemini") || strings.Contains(gText, "gemini"):
				scopedModel = "gemini"
			case strings.Contains(bid, "3p") || strings.Contains(bid, "partner") || strings.Contains(gText, "claude") || strings.Contains(gText, "gpt") || strings.Contains(gText, "partner"):
				scopedModel = "partner"
			}
			if scopedModel != "" && scopedModel != pool {
				continue
			}
			rem := b.RemainingFraction
			if rem == nil {
				rem = b.RemainingCamel
			}
			if !validAgyFraction(rem) {
				return true
			}
			wStr := strings.ToLower(strings.TrimSpace(b.Window))
			bText := bid + " " + strings.ToLower(strings.TrimSpace(orStr(b.Name, b.DisplayName)))
			is5h := wStr == "5h" || wStr == "five_hour" || strings.Contains(bText, "5h") || strings.Contains(bText, "five hour")
			isWeekly := wStr == "weekly" || wStr == "week" || wStr == "7d" || strings.Contains(bText, "weekly") || strings.Contains(bText, "7d")
			if !is5h && !isWeekly {
				return true
			}
		}
	}
	return false
}

func isAgyLegacyUsageError(diagnostics string) bool {
	lower := strings.ToLower(diagnostics)
	return strings.Contains(lower, `unexpected argument "usage"`) ||
		strings.Contains(lower, "unknown command") ||
		strings.Contains(lower, "unknown subcommand") ||
		strings.Contains(lower, "unrecognized command") ||
		strings.Contains(lower, "flag provided but not defined") ||
		strings.Contains(lower, "flags provided but not defined") ||
		strings.Contains(lower, "unknown flag")
}

func isAgyAuthError(diagnostics string) bool {
	lower := strings.ToLower(diagnostics)
	code, _ := extractExplicitHTTPStatus(diagnostics)
	return code == http.StatusUnauthorized || code == http.StatusForbidden ||
		strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "authentication required") ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "login required")
}

func evaluateAgyQuotaWindows(wins []subUsageWindow, pool string, now time.Time, rawIncomplete bool) routerQuotaProbe {
	want5h := pool + "_five_hour"
	wantWeekly := pool + "_weekly"
	var has5h, hasWeekly, limited bool
	var latestReset time.Time
	var latestKind string
	for _, w := range wins {
		if w.Stale {
			continue
		}
		if w.Scope != "" && (w.Scope != "model" || (pool != "" && w.ScopedModel != pool)) {
			continue
		}
		switch w.Kind {
		case want5h:
			has5h = true
		case wantWeekly:
			hasWeekly = true
		}
		if w.UsedPercent < 99 {
			continue
		}
		resetAt, hasReset := parseSubTime(w.ResetsAt)
		if hasReset && !resetAt.After(now) {
			continue
		}
		limited = true
		if hasReset && !resetAt.Before(latestReset) {
			latestReset, latestKind = resetAt, w.Kind
		} else if latestKind == "" {
			latestKind = w.Kind
		}
	}
	if limited {
		return routerQuotaProbe{
			Status:          probeLimited,
			Reason:          "该通道仍受额度限制",
			ResetAt:         latestReset,
			ResetWindowKind: latestKind,
			Source:          "subusage_window",
		}
	}
	if rawIncomplete || !has5h || !hasWeekly {
		return routerQuotaProbe{
			Status: probeError,
			Reason: "无法确认 Antigravity 额度，返回数据不完整",
		}
	}
	return routerQuotaProbe{Status: probeHealthy}
}

func dropEnvKeys(env []string, drop map[string]bool) []string {
	if len(drop) == 0 {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if drop[k] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (s *Server) probeRouterAgyOAuth(ctx context.Context, bin string, cfg agyLaunchConfig) routerQuotaProbe {
	now := time.Now()
	args := make([]string, 0, 4)
	if cfg.settingsArg != "" {
		args = append(args, "--settings", cfg.settingsArg)
	}
	args = append(args, "usage", "--json")
	cmd := exec.CommandContext(ctx, bin, args...)
	if cfg.shell.envClear {
		cmd.Env = []string{"AGY_CLI_DISABLE_AUTO_UPDATE=1"}
	} else {
		cmd.Env = setEnvKV(dropEnvKeys(asideEnv(os.Environ()), cfg.shell.childUnset), "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	}
	for _, k := range slices.Sorted(maps.Keys(cfg.shell.childEnv)) {
		if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") {
			continue
		}
		cmd.Env = setEnvKV(cmd.Env, k, cfg.shell.childEnv[k])
	}
	if cfg.home != "" && cfg.home != s.home {
		cmd.Env = setEnvKV(cmd.Env, "HOME", cfg.home)
	}
	if cfg.cwd != "" {
		if cfg.cwdExplicit {
			cmd.Dir = cfg.cwd
		} else if info, err := os.Stat(cfg.cwd); err == nil && info.IsDir() {
			cmd.Dir = cfg.cwd
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr cappedBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时"}
	}

	if env, ok := parseAgyUsageOutput([]byte(stdout.String())); ok {
		if err == nil && (env.Status == "" || strings.EqualFold(env.Status, "SUCCESS")) {
			if env.Command == nil || env.Command.Data == nil {
				return routerQuotaProbe{Status: probeError, Reason: "无法确认 Antigravity 额度，返回数据不完整"}
			}
			rawIncomplete := inspectAgyUsagePoolIncomplete(env, cfg.pool)
			wins := parseAgyQuotaSummary(agyUsageEnvelopeToSummary(env), now.UTC().Format(time.RFC3339))
			return evaluateAgyQuotaWindows(wins, cfg.pool, now, rawIncomplete)
		}
		if env.Error != "" {
			if isAgyAuthError(env.Error) {
				return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
			}
			return routerQuotaProbe{Status: probeError, Reason: "无法获取 Antigravity 额度，请检查网络或稍后重试"}
		}
	}

	diagnostics := stderr.String() + "\n" + stdout.String()
	if err != nil && isAgyLegacyUsageError(diagnostics) {
		return s.probeRouterAgySubUsage(ctx, cfg.home, cfg.pool, now)
	}
	if isAgyAuthError(diagnostics) {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	if code, _ := extractExplicitHTTPStatus(diagnostics); code == http.StatusTooManyRequests || classifyRouterQuotaError(diagnostics) != quotaNone {
		reset, _ := extractQuotaResetHint(diagnostics, now)
		return routerQuotaProbe{Status: probeLimited, Reason: "该通道仍受额度限制", ResetAt: reset}
	}
	return routerQuotaProbe{Status: probeError, Reason: "无法获取 Antigravity 额度，请检查网络或稍后重试"}
}

func (s *Server) probeRouterAgySubUsage(ctx context.Context, home, pool string, now time.Time) routerQuotaProbe {
	col := s.localSubUsageCollector()
	if home != "" && home != col.home {
		alt := newSubUsageCollector(home, col.sysmon)
		alt.agyURLs = append([]string(nil), col.agyURLs...)
		alt.client = col.client
		alt.readKeychainMetaFn = col.readKeychainMetaFn
		alt.readKeychainSecretFn = col.readKeychainSecretFn
		alt.readKeychainMetaStatusFn = col.readKeychainMetaStatusFn
		alt.readKeychainSecretStatusFn = col.readKeychainSecretStatusFn
		col = alt
	}
	res := col.probeAntigravity(ctx, now, "")
	if ctx.Err() != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时"}
	}
	if res.RateLimit {
		return routerQuotaProbe{Status: probeError, Reason: "用量接口请求频率受限，请稍后重试"}
	}
	if res.Skip {
		return routerQuotaProbe{Status: probeError, Reason: "未返回 Antigravity 额度信息，无法确认是否已恢复"}
	}
	if res.AuthFailed || res.Account == nil || res.Account.Status == "expired" {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	if res.Account.Status == "error" {
		return routerQuotaProbe{Status: probeError, Reason: orStr(res.Account.Error, "无法获取 Antigravity 额度，请检查网络或稍后重试")}
	}
	rawIncomplete := res.invalidPools[pool] || res.invalidPools["*"]
	return evaluateAgyQuotaWindows(res.Account.Windows, pool, now, rawIncomplete)
}

func probeGeminiInference(ctx context.Context, client *http.Client, model, apiKey string, now time.Time) routerQuotaProbe {
	const body = `{"contents":[{"role":"user","parts":[{"text":"` + routerProbePrompt + `"}]}],"generationConfig":{"maxOutputTokens":1},"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, routerGeminiAPI+model+":generateContent", strings.NewReader(body))
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "无法构造额度试探"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时或网络不可达"}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "无法读取额度试探结果"}
	}
	if resp.StatusCode == http.StatusOK {
		var result struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(data, &result) == nil {
			for _, item := range result.Candidates {
				for _, part := range item.Content.Parts {
					if !part.Thought && strings.TrimSpace(part.Text) != "" {
						return routerQuotaProbe{Status: probeHealthy}
					}
				}
			}
		}
		return routerQuotaProbe{Status: probeError, Reason: "模型未返回有效响应"}
	}
	detail := "HTTP " + strconv.Itoa(resp.StatusCode) + " " + string(bytes.TrimSpace(data))
	return routerQuotaProbeResult("agy", "", detail, errors.New("Gemini inference rejected"), now)
}
