package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// inlinedHelpSections lists the 7 built-in help topics that older releases
// wrote under help/<topic>.md and that now live inline in ROUTER.md.
// Explicitly excludes "memory" (which was never generated as help/memory.md)
// and any user-created custom help files.
var inlinedHelpSections = map[string]string{
	"authorization": "## Authorization and recovery",
	"cli":           "## CLI",
	"ledger":        "### Human-message ledger",
	"replies":       "## Replies",
	"tasks":         "## Task follow-up",
	"topics":        "### Topics",
	"workers":       "## Worker and webhook events",
}

// legacyInlinedHelpTopic maps a router-relative path like "help/cli.md" to one
// of the 7 formerly generated inlined help topics.
func legacyInlinedHelpTopic(rel string) (string, bool) {
	if !strings.HasPrefix(rel, "help/") || !strings.HasSuffix(rel, ".md") {
		return "", false
	}
	topic := strings.TrimSuffix(strings.TrimPrefix(rel, "help/"), ".md")
	if strings.Contains(topic, "/") {
		return "", false
	}
	if _, ok := inlinedHelpSections[topic]; !ok {
		return "", false
	}
	return topic, true
}

// legacyInlinedHelpHashes stores the SHA-256 digests of every historical
// unrendered built-in template for the 7 formerly split help topics
// (0ffe66b9e..v2026.1227.7). Matching the full normalized document prevents
// deleting user-edited copies or files with appended custom notes.
var legacyInlinedHelpHashes = map[string]map[string]bool{
	"authorization": {
		"1f05ce774b95c2ff3891fe83e71f7dc26df9b5d28f9f2f75424eda95f12276b6": true,
		"41237e5163d989d482cd97e2d214e2eae819a8396057966e233a3ba4fc19a91f": true,
		"be21b7680b308c9880656a614286d95d7d36e89d24828fe3dfdc9bc8adb57d60": true,
	},
	"cli": {
		"05ce322b26198fb22a750713c26504f65197c3148b36db8be91f2e073430ca0e": true,
		"08fad5392fea50a619344ae64c130f8302ec08aab674e600c46aba1e776433d5": true,
		"bced4cb4e43287c544d994ed69a4ac0c1df32f3ca67eb3e5dda64f278f0cf113": true,
		"d8f802489d49cad3a3d56be88e2c0d5f80d39309d51c5f0f5919f38e2ffa52c0": true,
		"f10cab3048bf3b954dd5490ae29ed5804655f604c319dadbc25b4d2a97acdbcd": true,
	},
	"ledger": {
		"101db134a555374d59cb6a0f274afbb19d19b8614b9ba8a2e4454e9aca942347": true,
		"de2369918f6c9a18ba49b8563eaf2f5b21448d79687235e84d16e539b41c5d21": true,
		"fc26ea895d21e61bd87c3988980ab23b453c34b1c735cd67c63694c8e2e58983": true,
	},
	"replies": {
		"23b92492873c78386267ca38a9cdcef007018a2ed7100201fdffff21034a3ad5": true,
		"33a346693b26375e7a4a0103a09501a133e4757024f157b24f1dd5a872176d90": true,
		"49f0dd3ca9fc666734e0889faa0bd9dfc50d5f4b83fcedf547cdef6fe817c7b5": true,
		"6a8c5c0d8bd670cdd8956caecc99a0f8881529373cb8ff876d60f8f17a6b3fa4": true,
		"8a8d30ba3a570d826e3d62dc4cce156fd44a7778c97b265f3527bc43c98e32c3": true,
		"90d2f676eac7b0f0ce425f143d943d83f8e7d0a704d61d367c7c1f00e2fa3302": true,
		"eb6d3bcd7093c7ab4738a1428516f96e8ee16df598224885a41136c7b5b46ddb": true,
		"edf5b1726d1dcdb71e4ceccc6e009e8fed4fc716529c642f710bc1a579ff1a21": true,
	},
	"tasks": {
		"09dadab97e51a42455d4d4b554aadcd0b575e05c8b7393c1b6a64ce128cc61f4": true,
		"96e9f54f0fcd3cab8e3a92072c1270192edda2ed3f3634af0616bf6d40678097": true,
		"d7d010f45fe7284f227b32f2b747dbd47c330919e8f4261eb7b786f188dd167a": true,
		"e4a1583306b07feb9661a7c24ea3035e78a7f64f98b08e1a11d895d5381bdb55": true,
		"eef794732b746098d35114d2ccc317f17c1d7b977949c3e36dcf101ccb4d2e13": true,
	},
	"topics": {
		"85155df574848fdbd54ed91ffeeef7b6a143946311ab7a94016d483be3454438": true,
	},
	"workers": {
		"2957f4fcb5541a26e3c4dba3dfae4e48e54139cdb03b1393993c770a13a1be92": true,
		"31e66758aa8c7a2b82579a1d0f731d9342dfcf4fd944050966d8bb3dc471ef7e": true,
		"8480d9f9bb1ec92f977e8621cbb8245d62054ebdc78678ee2e83dc84337dc3b4": true,
		"d9b85c5a1c70125f601e6dfd93ed420342034ce8f1d01af6f07bac34622c71ae": true,
	},
}

