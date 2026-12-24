package duomu

import (
	"context"
	"regexp"
	"strings"
	"time"
)

type askCheck struct {
	at            time.Time
	from, status  string
	sawDialog     bool
	cleanRead     bool
	clearedSince  time.Time
	clearedCount  int
	vanishedSince time.Time
	vanishedCount int
}

const (
	blockedCheckTTL      = 500 * time.Millisecond
	dialogCheckTTL       = 3 * time.Second
	blockedTrackExpiry   = 10 * time.Second
	blockedClearHold     = 450 * time.Millisecond
	blockedClearSamples  = 2
	blockedVanishHold    = 1500 * time.Millisecond
	blockedVanishSamples = 3
)

// dialogActionHintRe matches multi-action dialog key hints (such as
// "Enter to confirm · Esc to cancel", "Esc to cancel · Tab to amend",
// or "↑/↓ Navigate · enter Confirm"), distinct from Antigravity's bare
// working footer "esc to cancel   auto · ...".
var dialogActionHintRe = regexp.MustCompile(`(?i)\b(?:enter|tab)\b.*(?:confirm|cancel|select|navigate|continue|back|skip|close|review|amend|dismiss|submit)|(?:↑|↓|←|→).*(?:confirm|cancel|select|navigate|adjust|continue|back|skip|close|review|amend|dismiss|submit)|(?:confirm|submit|amend|navigate|select).*\besc\b`)

type compactCheck struct {
	at     time.Time
	gen    uint64
	status string
}

// hasFreshCleanDialogCheck reports whether pane already had a recent detection
// read at rawStatus confirming it was neither asking, compacting, nor working.
func (h *Herdr) hasFreshCleanDialogCheck(pane, rawStatus string) bool {
	if h == nil || pane == "" {
		return false
	}
	now := h.now()
	h.mu.RLock()
	c, ok := h.asks[pane]
	h.mu.RUnlock()
	return ok && c.cleanRead && c.from == rawStatus && c.status == rawStatus && !c.sawDialog && now.Sub(c.at) < dialogCheckTTL
}

// hasFreshCleanCompactCheck reports whether pane recently had a clean
// (non-compacting, non-working-override) detection read at status under the
// current write generation.
func (h *Herdr) hasFreshCleanCompactCheck(pane, status string) bool {
	if h == nil || pane == "" {
		return false
	}
	now := h.now()
	h.mu.RLock()
	c, ok := h.compactChk[pane]
	gen := h.askGen[pane]
	h.mu.RUnlock()
	return ok && c.gen == gen && c.status == status && now.Sub(c.at) < dialogCheckTTL
}

func (h *Herdr) recordCleanCompactCheck(pane, status string, gen uint64) {
	if h == nil || pane == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	if h.askGen[pane] == gen {
		if h.compactChk == nil {
			h.compactChk = make(map[string]compactCheck)
		}
		h.compactChk[pane] = compactCheck{at: now, gen: gen, status: status}
	}
	h.mu.Unlock()
}

func (h *Herdr) clearCompactCheck(pane string) {
	if h == nil || pane == "" {
		return
	}
	h.mu.Lock()
	delete(h.compactChk, pane)
	h.mu.Unlock()
}

func (h *Herdr) askGeneration(pane string) uint64 {
	if h == nil || pane == "" {
		return 0
	}
	h.mu.RLock()
	gen := h.askGen[pane]
	h.mu.RUnlock()
	return gen
}

func (h *Herdr) storeAskCheck(pane string, gen uint64, c askCheck) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.askGen[pane] != gen {
		return false
	}
	h.asks[pane] = c
	return true
}

// idleButAsking corrects herdr's "idle" for a startup or approval dialog.
func (h *Herdr) idleButAsking(ctx context.Context, pane string) bool {
	return h.cachedDialogStatus(ctx, pane, "", "idle", false) == "blocked"
}

