package duomu

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What the owner, and the assistant that goes on, are told of the calls the hub
// ran. It lands in a group, so an error's own words only get there when they are
// plain Chinese prose; paths, codes and traces stay in the log.

// uncertainConfirm marks an outcome nobody can tell.
type uncertainConfirm struct{ error }

func (u uncertainConfirm) Unwrap() error { return u.error }

const confirmReasonRunes = 80

var (
	confirmPlainReason = regexp.MustCompile(`^[\p{Han}0-9，。、；：！？（）“”「」… ]+$`)
	confirmLongNumber  = regexp.MustCompile(`[0-9]{4}`) // an ID
	// What to say when an error's own words will not do. Codes not listed say
	// nothing the owner could use, whatever their words.
	confirmReasons = map[string]string{
		extproto.ErrInvalidParams:     "参数无效",
		extproto.ErrCannotSend:        "飞书拒收",
		extproto.ErrMessageRecalled:   "该消息已撤回或移除",
		extproto.ErrMessageNotFound:   "该消息不存在或已被移除",
		extproto.ErrMessageUnreadable: "当前飞书用户无权读取此内容",
		extproto.ErrTimeout:           "没收到飞书的答复",
		extproto.ErrUncertain:         "没收到飞书的答复",
		errAccountChanged:             "飞书本人账号已变更",
		errRefused:                    "",
		errScopeRefused:               "",
	}
)

// confirmTold is a reason written for the owner. The call did not run.
type confirmTold string

func (r confirmTold) Error() string { return string(r) }
func (r confirmTold) Unwrap() error { return extproto.Errorf(errRefused, "%s", string(r)) }

// confirmReason says why in words fit for the chat, or nothing.
func confirmReason(err error) string {
	if told := confirmTold(""); errors.As(err, &told) {
		return string(told)
	}
	var e *extproto.Error
	if !errors.As(err, &e) {
		return ""
	}
	known, ok := confirmReasons[e.Code]
	if ok && confirmPlainReason.MatchString(e.Message) && !confirmLongNumber.MatchString(e.Message) && utf8.RuneCountInString(e.Message) <= confirmReasonRunes {
		return e.Message
	}
	return known
}

// logConfirm keeps the details out of the chat.
func logConfirm(c ownerConfirm, what string, err error) {
	detail := err.Error()
	if larkCredentialType(detail) != "" {
		detail = "details withheld: they hold a credential"
	}
	log.Printf("ext %s: confirmed %s %s %s: %s", c.Ext, c.Action, c.ID, what, detail)
}

func confirmActionTitle(m *ExtManifest, action, fallback string) string {
	if m != nil {
		if a := m.action(action); a != nil && a.Description != "" {
			title, _, _ := strings.Cut(a.Description, "。")
			title, _, _ = strings.Cut(title, "，")
			return title
		}
	}
	return fallback
}

func (h *extHost) shortConfirmLabel(c ownerConfirm) string {
	title := c.Action
	if h != nil {
		title = confirmActionTitle(h.manifest(c.Ext), c.Action, title)
	}
	for _, key := range []string{"chat", "target"} {
		if raw := strings.TrimSpace(actionString(c.Args, key)); raw != "" {
			if h != nil && h.store != nil {
				if conv, ok := h.store.conv(convID(c.Ext, raw)); ok && conv.Name != "" {
					return fmt.Sprintf("%s（%s）", title, conv.Name)
				}
			}
			break
		}
	}
	return title
}

// confirmLabel names a call and the conversation it is for, if any.
func (h *extHost) confirmLabel(c ownerConfirm) (what, conv string) {
	if to := cmp.Or(actionString(c.Args, "target"), actionString(c.Args, "chat")); to != "" {
		conv = h.convLabel(convID(c.Ext, to))
	}
	if what = directConfirmActions[c.Action]; what == "" {
		return h.shortConfirmLabel(c), conv
	}
	if conv != "" {
		what += "（" + conv + "）"
	}
	return what, conv
}

const confirmExcerptRunes = 20

func confirmExcerpt(what string, c ownerConfirm) string {
	if text := oneLine(actionString(c.Args, "text")); text != "" {
		what += "“" + showLiteral.Replace(clip(text, confirmExcerptRunes)) + "”"
	}
	return what
}

// paths are the files c sends, each once.
func (c ownerConfirm) paths() (out []string) {
	for path := range strings.Lines(actionString(c.Args, "paths")) {
		if path = strings.TrimSpace(path); path != "" && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// The inbox already holds the store lock. Avoid calling conv here.
func (st *extStore) canceledConfirmLabel(m *ExtManifest, c ownerConfirm) string {
	what := directConfirmActions[c.Action]
	if what == "" {
		what = confirmActionTitle(m, c.Action, "待确认操作")
	}
	if to := cmp.Or(actionString(c.Args, "target"), actionString(c.Args, "chat")); to != "" {
		if conv := st.conversationLocked(convID(c.Ext, to)); conv != nil && conv.Name != "" {
			what = "给“" + conv.Name + "”" + what
		}
	}
	if sendsFiles(c.Action) {
		paths := c.paths()
		unit := " 个"
		if c.Action == "send_images" {
			unit = " 张"
		}
		if len(paths) > 0 {
			what += fmt.Sprintf(" %d%s", len(paths), unit)
		}
	}
	return confirmExcerpt(what, c)
}

// confirmWhatWhere tells a call apart from the others, and where to look for it.
func (h *extHost) confirmWhatWhere(c ownerConfirm) (what, where string) {
	what, conv := h.confirmLabel(c)
	what = confirmExcerpt(what, c)
	if conv == "" {
		return what, "飞书对应的文档"
	}
	return what, "飞书会话“" + conv + "”"
}

func (h *extHost) confirmResult(c ownerConfirm, err error) string {
	what, _ := h.confirmLabel(c)
	if err == nil {
		return what + "：已成功"
	}
	outcome, reason := "失败，没有执行。", confirmReason(err)
	switch {
	case reason == confirmCanceled:
		return what + "：" + ownerConfirmCanceledText
	case errors.As(err, new(uncertainConfirm)):
		outcome = "结果不明，可能已经执行，不会自动重试，请到飞书核对。"
	case extproto.IsCode(err, errNeedsConfirm):
		reason = confirmWithdrawn
	}
	if reason != "" {
		reason = "原因：" + reason
	}
	return what + "：" + outcome + reason
}

// ownerConfirmCanceledText tells of a call the owner called off.
const ownerConfirmCanceledText = "已取消，没有执行。"

func ownerConfirmSummary(results []string) string {
	if len(results) == 1 {
		return "按你的确认处理完了。\n\n" + results[0]
	}
	var b strings.Builder
	b.WriteString("按你的确认处理完了：\n")
	for i, r := range results {
		fmt.Fprintf(&b, "\n%d. %s", i+1, r)
	}
	return b.String()
}
