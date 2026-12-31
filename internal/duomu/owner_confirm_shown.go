package duomu

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A yes counts only for what the owner had seen, so the answer and the yes are
// compared by the times Feishu gave the two messages, never by the hub's clock.
// Sending does not return that time: the hub reads the answer back once it is
// out, and again whenever the owner speaks before that worked.

var confirmShownRetries = []time.Duration{time.Second, 3 * time.Second}

func (h *extHost) learnConfirmsShown(confirms []ownerConfirm) {
	var asked []string
	for _, c := range confirms {
		if c.Answer != "" && c.ShownAt.IsZero() && !slices.Contains(asked, c.Answer) {
			asked = append(asked, c.Answer)
			go func() { h.learnConfirmShown(h.store.out(c.Answer)) }()
		}
	}
}

// learnConfirmShown looks up when Feishu has o, if it shows calls waiting for
// the owner. A document's thread has the times of its replies.
func (h *extHost) learnConfirmShown(o *OutboxItem) {
	if o == nil || o.State != extproto.DeliverySent || o.MessageID == "" || o.DocReply != nil {
		return
	}
	conv, ok := h.store.conv(o.Conv)
	r := h.run(larkxID)
	if !ok || conv.Ext != larkxID || r == nil || !conv.showsConfirm(o.Ref) {
		return
	}
	m, err := r.readLarkMessage(context.Background(), conv.Chat, o.MessageID)
	for _, wait := range confirmShownRetries {
		if err == nil {
			break
		}
		time.Sleep(wait)
		m, err = r.readLarkMessage(context.Background(), conv.Chat, o.MessageID)
	}
	if err != nil {
		log.Printf("ext: read when %s was shown: %v", o.Ref, err)
		return
	}
	at := parseAt(m.At)
	if at.IsZero() {
		log.Printf("ext: no time on the message of %s", o.Ref)
		return
	}
	if at.Nanosecond() == 0 { // to the second only: it may be from the end of it
		at = at.Add(time.Second - time.Millisecond)
	}
	h.setConfirmShown(o.Conv, o.Ref, at)
}

func (h *extHost) setConfirmShown(conv, answer string, at time.Time) {
	h.store.update(conv, func(c *InboxConv) {
		for _, topic := range c.askTopics() {
			if !slices.ContainsFunc(c.askOf(topic).Confirms, func(p ownerConfirm) bool { return p.Answer == answer }) {
				continue
			}
			c.setAsk(topic, func(a *ConvAsk) {
				a.Confirms = slices.Clone(a.Confirms)
				for i := range a.Confirms {
					if a.Confirms[i].Answer == answer {
						a.Confirms[i].ShownAt = at
					}
				}
			})
		}
	})
}

// showsConfirm reports whether answer holds calls whose time is still to learn.
func (c *InboxConv) showsConfirm(answer string) bool {
	return slices.ContainsFunc(c.askTopics(), func(topic string) bool {
		return slices.ContainsFunc(c.askOf(topic).Confirms, func(p ownerConfirm) bool { return p.Answer == answer && p.ShownAt.IsZero() })
	})
}

// shownInThread is when the comment thread has the hub's reply o, to the second
// like the owner's reply. Without its ID it is the latest that may be it.
func shownInThread(o *OutboxItem, owner docOwnerReply) time.Time {
	var at int64
	if o != nil {
		for _, r := range owner.thread {
			if r.ID == o.MessageID || o.MessageID == "" && r.ID != owner.floor.reply && docAIEcho(owner.floor.comment, r, true, []*OutboxItem{o}, "") {
				at = max(at, r.At)
			}
		}
	}
	if at == 0 {
		return time.Time{}
	}
	return time.Unix(at, 0)
}