var legacyHelpSubcommands = []string{
	"reply", "send", "spawn", "stop", "subscribe", "answer",
	"list", "show", "help", "task", "ledger", "timer", "watch", "search", "ext",
}

func extractLegacyHelpBin(topic, text string) string {
	between := func(prefix, suffix string) string {
		end := strings.Index(text, suffix)
		if end < 0 {
			return ""
		}
		start := strings.LastIndex(text[:end], prefix)
		if start < 0 {
			return ""
		}
		val := text[start+len(prefix) : end]
		if val == "" || strings.ContainsAny(val, "\r\n`") {
			return ""
		}
		return val
	}
	lineBefore := func(suffix string) string {
		end := strings.Index(text, suffix)
		if end < 0 {
			return ""
		}
		start := strings.LastIndex(text[:end], "\n")
		val := text[start+1 : end]
		if val == "" || strings.ContainsAny(val, "\r\n`") {
			return ""
		}
		return val
	}
	switch topic {
	case "cli":
		return lineBefore(" reply --re t123 <<'EOF'\n")
	case "ledger":
		return lineBefore(" ledger done l1\n")
	case "replies":
		return between("Use `", " reply` when the human needs an answer,")
	case "tasks":
		return between("Before doing or delegating work, run `", " task start SLUG`.")
	case "topics":
		if !strings.HasPrefix(text, "- `") {
			return ""
		}
		return between("- `", " reply --topic \"TITLE\"` and `")
	case "workers":
		return between("inspect `", " list` and stop finished")
	default:
		return ""
	}
}

func normalizeLegacyInlinedHelp(topic string, data []byte) string {
	text := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
	if text == "" {
		return ""
	}
	text += "\n"
	if bin := extractLegacyHelpBin(topic, text); bin != "" {
		for _, sc := range legacyHelpSubcommands {
			text = strings.ReplaceAll(text, bin+" "+sc, "{{BIN}} "+sc)
		}
	}
	switch topic {
	case "replies":
		const prefix = "Aim for ≤"
		const suffix = " characters (one Chinese character"
		if i := strings.Index(text, prefix); i >= 0 {
			rest := text[i+len(prefix):]
			if j := strings.Index(rest, suffix); j > 0 {
				digits := rest[:j]
				valid := true
				for k := 0; k < len(digits); k++ {
					if k == 0 && digits[k] == '-' && len(digits) > 1 {
						continue
					}
					if digits[k] < '0' || digits[k] > '9' {
						valid = false
						break
					}
				}
				if valid {
					text = text[:i+len(prefix)] + "{{WORDS}}" + rest[j:]
				}
			}
		}
	case "workers":
		text = strings.ReplaceAll(text, "is `bypass`.", "is `{{PERMS}}`.")
		text = strings.ReplaceAll(text, "is `ask-before-tool`.", "is `{{PERMS}}`.")
	case "cli":
		const prefix = "\n  launches in the background. Defaults: "
		if i := strings.Index(text, prefix); i >= 0 {
			rest := text[i+len(prefix):]
			if nl := strings.IndexByte(rest, '\n'); nl > 1 && rest[nl-1] == '.' && isLegacyWorkerDefaultsText(rest[:nl-1]) {
				text = text[:i+len(prefix)] + "{{WDEFAULTS}}" + rest[nl-1:]
			}
		}
	}
	return text
}

