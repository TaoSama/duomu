package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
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
	ref       string
	conv      string
	comment   string
	fullText  string
	normText  string
	footer    string
	startedAt time.Time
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
	docHold  *persistedDocEchoHold
	heldAt   time.Time
	timer    *time.Timer
}

type persistedActionEchoHold struct {
	Ext       string                `json:"ext"`
	Conv      string                `json:"conv"`
	Comment   string                `json:"comment,omitempty"`
	MsgID     string                `json:"msg_id"`
	NormText  string                `json:"norm_text"`
	In        incomingMsg           `json:"in"`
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
	normText := normalizeActionEchoText(fullText)
	if normText == "" {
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
		normText:  normText,
		footer:    strings.TrimSpace(footer),
		startedAt: now,
	}
	h.actionEchoMu.Lock()
	if h.inFlightActions == nil {
		h.inFlightActions = map[string]*inFlightActionSend{}
	}
	h.inFlightActions[ref] = entry
	h.actionEchoMu.Unlock()
	return entry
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
						Ref:       itemRef,
						Conv:      conv,
						Kind:      extproto.KindPush,
						Text:      fullText,
						Footer:    strings.TrimSpace(footer),
						MessageID: mid,
						State:     extproto.DeliverySent,
						At:        now,
						DoneAt:    now,
					}); err != nil {
						log.Printf("ext %s: record action receipt %s (%s): %v", ext, action, mid, err)
					}
				}
			}
		}
	}

	if inFlight == nil {
		return
	}

	// 2. Remove this in-flight send and decide which held echoes can settle now.
	var toRelease []*heldActionEcho
	h.actionEchoMu.Lock()
	delete(h.inFlightActions, inFlight.ref)
	otherInFlight := h.hasInFlightActionLocked(inFlight.conv, inFlight.comment, inFlight.normText)
	for key, held := range h.heldActionEchoes {
		if held.conv != inFlight.conv || held.comment != inFlight.comment || held.normText != inFlight.normText {
			continue
		}
		if confirmedIDs[held.msgID] || !otherInFlight {
			if held.timer != nil {
				held.timer.Stop()
			}
			delete(h.heldActionEchoes, key)
			toRelease = append(toRelease, held)
		}
	}
	h.actionEchoMu.Unlock()

	// 3. Delete released holds from SQLite and replay them through incoming/doc snapshot.
	for _, held := range toRelease {
		h.deleteActionEchoHoldDB(held.id)
		h.releaseHeldActionEcho(held)
	}
}

func (h *extHost) hasInFlightActionLocked(conv, comment, normText string) bool {
	for _, f := range h.inFlightActions {
		if f.conv == conv && f.comment == comment && f.normText == normText {
			return true
		}
	}
	return false
}

func (h *extHost) hasInFlightAction(conv, comment, normText string) bool {
	h.actionEchoMu.Lock()
	defer h.actionEchoMu.Unlock()
	return h.hasInFlightActionLocked(conv, comment, normText)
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

// holdActionEchoIfInFlight holds an incoming self-sent larkx message whose full
// text verbatim-matches an active in-flight action send until the receipt's
// message_id arrives, the hold timeout expires, or the process restarts.
func (h *extHost) holdActionEchoIfInFlight(m *ExtManifest, in incomingMsg) (bool, error) {
	if h == nil || m == nil || m.ID != larkxID || !in.Live || !in.Mine || in.Updated || in.bypassActionEchoHold || in.ID == "" {
		return false, nil
	}
	conv := convID(m.ID, in.Chat)
	normText := normalizeActionEchoText(in.Text)
	if normText == "" {
		return false, nil
	}
	// Fast path: no matching in-flight action send.
	if !h.hasInFlightAction(conv, "", normText) {
		return false, nil
	}
	// If the receipt already landed in ext_outbox, let oursAt reconcile directly.
	if h.hasOutboxMessageID(conv, in.ID) {
		return false, nil
	}

	holdKey := conv + ":" + in.ID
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
	if prev := h.heldActionEchoes[holdKey]; prev != nil && prev.timer != nil {
		prev.timer.Stop()
	}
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
	if prev := h.heldActionEchoes[holdKey]; prev != nil && prev.timer != nil {
		prev.timer.Stop()
	}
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
	delete(h.heldActionEchoes, holdKey)
	h.actionEchoMu.Unlock()

	h.deleteActionEchoHoldDB(holdKey)
	h.releaseHeldActionEcho(held)
}

func (h *extHost) releaseHeldActionEcho(held *heldActionEcho) {
	if h == nil || held == nil {
		return
	}
	if held.docHold != nil {
		h.releaseHeldDocEcho(held.docHold)
		return
	}
	m := h.manifest(held.ext)
	if m == nil {
		return
	}
	in := held.in
	in.bypassActionEchoHold = true
	if err := h.incoming(m, in); err != nil {
		log.Printf("ext %s: release held action echo %s: %v", held.ext, held.id, err)
	}
}

func (h *extHost) releaseHeldDocEcho(docHold *persistedDocEchoHold) {
	if h == nil || h.store == nil || docHold == nil || docHold.DocConvID == "" || docHold.Comment.ID == "" || docHold.ReplyID == "" {
		return
	}
	c, ok := h.store.conv(docHold.DocConvID)
	if !ok || c.Doc == nil {
		return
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
	}
}

func (h *extHost) saveActionEchoHoldDB(held *heldActionEcho) error {
	if h == nil || h.store == nil || h.store.db == nil {
		return nil
	}
	rec := persistedActionEchoHold{
		Ext:       held.ext,
		Conv:      held.conv,
		Comment:   held.comment,
		MsgID:     held.msgID,
		NormText:  held.normText,
		In:        held.in,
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
	if h == nil || h.sp == nil || h.store == nil || h.store.db == nil {
		return
	}
	rows, err := h.store.db.Query(`SELECT id, data FROM ext_action_echo_holds ORDER BY held_at ASC`)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("ext: query action echo holds: %v", err)
		}
		return
	}
	type rawHold struct {
		id   string
		data string
	}
	var pending []rawHold
	for rows.Next() {
		var r rawHold
		if err := rows.Scan(&r.id, &r.data); err == nil {
			pending = append(pending, r)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("ext: scan action echo holds: %v", err)
	}
	_ = rows.Close()

	for _, r := range pending {
		h.deleteActionEchoHoldDB(r.id)
		var rec persistedActionEchoHold
		if err := json.Unmarshal([]byte(r.data), &rec); err != nil {
			log.Printf("ext: decode action echo hold %s: %v", r.id, err)
			continue
		}
		rec.In.rawImages = rec.RawImages
		rec.In.rawFiles = rec.RawFiles
		h.releaseHeldActionEcho(&heldActionEcho{
			id:       r.id,
			ext:      rec.Ext,
			conv:     rec.Conv,
			comment:  rec.Comment,
			msgID:    rec.MsgID,
			normText: rec.NormText,
			in:       rec.In,
			docHold:  rec.DocHold,
			heldAt:   rec.HeldAt,
		})
	}
}
