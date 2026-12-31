package duomu

import (
	"cmp"
	"errors"
	"log"
	"reflect"
	"slices"
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What the owner clearly asks for in Feishu goes out at once. The hub makes
// sure it goes out only once and tells the main chat how it went.

const errOwnerCallDone = "这个动作在这条请求里已经执行过或试过，不要再执行"

func (t *Trigger) ownerDid(ext, action string, args map[string]any) bool {
	return slices.ContainsFunc(t.OwnerDone, func(c ownerConfirm) bool {
		return c.Ext == ext && c.Action == action && reflect.DeepEqual(c.Args, args)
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
	next.OwnerDone = append(slices.Clone(t.OwnerDone), c)
	if err := sp.persistTriggerOnlyLocked(&next); err != nil {
		return extproto.Errorf(extproto.ErrInternal, "没能记下这个动作，已停止执行：%v", err)
	}
	*t = next
	return nil
}

// tellOwnerCall posts how a call went in the main chat. Calls of one request
// share a message until the owner marks it read.
func (h *extHost) tellOwnerCall(c ownerConfirm, thread string, err error) {
	word, _ := h.sp.settings().triggerWords()
	_, conv := h.confirmLabel(c)
	title := confirmActionTitle(h.manifest(c.Ext), c.Action, c.Action)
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
	line, link := ownerCallNote(c, in, word, conv, title, err), ""
	if href := inboxHrefForThread(thread); href != "" {
		link = "\n\n[" + in("查看原请求", "View request") + "](" + href + ")"
	}
	for _, e := range sp.st.Entries {
		if e.Ref == t.ID && e.Tone == toneOwnerCall && !e.Removed && !sp.st.Dismissed[e.ID] {
			e.Text = strings.TrimSuffix(e.Text, link) + "\n\n" + line + link
			sp.changed()
			return
		}
	}
	sp.addEntryReplyLocked("collie", mainThread, line+link, t.ID, toneOwnerCall, nil, nil, true)
}

const (
	toneOwnerCall         = "owner-call"
	ownerCallExcerptRunes = 60
)

func ownerCallNote(c ownerConfirm, in func(zh, en string) string, word, conv, title string, err error) string {
	what := in("执行："+title, "done ("+c.Action+")")
	if strings.HasPrefix(c.Action, "forward_") {
		what = in("转发到", "forwarded to")
	} else if c.Action == "send_message" || sendsFiles(c.Action) {
		what = in("发到", "sent to")
	}
	if conv != "" {
		what += in("「"+conv+"」", " “"+conv+"”")
	}
	if text := showLiteral.Replace(clipRunes(oneLine(actionString(c.Args, "text")), ownerCallExcerptRunes)); text != "" {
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
