package duomu

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Mention expansion turns the raw "@token" mentions kept in the web composer
// draft into model-readable context blocks appended to the sent text. The
// stored Entry text and the Trigger prompt share the expanded text; the web
// bubble keeps showing the original draft and strips the block for display.
//
// mentionRef is one candidate the composer resolved while picking a mention.
// The token is the literal "@"-suffix as it appears in the draft.
type mentionRef struct {
	Token string `json:"token"`
	Kind  string `json:"kind"` // "file" | "session" (other values behave like session)

	Machine string `json:"machine,omitempty"`
	Root    string `json:"root,omitempty"` // file: absolute directory on Machine
	Path    string `json:"path,omitempty"` // file: slash-relative path under Root

	Name     string `json:"name,omitempty"`
	PaneID   string `json:"pane_id,omitempty"`
	Session  string `json:"session,omitempty"`
	External string `json:"external,omitempty"`

	// Metadata-only fallback for herdr/external candidates without a live Worker.
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
}

const (
	mentionBlockOpen  = "[引用上下文]"
	mentionBlockClose = "[/引用上下文]"

	mentionMaxRefs      = 8
	mentionSummaryRunes = 160
)

// mentionStatusZH maps the persisted worker status words to the Chinese labels
// used in the reference block. Unknown non-empty words pass through unchanged.
var mentionStatusZH = map[string]string{
	"starting": "启动中",
	"working":  "进行中",
	"running":  "运行中",
	"blocked":  "待确认",
	"waiting":  "等待中",
	"idle":     "空闲",
	"done":     "已完成",
	"ended":    "已结束",
	"failed":   "失败",
	"gone":     "已离开",
	"unknown":  "未知",
	"stopped":  "已停止",
	"paused":   "已暂停",
}

func mentionStatusLabel(status string) string {
	status = strings.TrimSpace(status)
	if status == "" {
		return "未知"
	}
	if zh, ok := mentionStatusZH[status]; ok {
		return zh
	}
	return oneLine(status)
}

// mentionMachineLabel renders a machine id for the block. An empty id is the
// hub itself; non-empty ids go through the fleet label resolver. The nil-herdr
// fallback keeps pure in-process tests and degenerate servers working.
func (sp *Super) mentionMachineLabel(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "hub"
	}
	if sp != nil && sp.s != nil && sp.s.herdr != nil {
		if label := strings.TrimSpace(sp.machineLabel(id)); label != "" {
			return oneLine(label)
		}
	}
	return oneLine(id)
}