func (h *Herdr) cachedDialogStatus(ctx context.Context, pane, kind, raw string, asyncBlocked bool) string {
	now := h.now()
	h.mu.RLock()
	c, ok := h.asks[pane]
	gen := h.askGen[pane]
	h.mu.RUnlock()

	ttl := dialogCheckTTL
	if raw == "blocked" || (ok && c.status == "blocked") {
		ttl = blockedCheckTTL
	}
	if ok && c.from == raw && now.Sub(c.at) < ttl {
		return c.status
	}

	prevActive := ok && c.from == raw && now.Sub(c.at) < blockedTrackExpiry
	if raw == "blocked" && asyncBlocked {
		h.scheduleBlockedRefresh(pane, kind, raw)
		if prevActive {
			return c.status
		}
		return raw
	}
	return h.evalDialogStatus(ctx, pane, kind, raw, now, gen, c, prevActive)
}

func (h *Herdr) scheduleBlockedRefresh(pane, kind, raw string) {
	h.mu.Lock()
	if h.askProbing == nil {
		h.askProbing = map[string]bool{}
	}
	if h.askProbing[pane] {
		h.mu.Unlock()
		return
	}
	h.askProbing[pane] = true
	h.mu.Unlock()

	go func() {
		defer func() {
			h.mu.Lock()
			delete(h.askProbing, pane)
			h.mu.Unlock()
		}()
		now := h.now()
		h.mu.RLock()
		c, ok := h.asks[pane]
		gen := h.askGen[pane]
		h.mu.RUnlock()
		prevActive := ok && c.from == raw && now.Sub(c.at) < blockedTrackExpiry
		prevStatus := raw
		if prevActive {
			prevStatus = c.status
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		nextStatus := h.evalDialogStatus(ctx, pane, kind, raw, now, gen, c, prevActive)
		if nextStatus != prevStatus {
			h.listsChanged()
		}
	}()
}

func (h *Herdr) evalDialogStatus(ctx context.Context, pane, kind, raw string, now time.Time, gen uint64, c askCheck, prevActive bool) string {
	next := askCheck{at: now, from: raw, status: raw}
	if prevActive {
		next.sawDialog = c.sawDialog
	}
	cacheable := true
	k := externalKinds[kind]

	if raw != "blocked" {
		if res, err := h.Read(ctx, pane, "detection", "text", 0); err == nil {
			switch {
			case screenAsks(res.Text):
				next.status = "blocked"
				next.sawDialog = true
			case screenCompacting(kind, res.Text):
				cacheable = false
			case (raw == "done" || raw == "idle" || raw == "unknown") && screenWorking(kind, res.Text):
				next.status = "working"
				cacheable = false
			default:
				if prevActive && c.status == "blocked" {
					if _, left := screenLeftDialog(kind, res.Text); !left && c.clearedCount == 0 {
						next.status = "blocked"
						next.clearedCount = 1
						next.clearedSince = now
					}
				}
				if next.status == raw && !next.sawDialog {
					next.cleanRead = true
				}
			}
		} else {
			if prevActive && c.status == "blocked" {
				return c.status
			}
			return raw
		}
	} else {
		var plain string
		if k == "claude" {
			screen, err := h.Read(ctx, pane, "visible", "ansi", 0)
			if err != nil {
				if prevActive {
					return c.status
				}
				return raw
			}
			plain = plainClaudeEffort(screen.Text)
			if claudeEffortDialog(plain) {
				next.status = "unknown"
				next.sawDialog = false
				h.storeAskCheck(pane, gen, next)
				return next.status
			}
			if _, effort, refused := claudeEffortReceipt(screen.Text); effort != "" || refused != nil {
				// Herdr may still report blocked just after the picker closed.
				next.status = "idle"
				next.sawDialog = false
				h.storeAskCheck(pane, gen, next)
				return next.status
			}
		} else {
			res, err := h.Read(ctx, pane, "detection", "text", 0)
			if err != nil {
				if prevActive {
					return c.status
				}
				return raw
			}
			plain = res.Text
		}

		switch {
		case screenAsks(plain) || (k == "codex" && codexQueuedAsk(plain)):
			next.status = "blocked"
			next.sawDialog = true
		case screenHasDialogActionHint(plain):
			next.status = "blocked"
		default:
			if leftStatus, left := screenLeftDialog(kind, plain); left {
				if prevActive && c.status != "blocked" {
					next.status = leftStatus
				} else {
					if prevActive && c.clearedCount > 0 {
						next.clearedSince = c.clearedSince
						next.clearedCount = c.clearedCount + 1
					} else {
						next.clearedSince = now
						next.clearedCount = 1
					}
					if next.clearedCount >= blockedClearSamples && now.Sub(next.clearedSince) >= blockedClearHold {
						next.status = leftStatus
						next.clearedSince = time.Time{}
						next.clearedCount = 0
					}
				}
			} else if prevActive && c.status != "blocked" {
				if screenHasDialogHint(plain) {
					next.status = "blocked"
				} else {
					next.status = c.status
				}
			} else if next.sawDialog && strings.TrimSpace(plain) != "" && !screenHasDialogHint(plain) {
				if prevActive && c.vanishedCount > 0 {
					next.vanishedSince = c.vanishedSince
					next.vanishedCount = c.vanishedCount + 1
				} else {
					next.vanishedSince = now
					next.vanishedCount = 1
				}
				if next.vanishedCount >= blockedVanishSamples && now.Sub(next.vanishedSince) >= blockedVanishHold {
					next.status = "working"
					next.sawDialog = false
					next.vanishedSince = time.Time{}
					next.vanishedCount = 0
				}
			}
		}
	}
	if cacheable {
		h.storeAskCheck(pane, gen, next)
	}
	return next.status
}

func screenHasDialogHint(plain string) bool {
	lines := strings.Split(plain, "\n")
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 6; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" || frameRe.MatchString(t) {
			continue
		}
		seen++
		if hintRe.MatchString(t) {
			return true
		}
	}
	return false
}

