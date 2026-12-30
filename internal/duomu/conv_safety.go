package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	nodeFirstTokenHeader        = "X-Duomu-First-Token"
	nodeSideEffectHeader        = "X-Duomu-Side-Effect"
	nodeSideEffectReasonHeader  = "X-Duomu-Side-Effect-Reason"
	nodeTurnCompleteHeader      = "X-Duomu-Turn-Complete"
	nodeAssistantProgressHeader = "X-Duomu-Assistant-Progress"
	nodeTurnActiveHeader        = "X-Duomu-Turn-Active"
)

// convSideEffectLevel classifies whether a turn has performed actions that
// make automatic switching or unconfirmed replay unsafe.
type convSideEffectLevel string

const (
	convSideEffectNone          convSideEffectLevel = "none"
	convSideEffectLocalEditOnly convSideEffectLevel = "local_edit_only"
	convSideEffectDetected      convSideEffectLevel = "detected"
	convSideEffectUnknown       convSideEffectLevel = "unknown"
)

func (l convSideEffectLevel) safeToAutoSwitch() bool {
	return l == convSideEffectNone || l == convSideEffectLocalEditOnly
}

type triggerTurnInspect struct {
	Matched          bool
	StaleTurn        bool
	FirstToken       bool
	HasAssistantText bool
	TurnActive       bool
	TurnComplete     bool
	Level            convSideEffectLevel
	ReasonCode       string
	Summary          string
}

type triggerSideEffectRecord struct {
	Kind    string
	Summary string
}

type convTurnSafety struct {
	AlreadySent      bool
	HasAnswer        bool
	HasAssistantText bool
	AnswerText       string
	Running          bool
	HasTranscript    bool
	TriggerVerified  bool
	TurnComplete     bool
	LegacyReply      bool
	ReadErr          string
	NoReply          bool
	FirstToken       bool
	FirstTokenKnown  bool
	Level            convSideEffectLevel
	ReasonCode       string
	StepSummary      string
}

func patchHasDelete(raw json.RawMessage) bool {
	s := string(raw)
	var wrapped string
	if json.Unmarshal(raw, &wrapped) == nil {
		s = wrapped
	}
	return strings.Contains(s, "*** Delete File:")
}

func triggerIDFromUserMessage(text string) string {
	const marker = singleEventMark
	header, found := strings.CutPrefix(text, marker)
	if !found {
		_, header, found = strings.Cut(text, "\n"+marker)
	}
	if !found {
		return ""
	}
	line, _, _ := strings.Cut(header, "\n")
	if id, _, matched := strings.Cut(line, " · "); matched {
		return strings.TrimSpace(id)
	}
	return ""
}

func (t *transcript) inspectTurnFrom(startIdx int, trigger string) triggerTurnInspect {
	out := triggerTurnInspect{Matched: true, Level: convSideEffectNone}
	hasThinking := t.turnThinkingLatest
	turnActive := t.turnActiveLatest
	if trigger != "" {
		hasThinking = t.turnThinkingTrigger == trigger
		turnActive = t.turnActiveTrigger == trigger
	}
	if hasThinking {
		out.FirstToken = true
	}
	if turnActive {
		out.TurnActive = true
	}
	for i := startIdx + 1; i < len(t.msgs); i++ {
		m := t.msgs[i]
		if m == nil || m.compact || m.wbHidden {
			continue
		}
		if m.Kind == "user" {
			break
		}
		switch m.Kind {
		case "assistant":
			if strings.TrimSpace(m.Text) != "" && !m.Error {
				out.FirstToken = true
				out.HasAssistantText = true
			}
		case "ask":
			out.FirstToken = true
		case "tool":
			out.FirstToken = true
			if m.ToolRunning {
				out.TurnActive = true
			}
			lvl, code, sum := classifyToolMessageSideEffect(m)
			out.Level, out.ReasonCode, out.Summary = mergeSideEffect(out.Level, out.ReasonCode, out.Summary, lvl, code, sum)
		}
	}
	if trigger == "" {
		out.TurnComplete = t.turnComplete
	} else {
		out.TurnComplete = t.turnComplete && t.replyTrigger == trigger && t.turnReply != nil
	}
	return out
}

