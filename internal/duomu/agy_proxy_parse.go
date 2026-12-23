package duomu

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	shellProxyCacheTTL    = 5 * time.Minute
	shellProxyNegativeTTL = 30 * time.Second
	maxStaticShellBytes   = 512 << 10
	maxStaticSourceDepth  = 3
)

type shellProxyCacheEntry struct {
	at      time.Time
	vars    map[string]string
	aliases []LauncherAlias
}

var shellProxyCache = struct {
	sync.Mutex
	byHome map[string]shellProxyCacheEntry
}{}

func resetShellProxyCache() {
	shellProxyCache.Lock()
	shellProxyCache.byHome = nil
	shellProxyCache.Unlock()
}

func shellStartupFilesForHome(home string) []string {
	if home == "" {
		return nil
	}
	primaryName, _, _ := aliasShell(home, loginShell())
	zshFiles := []string{".zshenv", ".zprofile", ".zshrc", ".zlogin"}
	bashFiles := []string{".bash_profile", ".bash_login", ".profile", ".bashrc"}
	ordered := append(bashFiles, zshFiles...)
	if primaryName == "zsh" {
		ordered = append(zshFiles, bashFiles...)
	}
	var out []string
	for _, rel := range ordered {
		if p := filepath.Join(home, rel); isFile(p) {
			out = append(out, p)
		}
	}
	return out
}

func loadStaticShellConfig(home string) (map[string]string, []LauncherAlias) {
	if home == "" {
		return nil, nil
	}
	now := time.Now()
	shellProxyCache.Lock()
	if ent, ok := shellProxyCache.byHome[home]; ok {
		ttl := shellProxyNegativeTTL
		if len(ent.vars) > 0 || len(ent.aliases) > 0 {
			ttl = shellProxyCacheTTL
		}
		if now.Sub(ent.at) < ttl {
			vars, aliases := maps.Clone(ent.vars), slices.Clone(ent.aliases)
			shellProxyCache.Unlock()
			return vars, aliases
		}
	}
	shellProxyCache.Unlock()

	files := shellStartupFilesForHome(home)
	if len(files) == 0 {
		return nil, nil
	}
	st := &staticShellParser{home: home, locals: map[string]string{}, visited: map[string]bool{}}
	for _, f := range files {
		st.parseFile(f, 0)
	}
	vars := st.exported
	if !hasProxyEndpointMap(vars) {
		for _, body := range st.useProxyBodies {
			if fnVars := parseProxyFuncWords(body, st.locals); len(fnVars) > 0 {
				vars = mergeProxyMaps(vars, fnVars)
			}
		}
	}

	shellProxyCache.Lock()
	if shellProxyCache.byHome == nil {
		shellProxyCache.byHome = map[string]shellProxyCacheEntry{}
	}
	shellProxyCache.byHome[home] = shellProxyCacheEntry{at: time.Now(), vars: maps.Clone(vars), aliases: slices.Clone(st.aliases)}
	shellProxyCache.Unlock()
	return vars, st.aliases
}

// readShellProxyEnv statically parses standard proxy variables from the user's
// login profiles, rc files, and use_proxy() body without executing shell code.
func readShellProxyEnv(_ context.Context, home string) map[string]string {
	vars, _ := loadStaticShellConfig(home)
	return vars
}

func readStaticAgyAliases(home string) []LauncherAlias {
	_, aliases := loadStaticShellConfig(home)
	return aliases
}

type staticShellParser struct {
	home           string
	locals         map[string]string
	exported       map[string]string
	useProxyBodies [][]shWord
	aliases        []LauncherAlias
	visited        map[string]bool
}

func (p *staticShellParser) parseFile(path string, depth int) {
	if depth > maxStaticSourceDepth {
		return
	}
	clean := filepath.Clean(path)
	if p.visited[clean] {
		return
	}
	fi, err := os.Stat(clean)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxStaticShellBytes {
		return
	}
	p.visited[clean] = true
	if raw, err := os.ReadFile(clean); err == nil {
		p.parseSource(string(raw), depth)
	}
}