func screenHasDialogActionHint(plain string) bool {
	lines := strings.Split(plain, "\n")
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 6; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" || frameRe.MatchString(t) {
			continue
		}
		seen++
		if dialogActionHintRe.MatchString(t) {
			return true
		}
	}
	return false
}

func agyComposerWorkingFooter(lines []string, top, box, bottom int) bool {
	ruled := top < box || bottom < len(lines)
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	for i := belowStart; i < len(lines); i++ {
		low := strings.ToLower(strings.TrimSpace(lines[i]))
		if low == "" {
			continue
		}
		if strings.HasPrefix(low, agyQueueFooter) {
			return true
		}
		if strings.Contains(low, "esc to cancel") && !dialogActionHintRe.MatchString(lines[i]) &&
			(ruled || strings.HasPrefix(low, "esc to cancel") && strings.Contains(low, "·")) {
			return true
		}
	}
	return false
}

// screenActiveTurn reports whether plain shows an active turn for kind,
// checking composer-anchored cues first and non-composer status lines only
// when no active composer box is present.
func screenActiveTurn(kind, plain string) bool {
	k := externalKinds[kind]
	if k == "" || plain == "" {
		return false
	}
	if screenCompacting(k, plain) {
		return true
	}
	lines := strings.Split(plain, "\n")
	top, box, bottom, hasComposer := composerBounds(lines, k)
	if hasComposer {
		if k != "agy" {
			return screenWorking(k, plain)
		}
		if len(screenQueuedRaw(k, plain)) > 0 {
			return true
		}
		if agyComposerWorkingFooter(lines, top, box, bottom) {
			return true
		}
		belowStart := bottom + 1
		if bottom == len(lines) {
			belowStart = box + 1
		}
		for i := belowStart; i < len(lines); i++ {
			if strings.Contains(strings.ToLower(strings.TrimSpace(lines[i])), "? for shortcuts") {
				return false
			}
		}
		for i, seen := top-1, 0; i >= 0 && seen < 8; i-- {
			line := strings.TrimSpace(lines[i])
			if line == "" {
				continue
			}
			seen++
			if seen == 1 && isAgySendingLine(line) {
				return true
			}
			if agyWorkingSpinner.MatchString(line) && activeEscCancelHint.MatchString(line) {
				return true
			}
		}
		return false
	}
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 8; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || frameRe.MatchString(line) {
			continue
		}
		seen++
		low := strings.ToLower(line)
		switch k {
		case "agy":
			if agyWorkingSpinner.MatchString(line) && activeEscCancelHint.MatchString(line) {
				return true
			}
			if isAgySendingLine(line) {
				return true
			}
		case "claude":
			if liveSpinner.MatchString(line) && activeEscInterruptHint.MatchString(line) {
				return true
			}
			if strings.Contains(low, "esc to interrupt") {
				return true
			}
		case "codex":
			if (strings.HasPrefix(line, "• ") || strings.HasPrefix(line, "◦ ")) && activeEscInterruptHint.MatchString(line) {
				return true
			}
			if strings.Contains(low, "esc to interrupt") {
				return true
			}
		}
	}
	return false
}

