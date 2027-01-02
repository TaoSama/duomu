package duomu

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

func isComposerBottomRule(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	return strings.HasPrefix(t, "╰") || strings.Trim(t, "─━") == ""
}

// screenInputBox splits a terminal screen into the active composer input box
// (including continuation lines before any closing frame rule) and the
// scrollback lines above it.
func screenInputBox(screen, kind string) (in string, above []string) {
	lines := strings.Split(screen, "\n")
	box := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if isPromptLine(lines[i]) {
			box = i
			break
		}
	}
	above = lines
	if box < len(lines) {
		end := len(lines)
		for i := box + 1; i < len(lines); i++ {
			if isComposerBottomRule(lines[i]) {
				end = i
				break
			}
		}
		in, above = strings.Join(lines[box:end], "\n"), lines[:box]
	}
	if kind == "claude" {
		top, bottom, ruled := claudePromptRules(lines)
		if ruled && top < box && box < bottom && isPromptLine(lines[top+1]) &&
			strings.HasPrefix(strings.TrimSpace(lines[top+1]), "❯") {
			in, above = strings.Join(lines[top+1:bottom], "\n"), lines[:top]
		}
	}
	return in, above
}

// screenHasUnsentPrompt reports whether the active composer box visibly holds
// an unsent paste badge or the prompt's opening snippet (swallowed Enter),
// without matching sent scrollback above an empty composer.
func screenHasUnsentPrompt(screen, prompt, kind string) bool {
	in, _ := screenInputBox(screen, kind)
	if in == "" {
		return false
	}
	low := strings.ToLower(in)
	if strings.Contains(low, "[pasted content") || strings.Contains(low, "[pasted text") {
		return true
	}
	first := strings.TrimSpace(firstLine(prompt))
	if r := []rune(first); len(r) > promptProbeRunes {
		first = string(r[:promptProbeRunes])
	}
	snippet := strings.TrimSpace(first)
	if len([]rune(snippet)) >= 6 && strings.Contains(in, snippet) {
		return true
	}
	return false
}

// pendingReadBackUnsent requires positive identity evidence linking the unsent
// input box to this delivery: the trigger's own event ID must be visible in
// the active input box. Anonymous collapsed paste badges stay read-only so two
// drafts sharing the same collapsed tag can never be mis-submitted.
func pendingReadBackUnsent(screen, kind, id string) bool {
	return screenPrompt(screen, receiptProbe(id), kind).probeTyped
}

// recoveryCheckWait is for the three looks sendRecoveryEnter takes.
const recoveryCheckWait = 3 * time.Second

// releaseEnterClaim lets the next reconcile pass try the Enter that was claimed
// for the batch id leads and never pressed. The message was seen in the input
// box, which rules out pasting it again.
func (sp *Super) releaseEnterClaim(target, id string, until time.Time) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	lead := sp.st.trigger(id)
	if lead == nil {
		return
	}
	claimed := lead.Deliveries[target].ReadBack
	if claimed == nil || !claimed.EnterSent || !claimed.Until.Equal(until) {
		return
	}
	var list []*Trigger
	for _, t := range sp.st.Triggers {
		if t.Deliveries[target].ReadBack == claimed {
			list = append(list, t)
		}
	}
	next := *claimed
	next.EnterSent, next.Reason = false, promptTyped.why()
	sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
		attempt := t.Deliveries[target]
		attempt.ReadBack = &next
		t.Deliveries[target] = attempt
	})
}

// sendRecoveryEnter re-verifies grace deadline, live agent status, absence of
// an approval dialog, and the trigger's own event ID in a fresh read-back
// after EnterSent has been durably claimed, then presses Enter once. A look
// that failed has pressed nothing, so it gives the claim back. The last look
// is a fresh one and has to show the message too: on a slow terminal the user
// may have replaced it since the look before.
func (sp *Super) sendRecoveryEnter(ctx context.Context, target, pane, kind, id string, until time.Time) {
	remaining := until.Sub(sp.now())
	if remaining <= 0 {
		log.Printf("receipt %s: grace expired during enter claim on %s; skipping send_keys", id, pane)
		return
	}
	checkCtx, cancelCheck := context.WithTimeout(ctx, min(recoveryCheckWait, remaining))
	if externalKinds[kind] == "codex" {
		release, _, lockErr := sp.s.herdr.lockCodexPane(checkCtx, pane)
		if lockErr != nil {
			cancelCheck()
			log.Printf("receipt %s: pane lock failed before recovery enter on %s: %v", id, pane, lockErr)
			sp.releaseEnterClaim(target, id, until)
			return
		}
		defer release()
	}
	var info struct {
		Agent Agent `json:"agent"`
	}
	if err := sp.s.herdr.Call(checkCtx, "agent.get", map[string]any{"target": pane}, &info); err != nil {
		cancelCheck()
		log.Printf("receipt %s: fresh agent check failed before recovery enter on %s: %v", id, pane, err)
		sp.releaseEnterClaim(target, id, until)
		return
	}
	if info.Agent.AgentStatus == "blocked" {
		cancelCheck()
		log.Printf("receipt %s: agent became blocked during enter claim on %s; skipping send_keys", id, pane)
		return
	}
	res, err := sp.s.herdr.Read(checkCtx, pane, "recent_unwrapped", "text", promptReadLines)
	if err != nil {
		cancelCheck()
		log.Printf("receipt %s: fresh screen read failed before recovery enter on %s: %v", id, pane, err)
		sp.releaseEnterClaim(target, id, until)
		return
	}
	stillUnsent := func(screen string) bool {
		if externalKinds[kind] == "codex" {
			if pk, _ := detectCodexPanel(screen); pk != codexPanelNone {
				return false
			}
		}
		return !screenAsks(screen) && !receiptOnScreen(screen, kind, id) && pendingReadBackUnsent(screen, kind, id)
	}
	if !stillUnsent(res.Text) {
		cancelCheck()
		log.Printf("receipt %s: composer changed during enter claim on %s; keeping read-only", id, pane)
		return
	}
	res, err = sp.s.herdr.ReadFresh(checkCtx, pane, "detection", "text", 0)
	cancelCheck()
	if err != nil {
		log.Printf("receipt %s: approval check failed before recovery enter on %s: %v", id, pane, err)
		sp.releaseEnterClaim(target, id, until)
		return
	}
	if !stillUnsent(res.Text) {
		log.Printf("receipt %s: a dialog opened or composer changed before recovery enter on %s; keeping read-only", id, pane)
		return
	}
	remaining = until.Sub(sp.now())
	if remaining <= 0 {
		log.Printf("receipt %s: grace expired during fresh check on %s; skipping send_keys", id, pane)
		return
	}
	enterCtx, cancelEnter := context.WithTimeout(ctx, min(2*time.Second, remaining))
	err = sp.s.herdr.SendKeys(enterCtx, pane, "enter")
	cancelEnter()
	if err != nil {
		log.Printf("receipt %s: recovery enter on %s uncertain: %v", id, pane, err)
		return
	}
	log.Printf("receipt %s: detected unsent prompt in composer on %s; sent enter", id, pane)
}

