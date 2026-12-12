package collie

import (
	"path"
	"strings"
)

// larkCommandClass is the safety verdict for an approval mentioning lark-cli;
// zero Other means no mention and no opinion.
type larkCommandClass int

const (
	larkCommandOther larkCommandClass = iota
	larkCommandGrantable
	larkCommandOutbound
	larkCommandBlocked
)

// larkCommandDecision is the stable result of classifyLarkApproval; Reason is a static token.
type larkCommandDecision struct {
	Class  larkCommandClass
	Family string
	Reason string
}

// Stable immutable reason tokens; never embed the classified command.
const (
	larkReasonNoApproval, larkReasonNotMentioned                       = "no_approval", "not_mentioned"
	larkReasonGrantedRead, larkReasonGrantedWrite, larkReasonOutbound  = "registered_read_action", "registered_non_outbound_write", "registered_outbound_action"
	larkReasonMissingDomain, larkReasonUnknownDomain, larkReasonRawAPI = "missing_domain", "unknown_domain", "raw_api"
	larkReasonUnknownAction, larkReasonUnknownFlag                     = "unknown_action", "unknown_flag"
	larkReasonComposite, larkReasonWrapper, larkReasonNotDirect        = "composite_command", "wrapper_command", "not_a_direct_command"
	larkReasonSubstitution, larkReasonExpansion                        = "command_substitution", "variable_expansion"
	larkReasonRedirect, larkReasonShellControl                         = "redirect_or_heredoc", "shell_control_operator"
	larkReasonUnterminatedQuote, larkReasonTruncated                   = "unterminated_quote", "truncated_command"
	larkReasonContinuation, larkReasonPossibleWrap, larkReasonMultiple = "line_continuation", "possible_line_wrap", "multiple_lark_commands"
)

const larkCLIName = "lark-cli"

type larkActionKind int

const (
	larkActionRead larkActionKind = iota
	larkActionWrite
	larkActionOutbound
)

// larkBaseActions is the minimal registered base surface. Listed writes
// mutate Base data but never send outside the tool, so they are grantable.
var larkBaseActions = map[string]larkActionKind{
	"+record-list": larkActionRead, "+record-search": larkActionRead, "+record-get": larkActionRead,
	"+table-list": larkActionRead, "+table-get": larkActionRead, "+field-list": larkActionRead,
	"+base-get": larkActionRead, "+base-block-list": larkActionRead, "+data-query": larkActionRead,
	"+record-upsert": larkActionWrite, "+record-batch-create": larkActionWrite,
	"+record-batch-update": larkActionWrite, "+table-create": larkActionWrite,
	"+table-update": larkActionWrite, "+field-create": larkActionWrite, "+field-update": larkActionWrite,
}
var larkImShortcutActions = map[string]larkActionKind{
	"+chat-list": larkActionRead, "+chat-search": larkActionRead, "+chat-members-list": larkActionRead,
	"+chat-messages-list": larkActionRead, "+messages-mget": larkActionRead, "+messages-search": larkActionRead,
	"+threads-messages-list": larkActionRead, "+flag-list": larkActionRead,
	"+feed-shortcut-list": larkActionRead, "+feed-group-list": larkActionRead,
	"+feed-group-list-item": larkActionRead, "+feed-group-query-item": larkActionRead,
	"+messages-send": larkActionOutbound, "+messages-reply": larkActionOutbound,
}

// larkImNativeActions covers the typed resource/method forms. Only the precise
// outbound methods are registered; unregistered resources remain blocked.
var larkImNativeActions = map[string]larkActionKind{
	"messages forward": larkActionOutbound, "messages merge_forward": larkActionOutbound,
	"messages urgent_app": larkActionOutbound, "messages urgent_phone": larkActionOutbound,
	"messages urgent_sms": larkActionOutbound, "reactions create": larkActionOutbound,
	"reactions delete": larkActionOutbound, "threads forward": larkActionOutbound,
}