// screenIdlePrompt reports whether plain shows an idle CLI composer box at the
// bottom of the terminal, rejecting dialog hints and non-matching prompt glyphs.
func screenIdlePrompt(kind, plain string) bool {
	k := externalKinds[kind]
	if k == "" || plain == "" {
		return false
	}
	lines := strings.Split(plain, "\n")
	top, box, bottom, ok := composerBounds(lines, k)
	if !ok {
		return false
	}
	promptClean := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[box]), "│┃|"))
	var glyph string
	switch k {
	case "agy":
		glyph = ">"
	case "claude":
		glyph = "❯"
	case "codex":
		glyph = "›"
	default:
		return false
	}
	if !strings.HasPrefix(promptClean, glyph) {
		return false
	}
	ruled := top < box || bottom < len(lines)
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	nonEmptyBelow := 0
	hasIdleFooter := false
	for i := belowStart; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || frameRe.MatchString(t) {
			continue
		}
		nonEmptyBelow++
		if nonEmptyBelow > maxBelowMenu {
			return false
		}
		if hintRe.MatchString(t) {
			return false
		}
		low := strings.ToLower(t)
		if strings.Contains(low, "? for shortcuts") ||
			strings.Contains(low, "shift+tab to cycle") ||
			strings.Contains(low, "⏎ send") ||
			strings.Contains(low, "← for agents") ||
			strings.Contains(low, "/effort") ||
			strings.Contains(low, "context ") && strings.Contains(low, "used") {
			hasIdleFooter = true
		}
	}
	if hasIdleFooter {
		return true
	}
	emptyPrompt := strings.TrimSpace(strings.TrimPrefix(promptClean, glyph)) == ""
	switch k {
	case "agy":
		return (ruled && emptyPrompt) || agyModeHint(lines, box, lines[box])
	case "claude":
		return ruled && (emptyPrompt || bottom < len(lines))
	case "codex":
		return emptyPrompt || strings.HasPrefix(strings.ToLower(promptClean), "› ask codex")
	}
	return false
}

// screenLeftDialog reports whether a pane that herdr still marks as blocked has
// clearly returned to an active turn ("working") or idle composer ("idle").
func screenLeftDialog(kind, plain string) (string, bool) {
	k := externalKinds[kind]
	if k == "" || plain == "" {
		return "", false
	}
	if screenAsks(plain) || (k == "codex" && codexQueuedAsk(plain)) {
		return "", false
	}
	if screenHasDialogActionHint(plain) {
		return "", false
	}
	if screenActiveTurn(k, plain) {
		return "working", true
	}
	if screenIdlePrompt(k, plain) {
		return "idle", true
	}
	return "", false
}

// fixStatus distinguishes real approvals from Claude's effort picker, detects
// terminal-dismissed approvals while Herdr still reports blocked, and catches
// prompts or active turns that Herdr sees as idle, done, unknown, or starting.
func (h *Herdr) fixStatus(ctx context.Context, item map[string]any) bool {
	return h.fixStatusMode(ctx, item, false)
}

