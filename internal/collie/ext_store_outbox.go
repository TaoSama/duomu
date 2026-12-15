package collie

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

// OutboxItem is one send to a conversation.
type OutboxItem struct {
	Ref               string                `json:"ref"`
	Conv              string                `json:"conv"`
	Kind              string                `json:"kind"`
	Text              string                `json:"text"`
	Footer            string                `json:"footer,omitempty"` // the end of Text
	ReplyTo           string                `json:"reply_to,omitempty"`
	ReplyMode         string                `json:"reply_mode,omitempty"`
	Trigger           string                `json:"trigger,omitempty"`
	State             string                `json:"state"` // pending | sent | deferred | uncertain | failed | expired
	MessageID         string                `json:"message_id,omitempty"`
	Reason            string                `json:"reason,omitempty"`
	Tries             int                   `json:"tries,omitempty"`
	At                time.Time             `json:"at"`
	DoneAt            time.Time             `json:"done_at,omitempty"`
	Files             []OutFile             `json:"files,omitempty"`
	Decision          *larkBotDecision      `json:"decision,omitempty"`
	DocReply          *larkDocReplyRoute    `json:"doc_reply,omitempty"`
	Personal          *larkBotPersonalRoute `json:"personal,omitempty"`
	WatchRuleID       string                `json:"watch_rule_id,omitempty"`
	WatchMsgKey       string                `json:"watch_msg_key,omitempty"`
	WatchReplyKind    string                `json:"watch_reply_kind,omitempty"`
	WatchLarkRequest  *larkRequest          `json:"watch_lark_request,omitempty"`
	WatchBotDedicated bool                  `json:"watch_bot_dedicated,omitempty"`
	// Feedback stripped from a lark-bot reply, kept with the send so it is
	// forwarded to chat:main only after the group reply is actually delivered.
	Feedback          []duomuFeedback `json:"feedback,omitempty"`
	MalformedFeedback []string        `json:"malformed_feedback,omitempty"`
}

func (o *OutboxItem) isWatchAutoReply() bool {
	return o != nil && o.WatchRuleID != "" && o.WatchReplyKind == watchReplyKindAuto
}

// OutFile is a picture or file a send carries, kept on the hub's disk.
type OutFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	// Link: too big to go through the extension, it goes as this download
	// link (ext_links.go) instead.
	Link string `json:"link,omitempty"`
}

const outPending = "pending"

// putOutIf saves o only while the stored send is still in one of the
// states given: an answer that came late never undoes a newer one.
func (st *extStore) putOutIf(o *OutboxItem, from ...string) error {
	_, err := st.putOutIfChanged(o, from...)
	return err
}