// larkKnownFlags is the union of flags for registered actions, from real
// `lark-cli <action> --help` output. Any flag outside it blocks the approval.
var larkKnownFlags = map[string]bool{
	"as": true, "at-chatter-ids": true, "attachment": true, "audio": true, "base-token": true, "chat-id": true,
	"chat-modes": true, "chat-type": true, "concise": true, "content": true, "data": true,
	"disable-search-by-user": true, "download-resources": true, "dry-run": true, "dsl": true, "end": true,
	"end-time": true, "enrich-feed-thread": true, "exclude-muted": true, "exclude-sender-type": true,
	"feed-group-id": true, "feed-id": true, "field-id": true, "fields": true, "file": true,
	"filter-json": true, "format": true, "help": true, "idempotency-key": true, "image": true,
	"include-attachment-type": true, "is-at-me": true, "is-manager": true, "jq": true, "json": true,
	"keyword": true, "limit": true, "markdown": true, "member-ids": true, "member-id-type": true,
	"member-types": true, "message-id": true, "message-ids": true, "msg-type": true, "name": true,
	"no-detail": true, "no-reactions": true, "offset": true, "order": true, "output": true,
	"overwrite": true, "page-all": true, "page-delay": true, "page-limit": true, "page-size": true,
	"page-token": true, "params": true, "parent-id": true, "profile": true, "query": true,
	"reaction-id": true, "receive-id-type": true, "record-id": true, "reply-in-thread": true,
	"search-field": true, "search-types": true, "sender": true, "sender-type": true, "sort": true,
	"sort-json": true, "start": true, "start-time": true, "table-id": true, "text": true,
	"thread": true, "thread-id": true, "type": true, "types": true, "user-id": true,
	"user-id-type": true, "uuid": true, "verify": true, "video": true, "video-cover": true,
	"view": true, "view-id": true, "yes": true,
}

// larkBoolFlags do not consume a following value; other known flags are value-taking.
var larkBoolFlags = map[string]bool{
	"concise": true, "disable-search-by-user": true, "download-resources": true, "dry-run": true,
	"enrich-feed-thread": true, "exclude-muted": true, "help": true, "is-at-me": true,
	"is-manager": true, "json": true, "no-detail": true, "no-reactions": true,
	"overwrite": true, "page-all": true, "reply-in-thread": true, "verify": true, "yes": true,
}
var larkKnownShortFlags = map[byte]bool{'h': true, 'o': true, 'q': true, 'v': true}

