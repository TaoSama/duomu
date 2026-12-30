package duomu

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

type convView struct {
	InboxConv
	Label   string `json:"label"`
	DocType string `json:"doc_type,omitempty"`
	// The last send's state, when it isn't plainly sent.
	Out *OutboxItem `json:"out,omitempty"`
	// Hidden: left out of the list (folded in the chat app, or a rule of 接入).
	Hidden bool `json:"hidden,omitempty"`
	// Avatar: where the page gets the chat's picture, through the hub.
	Avatar string `json:"avatar,omitempty"`
	// SendAs: "self" (sends as the signed-in human, e.g. Feishu), "bot" (sends
	// only as the bound bot, e.g. WeChat), or "none" when sending is unsupported.
	SendAs       string `json:"send_as,omitempty"`
	SendMedia    string `json:"send_media,omitempty"` // "all" | "images" | "none"
	NoFooter     bool   `json:"no_footer,omitempty"`
	PersonalSend bool   `json:"personal_send,omitempty"`
	BotAgent     bool   `json:"bot_agent,omitempty"`
	// BotName is the real name of the lark-bot application bound to this chat,
	// resolved from its status by binding. It is distinct from the conversation
	// name (a group's real name) and from the internal worker name.
	BotName string `json:"bot_name,omitempty"`
}

// hiddenInInbox: folded in the chat app, or caught by a rule switched on.
// Only the list leaves it out: your own trigger word works there as anywhere.
func hiddenInInbox(c InboxConv, rules []string) bool {
	if c.Folded {
		return true
	}
	for _, r := range rules {
		if r == hideMuted && c.Muted {
			return true
		}
		if text, ok := strings.CutPrefix(r, hideNamePrefix); ok && text != "" && strings.Contains(c.Name, text) {
			return true
		}
		if tag, ok := strings.CutPrefix(r, hideTagPrefix); ok && tag != "" && slices.Contains(c.Tags, tag) {
			return true
		}
	}
	return false
}

const (
	hideMuted      = "muted"
	hideNamePrefix = "name:"
	hideTagPrefix  = "tag:"
)

func (s *Server) inboxConv(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	query := r.URL.Query()
	id, lang := query.Get("id"), query.Get("lang")
	if !validInboxLanguage(lang) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的收件箱语言"})
		return
	}
	c, ok := s.ext.store.conv(id)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "no conversation " + id})
		return
	}
	if c.Kind == "doc" && c.Ext == larkxID {
		s.inboxLarkDocDetail(w, r, c)
		return
	}
	if query.Get("preview") == "1" {
		s.inboxConvPreview(w, c)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if before := query.Get("before"); before != "" {
		if len(before) > 128 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": inboxHistoryCursor, "error": "无效的历史位置，请重新打开会话"})
			return
		}
		page := s.inboxRecentWindow(r.Context(), &c, nil, nil, before, lang, false)
		if page.cursorInvalid {
			writeJSON(w, http.StatusConflict, map[string]string{"code": inboxHistoryCursor, "error": "历史位置已失效，请重新打开会话"})
			return
		}
		if page.history == nil {
			code, message := http.StatusConflict, "当前扩展不支持继续加载历史"
			if page.unavailable {
				code, message = http.StatusBadGateway, "暂时无法加载更早的消息"
			}
			writeJSON(w, code, map[string]string{"error": message})
			return
		}
		for i := range page.msgs {
			s.inboxMessageURLs(c.ID, &page.msgs[i])
			s.signInboxRead(c, &page.msgs[i])
		}
		writeJSON(w, http.StatusOK, map[string]any{"msgs": page.msgs, "history": page.history})
		return
	}
	// Nobody has opened it. A chat Duomu does not handle is read ahead only where
	// the extension keeps nothing either: the answer goes to the page and stays nowhere.
	prefetch := query.Get("prefetch") == "1"
	if prefetch && !c.On && !s.ext.run(c.Ext).prefetches() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	outs := map[string]*OutboxItem{}
	for _, o := range s.ext.store.outs(`conv = ?`, id) {
		outs[o.Ref] = o
	}
	msgs := s.ext.store.msgs(id, time.Time{})
	if !c.On {
		// A closed conversation shows its source window plus any outbox sends
		// made from Duomu, never saved incoming request context.
		var sent []InboxMsg
		for _, m := range msgs {
			if m.Ref != "" {
				sent = append(sent, m)
			}
		}
		msgs = sent
	}
	var recent inboxRecentResult
	if prefetch {
		var read bool
		if recent, read = s.inboxReadAhead(r.Context(), &c, msgs, outs, lang); !read {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	} else {
		if query.Get("timed_out") == "1" {
			s.ext.preloadLine(c.Ext).single()
		}
		recent = s.inboxRecentWindow(r.Context(), &c, msgs, outs, "", lang, false)
	}
	if now, ok := s.ext.store.conv(id); prefetch && (!ok || c.On && !now.On) { // switched off meanwhile
		w.WriteHeader(http.StatusNoContent)
		return
	}
	msgs = recent.msgs
	if recent.history != nil && recent.history.Read != nil && !prefetch {
		c = s.observeInboxRead(c, recent.history.Read)
	}
	if recent.localized {
		if recent.chatName != "" {
			c.Name = recent.chatName
		}
		if at, preview := latestLine(msgs); !at.IsZero() && !at.Before(c.LastAt) {
			c.LastAt, c.Preview = at, preview
			last := msgs[len(msgs)-1]
			c.LatestTopic = latestTopicTarget(cmp.Or(last.SourceID, last.ID), last.LarkMessage)
		}
	}
	for i := range msgs {
		s.inboxMessageURLs(c.ID, &msgs[i])
		if recent.history != nil && recent.history.Read != nil {
			s.signInboxRead(c, &msgs[i])
		}
	}
	out := map[string]any{"conv": s.convView(c), "msgs": msgs, "outbox": outs, "history_unavailable": recent.unavailable}
	if recent.connecting {
		out["history_connecting"] = true
	}
	if recent.history != nil {
		out["history"] = recent.history
	}
	if recent.lark != nil {
		out["lark"] = recent.lark
	}
	// Hub time ends before JSON encoding. Connector time includes the
	// extension and the round trip. The remainder also covers queueing and
	// serialization in both processes and on the node relay.
	timing := func(name string, elapsed time.Duration) {
		w.Header().Add("Server-Timing", fmt.Sprintf("%s;dur=%.2f", name, elapsed.Seconds()*1000))
	}
	timing("hub", time.Since(started)-recent.connector)
	if recent.connector > 0 {
		timing("connector", recent.connector)
	}
	if recent.extension > 0 {
		timing("extension", recent.extension)
		timing("relay", recent.connector-recent.extension)
	}
	writeJSON(w, 200, out)
}

