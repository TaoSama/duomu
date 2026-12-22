package duomu

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Reading what an alias launches: the agent, and the model, effort and
// endpoint it pins.

// Environment variables an alias may set that Collie shows as they are.
const (
	envAnthropicModel = "ANTHROPIC_MODEL"
	envClaudeEffort   = "CLAUDE_CODE_EFFORT_LEVEL"
	envAnthropicURL   = "ANTHROPIC_BASE_URL"
	envOpenAIURL      = "OPENAI_BASE_URL"
)

// codex config keys taken from -c key=value.
const (
	codexModelKey  = "model"
	codexEffortKey = "model_reasoning_effort"
)

// Commands that run the next word as the command.
var aliasWrappers = []string{"command", "exec", "noglob", "nocorrect", "builtin", "nohup"}

var (
	assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// Names whose values are credentials.
	secretNameRe = regexp.MustCompile(`(?i)(key|token|secret|passw|credential|cookie|auth|session|header)`)
	// Values that look like credentials whatever they are called.
	secretValRe = regexp.MustCompile(`^(sk-|sk_|ghp_|gho_|github_pat_|xox[abp]-|AKIA|AIza|eyJ)|^[A-Za-z0-9_+/=.-]{32,}$|(?i)bearer\s|api-key:`)
	// Names whose values are settings, never credentials, however random they look.
	plainNameRe = regexp.MustCompile(`(?i)(model|url|window|effort|dir|path|pct)`)
	// An endpoint carrying a credential in its query.
	secretQueryRe = regexp.MustCompile(`[?&](key|token|secret|auth)[^=]*=`)
)

type aliasShellStepKind uint8

const (
	aliasStepExport aliasShellStepKind = iota + 1
	aliasStepAssign
	aliasStepUnset
	aliasStepCD
	aliasStepUnknown
)

type aliasShellStep struct {
	kind aliasShellStepKind
	args []shWord
}

type aliasPrefixOpKind uint8

const (
	aliasPrefixAssign aliasPrefixOpKind = iota + 1
	aliasPrefixEnvClear
	aliasPrefixEnvUnset
	aliasPrefixEnvChdir
	aliasPrefixUncertain
)

type aliasPrefixOp struct {
	kind         aliasPrefixOpKind
	word         shWord
	inline       bool // for env --chdir=DIR (no tilde expansion)
	afterWrapper bool // assignment token appeared after a command wrapper (e.g. `command K=V cmd`)
}

type aliasShellCtx struct {
	steps           []aliasShellStep
	argWords        []shWord
	prefixOps       []aliasPrefixOp
	usedEnv         bool
	usedWrapperFlag bool
	nonSemiOp       bool
	hasTrailing     bool
	uncertain       bool
}

type shSegment struct {
	words  []shWord
	prevOp string
}