func (h *Herdr) fixListStatus(ctx context.Context, item map[string]any) bool {
	return h.fixStatusMode(ctx, item, true)
}

func (h *Herdr) fixStatusMode(ctx context.Context, item map[string]any, asyncBlocked bool) bool {
	pane, _ := item["pane_id"].(string)
	status, _ := item["agent_status"].(string)
	kind, _ := item["agent"].(string)
	checkAsks := status == "idle" || status == "done" || status == "unknown" || status == "starting"
	checkBlocked := status == "blocked" && externalKinds[kind] != ""
	if pane == "" || kind == "" || (!checkAsks && !checkBlocked) {
		return false
	}
	if corrected := h.cachedDialogStatus(ctx, pane, kind, status, asyncBlocked); corrected != status {
		item["agent_status"] = corrected
		return true
	}
	return false
}

// ScreenAsks reports whether a pane's screen shows a question with choices.
func (h *Herdr) ScreenAsks(ctx context.Context, pane string) bool {
	asking, ok := h.screenAsksChecked(ctx, pane)
	return ok && asking
}

// screenAsksChecked distinguishes "read succeeded with no dialog" from a read
// error so key-injection guards fail closed when detection cannot be read.
func (h *Herdr) screenAsksChecked(ctx context.Context, pane string) (asking, ok bool) {
	res, err := h.Read(ctx, pane, "detection", "text", 0)
	if err != nil {
		return false, false
	}
	return screenAsks(res.Text), true
}

// ReadAsk reads the screen a dialog would be on. Codex hides mid-turn questions
// under "Queued follow-up inputs" until Shift+Left opens them. The hint reads
// "⇧← to answer" or "shift+← to answer" on Linux.
func (h *Herdr) ReadAsk(ctx context.Context, pane string) (string, error) {
	return h.readAsk(ctx, pane, h.Read)
}

func (h *Herdr) readAsk(ctx context.Context, pane string, read func(context.Context, string, string, string, int) (ReadResult, error)) (string, error) {
	res, err := read(ctx, pane, "detection", "text", 0)
	if err != nil || !codexQueuedAsk(res.Text) {
		return res.Text, err
	}
	h.mu.Lock()
	recent := time.Since(h.unfolded[pane]) < unfoldEvery
	if !recent {
		h.unfolded[pane] = time.Now()
	}
	h.mu.Unlock()
	if recent {
		return res.Text, nil // pressed a moment ago: don't press again while it opens
	}
	if err := h.SendKeys(ctx, pane, "shift+left"); err != nil {
		return res.Text, err
	}
	for until := time.Now().Add(unfoldWait); time.Now().Before(until); {
		if err := sleepCtx(ctx, unfoldPoll); err != nil {
			return res.Text, err
		}
		if r, err := read(ctx, pane, "detection", "text", 0); err == nil && !codexQueuedAsk(r.Text) {
			return r.Text, nil
		}
	}
	return res.Text, nil
}

const (
	unfoldEvery = 3 * time.Second
	unfoldWait  = 2 * time.Second
	unfoldPoll  = 150 * time.Millisecond
)

// Claude repaints this warning while the approval is open. It can wrap
// between words, so accept a line break at each space but never a blank line.
var claudeApprovalCountdown = regexp.MustCompile(strings.ReplaceAll(
	`(?m)^([\t\x20]*⚠\x{FE0F}? Claude Code will automatically block this request in )(?:[0-9]+:[0-9]{2}|about [0-9]+ (?:minute|second)s?)(, to avoid holding up an unattended session[\t\x20]*)$`,
	" ", `(?:[ \t]+|[ \t]*\n[ \t]*)`,
))

var queuedQuestionRe = regexp.MustCompile(`^\?\s+\d+\s+questions?$`)

// codexQueuedAsk reports a question count followed by "⇧← to answer"
// or the Linux hint "shift+← to answer".
func codexQueuedAsk(screen string) bool {
	prev := ""
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if (t == "⇧← to answer" || t == "shift+← to answer") && queuedQuestionRe.MatchString(prev) {
			return true
		}
		prev = t
	}
	return false
}

