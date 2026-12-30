package duomu

import (
	"fmt"
	"log"
	"time"
)

// A conversation's assistant asks for a draft (draft_message) and ends its turn;
// the draft comes later, when it may not speak in that conversation any more.
// So the draft its owner asked for goes to them in the main chat, as a card that
// can be sent from there. Nothing goes to the conversation by itself.

// assistantDraftCardLocked is that card for the settled draft d, nil when its
// result goes back to who asked for it: the Router, a worker, or an assistant
// answering a colleague, whose drafts are not shown here.
func (sp *Super) assistantDraftCardLocked(d *inboxDraft) (*Entry, error) {
	c := d.continuation
	if c == nil || c.Request == nil || c.Target == routerName {
		return nil, nil
	}
	_, asked, ok := channelOf(c.Thread)
	if w := sp.st.Workers[c.Target]; !ok || w != nil && w.Conv == "" {
		return nil, nil
	}
	t, err := sp.deliveryTriggerLocked(c.Request.ID)
	if err != nil {
		return nil, err
	}
	if t == nil || !isLarkSource(t.Source) || t.memberLarkRequest() {
		return nil, nil
	}
	thread := extThreadPrefix + d.Conv
	if asked == d.Conv {
		thread = c.Thread // with its topic
	}
	href := inboxHrefForThread(thread)
	if href == "" {
		return nil, nil
	}
	rem := &inboxReminder{Href: href, DraftID: d.ID}
	text := "你要的回复草稿写好了，还没发出，确认后再发。"
	if d.Status == "done" && d.Draft != "" {
		rem.Draft, rem.DirectSend, rem.Run, rem.By = d.Draft, true, sp.draftWriterLocked(d), t.askedBy()
	} else {
		text = fmt.Sprintf("你要的回复草稿没写成：%s", orStr(d.Error, "没有内容"))
	}
	return &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: text, At: time.Now(), Check: true, InboxReminder: rem}, nil
}

func (sp *Super) draftWriterLocked(d *inboxDraft) runInfo {
	var ri runInfo
	if w := sp.st.Workers[d.Via]; w != nil {
		ri = w.runInfo()
	} else {
		ri, _ = sp.routerRunInfoLocked()
	}
	ri.StartedAt = d.CreatedAt.UTC().Round(0) // reads back from the database unchanged
	return ri
}

// draftAnswers says whether request has a draft that is being written or done,
// so a turn that said nothing did not fail.
func (h *extHost) draftAnswers(request string) bool {
	var n int
	err := h.store.db.QueryRow(`SELECT COUNT(*) FROM inbox_drafts WHERE status<>'error' AND data->'continuation'->'request'->>'id'=?`, request).Scan(&n)
	if err != nil {
		log.Printf("read the drafts of %s: %v", request, err)
	}
	return n > 0
}
