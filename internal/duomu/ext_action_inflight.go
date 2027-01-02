package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

// actionEchoHoldTimeout caps how long an incoming self-sent message whose full
// text verbatim-matches an in-flight larkx action send is held waiting for the
// action receipt's message_id. On timeout (or process restart), the held
// message is always released for normal processing so user messages are never
// dropped.
const actionEchoHoldTimeout = 5 * time.Second

type inFlightActionSend struct {
	ref          string
	conv         string
	comment      string
	fullText     string
	renderedText string
	normTexts    []string
	footer       string
	startedAt    time.Time
	words        *regexp.Regexp // echoWords of a chat message whose rendered text is not known up front
}

func (f *inFlightActionSend) matchesNorm(normText string) bool {
	if f == nil || normText == "" {
		return false
	}
	for _, n := range f.normTexts {
		if n == normText {
			return true
		}
	}
	return false
}

// larkMarkupRE matches what larkx may render differently from the source text:
// emphasis, code, links, emoji, mentions, quotes, headings and list bullets.
var larkMarkupRE = regexp.MustCompile("(?m)[*_`~\\[\\]<>#]|^\\s*[-+]")

var (
	larkFenceRE = regexp.MustCompile("(?m)^\\s{0,3}(?:```+|~~~+).*$")
	larkAtRE    = regexp.MustCompile(`<at user_id=["'][^"'\n]*["']>(.*?)</at>`)
	larkLinkRE  = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^\s)]+)\)`)
	larkTokenRE = regexp.MustCompile(`\[[^\[\]\n]*\]`) // [OK], [图片], a task's [x]
)

const atMark = "\x00"

// echoWords reduces a message to its letters and digits, leaving out what larkx
// may render differently, so Markdown and its rendering come out the same.
func echoWords(text string) string {
	text = larkFenceRE.ReplaceAllString(text, "")
	text = larkAtRE.ReplaceAllString(text, "@$1")
	text = larkLinkRE.ReplaceAllStringFunc(text, func(link string) string {
		if m := larkLinkRE.FindStringSubmatch(link); m[1] != m[2] {
			return m[1] + m[2]
		}
		return link[strings.Index(link, "](")+2:]
	})
	text = larkTokenRE.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '@' || r == 0 {
			return r
		}
		return -1
	}, text)
}

// echoWordsRE matches the echoWords of any rendering of text. Feishu may show a
// mention under another name, and one of yourself is dropped.
func echoWordsRE(text string) *regexp.Regexp {
	parts := strings.Split(echoWords(larkAtRE.ReplaceAllString(text, atMark)), atMark)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, "(?:@.{0,64})?") + "$")
}

// mayEcho reports whether a self-sent message could be this send's echo. A chat
// message with markup reads back differently, and the connector's notice of how
// may come late or not at all: until then the words alone are compared, and the
// receipt's ID decides.
func (f *inFlightActionSend) mayEcho(normText string) bool {
	return f.matchesNorm(normText) || (f.words != nil && f.renderedText == "" && f.words.MatchString(echoWords(normText)))
}

// isSelfActionEchoCandidate reports whether an incoming message was sent by the
// extension's own account. For larkx, live channel.receive sets Owner (personal
// account) rather than Mine, whereas archive catch-up sets Mine. Non-larkx
// extensions (e.g. lark_bot, where Owner is the human bound to the bot) keep
// checking Mine only.
func isSelfActionEchoCandidate(ext string, in incomingMsg) bool {
	return in.Mine || (ext == larkxID && in.Owner)
}

func quoteFooterLines(footer string) string {
	footer = strings.ReplaceAll(footer, "\r\n", "\n")
	footer = strings.ReplaceAll(footer, "\r", "\n")
	lines := strings.Split(strings.TrimSpace(footer), "\n")
	quoted := make([]string, 0, len(lines))
	for _, line := range lines {
		quoted = append(quoted, "> "+line)
	}
	return strings.Join(quoted, "\n")
}

func bodyWithoutFooter(text, footer string) string {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), strings.TrimSpace(footer)))
}

func actionImageCount(action string, args map[string]any) int {
	if action != "send_images" || args == nil {
		return 0
	}
	switch v := args["paths"].(type) {
	case []any:
		n := 0
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				n++
			}
		}
		return n
	case []string:
		n := 0
		for _, s := range v {
			if strings.TrimSpace(s) != "" {
				n++
			}
		}
		return n
	case string:
		n := 0
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
			if strings.TrimSpace(line) != "" {
				n++
			}
		}
		return n
	default:
		return 0
	}
}

// actionEchoNormTexts returns the normalized full-message text(s) that a sent
// larkx action can appear as when read back via channel.receive or archive.
// Chat POST messages with a footer render the footer as a quote block
// ("> <footer_line>"), while doc comments and plain TEXT keep unquoted text.
func actionEchoNormTexts(action string, args map[string]any, footer string) []string {
	var out []string
	add := func(s string) {
		n := normalizeActionEchoText(s)
		if n == "" {
			return
		}
		for _, prev := range out {
			if prev == n {
				return
			}
		}
		out = append(out, n)
	}
	if action != "reply_doc_comment" {
		f := strings.TrimSpace(footer)
		body := bodyWithoutFooter(actionString(args, "text"), f)
		var parts []string
		if body != "" {
			parts = append(parts, body)
		}
		if n := actionImageCount(action, args); n > 0 {
			for range n {
				parts = append(parts, "[图片]")
			}
		}
		if f != "" {
			parts = append(parts, quoteFooterLines(f))
		}
		if len(parts) > 0 {
			add(strings.Join(parts, "\n"))
		}
	}
	add(actionFullText(action, args, footer))
	return out
}

// outboxMatchesNorm reports whether an outbox item's full message (body + footer)
// matches norm verbatim in connector-rendered form, plain form, or larkx POST
// quoted-footer form.
func outboxMatchesNorm(o *OutboxItem, norm string) bool {
	if o == nil || norm == "" {
		return false
	}
	if o.RenderedText != "" && normalizeActionEchoText(o.RenderedText) == norm {
		return true
	}
	if normalizeActionEchoText(o.Text) == norm {
		return true
	}
	f := strings.TrimSpace(o.Footer)
	if f == "" {
		return false
	}
	body := bodyWithoutFooter(o.Text, f)
	qFooter := quoteFooterLines(f)
	rendered := qFooter
	plain := f
	if body != "" {
		rendered = body + "\n" + qFooter
		plain = body + "\n\n" + f
	}
	return normalizeActionEchoText(rendered) == norm || normalizeActionEchoText(plain) == norm
}

type persistedDocEchoHold struct {
	DocConvID string                  `json:"doc_conv_id"`
	Account   string                  `json:"account"`
	Target    extproto.LarkDocTarget  `json:"target"`
	Comment   extproto.LarkDocComment `json:"comment"`
	ReplyID   string                  `json:"reply_id"`
	Started   time.Time               `json:"started"`
	FreshAt   time.Time               `json:"fresh_at"`
	Hint      string                  `json:"hint,omitempty"`
}

type heldActionEcho struct {
	id       string
	ext      string
	conv     string
	comment  string
	msgID    string
	normText string
	in       incomingMsg
	edit     *incomingMsg // the latest edit made while it was held
	docHold  *persistedDocEchoHold
	heldAt   time.Time
	timer    *time.Timer
	seq      uint64 // arrival order
	settled  bool   // its receipt or its deadline came
}

type persistedActionEchoHold struct {
	Ext       string                `json:"ext"`
	Conv      string                `json:"conv"`
	Comment   string                `json:"comment,omitempty"`
	MsgID     string                `json:"msg_id"`
	NormText  string                `json:"norm_text"`
	In        incomingMsg           `json:"in"`
	Edit      *incomingMsg          `json:"edit,omitempty"`
	RawImages []extproto.Blob       `json:"raw_images,omitempty"`
	RawFiles  []extproto.Blob       `json:"raw_files,omitempty"`
	DocHold   *persistedDocEchoHold `json:"doc_hold,omitempty"`
	HeldAt    time.Time             `json:"held_at"`
}

func larkDocActionConv(account, token string) string {
	account, token = strings.TrimSpace(account), strings.TrimSpace(token)
	if account == "" || token == "" {
		return ""
	}
	return convID(larkxID, "doc-action:"+account+":"+token)
}

func (h *extHost) larkxAccountID() string {
	r := h.run(larkxID)
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc.State != extRunning {
		return ""
	}
	return strings.TrimSpace(r.status.AccountID)
}

func (h *extHost) resolveLarkDocActionTarget(args map[string]any) (account, token, feedID, comment, conv string) {
	account = strings.TrimSpace(actionString(args, "account"))
	if account == "" {
		account = h.larkxAccountID()
	}
	token = strings.TrimSpace(actionString(args, "token"))
	feedID = strings.TrimSpace(actionString(args, "feed_id"))
	comment = strings.TrimSpace(actionString(args, "comment"))
	if account == "" && h != nil && h.store != nil && (token != "" || feedID != "") {
		h.store.mu.Lock()
		for _, c := range h.store.convs {
			if c == nil || c.Ext != larkxID || c.Kind != "doc" || c.Doc == nil || c.Doc.Account == "" {
				continue
			}
			if (token != "" && (c.Doc.Token == token || (c.DocAI != nil && c.DocAI.Target.Token == token))) ||
				(feedID != "" && c.Doc.FeedID == feedID) {
				account = c.Doc.Account
				break
			}
		}
		h.store.mu.Unlock()
	}
	conv = larkDocActionConv(account, token)
	return account, token, feedID, comment, conv
}

func docActionConvs(c InboxConv, target *extproto.LarkDocTarget) []string {
	if c.Doc == nil || strings.TrimSpace(c.Doc.Account) == "" {
		return nil
	}
	var out []string
	add := func(tok string) {
		conv := larkDocActionConv(c.Doc.Account, tok)
		if conv == "" {
			return
		}
		for _, prev := range out {
			if prev == conv {
				return
			}
		}
		out = append(out, conv)
	}
	add(c.Doc.Token)
	if c.DocAI != nil {
		add(c.DocAI.Target.Token)
	}
	if target != nil {
		add(target.Token)
	}
	return out
}

func commentUpThrough(comment extproto.LarkDocComment, replyID string) extproto.LarkDocComment {
	cp := comment
	cp.Replies = nil
	for _, r := range comment.Replies {
		cp.Replies = append(cp.Replies, r)
		if r.ID == replyID {
			break
		}
	}
	return cp
}

// normalizeActionEchoText normalizes line endings and collapses blank lines
// between paragraphs while preserving exact characters and intra-line spaces,
// so Feishu TEXT ("\n\n" before footer) and POST ("\n" before footer) compare
// verbatim as whole messages (body + footer) without ever matching by last line
// alone.
func normalizeActionEchoText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func actionFullText(action string, args map[string]any, footer string) string {
	text := strings.TrimSpace(actionString(args, "text"))
	footer = strings.TrimSpace(footer)
	if footer == "" {
		return text
	}
	if text == "" {
		if action == "send_images" || action == "send_files" {
			return footer
		}
		return ""
	}
	if strings.HasSuffix(text, footer) {
		return text
	}
	if action == "reply_doc_comment" {
		suffix := "\n\n" + footer
		maxBody := docReplyLimit - len([]rune(suffix))
		if maxBody > 0 {
			body := []rune(text)
			if len(body) > maxBody {
				text = strings.TrimRightFunc(string(body[:maxBody]), unicode.IsSpace)
			}
		}
	}
	return text + "\n\n" + footer
}

func (h *extHost) actionEchoHoldDuration() time.Duration {
	if h != nil && h.actionHoldTimeout > 0 {
		return h.actionHoldTimeout
	}
	return actionEchoHoldTimeout
}

// beginActionSend registers an in-flight larkx message or document comment send
// BEFORE the RPC goes out so a live echo arriving ahead of the RPC receipt is
// held until the receipt's ID can reconcile (or release) it.
func (h *extHost) beginActionSend(ext, action, ref string, args map[string]any, footer string) *inFlightActionSend {
	if h == nil || ext != larkxID || ref == "" {
		return nil
	}
	var conv, comment string
	switch action {
	case "send_message", "send_images", "send_files":
		chat := strings.TrimSpace(actionString(args, "chat"))
		if chat == "" {
			return nil
		}
		conv = convID(ext, chat)
	case "reply_doc_comment":
		_, _, _, comment, conv = h.resolveLarkDocActionTarget(args)
		if conv == "" || comment == "" {
			return nil
		}
	default:
		return nil
	}
	fullText := actionFullText(action, args, footer)
	normTexts := actionEchoNormTexts(action, args, footer)
	if len(normTexts) == 0 {
		return nil
	}
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	entry := &inFlightActionSend{
		ref:       ref,
		conv:      conv,
		comment:   comment,
		fullText:  fullText,
		normTexts: normTexts,
		footer:    strings.TrimSpace(footer),
		startedAt: now,
	}
	if comment == "" && larkMarkupRE.MatchString(fullText) {
		entry.words = echoWordsRE(fullText)
	}
	h.actionEchoMu.Lock()
	if h.inFlightActions == nil {
		h.inFlightActions = map[string]*inFlightActionSend{}
	}
	h.inFlightActions[ref] = entry
	h.actionEchoMu.Unlock()
	return entry
}

// recordActionSendingRendered attaches the connector's actual rendered visible
// text (e.g. from larkx richtext.build -> richtext.to_text) to an active
// in-flight send BEFORE the remote platform submission, so an early live echo
// containing rendered Markdown (bold, links, lists, code, quotes, etc.) is
// held and reconciled by receipt message_id.
func (h *extHost) recordActionSendingRendered(ext, ref, chatID, renderedText string) {
	if h == nil || ext != larkxID {
		return
	}
	ref = strings.TrimSpace(ref)
	renderedText = strings.TrimSpace(renderedText)
	norm := normalizeActionEchoText(renderedText)
	if ref == "" || norm == "" {
		return
	}
	chatID = strings.TrimSpace(chatID)
	conv := convID(ext, chatID)
	h.actionEchoMu.Lock()
	entry := h.inFlightActions[ref]
	if entry == nil || (chatID != "" && entry.conv != conv) {
		h.actionEchoMu.Unlock()
		return
	}
	entry.renderedText = renderedText
	if !entry.matchesNorm(norm) {
		entry.normTexts = append(entry.normTexts, norm)
	}
	h.actionEchoMu.Unlock()
	// Not on the connector's time: it submits only once this is answered.
	go h.settleHeldEchoes(entry.conv, entry.comment, nil)
}

// settleHeldEchoes replays, in arrival order, the held messages of one target
// that no in-flight send can account for any more, plus those a receipt
// confirmed. One caller at a time replays a target, so they keep their order.
func (h *extHost) settleHeldEchoes(conv, comment string, confirmedIDs map[string]bool) {
	target := conv + "\x00" + comment
	h.actionEchoMu.Lock()
	defer h.actionEchoMu.Unlock()
	for _, held := range h.heldActionEchoes {
		if held.conv == conv && held.comment == comment && confirmedIDs[held.msgID] {
			held.settled = true
		}
	}
	if h.replayingEchoes[target] {
		return // that caller looks again before it leaves
	}
	if h.replayingEchoes == nil {
		h.replayingEchoes = map[string]bool{}
	}
	h.replayingEchoes[target] = true
	defer delete(h.replayingEchoes, target)
	for {
		held := h.nextSettledEchoLocked(conv, comment)
		if held == nil {
			return
		}
		held.timer.Stop()
		delete(h.heldActionEchoes, held.id)
		h.actionEchoMu.Unlock()
		if err := h.releaseHeldActionEcho(held); err == nil {
			h.deleteActionEchoHoldDB(held.id)
		}
		h.actionEchoMu.Lock()
	}
}

// nextSettledEchoLocked picks the earliest message that need not wait any more.
func (h *extHost) nextSettledEchoLocked(conv, comment string) *heldActionEcho {
	var next *heldActionEcho
	for _, held := range h.heldActionEchoes {
		if held.conv != conv || held.comment != comment || (next != nil && next.seq < held.seq) {
			continue
		}
		if held.settled || !h.hasInFlightActionLocked(conv, comment, held.normText) {
			next = held
		}
	}
	return next
}

// finishActionSend records any confirmed receipt message/reply ID(s) into
// ext_outbox, removes the in-flight send entry, and immediately reconciles or
// releases held messages/doc replies for this target/content.
func (h *extHost) finishActionSend(ext, action, ref string, args map[string]any, footer string, inFlight *inFlightActionSend, items []json.RawMessage, callErr error) {
	if h == nil || ext != larkxID {
		return
	}
	// 1. Persist confirmed receipt ID(s) BEFORE releasing any held echoes
	// so oursAt / docAIEcho sees the authoritative ID immediately.
	renderedText := h.renderedTextOf(inFlight)
	confirmedIDs := map[string]bool{}
	if callErr == nil && ref != "" && h.store != nil {
		now := time.Now()
		if h.sp != nil {
			now = h.sp.now()
		}
		fullText := actionFullText(action, args, footer)
		if fullText == "" {
			fullText = strings.TrimSpace(actionString(args, "text"))
		}
		if action == "reply_doc_comment" {
			account, token, feedID, comment, conv := h.resolveLarkDocActionTarget(args)
			if conv != "" && comment != "" {
				idx := 0
				for _, raw := range items {
					var item struct {
						ReplyID string `json:"reply_id"`
						Reply   *struct {
							ID string `json:"id"`
						} `json:"reply"`
					}
					if json.Unmarshal(raw, &item) != nil {
						continue
					}
					mid := ""
					if item.Reply != nil {
						mid = strings.TrimSpace(item.Reply.ID)
					}
					if mid == "" {
						mid = strings.TrimSpace(item.ReplyID)
					}
					if mid == "" || confirmedIDs[mid] {
						continue
					}
					confirmedIDs[mid] = true
					itemRef := ref
					if idx > 0 {
						itemRef = fmt.Sprintf("%s-%d", ref, idx)
					}
					idx++
					if err := h.store.putOut(&OutboxItem{
						Ref:       itemRef,
						Conv:      conv,
						Kind:      extproto.KindPush,
						Text:      fullText,
						Footer:    strings.TrimSpace(footer),
						MessageID: mid,
						ReplyTo:   comment,
						DocReply: &larkDocReplyRoute{
							Source:  extproto.LarkDocSource{Account: account, Token: token, FeedID: feedID},
							Comment: comment,
						},
						State:  extproto.DeliverySent,
						At:     now,
						DoneAt: now,
					}); err != nil {
						log.Printf("ext %s: record doc action receipt %s (%s): %v", ext, action, mid, err)
					}
				}
			}
		} else {
			chat := strings.TrimSpace(actionString(args, "chat"))
			if chat != "" {
				conv := convID(ext, chat)
				idx := 0
				for _, raw := range items {
					var item struct {
						MessageID string `json:"message_id"`
					}
					if json.Unmarshal(raw, &item) != nil {
						continue
					}
					mid := strings.TrimSpace(item.MessageID)
					if mid == "" || confirmedIDs[mid] {
						continue
					}
					confirmedIDs[mid] = true
					itemRef := ref
					if idx > 0 {
						itemRef = fmt.Sprintf("%s-%d", ref, idx)
					}
					idx++
					if err := h.store.putOut(&OutboxItem{
						Ref:          itemRef,
						Conv:         conv,
						Kind:         extproto.KindPush,
						Text:         fullText,
						RenderedText: renderedText,
						Footer:       strings.TrimSpace(footer),
						MessageID:    mid,
						State:        extproto.DeliverySent,
						At:           now,
						DoneAt:       now,
					}); err != nil {
						log.Printf("ext %s: record action receipt %s (%s): %v", ext, action, mid, err)
					}
				}
			}
		}
	}

	// 2. Remove this in-flight send and replay the held echoes that settles.
	h.endInFlightSend(inFlight, confirmedIDs)
}

func (h *extHost) endInFlightSend(inFlight *inFlightActionSend, confirmedIDs map[string]bool) {
	if inFlight == nil {
		return
	}
	h.actionEchoMu.Lock()
	delete(h.inFlightActions, inFlight.ref)
	h.actionEchoMu.Unlock()
	h.settleHeldEchoes(inFlight.conv, inFlight.comment, confirmedIDs)
}

// beginOutboxSend is beginActionSend for a reply or draft leaving through the outbox.
func (h *extHost) beginOutboxSend(ext string, send extproto.Send) *inFlightActionSend {
	action, text := "send_message", send.Text
	args := map[string]any{"chat": send.Chat}
	if len(send.Images) > 0 {
		action = "send_images"
		paths := make([]string, len(send.Images))
		for i, image := range send.Images {
			paths[i] = image.Name
		}
		args["paths"] = paths
	}
	if send.Link != "" { // larkx puts it between the text and the footer
		text = bodyWithoutFooter(text, send.Footer) + "\n\n" + send.Link
	}
	args["text"] = text
	return h.beginActionSend(ext, action, send.Ref, args, send.Footer)
}

// renderedTextOf is what the connector announced for a send, if it has.
func (h *extHost) renderedTextOf(inFlight *inFlightActionSend) string {
	if inFlight == nil {
		return ""
	}
	h.actionEchoMu.Lock()
	defer h.actionEchoMu.Unlock()
	return inFlight.renderedText
}

func (h *extHost) hasInFlightActionLocked(conv, comment, normText string) bool {
	for _, f := range h.inFlightActions {
		if f.conv == conv && f.comment == comment && f.mayEcho(normText) {
			return true
		}
	}
	return false
}

func (h *extHost) findInFlightDocConv(convs []string, comment, normText string) string {
	h.actionEchoMu.Lock()
	defer h.actionEchoMu.Unlock()
	for _, conv := range convs {
		if h.hasInFlightActionLocked(conv, comment, normText) {
			return conv
		}
	}
	return ""
}

func (h *extHost) hasOutboxMessageID(conv, msgID string) bool {
	if h == nil || h.store == nil || h.store.db == nil || conv == "" || msgID == "" {
		return false
	}
	var hit int
	err := h.store.db.QueryRow(
		`SELECT 1 FROM ext_outbox WHERE conv = ? AND json_extract(data, '$.message_id') = ? LIMIT 1`,
		conv, msgID,
	).Scan(&hit)
	return err == nil && hit == 1
}

func (h *extHost) hasOutboxDocReplyID(convs []string, comment, replyID string) bool {
	if h == nil || h.store == nil || h.store.db == nil || comment == "" || replyID == "" {
		return false
	}
	for _, conv := range convs {
		if conv == "" {
			continue
		}
		var hit int
		err := h.store.db.QueryRow(
			`SELECT 1 FROM ext_outbox WHERE conv = ? AND json_extract(data, '$.message_id') = ? AND json_extract(data, '$.doc_reply.comment') = ? LIMIT 1`,
			conv, replyID, comment,
		).Scan(&hit)
		if err == nil && hit == 1 {
			return true
		}
	}
	return false
}

// holdActionEchoIfInFlight holds an incoming self-sent larkx message that an
// in-flight action send could account for (see mayEcho) until the receipt's
// message_id arrives, the hold timeout expires, or the process restarts.
func (h *extHost) holdActionEchoIfInFlight(m *ExtManifest, in incomingMsg) (bool, error) {
	if h == nil || m == nil || m.ID != larkxID || in.bypassActionEchoHold || in.ID == "" {
		return false, nil
	}
	if in.Updated {
		return h.holdEditOfHeldEcho(m.ID, in)
	}
	if !in.Live || !isSelfActionEchoCandidate(m.ID, in) {
		return false, nil
	}
	conv := convID(m.ID, in.Chat)
	normText := normalizeActionEchoText(in.Text)
	if normText == "" {
		return false, nil
	}
	// Fast path: nothing in flight this could echo.
	h.actionEchoMu.Lock()
	mayEcho := h.hasInFlightActionLocked(conv, "", normText)
	h.actionEchoMu.Unlock()
	if !mayEcho {
		return false, nil
	}
	// If the receipt already landed in ext_outbox, let oursAt reconcile directly.
	if h.hasOutboxMessageID(conv, in.ID) {
		return false, nil
	}

	holdKey := conv + ":" + in.ID
	// Duplicate delivery for an already-held message keeps its original deadline
	// (first-seen + timeout) so repeated pushes can never extend the hold past 5s.
	h.actionEchoMu.Lock()
	if h.heldActionEchoes[holdKey] != nil {
		h.actionEchoMu.Unlock()
		return true, nil
	}
	h.actionEchoMu.Unlock()

	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	held := &heldActionEcho{
		id:       holdKey,
		ext:      m.ID,
		conv:     conv,
		msgID:    in.ID,
		normText: normText,
		in:       in,
		heldAt:   now,
	}
	if err := h.saveActionEchoHoldDB(held); err != nil {
		// Never drop an incoming message if persistence fails; proceed immediately.
		log.Printf("ext %s: persist action echo hold %s: %v", m.ID, holdKey, err)
		return false, nil
	}

	timeout := h.actionEchoHoldDuration()
	h.actionEchoMu.Lock()
	if !h.hasInFlightActionLocked(conv, "", normText) {
		// In-flight send settled while we wrote to SQLite; remove hold and run now.
		h.actionEchoMu.Unlock()
		h.deleteActionEchoHoldDB(holdKey)
		return false, nil
	}
	if h.heldActionEchoes == nil {
		h.heldActionEchoes = map[string]*heldActionEcho{}
	}
	if h.heldActionEchoes[holdKey] != nil {
		// Another goroutine already registered this holdKey; preserve its earlier deadline.
		h.actionEchoMu.Unlock()
		return true, nil
	}
	h.heldEchoSeq++
	held.seq = h.heldEchoSeq
	held.timer = time.AfterFunc(timeout, func() {
		h.releaseHeldActionEchoByTimeout(holdKey)
	})
	h.heldActionEchoes[holdKey] = held
	h.actionEchoMu.Unlock()
	return true, nil
}

// holdDocEchoIfInFlight holds an incoming self-authored document comment reply
// whose full text verbatim-matches an active in-flight reply_doc_comment send
// until the receipt's reply.id arrives, the hold timeout expires, or the
// process restarts.
func (h *extHost) holdDocEchoIfInFlight(c InboxConv, target *extproto.LarkDocTarget, comment extproto.LarkDocComment, reply extproto.LarkDocReply, started, freshAt time.Time, hint string) (bool, error) {
	if h == nil || c.Doc == nil || target == nil || comment.ID == "" || reply.ID == "" {
		return false, nil
	}
	normText := normalizeActionEchoText(reply.Text)
	if normText == "" {
		return false, nil
	}
	actionConvs := docActionConvs(c, target)
	if len(actionConvs) == 0 {
		return false, nil
	}
	matchedConv := h.findInFlightDocConv(actionConvs, comment.ID, normText)
	if matchedConv == "" {
		return false, nil
	}
	// If the receipt already landed in ext_outbox, let docAIEcho reconcile directly.
	allConvs := append([]string{c.ID}, actionConvs...)
	if h.hasOutboxDocReplyID(allConvs, comment.ID, reply.ID) {
		return false, nil
	}

	holdKey := matchedConv + ":" + comment.ID + ":" + reply.ID
	// Duplicate snapshot seeing an already-held floor keeps its original deadline.
	h.actionEchoMu.Lock()
	if h.heldActionEchoes[holdKey] != nil {
		h.actionEchoMu.Unlock()
		return true, nil
	}
	h.actionEchoMu.Unlock()

	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	held := &heldActionEcho{
		id:       holdKey,
		ext:      larkxID,
		conv:     matchedConv,
		comment:  comment.ID,
		msgID:    reply.ID,
		normText: normText,
		docHold: &persistedDocEchoHold{
			DocConvID: c.ID,
			Account:   c.Doc.Account,
			Target:    *target,
			Comment:   commentUpThrough(comment, reply.ID),
			ReplyID:   reply.ID,
			Started:   started,
			FreshAt:   freshAt,
			Hint:      hint,
		},
		heldAt: now,
	}
	if err := h.saveActionEchoHoldDB(held); err != nil {
		log.Printf("ext %s: persist doc action echo hold %s: %v", larkxID, holdKey, err)
		return false, nil
	}

	timeout := h.actionEchoHoldDuration()
	h.actionEchoMu.Lock()
	if !h.hasInFlightActionLocked(matchedConv, comment.ID, normText) {
		h.actionEchoMu.Unlock()
		h.deleteActionEchoHoldDB(holdKey)
		return false, nil
	}
	if h.heldActionEchoes == nil {
		h.heldActionEchoes = map[string]*heldActionEcho{}
	}
	if h.heldActionEchoes[holdKey] != nil {
		h.actionEchoMu.Unlock()
		return true, nil
	}
	h.heldEchoSeq++
	held.seq = h.heldEchoSeq
	held.timer = time.AfterFunc(timeout, func() {
		h.releaseHeldActionEchoByTimeout(holdKey)
	})
	h.heldActionEchoes[holdKey] = held
	h.actionEchoMu.Unlock()
	return true, nil
}

func (h *extHost) releaseHeldActionEchoByTimeout(holdKey string) {
	h.actionEchoMu.Lock()
	held := h.heldActionEchoes[holdKey]
	if held == nil {
		h.actionEchoMu.Unlock()
		return
	}
	// Timers a moment apart may fire out of order; whatever came before is due too.
	for _, other := range h.heldActionEchoes {
		if other.conv == held.conv && other.comment == held.comment && other.seq <= held.seq {
			other.settled = true
		}
	}
	h.actionEchoMu.Unlock()
	h.settleHeldEchoes(held.conv, held.comment, nil)
}

func (h *extHost) releaseHeldActionEcho(held *heldActionEcho) error {
	if h == nil || held == nil {
		return nil
	}
	if held.docHold != nil {
		return h.releaseHeldDocEcho(held.docHold)
	}
	m := h.manifest(held.ext)
	if m == nil {
		return nil
	}
	in := held.in
	in.bypassActionEchoHold = true
	if err := h.incoming(m, in); err != nil {
		log.Printf("ext %s: release held action echo %s: %v", held.ext, held.id, err)
		return err
	}
	if held.edit != nil {
		return h.incoming(m, *held.edit)
	}
	return nil
}

// holdEditOfHeldEcho keeps an edit behind the held message it changes.
func (h *extHost) holdEditOfHeldEcho(ext string, in incomingMsg) (bool, error) {
	h.actionEchoMu.Lock()
	defer h.actionEchoMu.Unlock()
	held := h.heldActionEchoes[convID(ext, in.Chat)+":"+in.ID]
	if held == nil {
		return false, nil
	}
	held.edit = &in
	return true, h.saveActionEchoHoldDB(held)
}

func (h *extHost) releaseHeldDocEcho(docHold *persistedDocEchoHold) error {
	if h == nil || h.store == nil || docHold == nil || docHold.DocConvID == "" || docHold.Comment.ID == "" || docHold.ReplyID == "" {
		return nil
	}
	c, ok := h.store.conv(docHold.DocConvID)
	if !ok || c.Doc == nil {
		return nil
	}
	target := docHold.Target
	snap := extproto.LarkDocResult{
		Status:   "ok",
		Target:   &target,
		Comments: []extproto.LarkDocComment{docHold.Comment},
	}
	floor := docFloorKey{comment: docHold.Comment.ID, reply: docHold.ReplyID}
	if err := h.fileDocSnapshotInternal(c, snap, docHold.Started, docHold.FreshAt, docHold.Hint, false, nil, docSnapshotOpts{
		bypassEchoHold: true,
		onlyFloor:      &floor,
	}); err != nil {
		log.Printf("ext %s: release held doc action echo %s/%s: %v", larkxID, docHold.Comment.ID, docHold.ReplyID, err)
		return err
	}
	return nil
}

func (h *extHost) saveActionEchoHoldDB(held *heldActionEcho) error {
	if h == nil || h.store == nil || h.store.db == nil {
		return nil
	}
	h.actionEchoMu.Lock()
	_, bad := h.unreadableActionEchoHolds[held.id]
	h.actionEchoMu.Unlock()
	if bad {
		return fmt.Errorf("ext_action_echo_holds row %q is unreadable on disk; refusing overwrite", held.id)
	}
	rec := persistedActionEchoHold{
		Ext:       held.ext,
		Conv:      held.conv,
		Comment:   held.comment,
		MsgID:     held.msgID,
		NormText:  held.normText,
		In:        held.in,
		Edit:      held.edit,
		RawImages: held.in.rawImages,
		RawFiles:  held.in.rawFiles,
		DocHold:   held.docHold,
		HeldAt:    held.heldAt,
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = h.store.db.Exec(
		`INSERT OR REPLACE INTO ext_action_echo_holds(id, conv, msg_id, held_at, data) VALUES(?,?,?,?,?)`,
		held.id, held.conv, held.msgID, held.heldAt.Unix(), string(b),
	)
	return err
}

func (h *extHost) deleteActionEchoHoldDB(holdKey string) {
	if h == nil || h.store == nil || h.store.db == nil || holdKey == "" {
		return
	}
	h.actionEchoMu.Lock()
	_, bad := h.unreadableActionEchoHolds[holdKey]
	h.actionEchoMu.Unlock()
	if bad {
		log.Printf("ext: refusing to delete unreadable action echo hold %q", holdKey)
		return
	}
	if _, err := h.store.db.Exec(`DELETE FROM ext_action_echo_holds WHERE id = ?`, holdKey); err != nil {
		log.Printf("ext: delete action echo hold %s: %v", holdKey, err)
	}
}

// stopActionEchoTimers cancels all in-memory hold timers on shutdown or reload
// without deleting persisted rows (so a restart recovers them safely).
func (h *extHost) stopActionEchoTimers() {
	if h == nil {
		return
	}
	h.actionEchoMu.Lock()
	for k, held := range h.heldActionEchoes {
		if held.timer != nil {
			held.timer.Stop()
		}
		delete(h.heldActionEchoes, k)
	}
	for k := range h.inFlightActions {
		delete(h.inFlightActions, k)
	}
	h.actionEchoMu.Unlock()
}

// recoverActionEchoHolds replays any incoming messages that were durably held
// when a previous process exited or restarted, ensuring no user message is lost.
func (h *extHost) recoverActionEchoHolds() {
	if err := h.recoverActionEchoHoldsWithMode(false); err != nil {
		log.Printf("ext: recover action echo holds: %v", err)
	}
}

func (h *extHost) recoverActionEchoHoldsWithMode(strictDecode bool) error {
	if h == nil || h.sp == nil || h.store == nil || h.store.db == nil {
		return nil
	}
	rows, err := h.store.db.Query(`SELECT id, data FROM ext_action_echo_holds ORDER BY rowid`)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("query ext_action_echo_holds: %w", err)
	}
	type rawHold struct {
		id   string
		data string
	}
	var pending []rawHold
	for rows.Next() {
		var r rawHold
		if err := rows.Scan(&r.id, &r.data); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan ext_action_echo_holds: %w", err)
		}
		pending = append(pending, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate ext_action_echo_holds: %w", err)
	}
	_ = rows.Close()

	// Validate all persisted holds before releasing any side effects when strict.
	decoded := make([]struct {
		id  string
		rec persistedActionEchoHold
	}, 0, len(pending))
	for _, r := range pending {
		var rec persistedActionEchoHold
		if err := json.Unmarshal([]byte(r.data), &rec); err != nil {
			log.Printf("ext: unreadable ext_action_echo_holds row %q (preserving on disk): %v", r.id, err)
			h.actionEchoMu.Lock()
			if h.unreadableActionEchoHolds == nil {
				h.unreadableActionEchoHolds = map[string]string{}
			}
			h.unreadableActionEchoHolds[r.id] = err.Error()
			h.actionEchoMu.Unlock()
			if strictDecode {
				return fmt.Errorf("decode ext_action_echo_holds row %q: %w", r.id, err)
			}
			continue
		}
		decoded = append(decoded, struct {
			id  string
			rec persistedActionEchoHold
		}{id: r.id, rec: rec})
	}
	for _, item := range decoded {
		rec := item.rec
		rec.In.rawImages = rec.RawImages
		rec.In.rawFiles = rec.RawFiles
		if err := h.releaseHeldActionEcho(&heldActionEcho{
			id:       item.id,
			ext:      rec.Ext,
			conv:     rec.Conv,
			comment:  rec.Comment,
			msgID:    rec.MsgID,
			normText: rec.NormText,
			in:       rec.In,
			edit:     rec.Edit,
			docHold:  rec.DocHold,
			heldAt:   rec.HeldAt,
		}); err == nil {
			h.deleteActionEchoHoldDB(item.id)
		}
	}
	return nil
}