const (
	agyTermsTitle   = "Terms of Service & Data Use"
	codexAuthTitle  = "Codex · Sign-in"
	claudeAuthTitle = "Claude · Sign-in"
	agyAuthTitle    = "Antigravity · Sign-in"
)

// Onboarding can clip its title, unbox the focused button, and wrap the
// navigation hints. Only the controls and optional model row can end the page.
const agyTermsHint = `(?i:(?:[↑↓←→](?:/[↑↓←→])?|enter|space|tab|esc)\s+(?:Navigate|Toggle|Confirm|Select|Continue|Back|Switch|Cancel))`

var agyTermsPageRe = regexp.MustCompile(
	`(?m)^[ \t]*Terms\s+of\s+Service\s+&\s+Data(?:\s+U(?:s(?:e)?)?)?[ \t]*\n(?s:.*?)` +
		`^[ \t]*(?:\[Previous\]|>\s*(?:\[Previous\]|Previous))\s+(?:\[Done\]|>\s*(?:\[Done\]|Done))\s+` +
		agyTermsHint + `(?:(?:[ \t]*·\s*|[ \t]*\n\s*)` + agyTermsHint + `)*` +
		`(?:\n[ \t]+[A-Za-z0-9][^>\n]* · (?:minimal|low|medium|high|xhigh|max))?\z`,
)

func wrappedPhrase(s string) string {
	return strings.ReplaceAll(regexp.QuoteMeta(s), " ", `(?:[ \t]+|[ \t]*\n[ \t]*)`)
}

func normalizeAuthKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "claude", "claude-code":
		return "claude"
	case "codex":
		return "codex"
	case "agy", "antigravity":
		return "antigravity"
	default:
		return ""
	}
}