func (p *staticShellParser) parseSource(src string, depth int) {
	words, err := shellSplit(stripShellHeredocs(src))
	if err != nil {
		return
	}
	var fnDepth int
	var inUseProxy, skipStmt bool
	var pendingFn string
	var fnBuf, stmt []shWord

	flushStmt := func() {
		defer func() { stmt, skipStmt = stmt[:0], false }()
		for len(stmt) > 0 && !stmt[0].quotedLead && (stmt[0].text == "then" || stmt[0].text == "do" || stmt[0].text == "else") {
			stmt = stmt[1:]
		}
		if len(stmt) == 0 {
			return
		}
		if fnDepth == 0 && pendingFn != "" {
			if !stmt[0].quotedLead && stmt[0].text == "{" {
				fnDepth, inUseProxy, pendingFn, fnBuf, stmt = 1, pendingFn == "use_proxy", "", fnBuf[:0], stmt[1:]
			} else {
				pendingFn = ""
			}
		}
		if fnDepth == 0 {
			if name, rest, opened, ok := matchFuncHeader(stmt); ok {
				if opened {
					fnDepth, inUseProxy, fnBuf, stmt = 1, name == "use_proxy", fnBuf[:0], rest
				} else {
					pendingFn = name
					return
				}
			}
		}
		if fnDepth > 0 {
			for _, w := range stmt {
				if !w.quotedLead && w.text == "{" {
					fnDepth++
				} else if !w.quotedLead && w.text == "}" {
					fnDepth--
					if fnDepth == 0 {
						if inUseProxy && len(fnBuf) > 0 {
							p.useProxyBodies = append(p.useProxyBodies, slices.Clone(fnBuf))
						}
						inUseProxy, fnBuf = false, fnBuf[:0]
						return
					}
				} else if inUseProxy {
					fnBuf = append(fnBuf, w)
				}
			}
			if inUseProxy && fnDepth > 0 {
				fnBuf = append(fnBuf, shWord{text: ";", op: true})
			}
			return
		}
		if !skipStmt {
			p.evalTopStmt(stmt, depth)
		}
	}

	for _, w := range words {
		if w.op {
			if w.text == "|" || w.text == "&" {
				skipStmt = true
			}
			flushStmt()
			continue
		}
		if w.unquotedRedir && fnDepth == 0 {
			skipStmt = true
		}
		stmt = append(stmt, w)
	}
	flushStmt()
}

func matchFuncHeader(stmt []shWord) (name string, rest []shWord, opened bool, ok bool) {
	if len(stmt) == 0 || stmt[0].quotedLead {
		return "", nil, false, false
	}
	idx := 0
	switch {
	case stmt[0].text == "function":
		if len(stmt) < 2 || stmt[1].quotedLead {
			return "", nil, false, false
		}
		raw := stmt[1].text
		opened = strings.HasSuffix(raw, "{")
		raw = strings.TrimSuffix(strings.TrimSuffix(raw, "{"), "()")
		if !isShellIdent(raw) {
			return "", nil, false, false
		}
		name, idx = raw, 2
	case strings.Contains(stmt[0].text, "()"):
		i := strings.Index(stmt[0].text, "()")
		cand, tail := stmt[0].text[:i], stmt[0].text[i+2:]
		if !isShellIdent(cand) || (tail != "" && tail != "{") {
			return "", nil, false, false
		}
		name, opened, idx = cand, tail == "{", 1
	case len(stmt) >= 2 && !stmt[1].quotedLead && (stmt[1].text == "()" || stmt[1].text == "(){") && isShellIdent(stmt[0].text):
		name, opened, idx = stmt[0].text, stmt[1].text == "(){", 2
	default:
		return "", nil, false, false
	}
	if !opened && idx < len(stmt) && !stmt[idx].quotedLead && stmt[idx].text == "()" {
		idx++
	}
	if !opened && idx < len(stmt) && !stmt[idx].quotedLead && stmt[idx].text == "{" {
		opened, idx = true, idx+1
	}
	return name, stmt[idx:], opened, true
}

func (p *staticShellParser) evalTopStmt(stmt []shWord, depth int) {
	if len(stmt) == 0 || stmt[0].unquotedRedir {
		return
	}
	switch stmt[0].text {
	case "source", ".":
		if len(stmt) >= 2 && !stmt[1].unquotedRedir {
			if target, ok := p.resolveStaticPath(stmt[1]); ok {
				p.parseFile(target, depth+1)
			}
		}
		return
	case "unset":
		for _, w := range stmt[1:] {
			if isShellIdent(w.text) {
				delete(p.locals, w.text)
				delete(p.exported, w.text)
			}
		}
		return
	case "alias":
		for _, w := range stmt[1:] {
			if strings.HasPrefix(w.text, "-") {
				continue
			}
			if k, v, ok := strings.Cut(w.text, "="); ok && k != "" {
				if al, ok := parseLauncher(k, v); ok && al.Kind == "agy" {
					p.aliases = append(p.aliases, al)
				}
			}
		}
		return
	}
	evalProxyAssignStmt(stmt, p.locals, func(k, v string) {
		if agyProxyEnvKey(k) && strings.TrimSpace(v) != "" && validAgyProxyEnvValue(k, v) {
			if p.exported == nil {
				p.exported = map[string]string{}
			}
			p.exported[k] = v
		}
	})
}

