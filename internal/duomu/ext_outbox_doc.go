package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	docReplyLimit = 4000
	docEchoMarker = "🤖 AI 代答"
)

// note is what must reach the reader whole: only text is cut to fit.
func (h *extHost) queueDocReply(c InboxConv, o *OutboxItem, route *larkDocReplyRoute, text, note, footer string, settle time.Duration) (*OutboxItem, error) {
	o.DocReply, o.ReplyTo = route, route.Comment
	o.Ref = "doc-" + o.answers()
	// Retain a recognizable marker even with a custom footer or uncertain receipt.
	if !isBuiltinAIFooterLine(lastPlainFooterLine(footer)) {
		footer = strings.TrimSpace(footer + "\n" + docEchoMarker)
	}
	o.Footer = footer
	scanErr := h.checkLarkSend(c, o, true, text, note, footer)
	if scanErr != nil {
		o.State, o.Reason, o.DoneAt = extproto.DeliveryFailed, scanErr.Error(), time.Now()
	} else if full, err := docReplyText(text, strings.TrimSpace(note+"\n\n"+footer)); err != nil {
		o.State, o.Reason, o.DoneAt = extproto.DeliveryFailed, err.Error(), time.Now()
	} else {
		o.Text = full
	}
	current, err := h.store.saveDocOutbox(o)
	if err != nil {
		return nil, err
	}
	if scanErr != nil {
		return current, scanErr
	}
	if current == o && o.State == outPending {
		if r := h.run(c.Ext); r != nil {
			current = h.startSend(r, o, settle)
		}
	}
	return current, nil
}

func (st *extStore) saveDocOutbox(o *OutboxItem) (*OutboxItem, error) {
	route := o.DocReply
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer rollbackLarkDoc(tx)
	// The floor keeps its own answer; a worker's report or a timer comes after it, once.
	const floor = `doc=? AND comment=? AND reply=? AND trigger=?`
	claim := `UPDATE lark_doc_floors SET outref=? WHERE outref='' AND ` + floor
	if o.Report != "" {
		claim = `UPDATE lark_doc_floors SET outref=outref WHERE NOT EXISTS (SELECT 1 FROM ext_outbox WHERE ref=?) AND ` + floor
	}
	res, err := tx.Exec(claim, o.Ref, route.Watch.key(route.Source.Account), route.Comment, route.Reply, o.Trigger)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
		current, err := st.readOut(o.Ref)
		if err == nil && current == nil {
			err = fmt.Errorf("此楼层的回评凭据已过期")
		}
		return current, err
	}
	if err := putOut(tx, o); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return o, nil
}

func (h *extHost) trySendDoc(r *extRun, c InboxConv, o *OutboxItem) bool {
	route := o.DocReply
	finish := func(state, reason string) bool {
		o.State, o.Reason, o.DoneAt = state, reason, time.Now()
		if err := h.store.finishDocSend(o); err != nil {
			log.Printf("larkx: save document reply %s: %v", o.Ref, err)
			return false
		}
		return true
	}
	if o.Tries > 0 {
		return finish(extproto.DeliveryUncertain, "暂未确认回评结果，请到飞书查看")
	}
	if !r.man.has(capLarkDocAI) {
		return finish(extproto.DeliveryFailed, "飞书扩展版本不支持文档评论 AI")
	}
	if h.docAIAccount() == "" {
		return false
	}
	if h.docAIAccount() != route.Source.Account || h.setting(larkxID).NoWrites || o.Trigger == "" {
		return finish(extproto.DeliveryFailed, "文档评论 AI 已关闭或扫码授权已变更")
	}
	allowed, err := h.larkxReplyAllowed(o)
	if err != nil {
		log.Printf("larkx: check document reply %s: %v", o.Ref, err)
		return false
	}
	if !allowed {
		return finish(extproto.DeliveryFailed, "文档评论的处理权限已变更")
	}
	if err := h.checkPendingLarkSend(c, o); err != nil {
		o.Text, o.Footer = "", ""
		return finish(extproto.DeliveryFailed, err.Error())
	}

	// Persist that the call is about to start. A timeout or a hub restart
	// leaves an uncertain receipt and never submits this reply a second time.
	o.Tries++
	data, err := json.Marshal(o)
	if err != nil {
		log.Printf("larkx: encode document reply %s: %v", o.Ref, err)
		return false
	}
	row, err := h.store.db.Exec(`UPDATE ext_outbox SET data=? WHERE ref=? AND state=? AND coalesce(json_extract(data,'$.tries'),0)=0`,
		string(data), o.Ref, outPending)
	if err != nil {
		log.Printf("larkx: claim document reply %s: %v", o.Ref, err)
		return false
	}
	n, err := row.RowsAffected()
	if err != nil {
		log.Printf("larkx: check document reply claim %s: %v", o.Ref, err)
		return false
	}
	if n == 0 {
		return true
	}

	req := extproto.LarkDocRequest{Source: route.Source, Target: &route.Watch.Target,
		Action: "auto_reply", Comment: route.Comment, Ref: o.Ref, Text: o.Text}
	var res extproto.LarkDocResult
	err = r.call(context.Background(), extproto.MInboxLarkDoc, req, &res)
	switch {
	case err == nil:
		if res.Reply != nil {
			o.MessageID = res.Reply.ID
		}
		reason := ""
		if res.Status == "refresh_failed" || o.MessageID == "" {
			reason = "已回发，飞书暂未返回完整楼层"
		}
		return finish(extproto.DeliverySent, reason)
	case unreachable(err) || extproto.IsCode(err, extproto.ErrUncertain):
		return finish(extproto.DeliveryUncertain, "暂未确认回评结果，请到飞书查看")
	default:
		var remote *extproto.Error
		if errors.As(err, &remote) {
			return finish(extproto.DeliveryFailed, remote.Message)
		}
		return finish(extproto.DeliveryFailed, err.Error())
	}
}

