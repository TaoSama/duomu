package duomu

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Sending answers back (extensions/README.md §3.5, §4): each send gets a ref,
// is stored before it goes out, and is retried with the same ref only while
// the extension could not be reached; the extension makes a ref go out at
// most once. An answer carries the footer.

const outboxGiveUp = time.Hour

// runInfo supplies the footer with information about the answering turn.
type runInfo struct {
	Agent, Model, Effort, Machine, Worker, Ctx string
	StartedAt                                  time.Time
}

var (
	footerVarRe   = regexp.MustCompile(`\{[a-z]+\}`)
	footerBreakRe = regexp.MustCompile(`\s*[\n\v\f\r\x1c-\x1e\x{85}\x{2028}\x{2029}]\s*`)
)

// renderFooter fills the template; unknown {names} stay as written.
func renderFooter(tpl string, vars map[string]string) string {
	return footerVarRe.ReplaceAllStringFunc(tpl, func(k string) string {
		if v, ok := vars[strings.Trim(k, "{}")]; ok {
			return v
		}
		return k
	})
}

// footerPrefix is the template's fixed start, which marks Duomu's own sends.
func footerPrefix(tpl string) string {
	if i := strings.IndexByte(tpl, '{'); i >= 0 {
		tpl = tpl[:i]
	}
	if len([]rune(strings.TrimSpace(tpl))) < 2 {
		return "" // too short to tell an answer from a message
	}
	return tpl
}

// knownFooterAgentSet returns Duomu's real engine display labels so built-in
// footer matching only accepts actual engine names (never arbitrary prose).
func knownFooterAgentSet() map[string]struct{} {
	set := map[string]struct{}{"固定回复": {}}
	for _, name := range agentNames {
		if n := strings.TrimSpace(name); n != "" {
			set[n] = struct{}{}
		}
	}
	return set
}

var (
	builtinFooterHeads = map[string]struct{}{
		"🤖 AI 代答，仅供参考":   {},
		docEchoMarker:       {},
		docActionEchoMarker: {},
		"AI 代发（Collie）":     {},
	}
	footerElapsedRe = regexp.MustCompile(`^(?:[0-9]+秒|[0-9]+分(?:[0-9]+秒)?|[0-9]+小时[0-9]+分|—)$`)
	// Strict known model full names only: closed allowlist of real model tier
	// suffixes (never matches free-form words like "GPT-5 migration plan" or
	// non-ASCII prose like "GPT-5 下周上线").
	footerKnownModelRe = regexp.MustCompile(`^(?:(?:Opus|Sonnet|Haiku)(?: [0-9]+(?:\.[0-9]+)*)?|GPT-[0-9]+(?:\.[0-9]+)*(?: (?:Codex|Mini|Nano|Turbo|Pro|Max|Spark|Astra|Sol|Preview|High|Medium|Low|XHigh|Fast))?|Gemini [0-9]+(?:\.[0-9]+)*(?: (?:Pro|Flash|Ultra|Lite|Preview|Experimental|Neon|Carbon|Helium|Hydrogen|Argon|High|Medium|Low|XHigh|Minimal)){1,3}|o[134](?:-(?:mini|pro|high|medium|low))?|(?:claude|gpt|gemini)-[a-z0-9]+(?:[.-][a-z0-9]+)*)$`)
)

func isKnownFooterModel(seg string) bool {
	if seg == "小模型" {
		return true
	}
	return footerKnownModelRe.MatchString(seg)
}

func builtinFooterSlot(seg string) int {
	seg = strings.TrimSpace(seg)
	if seg == "" {
		return -1
	}
	if _, ok := knownFooterAgentSet()[seg]; ok {
		return 0 // {agent}
	}
	if isKnownFooterModel(seg) {
		return 1 // {model}
	}
	if footerElapsedRe.MatchString(seg) {
		return 2 // {elapsed}
	}
	return -1
}

// isBuiltinAIFooterLine reports whether a plain last line is one of Duomu's
// built-in fixed AI footer formats (exact built-in phrase, or "🤖 AI 代答，仅供参考"
// followed by ordered non-repeating ·-separated {agent}, {model}, {elapsed}
// segments). Never guesses from custom ExtFooter templates.
func isBuiltinAIFooterLine(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	if _, ok := builtinFooterHeads[line]; ok {
		return true
	}
	if !strings.Contains(line, "·") {
		return false
	}
	parts := strings.Split(line, "·")
	if len(parts) < 2 || len(parts) > 4 {
		return false
	}
	if strings.TrimSpace(parts[0]) != "🤖 AI 代答，仅供参考" {
		return false
	}
	lastSlot := -1
	for _, p := range parts[1:] {
		slot := builtinFooterSlot(p)
		if slot <= lastSlot {
			return false
		}
		lastSlot = slot
	}
	return true
}

var (
	emptyFooterParensRe = regexp.MustCompile(`\(\s*\)|（\s*）`)
	footerAnySepTokenRe = regexp.MustCompile(`[ \t]*(?:·|•|\|)[ \t]*`)
)