// expandMentionRefsLocked appends one stable reference block for the mentions
// that actually occur in text with correct boundaries and resolve to
// metadata. It only reads st.Workers and performs no filesystem IO. The result
// is idempotent: applying it to an already expanded text returns that text
// unchanged. Callers must hold sp.mu.
func (sp *Super) expandMentionRefsLocked(text string, refs []mentionRef) string {
	if text == "" {
		return text
	}
	byToken := make(map[string]mentionRef, len(refs))
	for _, ref := range refs {
		// The wire token may arrive with or without the leading '@'.
		tok := strings.TrimPrefix(strings.TrimSpace(ref.Token), "@")
		if tok != "" {
			byToken[tok] = ref
		}
	}
	already := existingMentionTokens(text)
	lines := make([]string, 0, mentionMaxRefs)
	for _, token := range scanMentionTokens(text) {
		if len(lines) >= mentionMaxRefs || already[token] {
			continue
		}
		ref, hasRef := byToken[token]
		var line string
		switch {
		case hasRef && strings.EqualFold(strings.TrimSpace(ref.Kind), "file"):
			line = sp.fileMentionLine(token, ref)
		case hasRef:
			line = sp.sessionMentionLine(token, ref)
		default:
			// Payload-free legacy messages may still refer to a live worker by name.
			// An explicit payload never turns an unresolved token into another identity.
			if len(refs) == 0 {
				if w := sp.st.Workers[token]; w != nil {
					line = sp.workerMentionLine(token, w)
				}
			}
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		b.WriteString("\n\n")
	} else {
		b.WriteString("\n")
	}
	b.WriteString(mentionBlockOpen)
	for _, line := range lines {
		b.WriteByte('\n')
		b.WriteString(line)
	}
	b.WriteByte('\n')
	b.WriteString(mentionBlockClose)
	return b.String()
}

// fileMentionLine validates the path purely as text and renders one file row.
// It returns "" for any illegal form so unsafe or meaningless refs are simply
// omitted instead of ever emitting an escaped path.
func (sp *Super) fileMentionLine(token string, ref mentionRef) string {
	root := strings.TrimSpace(ref.Root)
	rel := strings.TrimSpace(ref.Path)
	if root == "" || rel == "" || !path.IsAbs(root) {
		return ""
	}
	if hasMentionControl(root) || hasMentionControl(rel) || hasMentionControl(token) {
		return ""
	}
	cleanRel, err := cleanFsRelative(rel)
	if err != nil || cleanRel == "" {
		return ""
	}
	full := path.Join(path.Clean(root), cleanRel)
	return "文件 @" + token + " = " + sp.mentionMachineLabel(ref.Machine) + ":" + full
}

// sessionMentionLine resolves the candidate to an authoritative Worker when
// possible; otherwise it renders the metadata the composer supplied.
func (sp *Super) sessionMentionLine(token string, ref mentionRef) string {
	if strings.TrimSpace(ref.External) == "" {
		if w := sp.resolveMentionWorker(token, ref); w != nil {
			return sp.workerMentionLine(token, w)
		}
	}
	name := oneLine(firstNonEmpty(ref.Name, token))
	machine := sp.mentionMachineLabel(ref.Machine)
	status := mentionStatusLabel(ref.Status)
	summary := mentionClipSummary(ref.Summary)
	return mentionSessionLine(token, name, machine, status, summary, "看全文请打开对应会话")
}

func (sp *Super) workerMentionLine(token string, w *Worker) string {
	name := oneLine(w.Name)
	if name == "" {
		name = token
	}
	machine := sp.mentionMachineLabel(w.Machine)
	status := mentionStatusLabel(workerDisplayStatus(w))
	summary := mentionClipSummary(w.LastReport)
	return mentionSessionLine(token, name, machine, status, summary, "看全文用 collie show "+w.Name)
}

func mentionSessionLine(token, name, machine, status, summary, show string) string {
	return "会话 @" + token + " = " + strings.Join([]string{
		name,
		machine,
		status,
		"最近汇报：" + summary,
		show,
	}, " | ")
}

// resolveMentionWorker finds the authoritative worker for a session candidate:
// explicit name first, then the typed token, then pane id and session id.
func (sp *Super) resolveMentionWorker(token string, ref mentionRef) *Worker {
	workers := sp.st.Workers
	if len(workers) == 0 {
		return nil
	}
	if name := strings.TrimSpace(ref.Name); name != "" {
		if w := workers[name]; w != nil {
			return w
		}
	}
	if w := workers[token]; w != nil {
		return w
	}
	if pane := strings.TrimSpace(ref.PaneID); pane != "" {
		local, machine := split(pane)
		machine = firstNonEmpty(machine, ref.Machine)
		for _, w := range workers {
			if w.PaneID == pane {
				return w
			}
		}
		for _, w := range workers {
			wLocal, wMachine := split(w.PaneID)
			if local != "" && wLocal == local && (machine == "" || wMachine == machine) {
				return w
			}
		}
	}
	if session := strings.TrimSpace(ref.Session); session != "" {
		for _, w := range workers {
			if w.Session == session {
				return w
			}
		}
	}
	return nil
}

// mentionClipSummary collapses all whitespace runs (including newlines) to
// single spaces and truncates by runes to roughly mentionSummaryRunes, keeping
// the whole rendered summary within that many runes.
func mentionClipSummary(s string) string {
	compact := oneLine(s)
	runes := []rune(compact)
	if len(runes) <= mentionSummaryRunes {
		return compact
	}
	if mentionSummaryRunes <= 1 {
		return "…"
	}
	return string(runes[:mentionSummaryRunes-1]) + "…"
}

func hasMentionControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// Mention tokens end at whitespace or sentence punctuation. Brackets and
// corner quotes are token characters while paired; an unmatched closing
// bracket ends the token, so both "@foo「bar」" and "「@worker」" work.
var mentionBrackets = map[rune]rune{
	'(': ')', '[': ']', '<': '>',
	'（': '）', '【': '】', '「': '」', '『': '』',
	'《': '》', '〈': '〉', '“': '”', '‘': '’',
}

func isMentionSentencePunct(r rune) bool {
	switch r {
	case '，', '。', '、', '；', '：', '？', '！', ',', ';', '!', '?':
		return true
	}
	return false
}

var mentionClosingBrackets = func() map[rune]bool {
	closing := make(map[rune]bool, len(mentionBrackets))
	for _, r := range mentionBrackets {
		closing[r] = true
	}
	return closing
}()

func isMentionClosingBracket(r rune) bool {
	return mentionClosingBrackets[r]
}

// mentionStartRune reports whether a rune immediately before '@' can begin a
// mention. Letters and digits are excluded so email addresses stay plain text.
func mentionStartRune(r rune) bool {
	if unicode.IsSpace(r) || isMentionSentencePunct(r) || isMentionClosingBracket(r) {
		return true
	}
	if _, ok := mentionBrackets[r]; ok {
		return true
	}
	switch r {
	case '…', '—', '－', '·', '～', '￥':
		return true
	}
	return false
}

// mentionStartBoundary reports whether an '@' at byte offset at begins a
// mention: text start, or the previous rune is a valid start rune. Email
// addresses like foo@bar.com fail here because '@' is preceded by a letter.
func mentionStartBoundary(text string, at int) bool {
	if at <= 0 {
		return at == 0
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:at])
	return prev != utf8.RuneError && mentionStartRune(prev)
}