// parseLauncher reads one alias; ok is false unless it starts an agent.
func parseLauncher(name, value string) (LauncherAlias, bool) {
	words, err := shellSplit(value)
	if err != nil || !aliasNameRe.MatchString(name) {
		return LauncherAlias{}, false
	}
	env := map[string]string{}
	var envNames []string
	setEnv := func(w string) {
		k, v, _ := strings.Cut(w, "=")
		if _, seen := env[k]; !seen {
			envNames = append(envNames, k)
		}
		env[k] = v
	}
	var steps []aliasShellStep
	nonSemiOp := false
	uncertain := false
	segs, trailingOp := segmentsWithOps(words)
	for segIdx, s := range segs {
		if s.prevOp != "" && s.prevOp != ";" && s.prevOp != "\n" {
			nonSemiOp = true
			if s.prevOp != "&&" {
				uncertain = true
			}
		}
		segWords := s.words
		seg := make([]string, len(segWords))
		for idx, w := range segWords {
			seg[idx] = w.text
		}
		if seg[0] == "export" {
			steps = append(steps, aliasShellStep{kind: aliasStepExport, args: segWords[1:]})
			for _, w := range seg[1:] {
				if assignRe.MatchString(w) {
					setEnv(w)
				}
			}
			continue
		}
		if seg[0] == "unset" {
			steps = append(steps, aliasShellStep{kind: aliasStepUnset, args: segWords[1:]})
			continue
		}
		if seg[0] == "cd" {
			steps = append(steps, aliasShellStep{kind: aliasStepCD, args: segWords[1:]})
			continue
		}
		if seg[0] == ":" || seg[0] == "true" {
			steps = append(steps, aliasShellStep{kind: aliasStepUnknown, args: segWords})
			continue
		}
		i, prefixOps, cmdAssigns, usedEnv, usedWrapperFlag := commandAtWords(segWords)
		if i < 0 {
			// Standalone shell variable assignment segment (no command).
			if len(segWords) > 0 && len(cmdAssigns) == len(segWords) && !usedEnv {
				steps = append(steps, aliasShellStep{kind: aliasStepAssign, args: segWords})
				for _, w := range cmdAssigns {
					setEnv(w)
				}
			} else {
				steps = append(steps, aliasShellStep{kind: aliasStepUnknown, args: segWords})
			}
			continue
		}
		if !slices.Contains(agentKinds, path.Base(seg[i])) {
			steps = append(steps, aliasShellStep{kind: aliasStepUnknown, args: segWords})
			continue
		}
		for _, w := range cmdAssigns {
			setEnv(w)
		}
		kind := path.Base(seg[i])
		a := LauncherAlias{Name: name, Kind: kind, Env: envNames}
		args := seg[i+1:]
		a.Model, a.Effort = launchModel(kind, args)
		if kind == "claude" {
			a.Model = cmp.Or(a.Model, env[envAnthropicModel])
			a.Effort = cmp.Or(a.Effort, env[envClaudeEffort])
		}
		a.BaseURL = cmp.Or(env[envAnthropicURL], env[envOpenAIURL])
		if secretVal(a.BaseURL) {
			a.BaseURL = hiddenVal
		}
		if !modelNameRe.MatchString(a.Model) {
			a.Model = "" // "$MODEL" and the like: only the shell knows
		}
		if !modelNameRe.MatchString(a.Effort) {
			a.Effort = ""
		}
		hasTrailing := segIdx+1 < len(segs) || (trailingOp != "" && trailingOp != ";" && trailingOp != "\n")
		a.raw, a.rawEnv = args, env
		a.rawShell = &aliasShellCtx{
			steps:           steps,
			argWords:        segWords[i+1:],
			prefixOps:       prefixOps,
			usedEnv:         usedEnv,
			usedWrapperFlag: usedWrapperFlag,
			nonSemiOp:       nonSemiOp,
			hasTrailing:     hasTrailing,
			uncertain:       uncertain,
		}
		a.Args = redactArgs(args)
		a.Command = redactCommand(words)
		return a, true
	}
	return LauncherAlias{}, false
}

// commandAt: where seg's command is, past assignments and wrappers; -1 if none.
func commandAt(seg []string, setEnv func(string)) int {
	words := make([]shWord, len(seg))
	for i, s := range seg {
		words[i] = shWord{text: s}
	}
	idx, _, assigns, _, _ := commandAtWords(words)
	if setEnv != nil {
		for _, w := range assigns {
			setEnv(w)
		}
	}
	return idx
}

// commandAtWords finds where seg's command is, past assignments and wrappers,
// collecting prefix env operations without mutating caller state.
func commandAtWords(seg []shWord) (cmdIdx int, ops []aliasPrefixOp, assigns []string, usedEnv, usedWrapperFlag bool) {
	seenWrapper := false
	for i := 0; i < len(seg); {
		w := seg[i]
		switch {
		case assignRe.MatchString(w.text):
			ops = append(ops, aliasPrefixOp{kind: aliasPrefixAssign, word: w, afterWrapper: seenWrapper})
			assigns = append(assigns, w.text)
			i++
		case w.text == "env":
			usedEnv = true
			var envOps []aliasPrefixOp
			var envAssigns []string
			i, envOps, envAssigns = skipEnvOptsWords(seg, i+1)
			ops = append(ops, envOps...)
			assigns = append(assigns, envAssigns...)
		case slices.Contains(aliasWrappers, w.text):
			wrapper := w.text
			// In zsh, unquoted `nocorrect` is a precommand modifier that
			// preserves assignment position; `command`, `exec`, `noglob`,
			// `builtin`, `nohup`, and quoted `nocorrect` end assignment
			// position so a following K=V word is not a shell assignment.
			if wrapper != "nocorrect" || w.quotedBeforeEq {
				seenWrapper = true
			}
			i++
			for i < len(seg) && strings.HasPrefix(seg[i].text, "-") { // command -p, exec -c
				usedWrapperFlag = true
				if wrapper == "exec" && seg[i].text == "-c" {
					ops = append(ops, aliasPrefixOp{kind: aliasPrefixEnvClear})
				} else if wrapper == "exec" && seg[i].text == "-a" && i+1 < len(seg) {
					i++ // exec -a argv0 cmd
				}
				i++
			}
		default:
			return i, ops, assigns, usedEnv, usedWrapperFlag
		}
	}
	return -1, ops, assigns, usedEnv, usedWrapperFlag
}