// renderFooterCompact fills known placeholders from vars while omitting any
// empty placeholder together with its adjacent separator so missing metadata
// never produces "助手未知 · 模型未知 · —". Non-empty segments, custom separators
// (e.g. "{agent}|{model}"), and intentional whitespace (e.g. double spaces) are
// preserved verbatim.
func renderFooterCompact(tpl string, vars map[string]string) string {
	renderSegment := func(seg string) (string, bool) {
		locs := footerVarRe.FindAllStringIndex(seg, -1)
		if len(locs) == 0 {
			return seg, strings.TrimSpace(seg) != ""
		}
		hadEmptyKnown := false
		hadNonEmptyKnown := false
		var b strings.Builder
		pos := 0
		for _, loc := range locs {
			b.WriteString(seg[pos:loc[0]])
			token := seg[loc[0]:loc[1]]
			name := strings.Trim(token, "{}")
			v, ok := vars[name]
			if !ok {
				b.WriteString(token) // keep unknown {names} literal
			} else if v != "" {
				hadNonEmptyKnown = true
				b.WriteString(v)
			} else {
				hadEmptyKnown = true
			}
			pos = loc[1]
		}
		b.WriteString(seg[pos:])
		replaced := b.String()
		if !hadEmptyKnown {
			return replaced, strings.TrimSpace(replaced) != ""
		}
		cleaned := emptyFooterParensRe.ReplaceAllString(replaced, "")
		if !hadNonEmptyKnown && strings.TrimSpace(cleaned) == "" {
			return "", false
		}
		// Only remove whitespace left dangling at the exact site of an omitted
		// placeholder, preserving intentional spacing elsewhere in static text.
		var trimmed strings.Builder
		pos = 0
		for _, loc := range locs {
			before := seg[pos:loc[0]]
			token := seg[loc[0]:loc[1]]
			name := strings.Trim(token, "{}")
			v, ok := vars[name]
			if !ok {
				trimmed.WriteString(before)
				trimmed.WriteString(token)
			} else if v != "" {
				trimmed.WriteString(before)
				trimmed.WriteString(v)
			} else {
				// Empty placeholder: drop leading space if at end or followed by space.
				after := seg[loc[1]:]
				if strings.TrimSpace(after) == "" || strings.HasPrefix(after, " ") || strings.HasPrefix(after, "\t") {
					before = strings.TrimRight(before, " \t")
				}
				trimmed.WriteString(before)
			}
			pos = loc[1]
		}
		tail := seg[pos:]
		if trimmed.Len() == 0 {
			tail = strings.TrimLeft(tail, " \t")
		}
		trimmed.WriteString(tail)
		out := emptyFooterParensRe.ReplaceAllString(trimmed.String(), "")
		if strings.TrimSpace(out) == "" {
			return "", false
		}
		return out, true
	}

	// Split on each structured separator token ("·", "•", "|") in place,
	// preserving every separator's exact surrounding whitespace even when a
	// template mixes multiple separator characters (e.g. "{agent}|{effort} · {model}").
	if locs := footerAnySepTokenRe.FindAllStringIndex(tpl, -1); len(locs) > 0 {
		segs := make([]string, 0, len(locs)+1)
		seps := make([]string, 0, len(locs))
		pos := 0
		for _, loc := range locs {
			segs = append(segs, tpl[pos:loc[0]])
			seps = append(seps, tpl[loc[0]:loc[1]])
			pos = loc[1]
		}
		segs = append(segs, tpl[pos:])

		var out strings.Builder
		keptAny := false
		for i, seg := range segs {
			rendered, ok := renderSegment(seg)
			if !ok {
				continue
			}
			if keptAny {
				out.WriteString(seps[i-1])
			}
			out.WriteString(rendered)
			keptAny = true
		}
		return out.String()
	}
	out, _ := renderSegment(tpl)
	return out
}

// renderExtFooter builds the rendered AI footer for ext using the configured
// ExtFooter template (falling back to defaultFooter) and run metadata.
// Returns "" when the extension suppresses footers (NoFooter).
func (h *extHost) renderExtFooter(ext string, ri runInfo, by string, started time.Time) string {
	if h == nil || h.extNoFooter(ext) {
		return ""
	}
	return h.renderExtFooterWithTemplate(ext, h.footer(), ri, by, started)
}

func (h *extHost) renderExtFooterWithTemplate(ext, tpl string, ri runInfo, by string, started time.Time) string {
	now := time.Now()
	if h != nil && h.sp != nil {
		now = h.sp.now()
	}
	elapsed := ""
	if !started.IsZero() && now.Sub(started) >= 0 {
		elapsed = elapsedText(now.Sub(started))
	}
	vars := map[string]string{
		"agent":   strings.TrimSpace(ri.Agent),
		"model":   strings.TrimSpace(ri.Model),
		"effort":  strings.TrimSpace(ri.Effort),
		"machine": strings.TrimSpace(ri.Machine),
		"worker":  strings.TrimSpace(ri.Worker),
		"ctx":     strings.TrimSpace(ri.Ctx),
		"time":    now.Format("15:04"),
		"by":      strings.TrimSpace(by),
		"elapsed": elapsed,
	}
	if h != nil && h.rainbowFooter(ext) {
		for k, v := range vars {
			vars[k] = footerBreakRe.ReplaceAllString(v, " ")
		}
	}
	return renderFooterCompact(tpl, vars)
}

// rainbowFooter reports whether ext colors its footers. Each footer line is
// then drawn on its own, so a value must not add lines the template lacks.
// It is also called with sp.mu held, hence not h.setting.
func (h *extHost) rainbowFooter(ext string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settingLocked(ext).Config["footer_color"] == "rainbow"
}

// askedBy is who asked for the answer to t: for a watched message, its sender.
func (t *Trigger) askedBy() string {
	if t.WatchOriginSource != "" && t.WatchOriginSender != "" {
		return t.WatchOriginSender
	}
	return t.From
}

// workerReplyRun is the run behind a worker's report t.
func (t *Trigger) workerReplyRun() runInfo {
	if t.LarkReplyRun != nil {
		return *t.LarkReplyRun
	}
	return runInfo{Worker: t.Ref}
}

func elapsedText(d time.Duration) string {
	if d < 0 {
		return "—"
	}
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d秒", s)
	case s < 3600:
		if s%60 == 0 {
			return fmt.Sprintf("%d分", s/60)
		}
		return fmt.Sprintf("%d分%d秒", s/60, s%60)
	}
	return fmt.Sprintf("%d小时%d分", s/3600, s%3600/60)
}

func newRef() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "o" + hex.EncodeToString(b), nil
}

// sendOut sends a dedicated worker's reply to its conversation.
func (h *extHost) sendOut(thread, text, kind string, ri runInfo, trig string) (*OutboxItem, error) {
	return h.sendOutMessage(thread, text, kind, ri, trig, nil, nil)
}

// sendFile is a picture or file to send: in the request (Data, base64), or
// uploaded ahead with `duomu reply --file` (ID, ext_links.go).
type sendFile struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Data string `json:"data,omitempty"`
	ID   string `json:"id,omitempty"`
}

// sendOutFiles also sends pictures and files; they wait on the hub's disk
// with the send, so a retry has them. A file too big to go through the
// extension goes as a download link: in the text, before the footer, or as
// the result's link.
func (h *extHost) sendOutFiles(thread, text, kind string, ri runInfo, trig string, files []sendFile) (*OutboxItem, error) {
	return h.sendOutMessage(thread, text, kind, ri, trig, files, nil)
}

type progressMode struct {
	kind         progressKind
	quotaAttempt *uint64
}

type progressKind uint8

const (
	progressNone progressKind = iota
	progressAuto
	progressNoAnswer
	progressOutcome // what came of the calls the owner approved, while the task goes on
	progressCapacityWait
	progressCapacityTerminal
)

func (h *extHost) sendOutMessage(thread, text, kind string, ri runInfo, trig string, files []sendFile, resolveRun func() runInfo) (*OutboxItem, error) {
	o, _, _, err := h.sendOutMessageInternal(thread, text, kind, ri, trig, files, resolveRun, nil, "", 0, progressMode{})
	return o, err
}

