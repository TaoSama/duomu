package duomu

import (
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/TaoSama/duomu/internal/extproto"
	"log"
	"net/http"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

// ---------------------------------------------------------------- conversation

func (s *Server) superSay(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text      string       `json:"text"`
		ClientID  string       `json:"client_id"`
		TabID     string       `json:"tab_id"`    // browser tab/client scope for typing/upload heartbeat
		Uploading bool         `json:"uploading"` // sender tab still has another attachment uploading
		Machine   string       `json:"machine"`   // where to dispatch this time, "" = the default
		Kind      string       `json:"kind"`
		Model     string       `json:"model"`
		Effort    string       `json:"effort"`
		Alias     *string      `json:"alias"` // absent: the default; "": none
		Re        string       `json:"re"`    // a message of Collie's (or the human's own) this answers
		Topic     string       `json:"topic"` // explicit topic from selected swatch or topic reader
		Answer    bool         `json:"answer"`
		Pick      bool         `json:"pick"` // option-button pick: dispatch immediately without coalescing delay
		Mentions  []mentionRef `json:"mentions"`
	}
	if !decode(w, r, &body) || strings.TrimSpace(body.Text) == "" {
		if strings.TrimSpace(body.Text) == "" {
			writeJSON(w, 400, map[string]any{"error": "empty message"})
		}
		return
	}
	if s.leaderDecisionSay(w, r, body.Re, body.Text, clip(body.ClientID, 80)) {
		return
	}
	if !(body.Answer && strings.TrimSpace(body.Re) != "") {
		if primitive, task := leaderPrimitive(body.Text); primitive != "" {
			s.leaderSay(w, r, body.Text, body.Machine, body.Re, body.Topic, clip(body.ClientID, 80), primitive, task)
			return
		}
	}
	sp := s.sup
	sp.mu.Lock()
	clientID := clip(body.ClientID, 80)
	ack, err := sp.clientAckLocked(clientID)
	if err != nil || ack != nil {
		sp.mu.Unlock()
		if err != nil {
			queuedWriteError(w, err)
		} else {
			writeJSON(w, 200, ack)
		}
		return
	}
	// Expand @mentions into model-readable context before the text becomes both
	// the Entry body and the Trigger prompt. The client_id replay above returns
	// early, so retries never append a second block.
	body.Text = sp.expandMentionRefsLocked(body.Text, body.Mentions)
	// The composer's "派到" chip: a one-off choice the router should honour.
	st := sp.st.Settings
	var hint []string
	if m := s.machineByName(body.Machine); m != "" || body.Machine == "local" {
		if m != st.WorkerMachine {
			name := "hub"
			if m != "" {
				name = m
			}
			hint = append(hint, "--machine "+name)
		}
	}
	if body.Kind == "agy" { // the composer's name for it
		body.Kind = "antigravity"
	}
	_, known := kinds[body.Kind]
	if known && kinds[body.Kind] != kinds[st.WorkerKind] {
		hint = append(hint, "--kind "+body.Kind)
	}
	// Model and alias choices only differ from the defaults for the default kind.
	defModel, defEffort, defAlias := "", "", ""
	if !known || kinds[body.Kind] == kinds[st.WorkerKind] {
		defModel, defEffort, defAlias = st.WorkerModel, st.WorkerEffort, st.WorkerAlias
	}
	alias := defAlias
	if body.Alias != nil {
		alias = *body.Alias
	}
	// An alias runs its own model: only the effort goes with one.
	if m := strings.TrimSpace(body.Model); m != "" && m != defModel && alias == "" && modelNameRe.MatchString(m) {
		hint = append(hint, "--model "+m)
	}
	if e := strings.TrimSpace(body.Effort); e != "" && e != defEffort && modelNameRe.MatchString(e) {
		hint = append(hint, "--effort "+e)
	}
	if a := body.Alias; a != nil && *a != defAlias && (*a == "" || aliasNameRe.MatchString(*a)) {
		if *a == "" {
			hint = append(hint, "--no-alias")
		} else {
			hint = append(hint, "--alias "+*a)
		}
	}
	note := ""
	if len(hint) > 0 {
		note = "[The human picked where this runs: spawn with " + strings.Join(hint, " ") + "]"
	}
	e, t, err := sp.sayWithOptionsLocked(body.Text, body.Re, body.Topic, note, clientID, body.Answer, body.Pick, body.TabID, body.Uploading)
	sp.mu.Unlock()
	if err != nil {
		var settled *optionSettledError
		if errors.As(err, &settled) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "已经处理过了", "decision": settled.decision})
		} else if errors.Is(err, errLeaderDecisionChoice) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
		} else {
			queuedWriteError(w, err)
		}
		return
	}
	resp := sayAckJSON(e.ID, t.ID, e.Topic, e.Text)
	writeJSON(w, 200, resp)
}

