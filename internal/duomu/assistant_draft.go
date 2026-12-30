package duomu

import (
	"errors"
	"log"
	"strings"
	"time"
)

// A conversation's assistant asks for a draft (draft_message) and ends its turn;
// the draft comes later, when it may not speak in that conversation any more.
// So the draft its owner asked for goes to them in the main chat, as a card that
// can be sent from there. Nothing goes to the conversation by itself.

const (
	assistantDraftReady  = "回复草稿" // whether it went out is on the card's own line
	assistantDraftFailed = "你要的回复草稿没写成："
	assistantDraftEmpty  = "没有内容"
)

var errDraftToMain = errors.New("这条请求的草稿会在 Duomu 主对话里交给本人确认，不再往原会话发消息")

// ownerDraftRequestLocked is the owner's request behind c, nil when the draft
// goes back to who asked for it: the Router, a worker, or an assistant answering
// a colleague, whose drafts are not shown here.
func (sp *Super) ownerDraftRequestLocked(c *draftContinuation) (*Trigger, error) {
	if c == nil || c.Request == nil || c.Target == routerName {
		return nil, nil
	}
	if _, _, ok := channelOf(c.Thread); !ok {
		return nil, nil
	}
	if w := sp.st.Workers[c.Target]; w != nil && w.Conv == "" {
		return nil, nil
	}
	t, err := sp.deliveryTriggerLocked(c.Request.ID)
	if err != nil || t == nil || !isLarkSource(t.Source) || t.memberLarkRequest() {
		return nil, err
	}
	return t, nil
}

// draftSilences says whether request may say nothing more in conv: its draft
// goes to the main chat and others read conv. Your chat with yourself, or with
// the bot, still gets the assistant's words.
func (request *Trigger) draftSilences(conv InboxConv) bool {
	return request != nil && request.DraftToMain && conv.Kind != chatSelf && conv.Kind != "doc" &&
		(conv.Ext == larkxID || conv.Kind == chatGroup)
}

// assistantDraftCardLocked is that card for the settled draft d, nil when its
// result goes elsewhere (ownerDraftRequestLocked).
func (sp *Super) assistantDraftCardLocked(d *inboxDraft) (*Entry, error) {
	t, err := sp.ownerDraftRequestLocked(d.continuation)
	if err != nil || t == nil {
		return nil, err
	}
	c := d.continuation
	_, asked, _ := channelOf(c.Thread)
	thread := extThreadPrefix + d.Conv
	if asked == d.Conv {
		thread = c.Thread // with its topic
	}
	href := inboxHrefForThread(thread)
	if href == "" {
		return nil, nil
	}
	rem := &inboxReminder{Href: href, DraftID: d.ID}
	text := assistantDraftReady
	if d.Status == "done" && d.Draft != "" {
		rem.Draft, rem.DirectSend, rem.Run, rem.By = d.Draft, true, sp.draftWriterLocked(d), t.askedBy()
	} else {
		text = assistantDraftFailed + orStr(d.Error, assistantDraftEmpty)
	}
	return &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: text, At: time.Now(), Check: true, InboxReminder: rem}, nil
}

// assistantDraftEnglish is the card e's line for a page in English, "" for any
// other entry; the pages translate it themselves (localizeDraftNotice).
func assistantDraftEnglish(e *Entry) string {
	if e.InboxReminder == nil || e.InboxReminder.DraftID == "" {
		return ""
	}
	reason, failed := strings.CutPrefix(e.Text, assistantDraftFailed)
	if !failed {
		return "Reply draft"
	}
	switch reason {
	case draftExpired:
		reason = "AI drafting timed out — try again"
	case draftAuthCanceled:
		reason = "Access to this conversation changed, so the draft was cancelled"
	case assistantDraftEmpty:
		reason = "It came back empty"
	}
	return "Couldn't write the reply draft you asked for: " + reason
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