func (st *extStore) finishDocSend(o *OutboxItem) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer rollbackLarkDoc(tx)
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	updated, err := tx.Exec(`UPDATE ext_outbox SET state=?, data=? WHERE ref=? AND state=?`, o.State, string(b), o.Ref, outPending)
	if err != nil {
		return err
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if route := o.DocReply; n != 0 && larkInboxID.MatchString(o.MessageID) {
		if _, err := rememberDocFloor(tx, route.Watch.key(route.Source.Account), route.Comment, o.MessageID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (h *extHost) failDocTurn(t *Trigger, reason string) {
	if t == nil || t.LarkRequest == nil || t.LarkRequest.Doc == nil {
		return
	}
	_, id, _ := channelOf(t.Thread)
	route := t.LarkRequest.Doc
	o := &OutboxItem{Ref: "doc-" + t.ID, Conv: id, Trigger: t.ID, State: extproto.DeliveryFailed,
		Reason: reason, At: time.Now(), DoneAt: time.Now(), DocReply: route, ReplyTo: route.Comment}
	if _, err := h.store.saveDocOutbox(o); err != nil {
		log.Printf("larkx: store failed document turn %s: %v", t.ID, err)
	}
}

// docDraftText is a draft's whole text as a document comment. It is never cut:
// a footer that does not fit beside it is left out.
func docDraftText(text, footer string) string {
	if footer == "" || len([]rune(text))+2+len([]rune(footer)) > docReplyLimit {
		return text
	}
	return text + "\n\n" + footer
}

// docReplyReadBack says whether the comment, read again after the write, holds the
// reply as it was sent. Reply alone does not tell: when that reading fails, the
// connector fills it with the text of the request.
func docReplyReadBack(res extproto.LarkDocResult, req extproto.LarkDocRequest) bool {
	return res.Reply != nil && res.Reply.ID != "" && slices.ContainsFunc(res.Comments, func(c extproto.LarkDocComment) bool {
		return c.ID == req.Comment && slices.ContainsFunc(c.Replies, func(r extproto.LarkDocReply) bool {
			return r.ID == res.Reply.ID && sameDocText(r.Text, req.Text)
		})
	})
}

// sameDocText compares a comment read back with the one sent; a document may
// lay its blank lines out differently.
func sameDocText(got, sent string) bool {
	return strings.Join(strings.Fields(got), "") == strings.Join(strings.Fields(sent), "")
}

func docReplyText(text, footer string) (string, error) {
	if utf := len([]rune(footer)); utf >= docReplyLimit-2 {
		return "", fmt.Errorf("AI 回评尾标超出飞书评论长度限制")
	}
	limit := docReplyLimit
	if footer != "" {
		limit -= len([]rune(footer)) + 2
	}
	body := []rune(text)
	if len(body) > limit {
		body = append(body[:limit-1], '…')
	}
	if footer == "" {
		return string(body), nil
	}
	return strings.TrimSpace(string(body)) + "\n\n" + footer, nil
}
