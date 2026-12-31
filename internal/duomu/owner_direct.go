package duomu

import (
	"cmp"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What the owner clearly asks for in Feishu goes out at once. The hub makes
// sure it goes out only once and tells the main chat how it went.

const errOwnerCallDone = "这个动作在这条请求里已经执行过或试过，不要再执行"

func (t *Trigger) ownerDid(ext, action string, args map[string]any) bool {
	return slices.ContainsFunc(t.OwnerDone, func(c ownerConfirm) bool { return c.sameCall(ext, action, args) })
}

// awaitsOwner reports whether this very call is already up for the owner to
// approve. Sending it now would send it again once they do.
func (h *extHost) awaitsOwner(ext, action string, args map[string]any, scope *extCallerScope) bool {
	_, id, _ := channelOf(scope.OwnerThread)
	conv, _ := h.store.conv(id)
	return slices.ContainsFunc(conv.askOf(scope.OwnerTopic).Confirms, func(c ownerConfirm) bool {
		return c.Request == scope.OwnerRequest && c.sameCall(ext, action, args)
	})
}

// claimOwnerCall notes the call on its request before it runs. The note stays
// however the call ends, so the same call never goes out twice for one request.
func (h *extHost) claimOwnerCall(c ownerConfirm) error {
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t := sp.callerTriggerLocked(c.Request)
	if t == nil {
		return extproto.Errorf(errRefused, "找不到发起这个动作的请求，没有执行")
	}
	if t.ownerDid(c.Ext, c.Action, c.Args) {
		return extproto.Errorf(errRefused, errOwnerCallDone)
	}
	next := *t
	c.Running = true
	next.OwnerDone = append(slices.Clone(t.OwnerDone), c)
	if err := sp.persistTriggerOnlyLocked(&next); err != nil {
		return extproto.Errorf(extproto.ErrInternal, "没能记下这个动作，已停止执行：%v", err)
	}
	*t = next
	return nil
}

// tellOwnerCall posts how a call went in the main chat. Calls of one request
// share a message until the owner marks it read.
func (h *extHost) tellOwnerCall(c ownerConfirm, err error) {
	word, _ := h.sp.settings().triggerWords()
	_, conv := h.confirmLabel(c)
	title := confirmActionTitle(h.manifest(c.Ext), c.Action, c.Action)
	text := cmp.Or(actionString(c.Args, "text"), h.forwardedText(c))
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t := sp.callerTriggerLocked(c.Request)
	if t == nil {
		log.Printf("ext: tell the main chat about %s: request is gone", c.Request)
		return
	}
	in := func(zh, en string) string { return en }
	if strings.ContainsFunc(t.LarkText, isCJKWordRune) {
		in = func(zh, en string) string { return zh }
	}
	line, link := ownerCallNote(c, in, word, conv, title, text, err), ""
	if href := inboxHrefForThread(t.Thread); href != "" {
		link = "\n\n[" + in("查看原请求", "View request") + "](" + href + ")"
	}
	var entry *Entry
	for _, e := range sp.st.Entries {
		if e.Ref == t.ID && e.Tone == toneOwnerCall && !e.Removed && !sp.st.Dismissed[e.ID] {
			entry = e
			break
		}
	}
	if entry != nil {
		entry.Text = strings.TrimSuffix(entry.Text, link) + "\n\n" + line + link
		sp.changed()
	} else {
		entry = sp.addEntryReplyLocked("collie", mainThread, line+link, t.ID, toneOwnerCall, nil, nil, true)
	}
	// Saved together, so a restart neither loses the message nor posts another.
	next := *t
	next.OwnerDone = slices.Clone(t.OwnerDone)
	for i := range next.OwnerDone {
		if next.OwnerDone[i].ID == c.ID {
			next.OwnerDone[i].Running = false
		}
	}
	if err := sp.saveDeliveryLocked([]Trigger{next}, entry); err != nil {
		log.Printf("ext: save how %s of %s went: %v", c.Action, t.ID, err)
		return
	}
	*t = next
}

// tellInterruptedOwnerCalls tells of the calls the hub stopped in the middle
// of. It runs before the extensions start, so none is under way.
func (h *extHost) tellInterruptedOwnerCalls() {
	var calls []ownerConfirm
	h.sp.mu.Lock()
	for _, t := range h.sp.st.Triggers {
		for _, c := range t.OwnerDone {
			if c.Running {
				calls = append(calls, c)
			}
		}
	}
	h.sp.mu.Unlock()
	for _, c := range calls {
		h.tellOwnerCall(c, extproto.Errorf(extproto.ErrUncertain, "the hub stopped before it heard back"))
	}
}

// forwardedText is what the message c forwards says, when the hub has it.
func (h *extHost) forwardedText(c ownerConfirm) string {
	id := strings.TrimSpace(actionString(c.Args, "message_id"))
	if !strings.HasPrefix(c.Action, "forward_") || id == "" {
		return ""
	}
	for _, m := range h.store.msgs(convID(c.Ext, strings.TrimSpace(actionString(c.Args, "chat"))), time.Time{}) {
		if m.ID == id || m.SourceID == id {
			return m.Text
		}
	}
	return ""
}

const (
	toneOwnerCall         = "owner-call"
	ownerCallExcerptRunes = 60
)

func ownerCallNote(c ownerConfirm, in func(zh, en string) string, word, conv, title, text string, err error) string {
	what, content := in("执行："+title, "done ("+c.Action+")"), ""
	switch kind := actionString(c.Args, "type"); {
	case c.Action == "forward_message":
		what, content = in("转发到", "forwarded to"), in("引用的消息", "the message you referred to")
	case c.Action == "forward_topic":
		what, content = in("转发到", "forwarded to"), in("话题", "a topic")
	case c.Action == "send_message":
		what = in("发到", "sent to")
	case sendsFiles(c.Action):
		what = in("发到", "sent to")
		var names []string
		for _, path := range c.paths() {
			names = append(names, filepath.Base(path))
		}
		content = showLiteral.Replace(clipRunes(strings.Join(names, in("、", ", ")), ownerCallExcerptRunes))
	case c.Action == "urgent_message" && (kind == "" || kind == "app"):
		what = in("发应用内加急到", "sent as an in-app alert to")
	}
	if conv != "" {
		what += in("「"+conv+"」", " “"+conv+"”")
	}
	if content != "" {
		what += in("：", ": ") + content
	}
	if text = showLiteral.Replace(clipRunes(oneLine(text), ownerCallExcerptRunes)); text != "" {
		what += in("：“", ": “") + text + "”"
	}
	if err == nil {
		return in("已按你的 `"+word+"` "+what+"。", "As you asked with `"+word+"`, "+what+".")
	}
	if !ownerConfirmErrIsDefiniteNotSent(err) {
		return in("不确定有没有"+what+"。没收到飞书的答复，不会重发，请到飞书看一眼。",
			"Unclear whether this was "+what+". Feishu didn't confirm. It won't be sent again, so please check in Feishu.")
	}
	reason := ""
	if e := (*extproto.Error)(nil); errors.As(err, &e) {
		reason = " Reason: " + strings.ReplaceAll(e.Code, "_", " ") + "."
	}
	return in("没有"+what+"。原因："+cmp.Or(strings.TrimSuffix(confirmReason(err), "。"), "执行时出错")+"。", "Not "+what+"."+reason)
}
