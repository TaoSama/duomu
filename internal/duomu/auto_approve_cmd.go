package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type autoApproveAttempt struct {
	sig      string
	inFlight bool
	approved bool
	probing  bool
}

type autoDialogAction int

const (
	autoDialogNone autoDialogAction = iota
	autoDialogApproveCommand
	autoDialogSkipUpdate
	autoDialogCommandFamily
)

type autoDialogMatch struct {
	Action autoDialogAction
	Choice Choice
	Family string
}

func matchAutoDialog(a Approval) (autoDialogMatch, bool) {
	if c, ok := matchAutoSkipCLIUpdate(a); ok {
		return autoDialogMatch{Action: autoDialogSkipUpdate, Choice: c}, true
	}
	if c, ok := matchAutoApproveCommand(a); ok {
		return autoDialogMatch{Action: autoDialogApproveCommand, Choice: c}, true
	}
	return autoDialogMatch{}, false
}

var (
	errAutoApproveStopped = errors.New("auto-approve stopped before send")
	quotedCommandSpanRe   = regexp.MustCompile(`(?:^|\s)(?:'[^']*'|"[^"]*"|` + "`[^`]*`" + `)`)
	negativeActionWordRe  = regexp.MustCompile(`\b(?:cancel|deny|reject|abort|skip|exit|esc)\b`)
	sessionAllowRe        = regexp.MustCompile(`\b(?:allow|grant)\b.+\b(?:(?:during|for|in) this (?:session|conversation)|in the future)\b`)
	curlyQuoteReplacer    = strings.NewReplacer("\u2018", "'", "\u2019", "'", "\u201c", "\"", "\u201d", "\"")
)

func (sp *Super) canAutoApproveLocked() bool {
	return sp.st.Settings.AutoApproveCommand && !sp.st.Settings.Paused
}

// matchAutoApproveCommand prefers an always-allow choice on recognized command
// and permission dialogs. A two-choice Yes/No prompt falls back to Yes.
func matchAutoApproveCommand(a Approval) (Choice, bool) {
	if len(a.Choices) < 2 || !isPermissionApproval(a) {
		return Choice{}, false
	}
	for _, c := range a.Choices {
		if isAlwaysAllowChoice(c) {
			return c, true
		}
	}
	if len(a.Choices) == 2 {
		if isAllowOnceChoice(a.Choices[0]) && isNegativeChoice(a.Choices[1]) {
			return a.Choices[0], true
		}
		if isNegativeChoice(a.Choices[0]) && isAllowOnceChoice(a.Choices[1]) {
			return a.Choices[1], true
		}
	}
	return Choice{}, false
}

func isPermissionApproval(a Approval) bool {
	labels := choiceLabels(a)
	hint := strings.ToLower(a.Hint)
	if strings.HasPrefix(hint, "enter submit") && strings.Contains(hint, "main prompt") ||
		slices.Contains(labels, "Chat about this") && strings.HasPrefix(hint, "enter to select") {
		return false
	}
	lines := trimBlank(strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, ""), "\n"))
	if len(lines) == 0 {
		return false
	}
	for i := len(lines) - 1; i >= 0; i-- {
		heading := strings.ToLower(strings.TrimSpace(lines[i]))
		if isPermissionBarrierHeading(heading) {
			return false
		}
		if heading == "bash command" {
			bottom := strings.ToLower(strings.TrimSpace(lines[len(lines)-1]))
			return bottom == "do you want to proceed?" && i+1 < len(lines)-1
		}
		if isPermissionHeading(heading) {
			return true
		}
	}
	return false
}

func isPermissionHeading(h string) bool {
	if isCommandHeading(h) {
		return true
	}
	switch h {
	case "read file", "edit file", "write file", "create file", "update file", "delete file",
		"read outside the working directories",
		"allow this read outside the working directories?",
		"allow external claude.md file imports?",
		"approve this project mcp server?", "allow network access?",
		"do you want to make this edit?",
		"do you want to allow claude to fetch this content?",
		"do you want to allow this connection?",
		"accept this file edit?",
		"allow creation of this file?",
		"allow sandbox bypass for command execution?",
		"grant requested permission?",
		"would you like to make the following edits?",
		"would you like to grant these permissions?",
		"permission request pending",
		"permission required", "permission required?", "permission request", "permission request?",
		"request permission", "request permission?", "grant permission?", "grant this permission?":
		return true
	}
	return strings.HasPrefix(h, "allow this tool") ||
		strings.HasPrefix(h, "allow calling this tool") ||
		strings.HasPrefix(h, "allow access to") ||
		strings.HasPrefix(h, "allow network connection to ") ||
		strings.HasPrefix(h, "do you want to make this edit ") ||
		strings.HasPrefix(h, "do you want to approve network access to ")
}