func (st *extStore) putOutIfChanged(o *OutboxItem, from ...string) (bool, error) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()

	tx, err := st.db.Begin()
	if err != nil {
		log.Printf("ext: save send tx: %v", err)
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	recalled := o.Conv != "" && o.MessageID != "" && isRecalledDB(tx, o.Conv, o.MessageID)
	saved := *o
	if recalled {
		saved.Text = ""
		saved.Footer = ""
		saved.Feedback = nil
		saved.MalformedFeedback = nil
	}
	b, err := json.Marshal(&saved)
	if err != nil {
		log.Printf("ext: save send: %v", err)
		return false, err
	}
	res, err := tx.Exec(`UPDATE ext_outbox SET state = ?, data = ? WHERE ref = ? AND state IN (?`+strings.Repeat(",?", len(from)-1)+`)`,
		append([]any{saved.State, string(b), saved.Ref}, toAny(from)...)...)
	if err != nil {
		log.Printf("ext: save send: %v", err)
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		log.Printf("ext: save send rows: %v", err)
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if saved.Conv != "" && saved.MessageID != "" {
		if err := stampMsgSourceIDDB(tx, saved.Conv, "out:"+saved.Ref, saved.MessageID); err != nil {
			log.Printf("ext: stamp outbox source_id: %v", err)
			return false, err
		}
	}
	var prev *InboxConv
	var prevSnapshot *InboxConv
	var newPreview string
	if recalled {
		outID := "out:" + saved.Ref
		if err := updateMsgViewDB(tx, saved.Conv, outID, recalledFallbackText, plainRecalledView()); err != nil {
			log.Printf("ext: scrub recalled outbox msg: %v", err)
			return false, err
		}
		if prev = st.convs[saved.Conv]; prev != nil && (prev.LastMsgID == outID || prev.LastMsgID == saved.MessageID) {
			cp := *prev
			prevSnapshot = &cp
			if line := inboxPreview(recalledFallbackText, "", true); line != "" && prev.Preview != line {
				updated := *prev
				updated.Preview = line
				if err := putInboxConv(tx, &updated); err != nil {
					log.Printf("ext: scrub recalled outbox preview: %v", err)
					return false, err
				}
				newPreview = line
			}
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("ext: commit send: %v", err)
		return false, err
	}
	if recalled {
		o.Text = ""
		o.Footer = ""
		o.Feedback = nil
		o.MalformedFeedback = nil
		if prev != nil && newPreview != "" {
			prev.Preview = newPreview
			notify = larkPendingMaybeDiffers(prevSnapshot, prev)
		}
	}
	return true, nil
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func (st *extStore) putOut(o *OutboxItem) error { return putOut(st.db, o) }

type outboxCommitError struct{ err error }

func (e outboxCommitError) Error() string { return e.err.Error() }
func (e outboxCommitError) Unwrap() error { return e.err }

// Recheck the anchor under the scheduler lock before publishing a send.
func (h *extHost) saveThreadReply(o *OutboxItem, thread string, anchored bool) error {
	return h.saveThreadReplyWithMsg(o, thread, anchored, nil, "")
}

func (h *extHost) saveThreadReplyWithMsg(o *OutboxItem, thread string, anchored bool, msg *InboxMsg, preview string) error {
	if !anchored && o.WatchRuleID == "" {
		return h.store.putOutWithMsgAndPreview(o, msg, preview)
	}
	var notifyPending bool
	defer func() {
		if notifyPending {
			h.store.notifyPending()
		}
	}()
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	if anchored {
		t, err := h.sp.deliveryTriggerLocked(o.Trigger)
		if err != nil {
			return err
		}
		if t == nil || t.effectiveExtThread() != thread {
			return fmt.Errorf("request %s is outside this conversation", o.Trigger)
		}
	}
	var err error
	notifyPending, err = h.sp.putWatchReplyOutWithMsgLocked(o, h.store, msg, preview)
	return err
}

// saveThreadReplyWithWake commits the outbox row, local message row, preview,
// and optional wake-on timer in a single SQLite transaction before publishing
// the timer or starting async send.
func (h *extHost) saveThreadReplyWithWake(o *OutboxItem, thread string, anchored bool, wakePlan *replyWakePlan, wakeOwner string, msg *InboxMsg, preview string) (*Timer, error) {
	if wakePlan == nil {
		return nil, h.saveThreadReplyWithMsg(o, thread, anchored, msg, preview)
	}
	var notifyPending bool
	defer func() {
		if notifyPending {
			h.store.notifyPending()
		}
	}()
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	if anchored {
		t, err := sp.deliveryTriggerLocked(o.Trigger)
		if err != nil {
			return nil, err
		}
		if t == nil || t.effectiveExtThread() != thread {
			return nil, fmt.Errorf("request %s is outside this conversation", o.Trigger)
		}
	}
	batch, err := sp.watchReplyBatchLocked(o)
	if err != nil {
		return nil, err
	}
	now := sp.now()
	prevSeq := sp.st.Seq
	wo := wakePlan.wakeOn.clone()
	owner := wakeOwner
	if owner == "" {
		owner = "reply"
	}
	tm := &Timer{
		ID:        sp.st.nextID("m"),
		Spec:      wakePlan.spec,
		Thread:    wakePlan.thread,
		Target:    wakePlan.target,
		Text:      wakePlan.text,
		NextRun:   wakePlan.next,
		Enabled:   true,
		Owner:     owner,
		Timezone:  wakePlan.zoneID,
		CreatedAt: now,
		WakeOn:    &wo,
		wakeOnRe:  wakePlan.wakeOnRe,
	}
	tx, err := sp.db.Begin()
	if err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	defer tx.Rollback()
	if err := sp.checkWatchReplyTx(tx, o, batch); err != nil {
		sp.st.Seq = prevSeq
		return nil, commitWatchReplyRefusal(tx, err)
	}
	if err := putOut(tx, o); err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	if msg != nil {
		added, err := putInboxMsg(tx, *msg)
		if err != nil {
			sp.st.Seq = prevSeq
			return nil, outboxCommitError{err}
		}
		if added {
			if err := trimInboxMsgs(tx, msg.Conv); err != nil {
				sp.st.Seq = prevSeq
				return nil, outboxCommitError{err}
			}
		}
	}
	updatedConv, beforeConv, err := h.store.noteLatestTxLocked(tx, o.Conv, o.At, preview, "out:"+o.Ref)
	if err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	if err := writeTimerRow(tx, tm); err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	if err := tx.Commit(); err != nil {
		sp.st.Seq = prevSeq
		return nil, outboxCommitError{err}
	}
	if updatedConv != nil {
		if c := h.store.convs[o.Conv]; c != nil {
			c.LastAt, c.Preview, c.LastMsgID = updatedConv.LastAt, updatedConv.Preview, updatedConv.LastMsgID
			notifyPending = larkPendingMaybeDiffers(beforeConv, c)
		}
	}
	sp.st.Timers = append(sp.st.Timers, tm)
	sp.changed()
	out := *tm
	outWO := tm.WakeOn.clone()
	out.WakeOn = &outWO
	return &out, nil
}

func putOut(w inboxWriter, o *OutboxItem) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = w.Exec(`INSERT INTO ext_outbox(ref,conv,at,state,data) VALUES(?,?,?,?,?)
		ON CONFLICT(ref) DO UPDATE SET state=excluded.state, data=excluded.data`, o.Ref, o.Conv, o.At.Unix(), o.State, string(b))
	return err
}

func (st *extStore) out(ref string) *OutboxItem {
	o, err := st.readOut(ref)
	if err != nil {
		log.Printf("ext: read send: %v", err)
	}
	return o
}

func (st *extStore) readOut(ref string) (*OutboxItem, error) {
	var o *OutboxItem
	err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE ref = ?`, func(x *OutboxItem) { o = x }, ref)
	return o, err
}

// outs lists matching sends, oldest first. Callers supply a fixed SQL condition.
func (st *extStore) outs(condition string, args ...any) []*OutboxItem {
	var out []*OutboxItem
	if err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE `+condition+` ORDER BY at`,
		func(o *OutboxItem) { out = append(out, o) }, args...); err != nil {
		log.Printf("ext: read sends: %v", err)
	}
	return out
}

// pendingOutsFor selects one extension's pending sends by its literal prefix.
func (st *extStore) pendingOutsFor(ext string) []*OutboxItem {
	if ext == larkxID {
		return st.outs(`state = ? AND (instr(conv, ?) = 1 OR json_type(data, '$.personal') = 'object')`, outPending, ext+":")
	}
	if ext == larkBotID {
		return st.outs(`state = ? AND instr(conv, ?) = 1 AND json_type(data, '$.personal') IS NULL`, outPending, ext+":")
	}
	return st.outs(`state = ? AND instr(conv, ?) = 1`, outPending, ext+":")
}

// recentOuts is conv's sends since a time.
func (st *extStore) recentOuts(conv string, since time.Time) ([]*OutboxItem, error) {
	var out []*OutboxItem
	err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE conv = ? AND at >= ? ORDER BY at`, func(o *OutboxItem) { out = append(out, o) }, conv, since.Unix())
	return out, err
}

// lastOut is conv's latest send, nil when none.
func (st *extStore) lastOut(conv string) *OutboxItem {
	var o *OutboxItem
	loadRows(st.db, `SELECT data FROM ext_outbox WHERE conv = ? ORDER BY at DESC LIMIT 1`, func(x *OutboxItem) { o = x }, conv)
	return o
}

// waitingConvs are the conversations with a send not yet out.
func (st *extStore) waitingConvs(states ...string) []string {
	rows, err := st.db.Query(`SELECT DISTINCT conv FROM ext_outbox WHERE state IN (?`+strings.Repeat(",?", len(states)-1)+`)`, toAny(states)...)
	if err != nil {
		log.Printf("ext: read sends: %v", err)
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if rows.Scan(&c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// expireStale ends sends pending for too long (the extension stayed off).
func (st *extStore) expireStale(before time.Time) {
	// The indexed time is in seconds. Check the full timestamp at the cutoff.
	for _, o := range st.outs(`state = ? AND at <= ?`, outPending, before.Unix()) {
		if o.At.Before(before) {
			o.State, o.Reason, o.DoneAt = "expired", "扩展一直没有运行，没有发出", time.Now()
			st.putOutIf(o, outPending)
		}
	}
}

// expireWatchDeferred ends watch rule replies an extension deferred and has
// not settled, so they stop holding the rule's reply quota. The extension may
// still deliver one later; delivered then counts it as sent, so the hit
// ledger is left as is here.
func (st *extStore) expireWatchDeferred(before time.Time) {
	for _, o := range st.outs(`state = ? AND at <= ? AND json_extract(data, '$.watch_rule_id') IS NOT NULL`,
		extproto.DeliveryDeferred, before.Unix()) {
		if o.At.Before(before) {
			o.State, o.Reason, o.DoneAt = extproto.DeliveryExpired, "扩展迟迟没有发出，已放弃等待", time.Now()
			st.putOutIf(o, extproto.DeliveryDeferred)
		}
	}
}

// trimOutbox drops sends kept past outboxKeep. Watch rule replies are the
// reply quota's ledger, so they age from when they finished and stay while
// still pending or deferred: dropping one early would let a late delivery
// exceed the quota.
func (st *extStore) trimOutbox(now time.Time) {
	before := now.Add(-outboxKeep)
	const old = `state != ? AND at %[1]s ? AND (json_extract(data, '$.watch_rule_id') IS NULL
		OR (state != ? AND COALESCE(unixepoch(data->>'done_at'), at) %[1]s ?))`
	args := []any{outPending, before.Unix(), extproto.DeliveryDeferred, before.Unix()}
	// Attachment cleanup uses the full time, while row deletion uses seconds.
	for _, o := range st.outs(fmt.Sprintf(old, "<="), args...) {
		if o.At.Before(before) && (o.WatchRuleID == "" || o.DoneAt.Before(before)) {
			dropOutboxFiles(o.Files)
		}
	}
	if _, err := st.db.Exec(`DELETE FROM ext_outbox WHERE `+fmt.Sprintf(old, "<"), args...); err != nil {
		log.Printf("ext: trim outbox: %v", err)
	}
}

func dropOutboxFiles(files []OutFile) {
	for _, file := range files {
		if err := os.Remove(file.Path); err != nil && !os.IsNotExist(err) {
			log.Printf("ext: drop a sent file: %v", err)
		}
	}
}