// inspectTriggerTurn inspects the transcript turn matching trigger for
// first-token activity, completion, and side effects. Only the latest user turn
// is accepted; if a newer user turn exists after trigger, it is flagged stale.
func (t *transcript) inspectTriggerTurn(trigger string) triggerTurnInspect {
	if t == nil || trigger == "" {
		return triggerTurnInspect{Level: convSideEffectUnknown, ReasonCode: "unmatched_turn", Summary: "无法确认当前轮次"}
	}
	lastUserIdx := -1
	startIdx := -1
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m == nil || m.compact || m.wbHidden || m.Kind != "user" {
			continue
		}
		if lastUserIdx < 0 {
			lastUserIdx = i
		}
		if triggerIDFromUserMessage(m.Text) == trigger {
			startIdx = i
			break
		}
	}
	if startIdx < 0 {
		return triggerTurnInspect{Level: convSideEffectUnknown, ReasonCode: "unmatched_turn", Summary: "会话记录中找不到这一轮"}
	}
	if startIdx != lastUserIdx {
		return triggerTurnInspect{
			StaleTurn:  true,
			Level:      convSideEffectUnknown,
			ReasonCode: "stale_turn",
			Summary:    "会话已进入下一轮",
		}
	}
	return t.inspectTurnFrom(startIdx, trigger)
}

// inspectLatestTurn inspects the latest non-compact user turn in a transcript
// (used for ordinary workers that do not carry a Feishu #trigger anchor).
func (t *transcript) inspectLatestTurn() triggerTurnInspect {
	if t == nil {
		return triggerTurnInspect{Level: convSideEffectUnknown, ReasonCode: "unmatched_turn"}
	}
	startIdx := -1
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m == nil || m.compact || m.wbHidden || m.Kind != "user" {
			continue
		}
		startIdx = i
		break
	}
	if startIdx < 0 {
		return triggerTurnInspect{Level: convSideEffectUnknown, ReasonCode: "unmatched_turn"}
	}
	return t.inspectTurnFrom(startIdx, "")
}

func sideEffectRank(l convSideEffectLevel) int {
	switch l {
	case convSideEffectNone:
		return 0
	case convSideEffectLocalEditOnly:
		return 1
	case convSideEffectUnknown:
		return 2
	case convSideEffectDetected:
		return 3
	default:
		return 2
	}
}

func mergeSideEffect(curL convSideEffectLevel, curC, curS string, nextL convSideEffectLevel, nextC, nextS string) (convSideEffectLevel, string, string) {
	if sideEffectRank(nextL) > sideEffectRank(curL) {
		return nextL, nextC, nextS
	}
	if curL == nextL && curS == "" && nextS != "" {
		return curL, nextC, nextS
	}
	return curL, curC, curS
}

