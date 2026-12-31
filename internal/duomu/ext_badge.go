package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// 角标发送: larkx sends a message through a Feishu app of yours, and Feishu names
// that app under it. The app is only allowed messages that you looked over and
// sent yourself, to people of your company, one conversation at a time.

const (
	badgeStatusWait = 40 * time.Second // it asks Feishu several things about each app
	badgeSendWait   = 25 * time.Second // on top of a send's own wait: it can still go out as usual after that

	errBadge = "badge_unavailable"
)

// sendSeen is what is known of how you came to send a message. Whatever does
// not say so leaves it empty: automatic replies, timers, requests carried out at once.
type sendSeen struct {
	Whole    bool // you sent it yourself with its recipient and all of its text and pictures in view
	Hidden   bool // it carries a file or link that was shown by name only
	Chats    int  // how many conversations that one decision of yours sends to
	Personal bool // it goes to the bot's own chat with you, see larkBotPersonalRoute
}

// noBadge is why such a message must not carry the badge, "" when it may. It is
// the only place that decides this; that the chat is inside your company, which
// only Feishu can tell, is up to larkx (lark_badge.py).
func (s sendSeen) noBadge() string {
	switch {
	case !s.Whole:
		return "没有经你逐条确认"
	case s.Hidden:
		return "带了看不到内容的文件"
	case s.Chats != 1:
		return "一次发给多个会话"
	case s.Personal:
		return "发给机器人的私聊"
	}
	return ""
}

// badgeFor is the app to send a message through, and why not when 角标发送 is on
// but this message goes out as usual.
func (h *extHost) badgeFor(ext string, seen sendSeen) (app, why string) {
	app = h.triggerSettings().ExtBadgeApp
	if app == "" || ext != larkxID {
		return "", ""
	}
	if why = seen.noBadge(); why != "" {
		return "", why
	}
	return app, ""
}

// seen says how an outgoing message was approved. inlined: files of it went into
// the text as links when it was sent.
func (o *OutboxItem) seen(inlined bool) sendSeen {
	hidden := inlined || slices.ContainsFunc(o.Files, func(f OutFile) bool {
		return f.Link != "" || !strings.HasPrefix(f.Mime, "image/")
	})
	return sendSeen{Whole: o.Seen, Hidden: hidden, Chats: 1, Personal: o.Personal != nil}
}

// seen says how a call you approved was shown to you.
func (c ownerConfirm) seen() sendSeen {
	return sendSeen{Whole: c.Named, Hidden: sendsFiles(c.Action), Chats: c.Chats}
}

// noteTargets records, on the calls one answer shows, which name the chat they
// write to and how many chats a yes to that answer writes to.
func (h *extHost) noteTargets(shown []ownerConfirm) {
	chats := map[string]bool{}
	for i, c := range shown {
		for _, k := range []string{"chat", "target"} {
			if chat := strings.TrimSpace(actionString(c.Args, k)); chat != "" {
				chats[convID(c.Ext, chat)] = true
			}
		}
		conv, ok := h.store.conv(convID(c.Ext, strings.TrimSpace(actionString(c.Args, "chat"))))
		shown[i].Named = ok && conv.Name != ""
	}
	for i := range shown {
		shown[i].Chats = len(chats)
	}
}

func noteNoBadge(ext, ref, why string) {
	if why != "" {
		log.Printf("ext %s: %s went out without the badge: %s", ext, ref, why)
	}
}

func (h *extHost) badgeStatus(ctx context.Context) (extproto.BadgeStatus, error) {
	var st extproto.BadgeStatus
	r := h.run(larkxID)
	if r == nil || !r.running() {
		return st, extproto.Errorf(extproto.ErrNotRunning, "飞书扩展没有运行")
	}
	ctx, cancel := context.WithTimeout(ctx, badgeStatusWait)
	defer cancel()
	err := r.call(ctx, extproto.MBadgeStatus, extproto.BadgeStatusRequest{Contribution: r.man.Contributes.Connector.ID}, &st)
	if extproto.IsCode(err, extproto.ErrUnknownMethod) {
		err = extproto.Errorf(extproto.ErrUnknownMethod, "飞书扩展版本太旧，请先更新")
	}
	return st, err
}

// pickBadgeApp is the app to save for 角标发送, "" for none. One that is new has to
// be among those of the computer larkx runs on and able to send for you.
func (h *extHost) pickBadgeApp(ctx context.Context, app string) (extproto.BadgeBot, error) {
	if app == "" {
		return extproto.BadgeBot{}, nil
	}
	if set := h.triggerSettings(); app == set.ExtBadgeApp {
		return extproto.BadgeBot{App: app, Name: set.ExtBadgeName}, nil
	}
	st, err := h.badgeStatus(ctx)
	if err != nil {
		return extproto.BadgeBot{}, err
	}
	i := slices.IndexFunc(st.Bots, func(b extproto.BadgeBot) bool { return b.App == app })
	if i < 0 {
		return extproto.BadgeBot{}, extproto.Errorf(errBadge, "这台电脑上没有这个机器人")
	}
	if st.Bots[i].Code != "" {
		return extproto.BadgeBot{}, extproto.Errorf(errBadge, "这个机器人还不能用来发消息，没有开启")
	}
	return st.Bots[i], nil
}

// extBadge handles GET /api/ext/badge: the apps to choose from and what each lacks.
func (s *Server) extBadge(w http.ResponseWriter, r *http.Request) {
	st, err := s.ext.badgeStatus(r.Context())
	if err != nil {
		writeBadgeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func writeBadgeError(w http.ResponseWriter, err error) {
	text := err.Error()
	var e *extproto.Error
	if errors.As(err, &e) {
		text = e.Message
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": text})
}