// classifyLarkApproval classifies the lark-cli command in the full
// Approval.Question (never the clipped summary or option labels). No mention
// is Other; any mention not a provably complete direct registered command is Blocked.
func classifyLarkApproval(a *Approval) larkCommandDecision {
	if a == nil {
		return larkCommandDecision{Class: larkCommandOther, Reason: larkReasonNoApproval}
	}
	if !strings.Contains(a.Question, larkCLIName) {
		return larkCommandDecision{Class: larkCommandOther, Reason: larkReasonNotMentioned}
	}
	question := strings.ReplaceAll(a.Question, "\r\n", "\n")
	question = strings.ReplaceAll(question, "\r", "\n")
	lines := strings.Split(question, "\n")
	mentionLine := -1
	mentions := 0
	for i, line := range lines {
		if strings.Contains(line, larkCLIName) {
			mentions++
			mentionLine = i
		}
	}
	// Two lines carrying the executable name mean two invocations or an
	// unresolvable multi-line command; either way completeness cannot be proven.
	if mentions > 1 {
		return blockedLark(larkReasonMultiple)
	}
	rawLine := strings.TrimRight(lines[mentionLine], " \t")
	if strings.HasSuffix(rawLine, `\`) {
		return blockedLark(larkReasonContinuation)
	}
	if reason := larkSurroundingLinesReason(lines, mentionLine); reason != "" {
		return blockedLark(reason)
	}
	words, reason := lexLarkSimpleLine(stripLarkPrompt(rawLine), false)
	if reason != "" {
		return blockedLark(reason)
	}
	if len(words) == 0 {
		return blockedLark(larkReasonNotDirect)
	}
	if !isLarkExecutable(words[0]) {
		head := path.Base(words[0])
		if larkWrapperCommands[head] {
			return blockedLark(larkReasonWrapper)
		}
		for _, w := range words[1:] {
			if isLarkExecutable(w) || strings.Contains(w, larkCLIName) {
				return blockedLark(larkReasonNotDirect)
			}
		}
		return blockedLark(larkReasonNotDirect)
	}
	pos := 1
	// Only --profile is allowed before the domain.
	for pos < len(words) {
		w := words[pos]
		if w == "--profile" {
			if pos+1 >= len(words) {
				return blockedLark(larkReasonTruncated)
			}
			pos += 2
			continue
		}
		if strings.HasPrefix(w, "--profile=") {
			pos++
			continue
		}
		break
	}
	if pos >= len(words) {
		return blockedLark(larkReasonMissingDomain)
	}
	domain := words[pos]
	pos++
	if strings.HasPrefix(domain, "-") || strings.HasPrefix(domain, "+") {
		return blockedLark(larkReasonMissingDomain)
	}
	switch domain {
	case "api":
		// The raw escape hatch can send anything; "hide send in --data" does
		// not change that the command is unregistered.
		return blockedLark(larkReasonRawAPI)
	case "base", "im", "auth":
	default:
		return blockedLark(larkReasonUnknownDomain)
	}
	kind, action, reason := resolveLarkAction(domain, words, pos)
	if reason != "" {
		return blockedLark(reason)
	}
	rest := words[pos+len(action):]
	if reason := validateLarkFlags(rest); reason != "" {
		return blockedLark(reason)
	}
	if reason := larkTrailingValueFlag(rest); reason != "" {
		return blockedLark(reason)
	}
	family := "lark-cli:" + domain
	switch kind {
	case larkActionOutbound:
		return larkCommandDecision{Class: larkCommandOutbound, Family: family, Reason: larkReasonOutbound}
	case larkActionWrite:
		return larkCommandDecision{Class: larkCommandGrantable, Family: family, Reason: larkReasonGrantedWrite}
	default:
		return larkCommandDecision{Class: larkCommandGrantable, Family: family, Reason: larkReasonGrantedRead}
	}
}
func blockedLark(reason string) larkCommandDecision {
	return larkCommandDecision{Class: larkCommandBlocked, Reason: reason}
}

// resolveLarkAction returns the action token count consumed (1 for shortcuts
// and auth status, 2 for native resource/method forms) and its class.
func resolveLarkAction(domain string, words []string, pos int) (larkActionKind, []string, string) {
	if pos >= len(words) {
		return 0, nil, larkReasonUnknownAction
	}
	first := words[pos]
	switch domain {
	case "auth":
		if first != "status" {
			return 0, nil, larkReasonUnknownAction
		}
		return larkActionRead, []string{first}, ""
	case "base":
		if !strings.HasPrefix(first, "+") {
			return 0, nil, larkReasonUnknownAction
		}
		kind, ok := larkBaseActions[first]
		if !ok {
			return 0, nil, larkReasonUnknownAction
		}
		return kind, []string{first}, ""
	case "im":
		if strings.HasPrefix(first, "+") {
			kind, ok := larkImShortcutActions[first]
			if !ok {
				return 0, nil, larkReasonUnknownAction
			}
			return kind, []string{first}, ""
		}
		if pos+1 >= len(words) {
			return 0, nil, larkReasonUnknownAction
		}
		key := first + " " + words[pos+1]
		kind, ok := larkImNativeActions[key]
		if !ok {
			return 0, nil, larkReasonUnknownAction
		}
		return kind, []string{first, words[pos+1]}, ""
	default:
		return 0, nil, larkReasonUnknownDomain
	}
}

// validateLarkFlags checks every flag-looking remainder token against the
// registered flag union. A "--" separator ends flag parsing; later tokens are
// positionals or values and are not inspected as flags.
func validateLarkFlags(rest []string) string {
	flagsEnded := false
	for _, w := range rest {
		if flagsEnded {
			continue
		}
		if w == "--" {
			flagsEnded = true
			continue
		}
		if strings.HasPrefix(w, "--") {
			name := strings.TrimPrefix(w, "--")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			if name == "" || !larkKnownFlags[name] {
				return larkReasonUnknownFlag
			}
			continue
		}
		if len(w) >= 2 && w[0] == '-' && w != "-" {
			// Boolean short flags may cluster. q/o take a value, so the rest
			// of the token is attached data rather than more flag letters.
			for i := 1; i < len(w); i++ {
				if !larkKnownShortFlags[w[i]] {
					return larkReasonUnknownFlag
				}
				if w[i] == 'q' || w[i] == 'o' {
					break
				}
			}
		}
	}
	return ""
}

// larkTrailingValueFlag catches a command cut off while a value-taking flag
// is still waiting for its value.
func larkTrailingValueFlag(rest []string) string {
	if len(rest) == 0 {
		return ""
	}
	last := rest[len(rest)-1]
	if strings.HasPrefix(last, "--") {
		name := strings.TrimPrefix(last, "--")
		if strings.IndexByte(name, '=') < 0 && larkKnownFlags[name] && !larkBoolFlags[name] {
			return larkReasonTruncated
		}
	}
	if len(last) == 2 && last[0] == '-' && larkKnownShortFlags[last[1]] && last[1] != 'h' && last[1] != 'v' {
		return larkReasonTruncated
	}
	return ""
}

// larkWrapperCommands run another command, so lark-cli after them is wrapped.
var larkWrapperCommands = map[string]bool{
	"sudo": true, "su": true, "doas": true, "pkexec": true, "env": true, "xargs": true,
	"command": true, "exec": true, "eval": true, "nohup": true, "time": true, "timeout": true,
	"nice": true, "sh": true, "bash": true, "zsh": true, "dash": true, "fish": true, "busybox": true, "runuser": true,
}

// isLarkExecutable accepts exactly lark-cli or a path with that base name.
func isLarkExecutable(word string) bool {
	return path.Base(word) == larkCLIName
}

// stripLarkPrompt removes a leading terminal prompt marker ("$ " or a cursor
// glyph). It only acts on the first token, so a real "$" expansion elsewhere
// stays visible to the lexer.
func stripLarkPrompt(line string) string {
	trimmed := strings.TrimLeft(line, " \t│┃║┆┊╎") // tolerate leftover box borders
	if rest, ok := strings.CutPrefix(trimmed, "$"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
		return strings.TrimLeft(rest, " \t│┃║┆┊╎")
	}
	for _, glyph := range []string{"❯", "›", ">"} {
		if rest, ok := strings.CutPrefix(trimmed, glyph); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			return strings.TrimLeft(rest, " \t")
		}
	}
	return trimmed
}

// larkSurroundingLinesReason rejects extra shell lines but retains fixed dialog
// prose; unknown context fails closed and following flags keep their wrap reason.
func larkSurroundingLinesReason(lines []string, idx int) string {
	for i, line := range lines {
		if i == idx {
			continue
		}
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if i > idx && (strings.HasPrefix(text, "--") || len(text) >= 2 && text[0] == '-' && isLarkLetter(text[1])) {
			return larkReasonPossibleWrap
		}
		switch text {
		case "Bash command", "Run this command?", "Would you like to run the following command?", "Do you want to proceed?":
			continue
		}
		return larkReasonComposite
	}
	return ""
}

// lexLarkSimpleLine scans one physical command line with shell quote rules.
// It returns decoded words only for a single simple command; unquoted
// operators, redirects, substitution, expansion or subshell block it, while
// quoted separators stay ordinary word content.
func lexLarkSimpleLine(line string, preview bool) ([]string, string) {
	var words []string
	var cur strings.Builder
	have := false
	quote := byte(0)

	flush := func() {
		if have {
			words = append(words, cur.String())
			cur.Reset()
			have = false
		}
	}
	write := func(b byte) {
		cur.WriteByte(b)
		have = true
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				write(c)
			}
			continue
		}
		if quote == '"' {
			switch c {
			case '"':
				quote = 0
			case '\\':
				if i+1 < len(line) {
					n := line[i+1]
					if strings.IndexByte("$`\"\\\n", n) >= 0 {
						i++
						if line[i] != '\n' {
							write(line[i])
						}
					} else {
						write('\\')
						write(n)
						i++
					}
				}
			case '$':
				if i+1 < len(line) && larkExpansionStart(line[i+1]) {
					return nil, larkReasonExpansion
				}
				write(c)
			case '`':
				return nil, larkReasonSubstitution
			default:
				write(c)
			}
			continue
		}
		switch {
		case c == ' ' || c == '\t':
			flush()
		case c == '#' && !have:
			// Shell comment: the rest of the line is not command text.
			i = len(line)
		case c == ';' || c == '&' || c == '|':
			return nil, larkReasonComposite
		case c == '>' || c == '<':
			return nil, larkReasonRedirect
		case c == '(' || c == ')':
			return nil, larkReasonShellControl
		case c == '`':
			return nil, larkReasonSubstitution
		case c == '$':
			if i+1 < len(line) {
				n := line[i+1]
				if n == '(' {
					return nil, larkReasonSubstitution
				}
				if n == '\'' {
					j, err := ansiQuoted(line, i+2, &cur, preview)
					if err != nil {
						return nil, larkReasonUnterminatedQuote
					}
					have = true
					i = j
					continue
				}
				if larkExpansionStart(n) {
					return nil, larkReasonExpansion
				}
			}
			write(c)
		case c == '\\':
			have = true
			if i+1 < len(line) {
				i++
				if line[i] != '\n' {
					cur.WriteByte(line[i])
				}
			}
		case c == '\'':
			have = true
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				return nil, larkReasonUnterminatedQuote
			}
			cur.WriteString(line[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			have = true
			quote = '"'
		default:
			write(c)
		}
	}
	if quote != 0 {
		return nil, larkReasonUnterminatedQuote
	}
	flush()
	return words, ""
}
func larkExpansionStart(b byte) bool {
	return b == '{' || b == '_' || isLarkLetter(b) || (b >= '0' && b <= '9')
}
func isLarkLetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