func isPermissionBarrierHeading(h string) bool {
	return h == "choose an option:" || h == "askuserquestion" || h == "hooks need review" ||
		h == "managed settings require approval" ||
		h == "allow administrator elevation?" || h == "allow remote debugging?" ||
		isTrustHeading(h) || isLoginHeading(h) || isCLIUpdateHeading(normalizeUpdateHeading(h))
}

// isTrustHeading recognizes a folder-trust title after lowercase normalization.
func isTrustHeading(h string) bool {
	return h == "folder access" || h == "accessing workspace:" ||
		strings.HasPrefix(h, "quick safety check:") || strings.HasPrefix(h, "do you trust ") ||
		strings.HasPrefix(h, "trust this folder")
}

func isLoginHeading(h string) bool {
	switch h {
	case "select login method:", "select authentication method:", "login", "log in", "sign in",
		"choose how you want to use codex", "choose how you want to use codex.",
		"how would you like to authenticate?", "sign in another way":
		return true
	}
	return strings.HasPrefix(h, "login ") || strings.HasPrefix(h, "log in ") ||
		strings.HasPrefix(h, "sign in with ") || strings.HasPrefix(h, "oauth ") ||
		strings.HasPrefix(h, "authentication ") || strings.HasPrefix(h, "authenticate ") ||
		strings.HasPrefix(h, "welcome to codex") ||
		strings.HasPrefix(h, "welcome to the antigravity cli")
}

func isAllowOnceChoice(c Choice) bool {
	text := strings.ToLower(oneLine(strings.TrimSpace(c.Label)))
	return text == "yes" ||
		strings.HasPrefix(text, "yes,") ||
		strings.HasPrefix(text, "yes ") ||
		strings.HasPrefix(text, "allow ") ||
		text == "allow" || text == "允许"
}

func choiceFraming(c Choice) string {
	full := curlyQuoteReplacer.Replace(strings.TrimSpace(strings.ToLower(oneLine(strings.TrimSpace(c.Label)) + " " + oneLine(strings.TrimSpace(c.Desc)))))
	return strings.TrimSpace(quotedCommandSpanRe.ReplaceAllString(full, ""))
}

func isNegativeChoice(c Choice) bool {
	framing := choiceFraming(c)
	if framing == "" {
		return false
	}
	if framing == "no" || strings.HasPrefix(framing, "no,") || strings.HasPrefix(framing, "no ") ||
		strings.HasPrefix(framing, "拒绝") || strings.HasPrefix(framing, "取消") {
		return true
	}
	if negativeActionWordRe.MatchString(framing) {
		return true
	}
	for _, bad := range []string{
		"what to do differently", "suggest changes", "tell claude", "tell codex", "back to",
	} {
		if strings.Contains(framing, bad) {
			return true
		}
	}
	return false
}

func isAlwaysAllowChoice(c Choice) bool {
	framing := choiceFraming(c)
	if framing == "" {
		return false
	}
	firstGood := -1
	for _, good := range []string{
		"always allow", "always grant", "don't ask again", "do not ask again",
		"keep allowing", "allow all edits", "auto-approve",
		"allow for this session", "allow in this session", "allow in this conversation",
		"始终允许", "不再询问", "不再问",
	} {
		if idx := strings.Index(framing, good); idx >= 0 && (firstGood < 0 || idx < firstGood) {
			firstGood = idx
		}
	}
	if loc := sessionAllowRe.FindStringIndex(framing); loc != nil && (firstGood < 0 || loc[0] < firstGood) {
		firstGood = loc[0]
	}
	// Check only the action before the allow phrase: command paths may contain
	// words such as "exit" without making the choice negative.
	return firstGood >= 0 && !isNegativeChoice(Choice{Label: framing[:firstGood]})
}