// Post-choice non-menu auth screens across Codex, Claude and Antigravity.
// Each regex anchors to the end of the trimmed screen (\z), tolerates narrow-
// terminal line wraps within headings/footers (never across blank lines), and
// rejects screens with an idle composer below, preventing agent replies that
// quote login instructions from matching. Card payloads never carry URLs,
// device codes or API keys.
var (
	codexBrowserAuthRe = regexp.MustCompile(
		`(?m)(?:^[ \t]*(?:` +
			wrappedPhrase("Finish signing in via your browser") + `|` +
			wrappedPhrase("Preparing device code login") + `|` +
			wrappedPhrase("Finish signing in to your gateway in the browser.") + `|` +
			wrappedPhrase("Sign in with device code") +
			`)[ \t]*\n(?s:.*?)|` +
			`^[ \t]*(?:1\.\s*)?` + wrappedPhrase("Open this link in your browser and sign in") + `(?s:.*?)` +
			`^[ \t]*(?:2\.\s*)?` + wrappedPhrase("Enter this one-time code after you are signed in") + `(?s:.*?))` +
			`^[ \t]*(?:Press(?:[ \t]+|[ \t]*\n[ \t]*)(?:esc|Esc|Ctrl\+C)(?:[ \t]+|[ \t]*\n[ \t]*)to(?:[ \t]+|[ \t]*\n[ \t]*)(?:cancel|quit)\.?|` +
			`Press(?:[ \t]+|[ \t]*\n[ \t]*)Enter(?:[ \t]+|[ \t]*\n[ \t]*)to(?:[ \t]+|[ \t]*\n[ \t]*)retry(?:[ \t]+|[ \t]*\n[ \t]*)or(?:[ \t]+|[ \t]*\n[ \t]*)Ctrl\+C(?:[ \t]+|[ \t]*\n[ \t]*)to(?:[ \t]+|[ \t]*\n[ \t]*)quit\.)[ \t]*\z`,
	)
	codexAPIKeyAuthRe = regexp.MustCompile(
		`(?m)^[ \t]*(?:>\s*)?` + wrappedPhrase("Use your own OpenAI API key for usage-based billing") + `[ \t]*\n(?s:.*?)` +
			`^[ \t]*Press(?:[ \t]+|[ \t]*\n[ \t]*)(?:enter|Enter)(?:[ \t]+|[ \t]*\n[ \t]*)to(?:[ \t]+|[ \t]*\n[ \t]*)save[ \t]*\n[ \t]*Press(?:[ \t]+|[ \t]*\n[ \t]*)(?:esc|Esc)(?:[ \t]+|[ \t]*\n[ \t]*)to(?:[ \t]+|[ \t]*\n[ \t]*)go(?:[ \t]+|[ \t]*\n[ \t]*)back[ \t]*(?:\n[ \t]*\n?[ \t]*[^\n]{1,120})?\z`,
	)
	claudeBrowserAuthRe = regexp.MustCompile(
		`(?m)(?:^[ \t]*(?:` +
			wrappedPhrase("Browser didn't open?") + `(?:[ \t]+|[ \t]*\n[ \t]*)(?:` + wrappedPhrase("Use the URL below") + `[^\n]*|Visit:)|` +
			wrappedPhrase("Opening browser to sign in") + `[^\n]*)[ \t]*\n(?s:.*?)` +
			`^[ \t]*(?:` + wrappedPhrase("Paste code here if prompted") + `[^\n]*|` +
			wrappedPhrase("Press Esc to cancel") + `[^\n]*|` +
			wrappedPhrase("Esc to cancel") + `[^\n]*)[ \t]*` +
			`(?:(?:\n[ \t]*(?:Esc\s+to\s+cancel|Enter\s+to\s+confirm|Press\s+Esc\s+to\s+cancel)[^\n]*){0,2})|` +
			`^[ \t]*` + wrappedPhrase("Paste code here if prompted") + `\s*>[ \t]*[^\n]*)\z`,
	)
	agyBrowserAuthRe = regexp.MustCompile(
		`(?m)(?:^[ \t]*(?:` +
			wrappedPhrase("Google OAuth sign-in") + `|` +
			wrappedPhrase("Welcome to the Antigravity CLI") + `[^\n]*|` +
			wrappedPhrase("Opening browser for Google OAuth") + `[^\n]*|` +
			wrappedPhrase("Open this URL in your browser:") +
			`)[ \t]*\n(?s:.*?)` +
			`(?:^[ \t]*` + wrappedPhrase("Paste the authorization code (or full callback URL) and press Enter:") + `[ \t]*[^\n]*(?:\n[^\n]{0,200})?(?:\n[ \t]*(?:Press\s+Esc|Esc\s+to\s+cancel)[^\n]*)?|` +
			`^[ \t]*` + wrappedPhrase("Waiting for authentication") + `(?:\s*\(timeout \d+s\))?\.\.\.[ \t]*\n[ \t]*(?:Press\s+Esc|Esc\s+to\s+cancel|` + wrappedPhrase("Paste the authorization code") + `[^\n]*|[A-Za-z0-9][^>\n]* · (?:minimal|low|medium|high|xhigh|max))[^\n]*)|` +
			`^[ \t]*` + wrappedPhrase("Paste the authorization code (or full callback URL) and press Enter:") + `[ \t]*[^\n]*(?:\n[^\n]{0,200})?(?:\n[ \t]*(?:Press\s+Esc|Esc\s+to\s+cancel)[^\n]*)?)\z`,
	)
	terminalComposerTailRe = regexp.MustCompile(`(?m)^[ \t]*(?:[❯›>][ \t]*$|\?\s+for\s+shortcuts\b|─{4,}[ \t]*$)`)
)

func agyTermsPage(plain string) bool {
	return agyTermsPageRe.MatchString(strings.TrimSpace(plain))
}

func terminalOnlyLoginApproval(screen string) (Approval, bool) {
	return terminalOnlyLoginApprovalForKind(screen, "")
}

func terminalOnlyLoginApprovalForKind(screen, kind string) (Approval, bool) {
	return terminalOnlyLoginApprovalChecked(strings.TrimSpace(screen), kind, isAgyProxyError(screen))
}