func (h *extHost) sendOutAutoProgress(thread, text, trig string) (*OutboxItem, bool, error) {
	o, reused, _, err := h.sendOutMessageInternal(thread, text, extproto.KindProgress, runInfo{}, trig, nil, nil, nil, "", 0, progressMode{kind: progressAuto})
	return o, reused, err
}

// replySettleWait bounds how long `duomu reply` waits for its send's first
// attempt; it stays under the CLI's 30-second request deadline.
const replySettleWait = 20 * time.Second

// replyOutcome is the answer to `duomu reply` on an extension thread: a
// send the extension refused is an error, and anything not sent yet says
// so with what happens next.
func replyOutcome(o *OutboxItem) (int, map[string]any) {
	resp := map[string]any{"sent": o.Ref, "state": o.State}
	switch o.State {
	case extproto.DeliveryFailed, extproto.DeliveryExpired:
		resp["error"] = fmt.Sprintf("发送失败（%s）：%s。这条没有发出，按原因改好后重新回复", o.Ref, o.Reason)
		return http.StatusBadGateway, resp
	case extproto.DeliverySent:
		resp["ok"] = true
	case extproto.DeliveryDeferred:
		resp["deferred"] = true
		resp["reason"] = o.Reason
		resp["hint"] = "已排队还没送达，条件满足后自动发出，不要重发"
	case extproto.DeliveryUncertain:
		resp["uncertain"] = true
		resp["reason"] = o.Reason
		resp["hint"] = "不确定是否送达，不要重发，先问对方有没有收到"
	default:
		resp["ok"] = true
		resp["hint"] = "仍在发送，结果见收件箱"
	}
	return http.StatusOK, resp
}

// sendOutMessageWithWake queues the send and starts its first attempt. With
// settle > 0 it waits that long for the attempt and returns the send as it
// then stands, so a rejected send can be reported to the caller.
func (h *extHost) sendOutMessageWithWake(thread, text, kind string, ri runInfo, trig string, files []sendFile, resolveRun func() runInfo, wakePlan *replyWakePlan, wakeOwner string, settle time.Duration) (*OutboxItem, *Timer, error) {
	o, _, wakeTimer, err := h.sendOutMessageInternal(thread, text, kind, ri, trig, files, resolveRun, wakePlan, wakeOwner, settle, progressMode{})
	return o, wakeTimer, err
}