// consumeGoQuotedPrefix parses a single canonical Go double-quoted string
// literal (as produced by fmt.Sprintf("%q", v)) at the start of s.
func consumeGoQuotedPrefix(s string) (val, rest string, ok bool) {
	if len(s) < 2 || s[0] != '"' {
		return "", "", false
	}
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		switch s[i] {
		case '\\':
			escaped = true
		case '"':
			tok := s[:i+1]
			v, err := strconv.Unquote(tok)
			if err != nil || strconv.Quote(v) != tok {
				return "", "", false
			}
			return v, s[i+1:], true
		case '\n', '\r':
			return "", "", false
		}
	}
	return "", "", false
}

// isLegacyWorkerDefaultsText reports whether s strictly matches the grammar
// emitted by workerDefaultsText for {{WDEFAULTS}}, with no extra free-form text.
func isLegacyWorkerDefaultsText(s string) bool {
	consumeQuotedField := func(in, prefix string, allowEmpty bool) (string, bool) {
		after, ok := strings.CutPrefix(in, prefix)
		if !ok {
			return "", false
		}
		v, rest, ok := consumeGoQuotedPrefix(after)
		if !ok || (!allowEmpty && v == "") {
			return "", false
		}
		return rest, true
	}

	rest, ok := consumeQuotedField(s, "kind ", true)
	if !ok {
		return false
	}
	rest, ok = consumeQuotedField(rest, ", computer ", false)
	if !ok {
		return false
	}
	rest, ok = consumeQuotedField(rest, ", cwd ", false)
	if !ok {
		return false
	}
	switch {
	case strings.HasPrefix(rest, ", alias "):
		rest, ok = consumeQuotedField(rest, ", alias ", false)
		if !ok {
			return false
		}
		rest, ok = strings.CutPrefix(rest, " (supplies the model)")
		if !ok {
			return false
		}
	case strings.HasPrefix(rest, ", model chosen by the agent"):
		rest = strings.TrimPrefix(rest, ", model chosen by the agent")
	case strings.HasPrefix(rest, ", model "):
		rest, ok = consumeQuotedField(rest, ", model ", false)
		if !ok {
			return false
		}
	default:
		return false
	}
	if rest == "" {
		return true
	}
	rest, ok = consumeQuotedField(rest, ", effort ", false)
	return ok && rest == ""
}

// isLegacyInlinedHelpFile reports whether data matches an exact built-in help
// file generated by releases <= v2026.1227.7 for one of the 7 now-inlined
// topics (after normalizing only known rendered template variables). Any
// user-authored file or edited/appended copy returns false.
func isLegacyInlinedHelpFile(topic string, data []byte) bool {
	valid := legacyInlinedHelpHashes[topic]
	if len(valid) == 0 {
		return false
	}
	norm := normalizeLegacyInlinedHelp(topic, data)
	if norm == "" {
		return false
	}
	sum := sha256.Sum256([]byte(norm))
	return valid[hex.EncodeToString(sum[:])]
}

var legacyHelpSections = map[string]string{
	"authorization": "## Authorization and recovery",
	"cli":           "## CLI",
	"external":      "## External conversations",
	"ledger":        "### Human-message ledger",
	"memory":        "## Memory",
	"replies":       "## Replies",
	"topics":        "### Topics",
	"richtext":      "### Rich text",
	"tasks":         "## Task follow-up",
	"timers":        "### Proactivity in chat:main",
	"workers":       "## Worker and webhook events",
}