func (p *staticShellParser) resolveStaticPath(w shWord) (string, bool) {
	raw := w.text
	if raw == "" || strings.Contains(raw, "$(") || strings.Contains(raw, "`") {
		return "", false
	}
	if w.expandShell {
		locals := maps.Clone(p.locals)
		locals["HOME"] = p.home
		var ok bool
		if raw, ok = evalSimpleProxyExpr(raw, true, locals); !ok || raw == "" {
			return "", false
		}
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if w.quotedLead || p.home == "" {
			return "", false
		}
		raw = expandTilde(raw, p.home)
	}
	if !filepath.IsAbs(raw) {
		if p.home == "" {
			return "", false
		}
		raw = filepath.Join(p.home, raw)
	}
	return filepath.Clean(raw), true
}

func evalProxyAssignStmt(stmt []shWord, locals map[string]string, recordExport func(k, v string)) {
	if len(stmt) == 0 || stmt[0].unquotedRedir {
		return
	}
	mode, idx := "", 0
	switch stmt[0].text {
	case "export":
		mode, idx = "export", 1
	case "local", "typeset", "declare":
		mode, idx = "local", 1
		for idx < len(stmt) && strings.HasPrefix(stmt[idx].text, "-") {
			if strings.Contains(stmt[idx].text, "x") && (stmt[0].text == "declare" || stmt[0].text == "typeset") {
				mode = "export"
			}
			idx++
		}
	default:
		if strings.Contains(stmt[0].text, "=") && !stmt[0].quotedBeforeEq {
			mode = "assign"
		} else {
			return
		}
	}
	for _, w := range stmt[idx:] {
		if w.unquotedRedir {
			return
		}
		if mode == "export" && strings.HasPrefix(w.text, "-") {
			if w.text == "-n" {
				return
			}
			continue
		}
		k, rawVal, hasEq := strings.Cut(w.text, "=")
		if !hasEq {
			if mode == "export" && isShellIdent(w.text) {
				if v, ok := locals[w.text]; ok {
					recordExport(w.text, v)
				}
			}
			continue
		}
		if w.quotedBeforeEq || !isShellIdent(k) {
			continue
		}
		val, ok := evalSimpleProxyExpr(rawVal, w.expandShell, locals)
		if !ok {
			continue
		}
		locals[k] = val
		if mode == "export" {
			recordExport(k, val)
		}
	}
}

func parseProxyFuncWords(words []shWord, baseLocals map[string]string) map[string]string {
	locals := maps.Clone(baseLocals)
	if locals == nil {
		locals = map[string]string{}
	}
	var exported map[string]string
	recordExport := func(k, v string) {
		if agyProxyEnvKey(k) && strings.TrimSpace(v) != "" && validAgyProxyEnvValue(k, v) {
			if exported == nil {
				exported = map[string]string{}
			}
			exported[k] = v
		}
	}
	var stmt []shWord
	skipStmt := false
	flush := func() {
		if !skipStmt && len(stmt) > 0 {
			evalProxyAssignStmt(stmt, locals, recordExport)
		}
		stmt, skipStmt = stmt[:0], false
	}
	for _, w := range words {
		if w.op {
			if w.text == "|" || w.text == "&" {
				skipStmt = true
			}
			flush()
			continue
		}
		if w.unquotedRedir {
			skipStmt = true
		}
		stmt = append(stmt, w)
	}
	flush()
	return exported
}

func isShellIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if (i == 0 && !(r == '_' || unicode.IsLetter(r))) || !(r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// evalSimpleProxyExpr resolves $VAR, ${VAR}, and ${VAR:-default} against local
// variables only; command substitutions and unresolved variables fail closed.
func evalSimpleProxyExpr(raw string, expandShell bool, locals map[string]string) (string, bool) {
	if !expandShell {
		return raw, true
	}
	if strings.Contains(raw, "$(") || strings.Contains(raw, "`") {
		return "", false
	}
	var out strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '$' {
			out.WriteByte(raw[i])
			continue
		}
		if i+1 >= len(raw) {
			return "", false
		}
		if raw[i+1] == '{' {
			end := strings.IndexByte(raw[i+2:], '}')
			if end < 0 {
				return "", false
			}
			expr := raw[i+2 : i+2+end]
			i += 2 + end
			if name, def, hasDef := strings.Cut(expr, ":-"); hasDef {
				if v := locals[name]; v != "" {
					out.WriteString(v)
				} else if !strings.ContainsAny(def, "$`") {
					out.WriteString(def)
				} else {
					return "", false
				}
				continue
			}
			v, ok := locals[expr]
			if !isShellIdent(expr) || !ok {
				return "", false
			}
			out.WriteString(v)
			continue
		}
		j := i + 1
		for j < len(raw) && (raw[j] == '_' || (raw[j] >= 'a' && raw[j] <= 'z') || (raw[j] >= 'A' && raw[j] <= 'Z') || (j > i+1 && raw[j] >= '0' && raw[j] <= '9')) {
			j++
		}
		name := raw[i+1 : j]
		v, ok := locals[name]
		if !isShellIdent(name) || !ok {
			return "", false
		}
		out.WriteString(v)
		i = j - 1
	}
	return out.String(), true
}