func (h *extHost) sendOutMessageInternal(thread, text, kind string, ri runInfo, trig string, files []sendFile, resolveRun func() runInfo, wakePlan *replyWakePlan, wakeOwner string, settle time.Duration, progress progressMode) (*OutboxItem, bool, *Timer, error) {
	_, convID, ok := channelOf(thread)
	if !ok {
		return nil, false, nil, fmt.Errorf("%s is not an extension conversation", thread)
	}
	conv, ok := h.store.conv(convID)
	if !ok {
		return nil, false, nil, fmt.Errorf("no conversation %s", convID)
	}
	topic := topicOf(thread)
	ask := conv.askOf(topic)
	if conv.Ext == larkxID {
		ask = ConvAsk{AskMsg: topic}
	}
	var anchorErr error
	var docRoute *larkDocReplyRoute
	var watchRuleID, watchMsgKey, watchReplyKind, watchDeliveryGroup string
	var watchOriginRootID, watchOriginTopic string
	var watchOriginAt time.Time
	watchNoAIFooter := false
	workerRequest := false // passes on a worker report or a timer
	fromWorker := false
	var t, report *Trigger
	var lookupErr error
	anchored, silent := false, false
	if trig != "" && (kind == extproto.KindAnswer || kind == extproto.KindProgress || kind == extproto.KindResult) {
		h.sp.mu.Lock()
		t, lookupErr = h.sp.deliveryTriggerLocked(trig)
		anchored = kind != extproto.KindResult || isLarkExtension(conv.Ext) || lookupErr != nil
		if t != nil && t.DraftRequest != nil {
			anchored = true
			if kind == extproto.KindResult {
				kind = extproto.KindAnswer
			}
			trig = t.DraftRequest.ID
			t, lookupErr = h.sp.deliveryTriggerLocked(trig)
		}
		if anchored && isLarkExtension(conv.Ext) && t != nil && (t.Source == "worker" || t.Source == "timer") && t.LarkRequestTrigger != "" {
			report = t
			trig = report.LarkRequestTrigger
			t, lookupErr = h.sp.deliveryTriggerLocked(trig)
		}
		silent = anchored && t.draftSilences(conv)
		h.sp.mu.Unlock()
	}
	if silent {
		return nil, false, nil, errDraftToMain
	}
	if anchored {
		switch {
		case lookupErr != nil:
			anchorErr = lookupErr
		case t == nil || t.effectiveExtThread() != thread:
			anchorErr = fmt.Errorf("request %s is outside this conversation", trig)
		case isLarkExtension(conv.Ext) && t.Source == "timer" && t.WatchOriginSource == "":
			ask.AskMsg, ask.AskAt = "", t.At
			if kind != extproto.KindProgress {
				kind = extproto.KindResult
			}
		case t.effectiveExtSource() != extThreadPrefix+conv.Ext:
			anchorErr = fmt.Errorf("request %s is outside this conversation", trig)
		case t.Source == watchSource && t.WatchRuleID != "" && t.WatchReplyMode != "":
			if t.WatchReplyMode != watchReplyModeAuto || h.setting(conv.Ext).NoWrites {
				anchorErr = fmt.Errorf("该触发规则当前为人工审批模式（或扩展写入已关闭），请使用 --inbox --draft 起草回复待确认")
			} else {
				askMsg := t.Ref
				if t.WatchOriginSource != "" && t.WatchOriginMsgID != "" {
					askMsg = t.WatchOriginMsgID
				}
				ask.AskMsg, ask.AskAt = askMsg, t.At
				if conv.Ext == larkxID {
					ask.AskBy = t.askedBy()
				}
				watchRuleID, watchMsgKey, watchReplyKind = t.WatchRuleID, t.WatchMsgKey, watchReplyKindAuto
				watchOriginRootID = t.WatchOriginRootID
				watchOriginTopic = firstNonEmpty(t.WatchOriginTopic, topicOf(t.WatchOriginThread))
				watchOriginAt = t.watchLatestMsgAt()
				watchDeliveryGroup = t.WatchDeliveryGroup
				watchNoAIFooter = h.sp.resolveWatchNoAIFooter(t.WatchRuleID, t.WatchNoAIFooter)
				if isLarkExtension(conv.Ext) && kind != extproto.KindProgress {
					kind = extproto.KindAnswer
				}
			}
		default:
			if t.LarkRequest != nil {
				docRoute = t.LarkRequest.Doc
			}
			askMsg := t.Ref
			if t.WatchOriginSource != "" {
				askMsg = t.WatchOriginMsgID
			}
			watchNoAIFooter = t.OwnerNoFooter
			if len(t.OwnerResults) > 0 && h.store.recalled(conv.ID, askMsg) {
				askMsg = topic // nothing can answer it there any more, but the owner has to hear what ran
			}
			ask.AskMsg, ask.AskAt = askMsg, t.At
			if conv.Ext == larkxID {
				ask.AskBy = t.askedBy()
			}
			workerRequest = report != nil
			fromWorker = workerRequest && report.Source == "worker"
			if isLarkExtension(conv.Ext) && kind != extproto.KindProgress {
				kind = extproto.KindAnswer
				if fromWorker {
					ri = report.workerReplyRun()
				}
			}
		}
	}
	m := h.manifest(conv.Ext)
	capacity := progress.kind == progressCapacityWait || progress.kind == progressCapacityTerminal
	withFooter := (kind != extproto.KindProgress || progress.kind == progressOutcome || capacity) && (m == nil || !m.Contributes.Channel.NoFooter) && !watchNoAIFooter
	if withFooter && resolveRun != nil && !fromWorker && anchorErr == nil {
		ri = resolveRun()
	}
	imageOnly := conv.Ext == larkxID && len(files) > 0 && strings.TrimSpace(text) == ""
	var feedbackItems []duomuFeedback
	var malformedFeedback []string
	if conv.Ext == larkBotID {
		// Structured feedback blocks are host-side material: strip them
		// before the reply reaches the chat or the inbox history.
		text, feedbackItems, malformedFeedback = extractDuomuFeedback(text)
	}
	if text = strings.TrimSpace(text); text == "" && !imageOnly {
		text = "（这一轮没有文字回复）"
	}
	var confirmNote string
	var confirmIDs []string
	confirmTopic := topic
	if docRoute != nil {
		confirmTopic = docRoute.Comment
	}
	if conv.Ext == larkxID && kind == extproto.KindAnswer && anchorErr == nil && trig != "" {
		confirmNote, confirmIDs = h.ownerConfirmText(conv.askOf(confirmTopic), trig)
		told, said, err := h.toldAlready(t, text, confirmNote == "" && len(files) == 0 && wakePlan == nil)
		if err != nil || told != nil {
			return told, told != nil, nil, err
		}
		text = said
		if confirmNote != "" && docRoute == nil {
			text = strings.TrimSpace(text + "\n\n" + confirmNote)
		}
	}
	started := ask.AskAt
	if capacity {
		// Queue time is not model runtime. Omit elapsed from system notices.
		started = time.Time{}
	} else if conv.Ext == larkxID && !fromWorker && ri.StartedAt.After(started) {
		started = ri.StartedAt
	}
	ref, err := newRef()
	if err != nil {
		return nil, false, nil, err
	}
	o := &OutboxItem{
		Ref: ref, Conv: convID, Kind: kind, Trigger: trig, State: outPending, At: time.Now(),
		AutoProgress:    progress.kind == progressAuto,
		NoAnswer:        progress.kind == progressNoAnswer || progress.kind == progressCapacityTerminal,
		CapacityRequest: capacity,
		QuotaAttempt:    progress.quotaAttempt,
		WatchRuleID:     watchRuleID, WatchMsgKey: watchMsgKey, WatchReplyKind: watchReplyKind,
		WatchOriginRootID: watchOriginRootID, WatchOriginTopic: watchOriginTopic, WatchOriginAt: watchOriginAt,
		WatchDeliveryGroup: watchDeliveryGroup,
		Feedback:           feedbackItems, MalformedFeedback: malformedFeedback,
	}
	if workerRequest {
		o.Report = report.ID
	}
	footer := ""
	if withFooter {
		footer = h.renderExtFooter(conv.Ext, ri, ask.AskBy, started)
	}
	if conv.Kind == "doc" {
		if wakePlan != nil {
			return nil, false, nil, fmt.Errorf("文档评论暂不支持 wake_timeout")
		}
		if anchorErr != nil {
			return nil, false, nil, anchorErr
		}
		if docRoute == nil || (topic != "" && docRoute.Comment != topic) || kind != extproto.KindAnswer || len(files) != 0 {
			return nil, false, nil, fmt.Errorf("文档评论只接受原请求的纯文字回答")
		}
		docOut, docErr := h.queueDocReply(conv, o, docRoute, text, confirmNote, footer, settle)
		if docErr == nil {
			h.markOwnerConfirmsShown(convID, confirmTopic, docOut.Ref, ri, confirmIDs)
		}
		return docOut, false, nil, docErr
	}
	if err := h.checkLarkSend(conv, o, true, text, footer); err != nil {
		return nil, false, nil, err
	}
	for _, f := range files {
		if err := h.checkLarkSend(conv, o, true, f.Name); err != nil {
			return nil, false, nil, err
		}
	}
	if anchorErr != nil {
		return nil, false, nil, anchorErr
	}
	if len(files) > 0 {
		if conv.Ext == larkBotID && conv.Kind == chatGroup {
			return nil, false, nil, fmt.Errorf("飞书机器人群聊只允许发送文字")
		}
		if m == nil || !m.has(capSend) {
			return nil, false, nil, fmt.Errorf("%s 只能发文字", conv.Ext)
		}
		if conv.Ext == larkxID {
			if !m.has(capSendImages) {
				return nil, false, nil, fmt.Errorf("当前飞书扩展版本只支持文字，请更新后发送图片")
			}
			if err := h.validateLarkMedia(files, m.has(capSendFiles)); err != nil {
				return nil, false, nil, err
			}
		}
		var links []string
		for i, f := range files {
			of, err := h.keepFile(o, i, f)
			if err != nil {
				h.dropUnsentOutboxFiles(ref)
				return nil, false, nil, fmt.Errorf("file %d: %v", i+1, err)
			}
			if of.Link != "" {
				links = append(links, of.Name+"："+of.Link)
			}
			o.Files = append(o.Files, of)
		}
		if len(links) > 0 && kind != extproto.KindResult {
			text += "\n\n" + bigFileLinkText(links)
		}
	}
	full := text
	if footer != "" {
		if full != "" {
			full += "\n\n"
		}
		full += footer
	}
	o.Text, o.Footer = full, footer
	if kind == extproto.KindAnswer || kind == extproto.KindProgress {
		o.ReplyTo = ask.AskMsg
	}
	if conv.Ext == larkxID && o.ReplyTo != "" {
		switch {
		case (workerRequest || progress.kind == progressOutcome || capacity) && conv.Kind == chatGroup && topic != "":
			o.ReplyMode = "comment"
		case workerRequest || conv.Kind != chatGroup:
			o.ReplyMode = "quote"
		}
	}
	saved, reused, wakeTimer, err := h.saveThreadReplyWithWake(o, thread, anchored, wakePlan, wakeOwner)
	if err != nil {
		if len(o.Files) > 0 {
			h.dropUnsentOutboxFiles(ref)
		}
		return nil, false, nil, err
	}
	if reused {
		return saved, true, wakeTimer, nil
	}
	h.markOwnerConfirmsShown(convID, confirmTopic, saved.Ref, ri, confirmIDs)
	display := full
	if imageOnly {
		text = inboxFilesSummary(files)
		display = text
		if footer != "" {
			display += "\n\n" + footer
		}
	}
	h.store.addMsg(InboxMsg{ID: "out:" + o.Ref, Conv: convID, At: o.At, Mine: true, Text: display, Ref: o.Ref})
	// The chat's last line is now Duomu's answer: the app keeps the echo of
	// our own send from Duomu, so nothing else would move the preview on.
	h.store.noteLatest(convID, o.At, inboxPreview(text, aiSender, false))
	// Feedback is not forwarded here: it rides the outbox item and reaches
	// chat:main only after the send path rechecks authorization and the group
	// reply is really delivered, so an offline-then-revoked reply can never
	// produce a feedback side effect.
	r := h.run(conv.Ext)
	if r == nil {
		return o, false, wakeTimer, nil
	}
	stored := h.startSend(r, o, settle)
	if wakeTimer != nil && (stored.State == extproto.DeliveryFailed || stored.State == extproto.DeliveryExpired) {
		// Nothing went out, so nothing will be answered: the caller replies
		// again and registers a fresh wake.
		if err := h.sp.dropTimer(wakeTimer.ID); err != nil {
			log.Printf("ext: drop wake timer %s of refused send %s: %v", wakeTimer.ID, o.Ref, err)
		} else {
			wakeTimer = nil
		}
	}
	return stored, false, wakeTimer, nil
}