func (sp *Super) clientAckLocked(clientID string) (map[string]any, error) {
	if clientID == "" {
		return nil, nil
	}
	var entry, trigger, topic, storedText string
	err := sp.db.QueryRow(`SELECT id, COALESCE(data->>'trigger_id', ''), COALESCE(data->>'topic', ''), COALESCE(data->>'text', '') FROM entries
		WHERE data->>'client_id' = ? AND thread = ? AND data->>'role' = 'user'
		ORDER BY n LIMIT 1`, clientID, mainThread).Scan(&entry, &trigger, &topic, &storedText)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Keep lost-response retries byte-identical, including mention-expanded text.
	return sayAckJSON(entry, trigger, topic, storedText), nil
}

func sayAckJSON(entry, trigger, topic, text string) map[string]any {
	resp := map[string]any{"entry": entry, "trigger": trigger, "text": text}
	if topic != "" {
		resp["topic"] = topic
	}
	return resp
}

func (s *Server) superTyping(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TabID     string `json:"tab_id"`
		ClientID  string `json:"client_id"`
		Active    bool   `json:"active"`
		Uploading bool   `json:"uploading"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.TabID)
	if id == "" {
		id = strings.TrimSpace(body.ClientID)
	}
	s.sup.SetWebTypingFor(id, body.Active || body.Uploading)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// sayLocked is your message to Collie, answering its message reID if set;
// note goes to Collie only.
func (sp *Super) sayLocked(text, reID, note, clientID string) (*Entry, *Trigger, error) {
	return sp.sayWithOptionsLocked(text, reID, "", note, clientID, false, false, "", false)
}

func (sp *Super) sayAnswerLocked(text, reID, note, clientID string, answer bool) (*Entry, *Trigger, error) {
	return sp.sayWithOptionsLocked(text, reID, "", note, clientID, answer, false, "", false)
}

func (sp *Super) sayWithImmediateLocked(text, reID, note, clientID string, immediate bool) (*Entry, *Trigger, error) {
	return sp.sayWithOptionsLocked(text, reID, "", note, clientID, false, immediate, "", false)
}

func (sp *Super) sayWithOptionsLocked(text, reID, topic, note, clientID string, answer, immediate bool, tabID string, uploading bool) (*Entry, *Trigger, error) {
	now := sp.now()
	if !immediate && !uploading {
		sp.clearWebTypingClientLocked(tabID, now)
	}
	re := sp.sayQuoteLocked(reID)
	settlement, err := sp.settleOptionLocked(reID, text, answer, false, now)
	if err != nil {
		return nil, nil, err
	}
	e := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: text, At: now, Re: re, Answer: answer && re != nil, Topic: sp.sayTopicLocked(topic, reID, text)}
	skillChoice := settlement.skillChoice
	prompt := text
	if re != nil { // which message they mean: Collie need not guess
		said, quotedText := "you said", clip(re.Text, 300)
		if re.Who == "你" {
			said = "the human said"
		}
		if skillChoice != nil && skillChoice.choice != dreamSkillSkip {
			quotedText = dreamSkillCardText(skillChoice.titles)
		}
		prompt = "[In reply to what " + said + " earlier: \"" + quotedText + "\"]\n" + prompt
	}
	t, th := sp.prepareTriggerLocked("chat", mainThread, "you", prompt, "", routerName, e.ID)
	t.PromptNote = strings.TrimSpace(note)
	t.Immediate = immediate
	e.ClientID = clientID
	skipSkill := skillChoice != nil && skillChoice.choice == dreamSkillSkip
	if skipSkill {
		t.Action, t.Status, t.Targets = "ignore", "ignored", nil
		e.TriggerID = t.ID
	} else {
		trackReceipt(e, t, routerName, sp.routerOnLocked())
	}
	var checks *topicCheckAcks
	// Explicit card actions keep the existing single-card settlement path.
	if !skipSkill && !answer && !immediate && e.Topic != "" {
		checks, err = sp.prepareTopicCheckAcksLocked(e)
		if err != nil {
			return nil, nil, err
		}
	}
	var deferredClear *deferredPinClear
	if reID != "" {
		promptID := strings.TrimSpace(strings.TrimPrefix(reID, "#"))
		if sp.st.Deferred[promptID] {
			prompt, _ := sp.entryLocked(promptID)
			if skillChoice != nil || (prompt != nil && decisionReply(prompt, []*Entry{e}) != nil) {
				deferredClear = sp.prepareDeferredPinClearLocked(promptID)
			}
		}
	}
	if err := sp.commitTriggerFullLocked(t, th, e, nil, nil, settlement.changes, nil, skillChoice, checks, deferredClear); err != nil {
		return nil, nil, err
	}
	if skipSkill {
		return e, t, nil
	}
	if immediate || routerTriggerTrack(t) == routerTrackImmediate {
		sp.wakeRouterLoop()
	} else {
		wait := routerDebounceWebHuman
		if until := sp.webTypingUntilLocked(now); until.After(now.Add(wait)) {
			wait = min(until.Sub(now), routerDebounceWebHumanMax)
		}
		sp.scheduleRouterDebounceWakeLocked(wait, now)
	}
	return e, t, nil
}

func (s *Server) superReply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text             string     `json:"text"`
		Thread           string     `json:"thread"`
		Re               string     `json:"re"`
		Options          []string   `json:"options"`
		AutoPick         *int       `json:"auto_pick"`
		AutoPickAction   *string    `json:"auto_pick_action"`
		AutoPickRollback *string    `json:"auto_pick_rollback"`
		Check            bool       `json:"check"`
		To               string     `json:"to"`
		Progress         bool       `json:"progress"`
		Files            []sendFile `json:"files"`
		Cwd              string     `json:"cwd"`
		Paths            []string   `json:"file_paths"`
		EvidenceFiles    []string   `json:"evidence_files"`
		Inbox            string     `json:"inbox"`
		Draft            string     `json:"draft"`
		WatchMsgKey      string     `json:"watch_msg_key"`
		Topic            string     `json:"topic"`
		WakeTimeout      string     `json:"wake_timeout"`
		WakeFrom         []string   `json:"wake_from"`
		WakeKeywords     []string   `json:"wake_keywords"`
		WakeRegex        string     `json:"wake_regex"`
		WakeNote         string     `json:"wake_note"`
		WakeTarget       string     `json:"wake_target"`
		WakeThread       string     `json:"wake_thread"`
	}
	if !decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Text) == "" && !larkImageReply(body.Thread, body.To, len(body.Files)) {
		writeJSON(w, 400, map[string]any{"error": "empty reply"})
		return
	}
	ref := strings.TrimPrefix(strings.TrimSpace(body.Re), "#")
	if strings.HasPrefix(ref, wbAskReplyPrefix) {
		if (body.Thread != "" && body.Thread != mainThread) || body.To != "" || body.Check || len(body.Options) > 0 ||
			body.Progress || body.Inbox != "" || body.Draft != "" || len(body.Files)+len(body.Paths)+len(body.EvidenceFiles) > 0 ||
			body.AutoPick != nil || body.AutoPickAction != nil || body.AutoPickRollback != nil {
			writeJSON(w, 400, map[string]any{"error": "工作台私有问答仅支持直接回复"})
			return
		}
		s.wbAskReply(w, ref, strings.TrimSpace(body.Text))
		return
	}
	private, err := s.sup.wbAskPublicRef(ref)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "无法核对回复引用"})
		return
	}
	if private || strings.HasPrefix(ref, wbAskIDPrefix) || body.Thread == wbAskThread {
		writeJSON(w, 400, map[string]any{"error": "请用 Duomu 投递时提供的私有引用回复工作台问题"})
		return
	}
	if err := validateInboxReminder(body.Inbox, body.Draft, body.Thread, body.To, body.Progress, len(body.Files)+len(body.Paths)+len(body.EvidenceFiles)); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if len(body.Paths) > 0 && (!isReplyFileThread(body.Thread) || body.To != "" || body.Progress || len(body.Files) > 0) {
		writeJSON(w, 400, map[string]string{"error": "file paths are only supported in chat threads"})
		return
	}
	if body.To != "" {
		if s.ext == nil {
			writeJSON(w, 400, map[string]any{"error": "extensions run on the hub"})
			return
		}
		c, ok := s.ext.homeConv(r.Context(), body.To)
		if !ok {
			writeJSON(w, 400, map[string]any{"error": "no chat of " + body.To + " with the human yet (is the extension on and signed in?)"})
			return
		}
		body.Thread = c.thread()
	}
	if draftID, ok := strings.CutPrefix(body.Thread, draftThreadPrefix); ok && s.ext != nil {
		accepted, err := s.ext.settleDraft(draftID, body.Text, "")
		if errors.Is(err, errDraftResultConflict) {
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		}
		if err != nil {
			if !errors.Is(err, errDraftResultPending) {
				log.Printf("settle draft %s: %v", draftID, err)
			}
			message := "暂时无法读取草稿，请重试"
			if accepted {
				message = "草稿结果暂未落库，Hub 将自动重试"
			}
			writeJSON(w, 503, map[string]any{"error": message})
			return
		}
		if !accepted {
			writeJSON(w, 404, map[string]any{"error": "draft not found or already finished"})
			return
		}
		s.sup.triggerRouterSync()
		writeJSON(w, 200, map[string]any{"ok": true, "draft": draftID})
		return
	}
	hasWakeOpts := strings.TrimSpace(body.WakeTimeout) != "" || len(body.WakeFrom) > 0 ||
		len(body.WakeKeywords) > 0 || strings.TrimSpace(body.WakeRegex) != "" ||
		strings.TrimSpace(body.WakeNote) != "" || strings.TrimSpace(body.WakeTarget) != "" ||
		strings.TrimSpace(body.WakeThread) != ""
	autoPickAttempted := body.AutoPick != nil || body.AutoPickAction != nil || body.AutoPickRollback != nil
	fileCount := len(body.Files) + len(body.Paths)
	evidenceCount := len(body.EvidenceFiles)
	if evidenceCount > 0 && !autoPickAttempted {
		err := &autoPickHardRejectError{
			gate: "evidence_requires_autopick",
			msg:  "--evidence-file requires a whitelisted auto-pick declaration; use --file for ordinary attachments",
		}
		s.recordAutoPickHardReject(err, body.AutoPickAction, fileCount, evidenceCount)
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	autoPickIncompatible := ""
	autoPickIncompatibleGate := ""
	switch {
	case !isMainThread(body.Thread) || body.To != "":
		autoPickIncompatible = "external or non-main thread"
		autoPickIncompatibleGate = "incompatible_context"
	case body.Check || body.Progress || body.Inbox != "" || body.Draft != "":
		autoPickIncompatible = "check, progress, inbox or draft reply"
		autoPickIncompatibleGate = "incompatible_context"
	case evidenceCount > 0 && fileCount > 0:
		autoPickIncompatible = "--file cannot be mixed with --evidence-file"
		autoPickIncompatibleGate = "evidence_mixed_with_file"
	case fileCount > 0:
		autoPickIncompatible = "regular --file attachments are not eligible for auto-pick; use --evidence-file for plain-text read-only reports"
		autoPickIncompatibleGate = "incompatible_files"
	case hasWakeOpts:
		autoPickIncompatible = "wake options"
		autoPickIncompatibleGate = "incompatible_context"
	}
	autoPick, err := parseAutoPickDeclaration(body.AutoPick, body.AutoPickAction, body.AutoPickRollback, body.Options, autoPickIncompatible, autoPickIncompatibleGate)
	if err != nil {
		s.recordAutoPickHardReject(err, body.AutoPickAction, fileCount, evidenceCount)
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	var wakeOwner string
	if hasWakeOpts {
		var ok bool
		wakeOwner, ok = s.authorizeWatch(w, r)
		if !ok {
			return
		}
	}
	wakePlan, err := prepareReplyWakePlan(body.Thread, body.WakeTimeout, body.WakeFrom, body.WakeKeywords, body.WakeRegex, body.WakeNote, body.WakeTarget, body.WakeThread, s.sup.now())
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	if wakePlan != nil && s.ext == nil {
		writeJSON(w, 400, map[string]any{"error": "extensions run on the hub"})
		return
	}
	if ext, _, ok := channelOf(body.Thread); ok && s.ext != nil {
		kind := s.ext.replyKind(body.Thread, body.To != "", body.Progress)
		if ext == larkBotID && (kind == extproto.KindAnswer || kind == extproto.KindProgress) && ref == "" {
			writeJSON(w, 400, map[string]any{"error": "请用 --re 指定这条回复对应的事件编号"})
			return
		}
		sent, wakeTimer, err := s.ext.sendOutMessageWithWake(body.Thread, body.Text, kind, runInfo{}, ref, body.Files, func() runInfo {
			return s.sup.routerReplyRunInfo(r.Context())
		}, wakePlan, wakeOwner, replySettleWait)
		if err != nil {
			s.sup.settleTimerRunOnReply(ref, body.Thread, timerRunStatusFailed, "", err.Error())
			status := 400
			var commitErr outboxCommitError
			if errors.As(err, &commitErr) {
				status = 500
			}
			if watchReplyRefused(err) {
				status = 409
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		if sent != nil && (sent.State == extproto.DeliveryFailed || sent.State == extproto.DeliveryExpired) {
			s.sup.settleTimerRunOnReply(ref, body.Thread, timerRunStatusFailed, "", orStr(sent.Reason, "渠道发送失败"))
		} else {
			s.sup.settleTimerRunOnReply(ref, body.Thread, timerRunStatusOK, body.Text, "")
		}
		status, resp := replyOutcome(sent)
		if wakeTimer != nil {
			resp["wake_timer"] = wakeTimer.ID
		}
		s.sup.triggerRouterSync()
		writeJSON(w, status, resp)
		return
	}
	if len(body.Files) > 0 {
		writeJSON(w, 400, map[string]any{"error": "--file only goes to an extension conversation (ext:… thread or --to)"})
		return
	}
	origin := s.replyOrigin(r)
	files, err := s.replyFiles(origin, body.Paths)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if evidenceCount > 0 {
		evidenceFiles, err := s.replyEvidenceFiles(origin, body.EvidenceFiles)
		if err != nil {
			s.recordAutoPickHardReject(err, body.AutoPickAction, fileCount, evidenceCount)
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		files = append(files, evidenceFiles...)
	}
	var reminder *inboxReminder
	watchMsgKey := strings.TrimSpace(body.WatchMsgKey)
	if watchMsgKey != "" && body.Inbox == "" {
		writeJSON(w, 400, map[string]string{"error": "--msg-key requires an inbox link"})
		return
	}
	if body.Inbox != "" {
		reminder = &inboxReminder{Href: body.Inbox, Draft: strings.TrimSpace(body.Draft)}
		if watchMsgKey != "" && ref == "" {
			writeJSON(w, 400, map[string]string{"error": "选择批量消息时必须用 --re 指定该批次事件"})
			return
		}
		if ref != "" {
			batchError := ""
			s.sup.mu.Lock()
			t, err := s.sup.deliveryTriggerLocked(ref)
			if err != nil {
				s.sup.mu.Unlock()
				queuedWriteError(w, err)
				return
			}
			if t != nil && t.WatchRuleID != "" && t.WatchMsgKey != "" {
				if watchMsgKey != "" && !t.watchBatchHasMsgKey(watchMsgKey) {
					batchError = "msg-key 不属于该批次事件"
				}
				if batchError == "" && t.WatchBatchID != "" {
					anchorKey := watchMsgKey
					if anchorKey == "" {
						anchorKey = t.WatchMsgKey
					}
					anchor, ok := t.watchBatchMessage(anchorKey)
					if !ok || !sameInboxTarget(anchor.InboxHref, body.Inbox) {
						batchError = "inbox 与所选批量消息的来源不匹配"
					}
				}
				if batchError == "" {
					reminder.WatchRuleID = t.WatchRuleID
					reminder.WatchMsgKey = t.WatchMsgKey
					reminder.WatchNoAIFooter = t.WatchNoAIFooter
					reminder.WatchBatchID = t.WatchBatchID
					if watchMsgKey != "" {
						reminder.WatchMsgKey = watchMsgKey
					}
				}
			} else if watchMsgKey != "" {
				batchError = "msg-key 不属于该批次事件"
			}
			s.sup.mu.Unlock()
			if batchError != "" {
				writeJSON(w, 400, map[string]string{"error": batchError})
				return
			}
		}
	}
	cwd := ""
	if path.IsAbs(body.Cwd) && len(body.Cwd) <= 4096 && strings.IndexFunc(body.Cwd, unicode.IsControl) < 0 {
		cwd = path.Clean(body.Cwd)
	}
	actionScope := s.promiseActionScope(r)
	e, warn, err := s.sup.replyWithAutoPick(body.Thread, body.Text, body.Re, body.Options, body.Check, reminder, files, origin, cwd, body.Topic, autoPick)
	if watchReplyRefused(err) {
		writeJSON(w, 409, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	s.sup.settleTimerRunOnReply(ref, body.Thread, timerRunStatusOK, body.Text, "")
	if len(e.Options) > 0 || e.Check {
		s.sup.recordPromiseAction(actionScope, promiseActionAsk)
	}
	res := map[string]any{"ok": true, "entry": e.ID}
	if warn != "" {
		res["warning"] = warn
	}
	s.sup.triggerRouterSync()
	writeJSON(w, 200, res)
}

func (s *Server) recordAutoPickHardReject(err error, action *string, fileCount, evidenceCount int) {
	if s == nil || s.sup == nil || s.sup.db == nil {
		return
	}
	act := ""
	if action != nil {
		act = clip(strings.TrimSpace(*action), 64)
	}
	detail := map[string]string{
		"gate":           orStr(autoPickHardGate(err), "invalid_declaration"),
		"action":         act,
		"files":          fmt.Sprint(fileCount),
		"evidence_files": fmt.Sprint(evidenceCount),
	}
	if logErr := s.sup.recordActivityLog(ActivityLogInput{
		At:       s.sup.now(),
		Category: "auto",
		Kind:     "auto-pick-rejected-hard",
		Machine:  "hub",
		Summary:  "倒计时代选申请被入口门禁拒绝",
		Detail:   detail,
	}); logErr != nil {
		log.Printf("duomu: record auto-pick hard reject: %v", logErr)
	}
}

func (s *Server) superDismiss(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, 400, map[string]any{"error": "id is required"})
		return
	}
	s.sup.mu.Lock()
	if e, _ := s.sup.entryLocked(id); e != nil && e.requiresChoice() {
		s.sup.mu.Unlock()
		leaderHTTPError(w, http.StatusConflict, "请从卡片上选择一项")
		return
	}
	err := s.sup.dismissLocked(id)
	s.sup.mu.Unlock()
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) superPin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
		Source string `json:"source"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, 400, map[string]any{"error": "id is required"})
		return
	}
	skipped, err := s.sup.PinWithSource(id, body.Pinned, body.Source)
	if err != nil {
		switch {
		case errors.Is(err, errPinNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		case errors.Is(err, errDeferSettled):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		default:
			queuedWriteError(w, err)
		}
		return
	}
	if skipped {
		writeJSON(w, 200, map[string]any{"ok": true, "pinned": false, "skipped": true})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "pinned": body.Pinned})
}