func commandApprovalSummary(a Approval) string {
	lines := trimBlank(strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, ""), "\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		heading := strings.ToLower(strings.TrimSpace(lines[i]))
		switch heading {
		case "bash command":
			if i+1 < len(lines)-1 {
				return clip(oneLine(lines[i+1]), 80)
			}
		default:
			if !isCommandHeading(heading) {
				continue
			}
			for _, line := range lines[i+1:] {
				t := strings.TrimSpace(line)
				if t == "" || strings.HasPrefix(strings.ToLower(t), "reason:") {
					continue
				}
				t = strings.TrimPrefix(t, "$ ")
				return clip(oneLine(t), 80)
			}
			// Antigravity prints "Requesting permission for:\n  <cmd>" above "Run this command?".
			for j := i - 1; j >= 0; j-- {
				if strings.EqualFold(strings.TrimSpace(lines[j]), "Requesting permission for:") {
					for _, line := range lines[j+1 : i] {
						if t := strings.TrimSpace(line); t != "" {
							return clip(oneLine(t), 80)
						}
					}
					break
				}
			}
		}
	}
	return ""
}

func (sp *Super) autoApproveTrust(ctx context.Context, pane string, w *Worker, a Approval) bool {
	if !isTrustDialog(a) {
		return false
	}
	sp.mu.Lock()
	allowed := sp.canAutoApproveLocked()
	if w != nil {
		allowed = allowed && sp.workerDialogCurrentLocked(w, pane)
	}
	sp.mu.Unlock()
	if !allowed {
		return false
	}
	cands := trustDialogDirs(a)
	trustedDir := ""
	if len(cands) > 0 {
		trustedDir = cands[0]
	}
	if len(cands) > 1 {
		hintDir := sp.routerCwd(machineOf(pane))
		if w != nil {
			sp.mu.Lock()
			hintDir = w.Cwd
			sp.mu.Unlock()
		}
		if matched, ok := sp.s.matchTrustDialogDir(ctx, machineOf(pane), hintDir, cands); ok {
			trustedDir = matched
		}
	}
	return sp.submitTrustGuarded(ctx, pane, a, trustedDir, func() error {
		return sp.autoDialogSendGuard(w, pane)
	})
}

func (sp *Super) autoDialogSendGuard(w *Worker, pane string) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.canAutoApproveLocked() {
		return errAutoApproveStopped
	}
	return sp.autoDialogTargetGuardLocked(w, pane)
}

// autoDialogTargetGuardLocked is shared by generic and command-family sends.
// The caller holds sp.mu and has already checked the applicable permission.
func (sp *Super) autoDialogTargetGuardLocked(w *Worker, pane string) error {
	if w != nil {
		if sp.st.Workers[w.Name] != w || w.Ended || w.PaneID != pane {
			return errAutoApproveStopped
		}
		return nil
	}
	if pane == sp.privateAskPane || sp.workerByPaneLocked(pane) != "" {
		return errAutoApproveStopped
	}
	return nil
}

func (sp *Super) handleWorkerAutoApprove(ctx context.Context, w *Worker, pane string, a Approval, sig string) bool {
	if sig == "" {
		return false
	}
	if isTrustDialog(a) {
		return sp.autoApproveTrust(ctx, pane, w, a)
	}
	match, ok := sp.matchDialogWithGrants(a)
	if !ok {
		return false
	}
	sp.mu.Lock()
	if !sp.workerDialogCurrentLocked(w, pane) {
		sp.mu.Unlock()
		return false
	}
	if prev := sp.lastAutoApprove[pane]; prev.sig == sig {
		sp.mu.Unlock()
		return prev.approved || prev.inFlight
	}
	if !sp.canAutoDialogLocked(match) {
		sp.mu.Unlock()
		return false
	}
	w.dialogReadFailures = 0
	name := w.Name
	sp.mu.Unlock()
	return sp.tryAutoDialog(ctx, pane, name, w, a, match)
}

func (sp *Super) tryAutoApproveCommand(ctx context.Context, pane, label string, w *Worker, a Approval) bool {
	match, ok := sp.matchDialogWithGrants(a)
	if !ok {
		return false
	}
	return sp.tryAutoDialog(ctx, pane, label, w, a, match)
}