// startSend makes the first attempt in the background. With settle > 0 it waits
// that long for the attempt and returns the send as it then stands.
func (h *extHost) startSend(r *extRun, o *OutboxItem, settle time.Duration) *OutboxItem {
	// The attempt works on its own copy: o is returned while it may still run.
	attempt := *o
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.trySend(r, &attempt)
	}()
	if settle <= 0 {
		return o
	}
	select {
	case <-done:
	case <-time.After(settle):
	}
	if stored := h.store.out(o.Ref); stored != nil {
		return stored
	}
	return o
}

// dropTimer deletes a timer whose purpose went away.
func (sp *Super) dropTimer(id string) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	i, _ := sp.timerByIDLocked(id)
	if i < 0 {
		return nil
	}
	if err := deleteTimerRow(sp.db, id); err != nil {
		return err
	}
	sp.st.Timers = append(sp.st.Timers[:i], sp.st.Timers[i+1:]...)
	sp.deletedTimers = append(sp.deletedTimers, id)
	sp.changed()
	return nil
}

// prepareFixedWatchReply builds and security-checks a fixed reply without
// publishing it. The caller holds sp.mu and persists the item with putOut in
// the same transaction as the watch hit, so a restart can recover the send.
func (h *extHost) prepareFixedWatchReply(rule ExtWatchRule, ev IngressEvent, cfg WatchSemanticConfig) (*OutboxItem, error) {
	if h == nil || h.store == nil {
		return nil, fmt.Errorf("extension host is unavailable")
	}
	conv, ok := h.store.conv(ev.ConvID)
	if !ok {
		return nil, fmt.Errorf("no conversation %s", ev.ConvID)
	}
	if h.setting(conv.Ext).NoWrites {
		return nil, errFixedReplyNeedsApproval
	}
	text := strings.TrimSpace(cfg.FixedReply)
	if text == "" {
		return nil, fmt.Errorf("固定回复内容为空")
	}
	noAIFooter := !cfg.includeAIFooter()
	m := h.manifest(conv.Ext)
	withFooter := (m == nil || !m.Contributes.Channel.NoFooter) && !noAIFooter
	footer := ""
	if withFooter {
		modelName := modelLabel(cfg.Model)
		if modelName == "" {
			modelName = "小模型"
		}
		who := strings.TrimSpace(ev.SenderName)
		if who == "" {
			who = strings.TrimSpace(ev.Sender)
		}
		footer = h.renderExtFooterWithTemplate(conv.Ext, h.footerLocked(),
			runInfo{Agent: "固定回复", Model: modelName, Effort: "默认"}, who, ev.At)
	}
	ref, err := newRef()
	if err != nil {
		return nil, err
	}
	o := &OutboxItem{
		Ref: ref, Conv: ev.ConvID, Kind: extproto.KindAnswer, State: outPending, At: time.Now(),
		WatchRuleID: rule.ID, WatchMsgKey: ev.MsgKey, WatchReplyKind: watchReplyKindAuto,
		WatchOriginRootID: ev.RootID, WatchOriginTopic: ev.Topic, WatchOriginAt: ev.At,
		WatchBotDedicated: ev.BotDedicated,
	}
	if ev.LarkReq != nil {
		req := *ev.LarkReq
		o.WatchLarkRequest = &req
	}
	// The caller holds sp.mu; defer the optional notification to
	// notifyFixedReplyCredential after that lock has been released.
	if err := h.checkLarkSend(conv, o, false, text, footer); err != nil {
		return o, err
	}
	full := text
	if footer != "" {
		full += "\n\n" + footer
	}
	o.Text, o.Footer = full, footer
	if ev.MsgID != "" {
		o.ReplyTo = ev.MsgID
	}
	if conv.Ext == larkxID && o.ReplyTo != "" && conv.Kind != chatGroup {
		o.ReplyMode = "quote"
	}
	return o, nil
}

// publishFixedWatchReply starts delivery only after the outbox row is durable.
func (h *extHost) publishFixedWatchReply(o *OutboxItem, text string) {
	conv, ok := h.store.conv(o.Conv)
	if !ok {
		log.Printf("ext: fixed reply conversation %s is unavailable", o.Conv)
		return
	}
	h.store.addMsg(InboxMsg{ID: "out:" + o.Ref, Conv: o.Conv, At: o.At, Mine: true, Text: o.Text, Ref: o.Ref})
	h.store.noteLatest(o.Conv, o.At, inboxPreview(text, aiSender, false))
	if r := h.run(conv.Ext); r != nil {
		go h.trySend(r, o)
	}
}