func validHelpTopic(topic string) bool {
	if topic == "" || topic[0] < 'a' || topic[0] > 'z' {
		return false
	}
	for _, r := range topic[1:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// splitRouterHelp keeps marked reference blocks out of the up-front manual.
// Each <!-- help:topic --> ... <!-- /help:topic --> block becomes one help file.
func splitRouterHelp(doc string) (string, map[string]string, error) {
	var main strings.Builder
	topics := map[string]string{}
	topic := ""
	var body strings.Builder
	for _, line := range strings.SplitAfter(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!-- help:") && strings.HasSuffix(trimmed, " -->") {
			if topic != "" {
				return "", nil, fmt.Errorf("nested Router help block %q", trimmed)
			}
			topic = strings.TrimSuffix(strings.TrimPrefix(trimmed, "<!-- help:"), " -->")
			if !validHelpTopic(topic) {
				return "", nil, fmt.Errorf("invalid Router help topic %q", topic)
			}
			if _, exists := topics[topic]; exists {
				return "", nil, fmt.Errorf("duplicate Router help topic %q", topic)
			}
			body.Reset()
			continue
		}
		if strings.HasPrefix(trimmed, "<!-- /help:") && strings.HasSuffix(trimmed, " -->") {
			closing := strings.TrimSuffix(strings.TrimPrefix(trimmed, "<!-- /help:"), " -->")
			if closing != topic {
				return "", nil, fmt.Errorf("unexpected Router help close %q", closing)
			}
			topics[topic] = strings.TrimSpace(body.String()) + "\n"
			topic = ""
			continue
		}
		if topic == "" {
			main.WriteString(line)
		} else {
			body.WriteString(line)
		}
	}
	if topic != "" {
		return "", nil, fmt.Errorf("unclosed Router help topic %q", topic)
	}
	return main.String(), topics, nil
}

func writeRouterHelpFiles(dir string, topics map[string]string, render func(string) string) error {
	helpDir := filepath.Join(dir, "help")
	for topic := range inlinedHelpSections {
		if _, ok := topics[topic]; ok {
			continue
		}
		p := filepath.Join(helpDir, topic+".md")
		fi, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if !isLegacyInlinedHelpFile(topic, raw) {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(topics) == 0 {
		return nil
	}
	if err := os.MkdirAll(helpDir, 0o700); err != nil {
		return err
	}
	for topic, body := range topics {
		body = strings.TrimSpace(render(body))
		if body != "" {
			body += "\n"
		}
		if err := os.WriteFile(filepath.Join(helpDir, topic+".md"), []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func markdownSection(doc, heading string) (string, bool) {
	lines := strings.SplitAfter(doc, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != heading {
			continue
		}
		level := len(heading) - len(strings.TrimLeft(heading, "#"))
		var body strings.Builder
		body.WriteString(line)
		fence := ""
		for _, next := range lines[i+1:] {
			trimmed := strings.TrimSpace(next)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				marker := trimmed[:3]
				if fence == "" {
					fence = marker
				} else if fence == marker {
					fence = ""
				}
				body.WriteString(next)
				continue
			}
			if fence == "" && strings.HasPrefix(trimmed, "#") {
				nextLevel := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
				if nextLevel <= level && len(trimmed) > nextLevel && trimmed[nextLevel] == ' ' {
					return body.String(), true
				}
			}
			body.WriteString(next)
		}
		return body.String(), true
	}
	return "", false
}

func helpTopics(dir string) ([]string, error) {
	set := map[string]bool{}
	for topic := range legacyHelpSections {
		set[topic] = true
	}
	files, err := os.ReadDir(filepath.Join(dir, "help"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, file := range files {
		if !file.IsDir() && strings.HasSuffix(file.Name(), ".md") {
			set[strings.TrimSuffix(file.Name(), ".md")] = true
		}
	}
	topics := make([]string, 0, len(set))
	for topic := range set {
		topics = append(topics, topic)
	}
	sort.Strings(topics)
	return topics, nil
}

func readRouterHelp(dir, topic string) (string, error) {
	if !validHelpTopic(topic) {
		return "", fmt.Errorf("invalid help topic %q", topic)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "help", topic+".md"))
	if err == nil {
		// Stale legacy built-in help files from <= v2026.1227.7 must not shadow
		// the live inlined section in ROUTER.md, while user-authored files (even
		// with the same filename) continue to be honored as-is.
		if heading := inlinedHelpSections[topic]; heading != "" && isLegacyInlinedHelpFile(topic, raw) {
			manual, merr := os.ReadFile(filepath.Join(dir, "ROUTER.md"))
			if merr == nil {
				if body, ok := markdownSection(string(manual), heading); ok {
					return body, nil
				}
			} else if !os.IsNotExist(merr) {
				return "", merr
			}
		}
		return string(raw), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	manual, err := os.ReadFile(filepath.Join(dir, "ROUTER.md"))
	if os.IsNotExist(err) {
		return "", errRouterDirNotFound
	}
	if err != nil {
		return "", err
	}
	if heading := legacyHelpSections[topic]; heading != "" {
		if body, ok := markdownSection(string(manual), heading); ok {
			return body, nil
		}
	}
	topics, err := helpTopics(dir)
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("unknown help topic %q; available: %s", topic, strings.Join(topics, ", "))
}