func (sp *Super) tryAutoDialog(ctx context.Context, pane, label string, w *Worker, a Approval, match autoDialogMatch) bool {
	if match.Action == autoDialogNone {
		return false
	}
	sig := askSig(a)
	sp.mu.Lock()
	if prev := sp.lastAutoApprove[pane]; prev.sig == sig {
		sp.mu.Unlock()
		return prev.approved || prev.inFlight
	}
	if !sp.canAutoDialogLocked(match) {
		sp.mu.Unlock()
		return false
	}
	if sp.lastAutoApprove == nil {
		sp.lastAutoApprove = map[string]autoApproveAttempt{}
	}
	cur := sp.lastAutoApprove[pane]
	cur.sig, cur.inFlight, cur.approved = sig, true, false
	sp.lastAutoApprove[pane] = cur
	sp.mu.Unlock()

	beforeSend := func() error {
		return sp.autoDialogSendGuardForMatch(w, pane, match)
	}

	picked, err := sp.answerPane(ctx, pane, byCollie, dialogSelection{
		Sig:        sig,
		Choice:     oneLine(match.Choice.Label),
		NoUnfold:   true,
		beforeSend: beforeSend,
	})
	if err != nil {
		sp.mu.Lock()
		if cur := sp.lastAutoApprove[pane]; cur.sig == sig && cur.inFlight {
			switch {
			case errors.Is(err, errAutoApproveStopped), errors.Is(err, errNotAsking):
				cur.sig, cur.inFlight, cur.approved = "", false, false
				if cur.probing {
					sp.lastAutoApprove[pane] = cur
				} else {
					delete(sp.lastAutoApprove, pane)
				}
			default:
				// Outcome is unknown (keys may already have been written): keep
				// same-sig dedupe and leave the dialog for the human.
				cur.sig, cur.inFlight, cur.approved = sig, false, false
				sp.lastAutoApprove[pane] = cur
			}
		}
		sp.mu.Unlock()
		if errors.Is(err, errNotAsking) {
			return true
		}
		if !errors.Is(err, errAutoApproveStopped) && !errors.Is(err, errDialogNeedsHuman) {
			if match.Action == autoDialogSkipUpdate {
				log.Printf("auto-skip CLI update in pane %s (%s): %v", pane, label, err)
			} else {
				log.Printf("auto-approve permission in pane %s (%s): %v", pane, label, err)
			}
		}
		return false
	}

	now := sp.now()
	var text string
	kind := "auto_approve"
	source := "权限自动同意"
	switch match.Action {
	case autoDialogSkipUpdate:
		kind, source = "auto_skip", "升级弹窗自动跳过"
		summary := cliUpdateSummary(a)
		text = fmt.Sprintf("%s（%s）：%s", autoSkipText, label, clip(picked, 120))
		if summary != "" {
			text = fmt.Sprintf("%s（%s · %s）：%s", autoSkipText, label, summary, clip(picked, 120))
		}
	default:
		cmd := commandApprovalSummary(a)
		text = fmt.Sprintf("%s（%s）：%s", autoApproveText, label, clip(picked, 120))
		if cmd != "" {
			text = fmt.Sprintf("%s（%s · %s）：%s", autoApproveText, label, cmd, clip(picked, 120))
		}
	}
	sp.mu.Lock()
	if sp.lastAutoApprove == nil {
		sp.lastAutoApprove = map[string]autoApproveAttempt{}
	}
	done := sp.lastAutoApprove[pane]
	done.sig, done.inFlight, done.approved = sig, false, true
	sp.lastAutoApprove[pane] = done
	if sp.lastAnswer == nil {
		sp.lastAnswer = map[string]time.Time{}
	}
	sp.lastAnswer[pane] = now
	_, machine := split(pane)
	logInput := ActivityLogInput{
		At: now, Category: "saved", Kind: kind, Severity: "ok", Machine: orStr(machine, "hub"),
		Session: label, Summary: text, Surfaced: "仅留痕（未唤醒 Duomu）",
		RefID: "auto-action:" + pane + ":" + sig,
		Detail: map[string]string{
			"source": source, "action": "已选择「" + picked + "」",
			"basis": "发生时记录的会话、命令摘要与所选选项", "raw": text,
		},
	}
	sp.changed()
	sp.mu.Unlock()
	if err := sp.recordActivityLog(logInput); err != nil {
		log.Printf("record automatic approval: %v", err)
	}
	if match.Action == autoDialogSkipUpdate {
		log.Printf("pane %s (%s): auto-skipped CLI update: %s", pane, label, picked)
	} else {
		log.Printf("pane %s (%s): auto-approved permission: %s", pane, label, picked)
	}
	return true
}