// notifyFixedReplyCredential preserves the existing visible credential-block
// event for callers that validated while holding sp.mu.
func (h *extHost) notifyFixedReplyCredential(ev IngressEvent, o *OutboxItem, err error) {
	if !errors.Is(err, errLarkCredential) {
		return
	}
	ref := ""
	if o != nil {
		ref = o.Ref
	}
	h.notifyCredentialBlocked(ev.ConvID, ref)
}

func (h *extHost) dropUnsentOutboxFiles(ref string) {
	if err := os.RemoveAll(filepath.Join(h.home, "ext-outbox", ref)); err != nil {
		log.Printf("ext: drop the files of an unsent %s: %v", ref, err)
	}
}

// keepFile puts file i of send o into the send's folder on the hub, and
// gives one too big to go through the extension its link.
func (h *extHost) keepFile(o *OutboxItem, i int, f sendFile) (OutFile, error) {
	dir := filepath.Join(h.home, "ext-outbox", o.Ref)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return OutFile{}, err
	}
	of := OutFile{Path: filepath.Join(dir, fmt.Sprintf("%d-%s", i, uploadName(f.Name))), Name: f.Name, Mime: f.Mime}
	var size int64
	if f.ID != "" {
		src, ok := h.stagedPath(f.ID)
		if !ok {
			return OutFile{}, fmt.Errorf("bad upload id")
		}
		if err := os.Rename(src, of.Path); err != nil {
			return OutFile{}, fmt.Errorf("the upload is gone (it waits %s): %v", stagedKeep, err)
		}
		fi, err := os.Stat(of.Path)
		if err != nil {
			return OutFile{}, err
		}
		size = fi.Size()
	} else {
		b, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			return OutFile{}, err
		}
		if err := os.WriteFile(of.Path, b, 0o600); err != nil {
			return OutFile{}, err
		}
		size = int64(len(b))
	}
	if size > extFileInlineMost {
		link, err := h.fileLink(o.Ref, i, o.At)
		if err != nil {
			return OutFile{}, err
		}
		of.Link = link
	}
	return of, nil
}

// delivered records what the extension says became of a send.
func (h *extHost) delivered(r *extRun, d extproto.Delivery) error {
	o, err := h.store.readOut(d.Ref)
	if err != nil {
		return err
	}
	if o == nil || o.Personal != nil || !strings.HasPrefix(o.Conv, r.man.ID+":") {
		return nil
	}
	o.State, o.Reason = d.State, d.Reason
	if d.MessageID != "" {
		o.MessageID = d.MessageID
	}
	if d.State != extproto.DeliveryDeferred {
		o.DoneAt = time.Now()
	}
	from := []string{outPending, extproto.DeliveryDeferred}
	if d.State == extproto.DeliverySent && o.WatchRuleID != "" {
		// The hub gives up deferred rule replies on its own, but the
		// extension may still deliver one; count it once it really went out.
		from = append(from, extproto.DeliveryExpired)
	}
	changed, err := h.settleOutboxTransition(o, from...)
	if err != nil {
		if cur, rerr := h.store.readOut(o.Ref); rerr == nil && cur != nil && cur.State == d.State {
			h.dispatchOutboxSettled(cur)
			if cur.State == extproto.DeliveryFailed || cur.State == extproto.DeliveryExpired {
				h.recordWatchReplyFailedIfNeeded(cur)
			}
			return nil
		}
		return err
	}
	if !changed {
		return nil
	}
	if d.State == extproto.DeliveryFailed || d.State == extproto.DeliveryExpired {
		h.recordWatchReplyFailedIfNeeded(o)
	}
	return nil
}

// editLarkProgress updates an existing larkx progress placeholder in place.
// Any failure or uncertain result is logged and ignored so progress updates
// never spam additional messages or block the worker turn.
func (h *extHost) editLarkProgress(convID, triggerID, progRef, msgID, text string) {
	if h == nil || h.store == nil || convID == "" || msgID == "" || text == "" {
		return
	}
	if _, busy := h.progressEdits.LoadOrStore(msgID, true); busy {
		return
	}
	defer h.progressEdits.Delete(msgID)

	conv, ok := h.store.conv(convID)
	if !ok || conv.Ext != larkxID || conv.Kind == "doc" {
		return
	}
	r := h.run(conv.Ext)
	if r == nil || !r.running() {
		return
	}
	if triggerID != "" {
		if h.sp != nil && !h.sp.isConvProgressTurnActive(convID, triggerID) {
			return
		}
		if allowed, err := h.larkxReplyAllowed(&OutboxItem{Conv: convID, Trigger: triggerID}); err != nil || !allowed {
			return
		}
	}
	reqID, err := newRef()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), larkProgressActionWait)
	defer cancel()
	var res extproto.ActionResult
	args := extproto.ActionsDo{
		Contribution: r.man.Contributes.Connector.ID,
		Name:         "edit_message",
		Args: map[string]any{
			"chat":       conv.Chat,
			"message_id": msgID,
			"text":       text,
			"ai_footer":  false,
		},
		RequestID: reqID,
	}
	if err := r.call(ctx, extproto.MActionsDo, args, &res); err != nil {
		log.Printf("ext %s: edit progress %s: %v", conv.Ext, msgID, err)
		return
	}
	if progRef != "" && (triggerID == "" || h.sp == nil || h.sp.isConvProgressTurnActive(convID, triggerID)) {
		h.store.updateMsgView(convID, "out:"+progRef, text, nil)
	}
}

func isUnknownLarkActionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return extproto.IsCode(err, extproto.ErrUnknownMethod) ||
		strings.Contains(msg, "未知的飞书收件箱操作") ||
		strings.Contains(msg, "未知的飞书操作")
}

func (h *extHost) queryLarkSendStatus(r *extRun, ref string) (extproto.SendStatusResult, error) {
	var res extproto.SendStatusResult
	if r == nil || !r.running() || ref == "" {
		return res, extproto.Errorf(extproto.ErrNotRunning, "extension is not running")
	}
	ctx, cancel := context.WithTimeout(context.Background(), larkProgressActionWait)
	defer cancel()
	req := extproto.SendStatusRequest{
		Contribution: r.man.Contributes.Connector.ID,
		Ref:          ref,
	}
	err := r.call(ctx, extproto.MChannelSendStatus, req, &res)
	return res, err
}