func (s *Server) superDeferPending(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string   `json:"id"`
		Pane     string   `json:"pane"`
		Sig      string   `json:"sig"`
		Summary  string   `json:"summary"`
		Choices  []string `json:"choices"`
		Deferred bool     `json:"deferred"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	pane := strings.TrimSpace(body.Pane)
	if id == "" && pane == "" {
		writeJSON(w, 400, map[string]any{"error": "id or pane is required"})
		return
	}
	var (
		res deferPendingResult
		err error
	)
	if pane != "" || strings.HasPrefix(id, panePinPrefix) {
		targetPane := pane
		if targetPane == "" {
			targetPane = strings.TrimPrefix(id, panePinPrefix)
		}
		res, err = s.sup.DeferAsk(r.Context(), targetPane, body.Sig, body.Summary, body.Choices, body.Deferred)
	} else {
		res, err = s.sup.DeferPending(id, body.Deferred)
	}
	switch {
	case errors.Is(err, errDeferNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, errDeferSettled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, errAskProbeFailed):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
	case err != nil:
		queuedWriteError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                  true,
			"deferred":            res.Deferred,
			"pinned":              res.Pinned,
			"auto_pick_cancelled": res.AutoPickCancelled,
			"restored":            res.Restored,
		})
	}
}

// replyLen is a reply's length as people read it: each Chinese/Japanese/Korean
// character counts one, and so does each run of Latin text (a word).
func replyLen(s string) int {
	n, cjk := 0, 0
	for _, f := range strings.Fields(stripRichReplyBlocks(s)) {
		ascii := true
		for _, r := range f {
			if r > 0x2E80 {
				cjk++
				ascii = false
			}
		}
		if ascii {
			n++
		}
	}
	return n + cjk
}

var (
	replyFenceLine     = regexp.MustCompile("^( {0,3})(`{3,}|~{3,})(.*)$")
	replyMermaidNote   = regexp.MustCompile(`(?m)^\s*%%\s+@note\s+[-\pL\pM\pN_]+[ \t]+[^\n]+$`)
	replyMermaidConfig = regexp.MustCompile(`%%\s*\{`)
	replySVGDoctype    = regexp.MustCompile(`(?i)<!DOCTYPE`)
)

