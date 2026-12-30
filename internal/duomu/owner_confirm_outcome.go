package duomu

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"regexp"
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

const (
	confirmReasonRunes = 80
	confirmUnclear     = "没有得到明确结果"
)

var (
	confirmPlainReason = regexp.MustCompile(`^[\p{Han}0-9，。、；：！？（）“”「」… ]+$`)
	confirmLongNumber  = regexp.MustCompile(`[0-9]{4}`) // an ID
	// Anything not listed, or not plain, is told as confirmUnclear or 没能执行.
	confirmReasons = map[string]string{
		extproto.ErrInvalidParams:     "内容或参数不符合要求",
		extproto.ErrCannotSend:        "飞书没有接受",
		extproto.ErrMessageRecalled:   "目标消息已撤回",
		extproto.ErrMessageNotFound:   "找不到目标消息",
		extproto.ErrMessageUnreadable: "看不到目标消息",
		extproto.ErrTimeout:           "等飞书答复超时",
		extproto.ErrUncertain:         confirmUnclear,
		errAccountChanged:             "飞书账号换过了",
		errRefused:                    "没有权限或已被拦下",
		errScopeRefused:               "没有权限或已被拦下",
		"forbidden":                   "没有权限或已被拦下",
		"disabled":                    "这个动作没有开启",
		"unsupported":                 "飞书扩展不支持这个动作",
		errUnknownAction:              "飞书扩展不支持这个动作",
	}
)

// confirmTold is a reason written for the owner. The call did not run.
type confirmTold string

func (r confirmTold) Error() string { return string(r) }
func (r confirmTold) Unwrap() error { return extproto.Errorf(errRefused, "%s", string(r)) }

// confirmReason says why in words fit for the chat.
func confirmReason(err error) string {
	fallback := "没能执行"
	if errors.As(err, new(uncertainConfirm)) {
		fallback = confirmUnclear
	}
	if told := confirmTold(""); errors.As(err, &told) {
		return string(told)
	}
	var e *extproto.Error
	if !errors.As(err, &e) {
		return fallback
	}
	known, ok := confirmReasons[e.Code]
	if !ok {
		return fallback
	}
	if confirmPlainReason.MatchString(e.Message) && !confirmLongNumber.MatchString(e.Message) && utf8.RuneCountInString(e.Message) <= confirmReasonRunes {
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

func (h *extHost) shortConfirmLabel(c ownerConfirm) string {
	title := c.Action
	if h != nil {
		if m := h.manifest(c.Ext); m != nil {
			if a := m.action(c.Action); a != nil && a.Description != "" {
				title, _, _ = strings.Cut(a.Description, "。")
				title, _, _ = strings.Cut(title, "，")
			}
		}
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

// confirmWhatWhere tells a call apart from the others, and where to look for it.
func (h *extHost) confirmWhatWhere(c ownerConfirm) (what, where string) {
	what, conv := h.confirmLabel(c)
	if text := oneLine(actionString(c.Args, "text")); text != "" {
		what += "“" + showLiteral.Replace(clip(text, confirmExcerptRunes)) + "”"
	}
	if conv == "" {
		return what, "飞书对应的文档"
	}
	return what, "飞书会话“" + conv + "”"
}

func (h *extHost) confirmResult(c ownerConfirm, err error) string {
	what, _ := h.confirmLabel(c)
	switch {
	case err == nil:
		return what + "：已成功"
	case errors.As(err, new(uncertainConfirm)):
		return what + "：结果不明，可能已经执行，不会自动重试，请到飞书核对。原因：" + confirmReason(err)
	case extproto.IsCode(err, errNeedsConfirm):
		return what + "：失败，没有执行。原因：确认已撤回或过期"
	}
	return what + "：失败，没有执行。原因：" + confirmReason(err)
}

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