// promptProbe is a few words of text as an agent draws them back: the start
// of a line, short enough not to wrap. The first line not already on screen
// is taken, so a header every message has ("[collie] 1 new event") doesn't
// make an old message look like the new one.
func promptProbe(text, screen string) string {
	first := ""
	for _, s := range strings.Split(text, "\n") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if r := []rune(s); len(r) > promptProbeRunes {
			s = string(r[:promptProbeRunes])
		}
		if first == "" {
			first = s
		}
		if strings.HasPrefix(s, "[collie] ") {
			continue
		}
		if !strings.Contains(screen, s) {
			return s
		}
	}
	return first
}

// submit hands text to herdr. herdr 0.8 refuses agent.prompt while it still
// marks the agent launch_pending, which can stick for good; once herdr
// reports the agent idle the terminal is ready, so paste into the pane and
// press enter instead.
func (h *Herdr) submit(ctx context.Context, target, pane, text string) error {
	return h.submitWithGuard(ctx, target, pane, text, "", nil)
}

func (h *Herdr) submitWithGuard(ctx context.Context, target, pane, text, probe string, escLeft *int) error {
	ctx = forAgent(ctx, pane)
	err := h.writePane(ctx, pane, func() error {
		return h.Call(ctx, "agent.prompt", map[string]any{"target": target, "text": text}, nil)
	})
	var he *HerdrError
	if isPaneChanged(err) {
		return err
	}
	if err == nil || !errors.As(err, &he) || (he.Code != "agent_not_found" && he.Code != "agent_not_ready") {
		return err
	}
	if pane == "" {
		if pane = h.paneOfName(ctx, target); pane == "" {
			return err
		}
	}
	var info struct {
		Agent struct {
			Kind   *string `json:"agent"`
			Status string  `json:"agent_status"`
		} `json:"agent"`
	}
	if h.Call(ctx, "agent.get", map[string]any{"target": pane}, &info) != nil {
		return err
	}
	// When called from Prompt (escLeft != nil) for Codex, re-read under
	// lockCodexPane right before fallback paste and again before Enter.
	if escLeft != nil && externalKinds[deref(info.Agent.Kind)] == "codex" {
		fresh, _, seen, _, guardErr := h.readGuardedCodexLocked(ctx, pane, probe, escLeft, true, true)
		if guardErr != nil {
			return guardErr
		}
		if !seen {
			return err
		}
		switch fresh.status {
		case "idle", "done":
			return h.pasteCodexLocked(ctx, pane, text, probe, fresh)
		case "working", "blocked":
			return &HerdrError{Code: "agent_blocked", Message: "agent is " + fresh.status}
		default:
			return err
		}
	}
	switch info.Agent.Status {
	case "idle", "done":
	case "working", "blocked":
		return &HerdrError{Code: "agent_blocked", Message: "agent is " + info.Agent.Status}
	default:
		return err // still starting: let the caller retry
	}
	// herdr 0.8 also says "idle" while a dialog (folder trust, a permission
	// question) is up; pasting there would answer it. Look first.
	if h.ScreenAsks(ctx, pane) {
		return &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
	}
	return h.paste(ctx, pane, text)
}

// paste types text into a pane as one bracketed paste, which keeps
// multi-line text one message, and presses enter.
func (h *Herdr) paste(ctx context.Context, pane, text string) error {
	ctx = forAgent(ctx, pane)
	if err := h.SendText(ctx, pane, "\x1b[200~"+text+"\x1b[201~"); err != nil {
		return err
	}
	if err := sleepCtx(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	return h.SendKeys(ctx, pane, "enter")
}