func terminalOnlyLoginApprovalChecked(trimmed, kind string, proxyError bool) (Approval, bool) {
	if trimmed == "" || proxyError {
		return Approval{}, false
	}
	// If the bottom of the screen shows an active CLI composer box, the auth
	// text above is just quoted conversation or terminal scrollback.
	tail := tailLines(trimmed, 6)
	if terminalComposerTailRe.MatchString(tail) {
		return Approval{}, false
	}
	nk := normalizeAuthKind(kind)
	var title, authCLI string
	switch {
	case (nk == "" || nk == "codex") && (codexBrowserAuthRe.MatchString(trimmed) || codexAPIKeyAuthRe.MatchString(trimmed)):
		title, authCLI = codexAuthTitle, "codex"
	case (nk == "" || nk == "claude") && claudeBrowserAuthRe.MatchString(trimmed):
		title, authCLI = claudeAuthTitle, "claude"
	case (nk == "" || nk == "antigravity") && agyBrowserAuthRe.MatchString(trimmed):
		title, authCLI = agyAuthTitle, "antigravity"
	default:
		return Approval{}, false
	}
	return Approval{
		Title:        title,
		TerminalOnly: true,
		AuthCLI:      authCLI,
		Question:     title + "\n\nComplete login in terminal.",
		// Never copy OAuth URLs, device codes, or API key input onto the card.
		Screen: "",
	}, true
}

func screenAsks(screen string) bool {
	_, ok := visibleApproval(screen)
	return ok
}

// visibleApproval reports a live dialog at the bottom of the screen. The agy
// terms page and post-choice CLI sign-in screens require terminal interaction.
// For other dialogs, an idle prompt ("❯ Try …") over a status line is not one,
// and nor is a list or dialog the agent printed in its reply, which has the
// input box below it:
//   - an empty prompt or the input box's footer under the menu rules it out;
//   - numbered options need a key hint ("Enter to confirm · Esc to cancel")
//     or exactly one selection cursor ("❯ 1. Yes");
//   - unnumbered options need both.
func visibleApproval(screen string) (Approval, bool) {
	return visibleApprovalForKind(screen, "")
}

func visibleApprovalForKind(screen, kind string) (Approval, bool) {
	nk := normalizeAuthKind(kind)
	if (nk == "" || nk == "antigravity") && agyTermsPage(screen) {
		return Approval{
			Title:        agyTermsTitle,
			paneKind:     kind,
			TerminalOnly: true,
			Question:     "Antigravity · " + agyTermsTitle + "\n\nReview the terms and any data-use options in the terminal, then select [Done] to continue.",
			Screen:       tailLines(screen, 18),
		}, true
	}
	proxyError := isAgyProxyError(screen)
	if a, ok := terminalOnlyLoginApprovalChecked(strings.TrimSpace(screen), kind, proxyError); ok {
		a.paneKind = kind
		return a, true
	}
	a := parseApproval(screen)
	a.paneKind = kind
	a.loginProxyError = proxyError
	if len(a.Choices) < 2 || a.idleBelow || a.after > maxBelowMenu {
		return a, false
	}
	if a.Choices[0].Text == "" {
		return a, a.Hint != "" && a.cursors == 1
	}
	return a, a.Hint != "" || a.cursors == 1
}

// maxBelowMenu: a live dialog has at most a footer or status line or two
// under its options (agy: "auto · Gemini 4 Carbon · high").
const maxBelowMenu = 4

// Antigravity's multi-select Enter submits the boxes already checked, even
// when the cursor rests on an unchecked choice.
func agyCheckboxChoice(c *Choice) {
	if label, ok := strings.CutPrefix(c.Label, "[ ] "); ok {
		c.Label = label
		c.Keys[len(c.Keys)-1] = "space"
		c.Keys = append(c.Keys, "enter")
	} else {
		c.Label = strings.TrimPrefix(c.Label, "[x] ")
	}
}