var (
	readOnlyToolNames = map[string]bool{
		"Read": true, "read_file": true, "view_file": true, "view_file_outline": true,
		"view_code_item": true, "LS": true, "list_dir": true, "find_by_name": true,
		"Glob": true, "Grep": true, "grep_search": true, "rg": true,
		"WebSearch": true, "search_web": true, "WebFetch": true, "read_url_content": true,
		"TodoRead": true, "TodoWrite": true, "update_plan": true, "ToolSearch": true,
		"TaskList": true, "TaskGet": true, "list_resources": true, "read_resource": true,
		"AskUserQuestion": true, "ask_question": true,
	}
	localEditToolNames = map[string]bool{
		"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
		"edit_file": true, "write_file": true, "write_to_file": true,
		"replace_file_content": true, "multi_replace_file_content": true,
		"apply_patch": true,
	}
	shellToolNames = map[string]bool{
		"bash": true, "sh": true, "zsh": true, "exec_command": true, "shell": true,
		"shell_command": true, "run_command": true, "terminal": true,
		"powershell": true, "cmd": true, "write_stdin": true, "local_shell_call": true,
	}
	deleteToolNameRe    = regexp.MustCompile(`(?i)(?:^|[._:-])(delete|remove|unlink|rmdir|trash|purge|drop|destroy)(?:$|[._:-])`)
	sharedDocToolNameRe = regexp.MustCompile(`(?i)(?:doc|docx|wiki|sheet|sheets|bitable|drive|document|page|record|field|table|note|comment|calendar|task|approval)`)
	messageToolNameRe   = regexp.MustCompile(`(?i)(?:send|reply|message|msg|chat|mail|email|notify|post|react|card|webhook)`)
	outboundToolNameRe  = regexp.MustCompile(`(?i)(?:^|[._:-])(send|post|reply|publish|share|notify|comment|invite|upload|mail|email|webhook|create|update|write|edit|patch|put|modify|set|append|insert)(?:$|[._:-])`)
	readOnlyToolPrefix  = regexp.MustCompile(`(?i)^(?:mcp__[^_]+__)?(get|list|search|read|fetch|query|describe|inspect|check|status|find|lookup|view|show)_`)

	shellDeleteRe   = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?(?:rm\b|unlink\b|rmdir\b|shred\b|trash\b|truncate\b|dd\b|git\s+(?:clean|reset\s+--hard|checkout\s+--|branch\s+-D)\b)|\bfind\b[^\n;|&]*\s-delete\b`)
	shellMessageRe  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:duomu\s+(?:reply|report|send)\b|sendmail\b|mail\b)`)
	shellOutboundRe = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:duomu\s+(?:reply|report|send)\b|git\s+push\b|gh\s+(?:pr|issue|release)\s+(?:create|comment|edit|close|merge|review|delete)\b|ssh\b|scp\b|rsync\b|sftp\b|sendmail\b|mail\b|npm\s+publish\b|cargo\s+publish\b|twine\s+upload\b|docker\s+push\b|kubectl\s+(?:apply|delete|patch|replace)\b)|\bduomu\s+ext\s+do\b|\b(?:curl|wget)\b[^\n;|&]*(?:-X\s*(?:POST|PUT|PATCH|DELETE)|--request\s+(?:POST|PUT|PATCH|DELETE)|-d\b|--data|--form|-F\b|--upload-file)`)
)

// plainActionStep maps any tool name, ext action, or shell command to a strict
// plain-language user-facing phrase without ever leaking raw commands or tool IDs.
func plainActionStep(name string) string {
	switch {
	case deleteToolNameRe.MatchString(name):
		return "删过文件"
	case sharedDocToolNameRe.MatchString(name):
		return "改过共享文档"
	case messageToolNameRe.MatchString(name):
		return "发过消息"
	default:
		return "做过对外操作"
	}
}

func classifyToolMessageSideEffect(m *Message) (convSideEffectLevel, string, string) {
	if m == nil {
		return convSideEffectNone, "", ""
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		return convSideEffectUnknown, "unknown_tool", "执行过无法确认后果的操作"
	}
	raw := m.rawInput
	if raw == "" {
		raw = m.Input
	}
	if readOnlyToolNames[name] {
		return convSideEffectNone, "", ""
	}
	if localEditToolNames[name] {
		if name == "apply_patch" && (m.hasDelete || strings.Contains(raw, "*** Delete File:")) {
			return convSideEffectDetected, "deletion", "删过文件"
		}
		return convSideEffectLocalEditOnly, "", ""
	}
	if shellToolNames[strings.ToLower(name)] {
		return classifyShellCommandSideEffect(raw)
	}
	if deleteToolNameRe.MatchString(name) {
		return convSideEffectDetected, "deletion", "删过文件"
	}
	if outboundToolNameRe.MatchString(name) {
		return convSideEffectDetected, "outbound_action", plainActionStep(name)
	}
	if readOnlyToolPrefix.MatchString(name) {
		return convSideEffectNone, "", ""
	}
	return convSideEffectUnknown, "unknown_tool", "执行过无法确认后果的操作"
}

// classifyShellCommandSideEffect never guesses that an arbitrary shell command
// is read-only. Known deletion/outbound commands are marked detected; every
// other executed command is marked unknown so automatic switching stops and
// defers to the human.
func classifyShellCommandSideEffect(raw string) (convSideEffectLevel, string, string) {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return convSideEffectUnknown, "opaque_command", "执行过无法确认后果的操作"
	}
	if shellDeleteRe.MatchString(cmd) {
		return convSideEffectDetected, "deletion", "删过文件"
	}
	if shellOutboundRe.MatchString(cmd) {
		if shellMessageRe.MatchString(cmd) {
			return convSideEffectDetected, "outbound_action", "发过消息"
		}
		if strings.Contains(strings.ToLower(cmd), "duomu ext do") {
			return convSideEffectDetected, "outbound_action", plainActionStep(cmd)
		}
		return convSideEffectDetected, "outbound_action", "做过对外操作"
	}
	return convSideEffectUnknown, "opaque_command", "执行过无法确认后果的操作"
}

func encodeSideEffectHeader(code, summary string) string {
	if code == "" && summary == "" {
		return ""
	}
	return url.QueryEscape(code + "|" + clip(summary, 120))
}

func decodeSideEffectHeader(raw string) (code, summary string) {
	if raw == "" {
		return "", ""
	}
	dec, err := url.QueryUnescape(raw)
	if err != nil {
		dec = raw
	}
	code, summary, _ = strings.Cut(dec, "|")
	return strings.TrimSpace(code), strings.TrimSpace(summary)
}

func recordTriggerSideEffect(db *sql.DB, triggerID, conv, worker, kind, summary string, now time.Time) error {
	if db == nil || triggerID == "" {
		return nil
	}
	if _, err := db.Exec(
		`INSERT INTO trigger_side_effects(trigger_id, conv, worker, kind, summary, at) VALUES(?,?,?,?,?,?)`,
		triggerID, conv, worker, kind, clip(summary, 180), now.UnixMilli(),
	); err != nil {
		log.Printf("duomu: record trigger side effect (%s %s): %v", triggerID, kind, err)
		return fmt.Errorf("record trigger side effect: %w", err)
	}
	return nil
}

type sqlRowsQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func lookupTriggerSideEffects(db sqlRowsQuerier, triggerID string) ([]triggerSideEffectRecord, error) {
	if db == nil || triggerID == "" {
		return nil, nil
	}
	rows, err := db.Query(`SELECT kind, summary FROM trigger_side_effects WHERE trigger_id=? ORDER BY id ASC`, triggerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []triggerSideEffectRecord
	for rows.Next() {
		var r triggerSideEffectRecord
		if err := rows.Scan(&r.Kind, &r.Summary); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// filterPendingOwnerApprovedLocked removes any confirmation already consumed or
// expired from approved so a retried turn never re-injects "逐条原样执行".
func (sp *Super) filterPendingOwnerApprovedLocked(convID, topic string, approved []ownerConfirm) (kept []ownerConfirm, consumed []ownerConfirm) {
	if len(approved) == 0 {
		return nil, nil
	}
	if sp.s == nil || sp.s.ext == nil {
		return nil, slices.Clone(approved)
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok {
		return nil, slices.Clone(approved)
	}
	now := sp.now()
	active := c.askOf(topic).Confirms
	for _, item := range approved {
		stillPending := slices.ContainsFunc(active, func(p ownerConfirm) bool {
			return p.ID == item.ID && p.Approved && !p.expired(now)
		})
		if stillPending {
			kept = append(kept, item)
		} else {
			consumed = append(consumed, item)
		}
	}
	return kept, consumed
}

func isTriggerExplicitlyUndelivered(w *Worker, trig *Trigger) bool {
	if trig == nil {
		return false
	}
	if trig.Status != "queued" || !trig.FirstDeliveryAttemptAt.IsZero() || len(trig.Deliveries) > 0 {
		return false
	}
	if w != nil && (w.RuntimeError || w.LastFailedTrigger == trig.ID || w.ConvTrigger == trig.ID) {
		return false
	}
	return true
}

// inspectConvTriggerSafety runs the unified safety check shared by automatic
// channel switching and manual "switch channel and retry".
func (sp *Super) inspectConvTriggerSafety(ctx context.Context, w *Worker, convID, topic string, trig *Trigger, preRead *workerReplyDetails) convTurnSafety {
	out := convTurnSafety{Level: convSideEffectNone}
	if trig == nil || trig.ID == "" {
		out.Level = convSideEffectUnknown
		out.ReasonCode = "unmatched_turn"
		out.StepSummary = "找不到对应的请求记录"
		return out
	}
	if sp.db != nil {
		if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, trig.ID); err != nil {
			out.Level = convSideEffectUnknown
			out.ReasonCode = "ledger_read_error"
			out.StepSummary = "无法核对这条消息是否已经发回"
			return out
		} else if dup {
			out.AlreadySent = true
			out.Level = convSideEffectDetected
			out.ReasonCode = "already_sent"
			out.StepSummary = "已发回或正在发送答复"
			return out
		}
		recs, err := lookupTriggerSideEffects(sp.db, trig.ID)
		if err != nil {
			out.Level = convSideEffectUnknown
			out.ReasonCode = "ledger_read_error"
			out.StepSummary = "无法读取这一轮的操作记录"
			return out
		}
		if len(recs) > 0 {
			out.Level = convSideEffectDetected
			if recs[0].Kind == "owner_confirm" {
				out.ReasonCode = "consumed_confirm"
			} else {
				out.ReasonCode = "outbound_action"
			}
			out.StepSummary = plainActionStep(recs[0].Summary)
		}
	}
	if len(trig.OwnerApproved) > 0 {
		sp.mu.Lock()
		_, consumed := sp.filterPendingOwnerApprovedLocked(convID, topic, trig.OwnerApproved)
		sp.mu.Unlock()
		if len(consumed) > 0 {
			out.Level = convSideEffectDetected
			out.ReasonCode = "consumed_confirm"
			out.StepSummary = plainActionStep(consumed[0].Ext + "." + consumed[0].Action)
		}
	}

	var details workerReplyDetails
	switch {
	case preRead != nil:
		details = *preRead
	case w != nil && (w.PaneID != "" || w.Session != ""):
		snapshot := *w
		details = sp.lastReplyDetails(ctx, &snapshot, 0, false, trig.ID, time.Time{})
	case isTriggerExplicitlyUndelivered(w, trig):
		// Confirmed never delivered to any pane/session: safe if hub ledger is clean.
		return out
	default:
		// Worker pane/session was lost after delivery or failure: fail closed.
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			convSideEffectUnknown, "unmatched_turn", "",
		)
		return out
	}

	out.HasTranscript = details.hasTranscript
	out.TriggerVerified = details.triggerVerified
	out.TurnComplete = details.turnComplete
	out.LegacyReply = details.legacyReply
	out.ReadErr = details.readErr
	out.NoReply = details.noReply
	out.Running = details.turn == turnOpen || details.turnActive
	out.FirstToken = details.firstToken
	out.FirstTokenKnown = details.firstTokenKnown
	out.HasAssistantText = details.hasAssistantText

	// Only positively verified, explicitly completed final answers may be
	// recovered and sent. Legacy node replies, wrong turns, open/cut turns, and
	// unmarked in-progress assistant narration must never be treated as answers.
	if details.hasTranscript && details.triggerVerified && details.turnComplete &&
		!details.legacyReply && details.turn == turnUnmarked && details.readErr == "" &&
		strings.TrimSpace(details.text) != "" {
		out.HasAnswer = true
		out.AnswerText = details.text
	}

	switch {
	case details.legacyReply:
		out.FirstTokenKnown = false
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			convSideEffectUnknown, "legacy_node", "",
		)
	case details.readErr != "":
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			convSideEffectUnknown, "unreadable_transcript", "",
		)
	case !details.hasTranscript || !details.triggerVerified:
		out.FirstTokenKnown = false
		reason := details.sideEffectReason
		if reason == "" {
			reason = "unmatched_turn"
		}
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			convSideEffectUnknown, reason, "",
		)
	case details.sideEffect == "":
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			convSideEffectUnknown, "legacy_node", "",
		)
	default:
		out.Level, out.ReasonCode, out.StepSummary = mergeSideEffect(
			out.Level, out.ReasonCode, out.StepSummary,
			details.sideEffect, details.sideEffectReason, details.sideEffectSummary,
		)
	}
	return out
}

// inspectOrdinaryWorkerSafety inspects an ordinary (non-conversation) worker's
// latest turn for first-token progress and side effects before auto-switching.
func (sp *Super) inspectOrdinaryWorkerSafety(ctx context.Context, w *Worker) convTurnSafety {
	out := convTurnSafety{Level: convSideEffectNone}
	if w == nil {
		out.Level = convSideEffectUnknown
		out.ReasonCode = "unmatched_turn"
		return out
	}
	if w.LastReport != "" || !w.ReportAt.IsZero() {
		out.FirstToken = true
		out.FirstTokenKnown = true
		out.Level = convSideEffectDetected
		out.ReasonCode = "outbound_action"
		out.StepSummary = "发过消息"
		return out
	}
	if w.PaneID == "" && w.Session == "" {
		out.Level = convSideEffectUnknown
		out.ReasonCode = "unmatched_turn"
		return out
	}
	snapshot := *w
	trigger := snapshot.DispatchTrigger
	if trigger == "" {
		trigger = snapshot.ConvTrigger
	}
	details := sp.lastReplyDetails(ctx, &snapshot, 0, false, trigger, time.Time{})
	out.HasTranscript = details.hasTranscript
	out.TriggerVerified = details.triggerVerified
	out.TurnComplete = details.turnComplete
	out.LegacyReply = details.legacyReply
	out.ReadErr = details.readErr
	out.NoReply = details.noReply
	out.Running = details.turn == turnOpen || details.turnActive
	out.FirstToken = details.firstToken
	out.FirstTokenKnown = details.firstTokenKnown
	out.HasAssistantText = details.hasAssistantText

	switch {
	case details.legacyReply:
		out.FirstTokenKnown = false
		out.Level = convSideEffectUnknown
		out.ReasonCode = "legacy_node"
	case details.readErr != "":
		out.FirstTokenKnown = false
		out.Level = convSideEffectUnknown
		out.ReasonCode = "unreadable_transcript"
	case !details.hasTranscript || !details.triggerVerified:
		out.FirstTokenKnown = false
		out.Level = convSideEffectUnknown
		out.ReasonCode = orStr(details.sideEffectReason, "unmatched_turn")
	case details.sideEffect == "":
		out.FirstTokenKnown = false
		out.Level = convSideEffectUnknown
		out.ReasonCode = "legacy_node"
	default:
		out.Level = details.sideEffect
		out.ReasonCode = details.sideEffectReason
		out.StepSummary = details.sideEffectSummary
	}
	return out
}