// verifyLarkProgressRecall checks an attempted recall using only read RPCs.
func (h *extHost) verifyLarkProgressRecall(r *extRun, conv InboxConv, progRef, msgID string) {
	ctx, cancel := context.WithTimeout(context.Background(), larkProgressActionWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	req := extproto.InboxLarkActionRequest{Action: "recall_status", ChatID: conv.Chat, MessageID: msgID}
	check := func() (bool, error) {
		started, err := h.store.beginProgressRecallCheck(conv.ID, msgID)
		if err != nil || !started {
			return false, err
		}
		return true, r.call(ctx, extproto.MInboxLarkAction, req, &res)
	}
	checked, err := check()
	if checked && isUnknownLarkActionErr(err) {
		// Older connectors can verify disappearance through read_message.
		req.Action = "read_message"
		_, err = check()
	}
	if err != nil && !extproto.IsCode(err, extproto.ErrMessageRecalled) && !extproto.IsCode(err, extproto.ErrMessageNotFound) {
		log.Printf("ext %s: verify progress recall %s: %v", conv.Ext, msgID, err)
		return
	}
	if extproto.IsCode(err, extproto.ErrMessageRecalled) || extproto.IsCode(err, extproto.ErrMessageNotFound) || res.RecallStatus == "recalled" {
		h.finishLarkProgressRecall(conv.ID, progRef, msgID)
	}
}

// recallLarkProgress retries only definite pre-write refusals. If the result
// is missing or ambiguous, subsequent attempts only verify the remote state.
func (h *extHost) recallLarkProgress(convID, progRef, msgID string) {
	if h == nil || h.store == nil || convID == "" || msgID == "" {
		return
	}
	conv, ok := h.store.conv(convID)
	if !ok || conv.Ext != larkxID || conv.Kind == "doc" {
		return
	}
	key := convID + "\x00" + msgID
	if _, busy := h.progressRecalling.LoadOrStore(key, true); busy {
		return
	}
	defer h.progressRecalling.Delete(key)

	todo, err := h.store.progressRecallTodo(convID, msgID)
	if err != nil {
		log.Printf("ext %s: read progress recall %s: %v", conv.Ext, msgID, err)
		return
	}
	if todo == nil || todo.State == progressRecallStateExhausted {
		return
	}
	if progRef == "" {
		progRef = todo.Ref
	}
	if progRef != "" {
		stored, err := h.store.readOut(progRef)
		if err != nil {
			log.Printf("ext %s: read progress %s: %v", conv.Ext, progRef, err)
			return
		}
		if stored != nil && stored.ProgressRecalled {
			h.finishLarkProgressRecall(convID, progRef, msgID)
			return
		}
	}
	r := h.run(conv.Ext)
	if r == nil || !r.running() || !r.man.has(capLarkInbox) {
		return
	}
	if todo.State == progressRecallStateVerify {
		h.verifyLarkProgressRecall(r, conv, progRef, msgID)
		return
	}
	started, err := h.store.beginProgressRecall(convID, msgID)
	if err != nil {
		log.Printf("ext %s: record progress recall %s: %v", conv.Ext, msgID, err)
		return
	}
	if !started {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), larkProgressActionWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	req := extproto.InboxLarkActionRequest{
		Action:    "recall",
		ChatID:    conv.Chat,
		MessageID: msgID,
	}
	if err := r.call(ctx, extproto.MInboxLarkAction, req, &res); err != nil &&
		!extproto.IsCode(err, extproto.ErrMessageRecalled) && !extproto.IsCode(err, extproto.ErrMessageNotFound) {
		var rpcErr *extproto.Error
		if errors.As(err, &rpcErr) {
			switch rpcErr.Code {
			case extproto.ErrNotReady, extproto.ErrNotSignedIn, extproto.ErrNotRunning, extproto.ErrHubUnavailable:
				if saveErr := h.store.requeueUnstartedProgressRecall(convID, msgID); saveErr != nil {
					log.Printf("ext %s: requeue unstarted progress recall %s: %v", conv.Ext, msgID, saveErr)
				}
			}
		}
		log.Printf("ext %s: recall progress %s: %v", conv.Ext, msgID, err)
		return
	}
	h.finishLarkProgressRecall(convID, progRef, msgID)
}

func (h *extHost) finishLarkProgressRecall(convID, progRef, msgID string) {
	if err := h.store.completeProgressRecall(convID, msgID, progRef); err != nil {
		log.Printf("ext %s: complete progress recall %s: %v", larkxID, msgID, err)
		return
	}
	if progRef != "" {
		h.store.updateMsgView(convID, "out:"+progRef, inboxRecallText, &extproto.MessageView{Kind: "recalled"})
	}
}

func (h *extHost) flushLarkProgressReceipts(r *extRun) {
	if h == nil || h.store == nil || r == nil || r.man.ID != larkxID || !r.running() {
		return
	}
	if !h.progressReceipts.TryLock() {
		return
	}
	defer h.progressReceipts.Unlock()
	for _, todo := range h.store.pendingProgressReceipts() {
		if !r.running() {
			return
		}
		res, err := h.queryLarkSendStatus(r, todo.Ref)
		if err != nil {
			log.Printf("ext %s: check progress receipt %s: %v", r.man.ID, todo.Ref, err)
			continue
		}
		switch res.State {
		case extproto.DeliverySent:
			if res.MessageID == "" {
				continue
			}
			if _, _, err := h.store.resolveProgressReceiptSent(todo.Ref, res.MessageID, time.Now()); err != nil {
				log.Printf("ext %s: resolve sent progress receipt %s: %v", r.man.ID, todo.Ref, err)
			}
		case outPending:
			// Still in-flight in the connector; re-check on the next pass.
		case extproto.DeliveryUncertain:
			if err := h.store.resolveProgressReceiptUncertain(todo.Ref, res.Reason, time.Now()); err != nil {
				log.Printf("ext %s: resolve uncertain progress receipt %s: %v", r.man.ID, todo.Ref, err)
			}
		case extproto.SendStatusNotFound:
			// Confirmed not sent ("not_found"): clear check while preserving outbox history.
			h.store.deleteProgressReceipt(todo.Ref)
		}
	}
}

func (h *extHost) flushLarkProgressRecalls(r *extRun) {
	if h == nil || h.store == nil || r == nil || r.man.ID != larkxID || !r.running() || !r.man.has(capLarkInbox) {
		return
	}
	for _, todo := range h.store.pendingProgressRecalls() {
		if !r.running() {
			return
		}
		h.recallLarkProgress(todo.Conv, todo.Ref, todo.MsgID)
	}
}

func (h *extHost) recallLarkProgressForTrigger(convID, triggerID string) {
	if h == nil || h.store == nil || !strings.HasPrefix(convID, larkxID+":") || triggerID == "" {
		return
	}
	now := time.Now()
	for _, p := range h.store.sentAutoProgressOuts(convID, triggerID) {
		h.store.enqueueProgressRecall(p.Conv, p.MessageID, p.Ref, p.Trigger, now)
	}
	r := h.run(larkxID)
	if r == nil || !r.running() || !r.man.has(capLarkInbox) {
		return
	}
	for _, todo := range h.store.pendingProgressRecallsForTrigger(convID, triggerID) {
		go h.recallLarkProgress(todo.Conv, todo.Ref, todo.MsgID)
	}
}

func (h *extHost) handleLarkProgressOutboxSent(o *OutboxItem) {
	if h == nil || o == nil || !strings.HasPrefix(o.Conv, larkxID+":") || o.Trigger == "" {
		return
	}
	if o.AutoProgress && o.Kind == extproto.KindProgress {
		if o.MessageID == "" {
			return
		}
		// If a final reply already settled (queued atomically in the same
		// transaction or present in the outbox/ledger), recall this late
		// placeholder immediately without attaching it to the worker as live.
		if h.store.hasProgressRecall(o.Conv, o.MessageID) || h.store.hasTerminalFinalReply(o.Conv, o.Trigger) {
			h.store.enqueueProgressRecall(o.Conv, o.MessageID, o.Ref, o.Trigger, time.Now())
			go h.recallLarkProgress(o.Conv, o.Ref, o.MessageID)
			return
		}
		if h.sp == nil {
			return
		}
		if stale := h.sp.noteConvProgressSent(o.Conv, o.Trigger, o.Ref, o.MessageID); stale {
			h.store.enqueueProgressRecall(o.Conv, o.MessageID, o.Ref, o.Trigger, time.Now())
			go h.recallLarkProgress(o.Conv, o.Ref, o.MessageID)
		}
		return
	}
	if o.Kind == extproto.KindAnswer || o.Kind == extproto.KindResult {
		h.recallLarkProgressForTrigger(o.Conv, o.Trigger)
	}
}

// handleLarkProgressOutboxTerminal recalls any delivered automatic progress
// placeholder once the turn's final answer reaches a terminal outbox state
// (failed, expired, or uncertain). For uncertain main replies, the reply itself
// remains terminal and is never resent, while the stale "processing" notice is
// cleaned up best-effort so the chat is not left hanging indefinitely.
func (h *extHost) handleLarkProgressOutboxTerminal(o *OutboxItem) {
	if h == nil || o == nil || !strings.HasPrefix(o.Conv, larkxID+":") || o.Trigger == "" {
		return
	}
	go h.retellOwnerConfirms(o.Trigger, o.Ref)
	if o.Kind == extproto.KindAnswer || o.Kind == extproto.KindResult {
		h.recallLarkProgressForTrigger(o.Conv, o.Trigger)
	}
}

// interestChats: chats with a send still waiting or a timer set to send there.
func (h *extHost) interestChats(ext string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(conv string) {
		if c, ok := h.store.conv(conv); ok && c.Ext == ext && !seen[c.Chat] {
			seen[c.Chat] = true
			out = append(out, c.Chat)
		}
	}
	for _, c := range h.store.waitingConvs(outPending, extproto.DeliveryDeferred) {
		add(c)
	}
	h.sp.mu.Lock()
	var threads []string
	for _, t := range h.sp.st.Timers {
		if t.Enabled {
			threads = append(threads, t.Thread)
		}
	}
	h.sp.mu.Unlock()
	for _, th := range threads {
		if _, conv, ok := channelOf(th); ok {
			add(conv)
		}
	}
	return out
}

// homeConv is where `duomu reply --to <ext>` goes: the bot's chat with you,
// or your chat with yourself.
func (h *extHost) homeConv(ctx context.Context, ext string) (InboxConv, bool) {
	prefix := ""
	if ext == larkBotID {
		r := h.run(ext)
		if r == nil {
			return InboxConv{}, false
		}
		binding, err := r.larkBotBinding(ctx, "")
		if err != nil {
			return InboxConv{}, false
		}
		prefix = binding.ID + "/"
	}
	for _, c := range h.store.list(ext) {
		if (c.Owner || c.Kind == chatSelf) && strings.HasPrefix(c.Chat, prefix) {
			return c, true
		}
	}
	return InboxConv{}, false
}

// replyKind: what a reply into an extension conversation is.
func (h *extHost) replyKind(thread string, push, progress bool) string {
	switch {
	case progress:
		return extproto.KindProgress
	case push:
		return extproto.KindPush
	}
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	for i := len(h.sp.st.Triggers) - 1; i >= 0; i-- {
		if t := h.sp.st.Triggers[i]; t.Thread == thread {
			if t.Source == "timer" {
				return extproto.KindResult
			}
			break
		}
	}
	return extproto.KindAnswer
}

func agentLabel(kind string) string {
	if n := agentNames[kinds[kind]]; n != "" {
		return n
	}
	if n := agentNames[kind]; n != "" {
		return n
	}
	return kind
}

func (sp *Super) machineLabel(id string) string {
	if m, err := sp.s.herdr.machine(id); err == nil && m != nil {
		return m.Name
	}
	return id
}

// modelLabel is a model's display name for the footer, by the same rules
// as the web app's modelName: claude-opus-5-5 → Opus 5.5, opus →
// Opus, gemini-4-neon-high → Gemini 4 Neon High, gpt-6.2-astra → GPT-6.2
// Astra; anything else stays as it is.
func modelLabel(id string) string {
	base := strings.TrimSuffix(strings.TrimSpace(id), "[1m]")
	if m := claudeModelRe.FindStringSubmatch(base); m != nil {
		v := m[2]
		if m[3] != "" {
			v += "." + m[3]
		}
		return capitalize(m[1]) + " " + v
	}
	if m := vendorModelRe.FindStringSubmatch(base); m != nil {
		var words []string
		for _, w := range strings.Split(m[2], "-") {
			if w != "" {
				words = append(words, capitalize(w))
			}
		}
		if m[1] == "gpt" {
			return "GPT-" + strings.Join(words, " ")
		}
		return "Gemini " + strings.Join(words, " ")
	}
	if bareAlias.MatchString(base) {
		return capitalize(base)
	}
	return id
}

var (
	claudeModelRe = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)
	vendorModelRe = regexp.MustCompile(`^(gemini|gpt)-(\d[\w.-]*)$`)
)

func capitalize(w string) string {
	if w == "" {
		return w
	}
	return strings.ToUpper(w[:1]) + w[1:]
}