// scanMentionTokens returns distinct valid @tokens in first-occurrence order.
// Its bracket stack is the server-side form of the composer tokenizer rule.
func scanMentionTokens(text string) []string {
	tokens := make([]string, 0)
	seen := make(map[string]bool)
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '@' && mentionStartBoundary(text, i) {
			j := i + size
			start := j
			brackets := make([]rune, 0, 2)
			for j < len(text) {
				rr, sz := utf8.DecodeRuneInString(text[j:])
				if rr == utf8.RuneError && sz == 1 {
					j++
					continue
				}
				if unicode.IsSpace(rr) || unicode.IsControl(rr) || isMentionSentencePunct(rr) {
					break
				}
				if closing, ok := mentionBrackets[rr]; ok {
					brackets = append(brackets, closing)
				} else if isMentionClosingBracket(rr) {
					if len(brackets) == 0 || brackets[len(brackets)-1] != rr {
						break
					}
					brackets = brackets[:len(brackets)-1]
				}
				j += sz
			}
			token := text[start:j]
			if token != "" && !hasMentionControl(token) && !seen[token] {
				seen[token] = true
				tokens = append(tokens, token)
			}
			i = j
			continue
		}
		i += size
	}
	return tokens
}

// existingMentionTokens collects the tokens already rendered inside an
// [引用上下文] block, so re-expanding text never duplicates a block.
func existingMentionTokens(text string) map[string]bool {
	out := make(map[string]bool)
	openAt := strings.Index(text, mentionBlockOpen)
	if openAt < 0 {
		return out
	}
	section := text[openAt:]
	if rel := strings.Index(section[len(mentionBlockOpen):], mentionBlockClose); rel >= 0 {
		section = section[:len(mentionBlockOpen)+rel]
	}
	for _, line := range strings.Split(section, "\n") {
		var token string
		switch {
		case strings.HasPrefix(line, "文件 @"):
			token = strings.TrimPrefix(line, "文件 @")
		case strings.HasPrefix(line, "会话 @"):
			token = strings.TrimPrefix(line, "会话 @")
		default:
			continue
		}
		if head, _, ok := strings.Cut(token, " = "); ok {
			token = head
		}
		if token != "" {
			out[token] = true
		}
	}
	return out
}