func validInboxLanguage(lang string) bool {
	return lang == "" || lang == "zh" || lang == "en"
}

func (s *Server) inboxSetConv(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID             string  `json:"id"`
		On             *bool   `json:"on"`
		Anyone         *bool   `json:"anyone"`
		AllowDangerous *bool   `json:"allow_dangerous"`
		Handler        *string `json:"handler"`
		Seen           bool    `json:"seen"`
	}
	if !decode(w, r, &body) {
		return
	}
	if current, ok := s.ext.store.conv(body.ID); ok && current.Kind == "doc" {
		docError(w, http.StatusBadRequest, "文档评论请在文档详情中操作", "")
		return
	}
	// Ingestion and the delivery journal take the same lock before reading
	// the conversation, so they see either side of a committed change.
	sup := s.currentSuper()
	sup.mu.Lock()
	var previous InboxConv
	c, ok, err := s.ext.store.changeConv(body.ID, func(c *InboxConv) error {
		previous = *c
		if body.On != nil {
			c.On = *body.On
		}
		if body.Anyone != nil {
			c.Anyone = *body.Anyone
		}
		if body.Handler != nil && (*body.Handler == handlerCollie || *body.Handler == handlerAgent) {
			c.Handler = *body.Handler
		}
		if body.On != nil && *body.On {
			c.Handed = time.Now() // what came before isn't context for the first request
		}
		return c.setLarkAccess(previous, body.AllowDangerous)
	})
	sup.mu.Unlock()
	if err == nil && ok && c.Ext == larkxID &&
		(c.AllowDangerous != previous.AllowDangerous || c.larkPublic() != previous.larkPublic()) {
		operator := "browser"
		if master, _ := s.identity(r); master {
			operator = "master"
		}
		log.Printf("larkx guard policy=%s config conv=%q operator=%s public=%t dangerous=%t grant=%d epoch=%d",
			larkPolicyVersion, c.ID, operator, c.larkPublic(), c.AllowDangerous, c.LarkGrant, c.LarkPublicEpoch)
	}
	if err != nil {
		if errors.Is(err, errLarkAccess) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		} else {
			log.Printf("ext: update conversation: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "未能保存会话设置"})
		}
		return
	}
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "no conversation " + body.ID})
		return
	}
	if body.Seen || body.On != nil {
		s.ext.readConvs([]string{c.ID}) // best-effort mark on settings changes
		c, _ = s.ext.store.conv(c.ID)
	}
	if body.On != nil && !*body.On {
		s.ext.store.dropMsgs(c.ID) // a closed chat keeps only its preview (§7)
	}
	writeJSON(w, 200, map[string]any{"conv": s.convView(c)})
}

// convView is one conversation as the page gets it: its label and its picture through the hub.
func (s *Server) convView(c InboxConv) convView {
	sendAs, sendMedia, noFooter := s.ext.convSendCaps(c)
	v := convView{InboxConv: s.ext.displayConversation(c), Label: c.Ext, Avatar: s.ext.convAvatarPath(c), SendAs: sendAs, SendMedia: sendMedia, NoFooter: noFooter, PersonalSend: s.ext.personalRoute(c) != nil}
	if c.Ext == larkxID && c.Kind == "doc" {
		v.DocType = larkDocIconType(c)
	}
	v.Doc = nil // source token and account stay on the hub and connector
	if c.Ext == larkBotID {
		v.BotAgent = s.ext.larkBotRoute(c, s.ext.setting(larkBotID)).profile.Enabled
		if bot := botStatusForChat(s.ext.larkBotStatus(), c.Chat); bot != nil {
			v.BotName = bot.Name
		}
	}
	if m := s.ext.manifest(c.Ext); m != nil {
		v.Label = extLabel(m)
	}
	return v
}