func replyFenceEnd(lines []string, start int, fence string) (int, bool) {
	for i := start + 1; i < len(lines); i++ {
		line := strings.TrimLeft(lines[i], " ")
		if len(lines[i])-len(line) <= 3 && strings.HasPrefix(line, fence) && strings.Trim(strings.TrimRight(line, " \t"), string(fence[0])) == "" {
			return i, true
		}
	}
	return len(lines) - 1, false
}

// Markdown trims ECMAScript whitespace, which differs from Unicode White_Space.
func replyMarkdownSpace(r rune) bool {
	return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
}

func replyFenceRendersRich(info string, indent int, lines []string) bool {
	fields := strings.FieldsFunc(info, replyMarkdownSpace)
	if len(fields) == 0 {
		return false
	}
	tag := strings.TrimPrefix(strings.ToLower(fields[0]), "language-")
	if tag == "html" && len(fields) > 1 && (strings.EqualFold(fields[1], "card") || strings.EqualFold(fields[1], "preview")) {
		tag = "html-card"
	}
	switch tag {
	case "kpi", "timeline":
		return replyRichRowsValid(tag, lines)
	case "mermaid", "svg", "html-card":
	default:
		return false
	}

	var body strings.Builder
	for i, line := range lines {
		if i > 0 {
			body.WriteByte('\n')
		}
		spaces := len(line) - len(strings.TrimLeft(line, " "))
		body.WriteString(line[min(indent, spaces):])
	}
	source := body.String()
	if strings.TrimFunc(source, replyMarkdownSpace) == "" {
		return false
	}
	const visualSourceLimit = 100000
	size := 0
	for _, r := range source {
		size += utf16.RuneLen(r)
		if size > visualSourceLimit {
			return false
		}
	}
	switch tag {
	case "svg":
		var svg struct{ XMLName xml.Name }
		return !replySVGDoctype.MatchString(source) && xml.Unmarshal([]byte(source), &svg) == nil &&
			svg.XMLName.Local == "svg" && (svg.XMLName.Space == "" || svg.XMLName.Space == "http://www.w3.org/2000/svg")
	case "mermaid":
		// The browser resolves the diagram itself. Check its known header and directive restrictions here.
		diagram := replyMermaidNote.ReplaceAllString(source, "")
		kind := strings.FieldsFunc(diagram, replyMarkdownSpace)
		if len(kind) == 0 || replyMermaidConfig.MatchString(diagram) {
			return false
		}
		switch kind[0] {
		case "flowchart", "graph", "sequenceDiagram", "stateDiagram", "stateDiagram-v2", "erDiagram", "classDiagram", "classDiagram-v2", "gantt", "pie":
			return true
		default:
			return false
		}
	default:
		return true // html-card renders a sanitized fragment
	}
}

func replyRichRowsValid(kind string, lines []string) bool {
	seen := false
	for _, line := range lines {
		line = strings.TrimFunc(line, replyMarkdownSpace)
		if line == "" {
			continue
		}
		seen = true
		start, columns := 0, 1
		state := ""
		for i := 0; i < len(line); i++ {
			if line[i] == '|' && (i == 0 || line[i-1] != '\\') {
				if columns == 1 {
					state = strings.TrimFunc(line[:i], replyMarkdownSpace)
				}
				columns++
				start = i + 1
			}
		}
		if kind == "kpi" {
			if columns < 2 || columns > 3 {
				return false
			}
			continue
		}
		if columns != 2 || strings.TrimFunc(line[start:], replyMarkdownSpace) == "" {
			return false
		}
		switch state {
		case "done", "running", "failed", "pending":
		default:
			return false
		}
	}
	return seen
}