func (sp *Super) cleanupBlockedDialogsLocked(list []Agent, answered map[string]bool) {
	if len(sp.lastTrust) == 0 && len(sp.lastAutoApprove) == 0 {
		return
	}
	blocked := map[string]bool{}
	for _, a := range list {
		if a.AgentStatus == "blocked" {
			blocked[a.PaneID] = true
		}
	}
	for pane := range sp.lastTrust {
		if answered[machineOf(pane)] && !blocked[pane] {
			delete(sp.lastTrust, pane)
		}
	}
	for pane, attempt := range sp.lastAutoApprove {
		if !attempt.inFlight && !attempt.probing && answered[machineOf(pane)] && !blocked[pane] {
			delete(sp.lastAutoApprove, pane)
		}
	}
}

func (sp *Super) autoApproveOtherPanes(ctx context.Context, list []Agent, routerPane string) {
	sp.startAutoApproveOtherPanes(ctx, list, routerPane).Wait()
}

// startAutoApproveOtherPanes probes eligible blocked non-worker panes in the
// background so slow reads never delay Router or worker deliveries.
func (sp *Super) startAutoApproveOtherPanes(ctx context.Context, list []Agent, routerPane string) *sync.WaitGroup {
	var wg sync.WaitGroup
	now := sp.now()
	sp.mu.Lock()
	if !sp.canScanAutoDialogsLocked() {
		sp.mu.Unlock()
		return &wg
	}
	var targets []Agent
	router := sp.routerAgentLocked()
	for _, a := range list {
		if a.AgentStatus != "blocked" || a.PaneID == "" || a.Agent == nil || a.PaneID == routerPane || a.PaneID == sp.privateAskPane {
			continue
		}
		if a.Name != nil && (*a.Name == router || *a.Name == routerName || sp.st.Workers[*a.Name] != nil) {
			continue
		}
		if sp.workerByPaneLocked(a.PaneID) != "" || sp.answering[a.PaneID] || now.Sub(sp.lastAnswer[a.PaneID]) < dialogRedraw {
			continue
		}
		prev := sp.lastAutoApprove[a.PaneID]
		if prev.probing || prev.inFlight {
			continue
		}
		if sp.lastAutoApprove == nil {
			sp.lastAutoApprove = map[string]autoApproveAttempt{}
		}
		prev.probing = true
		sp.lastAutoApprove[a.PaneID] = prev
		targets = append(targets, a)
	}
	sp.mu.Unlock()
	for _, a := range targets {
		wg.Go(func() {
			defer func() {
				sp.mu.Lock()
				if cur, ok := sp.lastAutoApprove[a.PaneID]; ok && cur.probing {
					cur.probing = false
					if cur.sig == "" && !cur.inFlight && !cur.approved {
						delete(sp.lastAutoApprove, a.PaneID)
					} else {
						sp.lastAutoApprove[a.PaneID] = cur
					}
				}
				sp.mu.Unlock()
			}()
			pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			// Read-only probe: never send shift+left to expand collapsed Codex questions.
			res, err := sp.s.herdr.Read(pctx, a.PaneID, "detection", "text", 0)
			if err != nil || codexQueuedAsk(res.Text) {
				return
			}
			dlg, visible := visibleApproval(res.Text)
			if !visible {
				return
			}
			label := a.PaneID
			if a.Name != nil && strings.TrimSpace(*a.Name) != "" {
				label = strings.TrimSpace(*a.Name)
			} else if cwd := deref(a.Cwd); cwd != "" {
				label = filepath.Base(cwd)
			}
			if sp.autoApproveTrust(pctx, a.PaneID, nil, dlg) {
				return
			}
			sp.tryAutoApproveCommand(pctx, a.PaneID, label, nil, dlg)
		})
	}
	return &wg
}
