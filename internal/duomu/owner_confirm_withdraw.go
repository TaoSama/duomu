package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// An approval stands only as long as the message that gave it. Recalling or
// editing that message drops the calls nobody has taken yet, in the same
// transaction that files the change, and taking a call looks at the message once
// more. Both hold the store's lock, so a call is either dropped or taken. One
// already taken has gone out, and is reported as such.

const confirmWithdrawn = "确认已撤回或过期"

func (a *ConvAsk) dropConfirm(i int, reason string, now time.Time) {
	a.ConfirmStates = upsertConfirmState(a.ConfirmStates, ownerConfirmState{
		ID: a.Confirms[i].ID, State: ownerConfirmStateCanceled, Reason: reason, At: now,
	})
	a.Confirms = slices.Delete(slices.Clone(a.Confirms), i, i+1)
}

// withoutConfirms is the conversation with the approved calls gone matches, or
// nil when there are none. Callers hold st.mu, save it and then publish it.
func (st *extStore) withoutConfirmsLocked(conv string, gone func(ownerConfirm) bool) *InboxConv {
	cur := st.conversationLocked(conv)
	if cur == nil {
		return nil
	}
	c, changed := *cur, false
	for _, topic := range cur.askTopics() {
		match := func(p ownerConfirm) bool { return p.Approved && p.By != "" && gone(p) }
		if !slices.ContainsFunc(c.askOf(topic).Confirms, match) {
			continue
		}
		changed = true
		c.setAsk(topic, func(a *ConvAsk) {
			for i := slices.IndexFunc(a.Confirms, match); i >= 0; i = slices.IndexFunc(a.Confirms, match) {
				a.dropConfirm(i, confirmWithdrawn, time.Now())
			}
		})
	}
	if !changed {
		return nil
	}
	return &c
}

func (st *extStore) withdrawConfirms(conv, message string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	c := st.withoutConfirmsLocked(conv, func(p ownerConfirm) bool { return p.By == message })
	if c == nil {
		return nil
	}
	if err := st.putConvTxLocked(st.db, c); err != nil {
		return err
	}
	st.convs[c.ID] = c
	return nil
}

// updateIncomingLocked files an edit of an earlier message.
func (st *extStore) updateIncomingLocked(conv string, in incomingMsg) error {
	c := st.withoutConfirmsLocked(conv, func(p ownerConfirm) bool {
		return p.By == in.ID && (oneLine(in.Text) != oneLine(p.ByText) || !in.nothingAttached())
	})
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := updateInboxMsgView(tx, conv, in.ID, in.Text, in.View); err != nil {
		return err
	}
	return st.commitWithConvLocked(tx, c)
}

// commitWithConvLocked commits tx with c, if any, and then publishes c.
func (st *extStore) commitWithConvLocked(tx *sql.Tx, c *InboxConv) error {
	if c != nil {
		if err := st.putConvTxLocked(tx, c); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if c != nil {
		st.convs[c.ID] = c
	}
	return nil
}

// confirmStandsLocked looks at the message that approved c as filed now. A
// history page may word it differently than the push did, so it may differ as
// long as it still approves. Callers hold st.mu and have no transaction open.
func (st *extStore) confirmStandsLocked(conv string, c ownerConfirm, approves func(string) bool) (bool, error) {
	if c.By == "" {
		return true, nil
	}
	if recalled, err := st.isMsgRecalledLocked(conv, c.By); err != nil || recalled {
		return false, err
	}
	var raw []byte
	err := st.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, c.By).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil // no longer kept; a change to it would have dropped c
	}
	if err != nil {
		return false, err
	}
	var m InboxMsg
	if err := json.Unmarshal(raw, &m); err != nil {
		return false, err
	}
	return oneLine(m.Text) == oneLine(c.ByText) || approves(m.Text), nil
}

// approvesAgain judges the present text of a message that approved something in ext.
func (h *extHost) approvesAgain(ext string) func(text string) bool {
	set := h.sp.settings()
	return func(text string) bool {
		request, triggered, _ := incomingMsg{Mine: true, Text: text}.requestWithSettings(ext, set)
		return triggered && ownerApproves(request)
	}
}

// askConfirmStands asks Feishu whether the message that approved t is still
// there and unchanged: one filed before a restart or an outage may have been
// recalled meanwhile, with the news yet to arrive. An error means it cannot tell.
func (h *extHost) askConfirmStands(ctx context.Context, t *Trigger) error {
	ext, id, _ := channelOf(t.Thread)
	conv, ok := h.store.conv(id)
	r := h.run(ext)
	if ext != larkxID || !ok || r == nil || t.OwnerApproved[0].By == "" || t.Ref == "" || h.sp.now().Sub(t.At) > ownerConfirmKeep {
		return nil // only larkx can look; an old one is refused anyway
	}
	if t.OwnerApproved[0].Account != h.larkAccountID() {
		return nil // another account may not see it; the calls are refused for that
	}
	now, err := r.readLarkMessage(ctx, conv.Chat, t.Ref)
	if extproto.IsCode(err, extproto.ErrMessageRecalled) || extproto.IsCode(err, extproto.ErrMessageNotFound) {
		return h.store.withdrawConfirms(id, t.Ref)
	}
	if err != nil {
		return err
	}
	if now.View != nil && now.View.Kind == "recalled" ||
		oneLine(now.Text) != oneLine(t.OwnerApproved[0].ByText) && !h.approvesAgain(ext)(now.Text) {
		return h.store.withdrawConfirms(id, t.Ref)
	}
	return nil
}

type larkMessageNow struct {
	Text string                `json:"text"`
	View *extproto.MessageView `json:"view"`
	At   string                `json:"at"`
}

// readLarkMessage reads one message as Feishu has it now.
func (r *extRun) readLarkMessage(ctx context.Context, chat, id string) (m larkMessageNow, err error) {
	var out extproto.ActionResult
	if err := r.call(ctx, extproto.MActionsDo, extproto.ActionsDo{Contribution: r.man.Contributes.Connector.ID,
		Name: "read_message", Args: map[string]any{"chat": chat, "message_id": id}}, &out); err != nil {
		return m, err
	}
	if len(out.Items) == 0 {
		return m, fmt.Errorf("no message %s in the answer", id)
	}
	return m, json.Unmarshal(out.Items[0], &m)
}

func (st *extStore) recalled(conv, message string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	recalled, err := st.isMsgRecalledLocked(conv, message)
	if err != nil {
		log.Printf("ext: check recalled message %s: %v", message, err)
	}
	return recalled
}