// segmentsWithOps splits words at control operators while preserving word
// metadata, the strongest preceding control operator, and any trailing operator.
func segmentsWithOps(words []shWord) ([]shSegment, string) {
	var out []shSegment
	var cur []shWord
	pendingOp := ""
	for _, w := range words {
		if w.op {
			if len(cur) > 0 {
				out = append(out, shSegment{words: cur, prevOp: pendingOp})
				cur = nil
				pendingOp = w.text
			} else if pendingOp == "" || (w.text != ";" && w.text != "\n") {
				pendingOp = w.text
			}
			continue
		}
		cur = append(cur, w)
	}
	if len(cur) > 0 {
		out = append(out, shSegment{words: cur, prevOp: pendingOp})
		return out, ""
	}
	return out, pendingOp
}

// segments splits words at control operators, dropping empty commands.
func segments(words []shWord) [][]string {
	var out [][]string
	var cur []string
	for _, w := range words {
		if w.op {
			if len(cur) > 0 {
				out = append(out, cur)
			}
			cur = nil
			continue
		}
		cur = append(cur, w.text)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// skipEnvOptsWords steps over env's options and assignments from seg[i].
func skipEnvOptsWords(seg []shWord, i int) (next int, ops []aliasPrefixOp, assigns []string) {
	for i < len(seg) {
		w := seg[i]
		switch {
		case w.text == "--":
			return i + 1, ops, assigns
		case w.text == "-i" || w.text == "--ignore-environment" || w.text == "-":
			ops = append(ops, aliasPrefixOp{kind: aliasPrefixEnvClear})
			i++
		case w.text == "-u" || w.text == "--unset":
			if i+1 < len(seg) {
				ops = append(ops, aliasPrefixOp{kind: aliasPrefixEnvUnset, word: seg[i+1]})
			} else {
				ops = append(ops, aliasPrefixOp{kind: aliasPrefixUncertain})
			}
			i += 2
		case strings.HasPrefix(w.text, "--unset="):
			ops = append(ops, aliasPrefixOp{
				kind: aliasPrefixEnvUnset,
				word: shWord{text: strings.TrimPrefix(w.text, "--unset="), quotedLead: w.valQuotedLead, literalShell: w.literalShell},
			})
			i++
		case w.text == "-C" || w.text == "--chdir":
			if i+1 < len(seg) {
				ops = append(ops, aliasPrefixOp{kind: aliasPrefixEnvChdir, word: seg[i+1]})
			} else {
				ops = append(ops, aliasPrefixOp{kind: aliasPrefixUncertain})
			}
			i += 2
		case strings.HasPrefix(w.text, "--chdir="):
			ops = append(ops, aliasPrefixOp{
				kind:   aliasPrefixEnvChdir,
				word:   shWord{text: strings.TrimPrefix(w.text, "--chdir="), quotedLead: w.valQuotedLead, literalShell: w.literalShell},
				inline: true,
			})
			i++
		case strings.HasPrefix(w.text, "-"): // unknown env option (-S, -u=..., etc.)
			if w.text != "-0" && w.text != "--null" {
				ops = append(ops, aliasPrefixOp{kind: aliasPrefixUncertain})
			}
			i++
		case assignRe.MatchString(w.text):
			ops = append(ops, aliasPrefixOp{kind: aliasPrefixAssign, word: w})
			assigns = append(assigns, w.text)
			i++
		default:
			return i, ops, assigns
		}
	}
	return i, ops, assigns
}

// launchModel reads the model and effort a launcher's flags pin.
func launchModel(kind string, args []string) (model, effort string) {
	model, effort = launchFlags(kind, args)
	if kind == "agy" {
		m, e := agySplit(model) // --model gemini-3.8-flash-high
		model, effort = m, cmp.Or(effort, e)
	}
	return model, effort
}

// launchFlags: the model and effort flags as given.
func launchFlags(kind string, args []string) (model, effort string) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		flag, val, inline := strings.Cut(args[i], "=")
		next := func() string {
			if inline {
				return val
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case flag == "--model" || (kind == "codex" && flag == "-m"):
			model = next()
		case kind == "codex" && strings.HasPrefix(args[i], "-m") && len(args[i]) > 2 && !inline:
			model = args[i][2:] // -mgpt-5
		case kind != "codex" && flag == "--effort":
			effort = next()
		case kind == "codex" && (flag == "-c" || flag == "--config"):
			k, v, _ := strings.Cut(next(), "=")
			switch strings.TrimSpace(k) {
			case codexModelKey:
				model = tomlString(v)
			case codexEffortKey:
				effort = tomlString(v)
			}
		case kind == "claude" && !inline && i+1 < len(args) && aliasFlagConsumesValue(kind, flag, args[i+1]):
			i++
		}
	}
	return model, effort
}

// tomlString: the value of a -c override, quoted or bare.
func tomlString(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

func secretVal(v string) bool {
	if v == "" || strings.HasPrefix(v, "$") {
		return false // a reference to a variable, not the value
	}
	if strings.ContainsAny(v[:1], "/~.") {
		return false // a path
	}
	low := strings.ToLower(v)
	if strings.Contains(low, "://") {
		// An endpoint: secret only when it carries credentials.
		return strings.Contains(v, "@") || secretQueryRe.MatchString(low)
	}
	return secretValRe.MatchString(v)
}

// redactWord hides a NAME=value or --flag=value whose value is a secret.
func redactWord(w string) string {
	if k, v, ok := strings.Cut(w, "="); ok && (assignRe.MatchString(w) || strings.HasPrefix(k, "-")) {
		if plainNameRe.MatchString(k) && !secretNameRe.MatchString(k) && !(strings.Contains(v, "://") && secretVal(v)) {
			return w
		}
		if (secretNameRe.MatchString(k) && !strings.HasPrefix(v, "$") && v != "") || secretVal(v) {
			return k + "=" + hiddenVal
		}
		return w
	}
	if secretVal(w) {
		return hiddenVal
	}
	return w
}

// modelFlags take a model or effort, never a secret, however random it looks.
var modelFlags = []string{"--model", "-m", "--effort"}

// launchArgs: what follows the alias's command, unredacted where it was read
// (a list from another computer only has the redacted copy).
func (a *LauncherAlias) launchArgs() []string {
	if a.raw != nil {
		return a.raw
	}
	return a.Args
}

// redactArgs hides secret values, including the one after a --api-key style flag.
func redactArgs(args []string) []string {
	out := make([]string, len(args))
	for i, w := range args {
		if i > 0 && slices.Contains(modelFlags, args[i-1]) {
			out[i] = w
			continue
		}
		out[i] = redactWord(w)
		if i > 0 && strings.HasPrefix(args[i-1], "-") && !strings.Contains(args[i-1], "=") &&
			secretNameRe.MatchString(args[i-1]) && !strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "$") {
			out[i] = hiddenVal
		}
	}
	return out
}

// redactCommand rebuilds the alias's value for showing, secrets hidden.
func redactCommand(words []shWord) string {
	var plain []string
	for _, w := range words {
		plain = append(plain, w.text)
	}
	red := redactArgs(plain)
	var b strings.Builder
	for i, w := range words {
		if i > 0 && !(w.op && w.text == ";") {
			b.WriteByte(' ')
		}
		switch {
		case w.op && w.text == "\n":
			b.WriteString(";")
		case w.op, red[i] == hiddenVal, strings.HasSuffix(red[i], "="+hiddenVal):
			b.WriteString(red[i])
		case assignRe.MatchString(red[i]):
			k, v, _ := strings.Cut(red[i], "=")
			b.WriteString(k + "=" + showQuote(v))
		default:
			b.WriteString(showQuote(red[i]))
		}
	}
	return b.String()
}

// showQuote quotes a word for reading: "$VAR" keeps the double quotes that
// say it is expanded.
func showQuote(w string) string {
	if q := shellQuote(w); q == w || !strings.Contains(w, "$") || strings.ContainsAny(w, "\"`\\") {
		return q
	}
	return `"` + w + `"`
}

// ---------------------------------------------------------------- launching

// Claude's --resume/-r has an optional value.
var claudeValueFlags = []string{
	"--add-dir", "--agent", "--agents", "--allowedTools", "--allowed-tools",
	"--append-system-prompt", "--append-system-prompt-file", "--autocompact",
	"--betas", "--disallowedTools", "--disallowed-tools", "--effort",
	"--fallback-model", "--input-format", "--json-schema", "--max-budget-usd",
	"--max-turns", "--mcp-config", "--model", "--name", "-n", "--output-format",
	"--permission-mode", "--plugin-dir", "--session-id", "--setting-sources",
	"--settings", "--system-prompt", "--system-prompt-file", "--tools",
}

// valueFlags: launch flags that take a mandatory value, by herdr kind.
var valueFlags = map[string][]string{
	"claude": claudeValueFlags,
	"agy":    {"--model", "--effort", "--conversation", "--settings"},
	"codex":  {"-m", "--model", "-c", "--config", "-a", "--ask-for-approval", "-s", "--sandbox", "-p", "--profile", "-C", "--cd"},
}

// repeatFlags may be given again: their values add up or the last one wins.
var repeatFlags = []string{"-c", "--config", "--allowedTools", "--add-dir"}

func aliasFlagConsumesValue(kind, flag, next string) bool {
	if kind == "claude" && (flag == "--resume" || flag == "-r") {
		return !strings.HasPrefix(next, "-")
	}
	return slices.Contains(valueFlags[kind], flag)
}

// aliasArgs: what Collie adds after the alias's name. A flag the alias
// already has stays out (codex refuses a flag given twice), and so do any
// model (the alias runs its own) and an effort equal to the alias's.
func aliasArgs(a *LauncherAlias, args []string) []string {
	has := map[string]bool{}
	bound := a.launchArgs()
	for i := 0; i < len(bound); i++ {
		w := bound[i]
		if w == "--" {
			break
		}
		f, _, inline := strings.Cut(w, "=")
		if a.Kind == "codex" && strings.HasPrefix(f, "-m") && f != "-m" {
			has["-m"] = true // -mgpt-5 already contains its value
			continue
		}
		has[f] = true
		if !inline && i+1 < len(bound) && aliasFlagConsumesValue(a.Kind, f, bound[i+1]) {
			i++
		}
	}
	// Antigravity refuses another --effort for a model id that names its level.
	levelled := false
	if a.Kind == "agy" {
		pinned, _ := launchFlags(a.Kind, a.launchArgs())
		_, level := agySplit(pinned)
		levelled = level != ""
	}
	var out []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return append(out, args[i:]...)
		}
		f, _, inline := strings.Cut(w, "=")
		pair := []string{w}
		if !inline && i+1 < len(args) && aliasFlagConsumesValue(a.Kind, f, args[i+1]) {
			pair = append(pair, args[i+1])
			i++
		}
		model, effort := launchModel(a.Kind, pair)
		switch {
		case !strings.HasPrefix(w, "-"):
			// a subcommand or its argument (codex resume <id>)
		case model != "":
			continue // an alias runs its own model (or the agent's default), never another
		case effort != "":
			if effort == a.Effort || levelled {
				continue
			}
		case a.Kind == "agy" && (f == "--continue" || f == "-continue" || f == "-c"):
			// An explicit boolean value can override the alias's continue flag.
		case has[f] && !slices.Contains(repeatFlags, f):
			continue // the alias's own (with its value, when it takes one) wins
		}
		out = append(out, pair...)
	}
	return out
}

// aliasModel: the model an agent started through alias a runs, as far as
// Collie knows; without an alias, model.
func aliasModel(a *LauncherAlias, model string) string {
	if a != nil {
		return cmp.Or(a.Runs, a.Model)
	}
	return model
}
