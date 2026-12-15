package collie

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

const (
	larkShowRecalledKey  = "show_recalled"
	recalledFallbackText = "撤回了一条消息"
)

func plainRecalledView() *extproto.MessageView {
	return &extproto.MessageView{
		Kind:  "recalled",
		Nodes: []extproto.MessageNode{{Kind: "text", Text: recalledFallbackText}},
	}
}

func (h *extHost) larkBoolConfig(key string) bool {
	if h == nil {
		return false
	}
	v, _ := h.setting(larkxID).Config[key].(bool)
	return v
}

func (h *extHost) larkShowRecalled() bool { return h.larkBoolConfig(larkShowRecalledKey) }

func sanitizeHiddenRecalled(msgs []InboxMsg) {
	for i := range msgs {
		if msgs[i].View != nil && msgs[i].View.Kind == "recalled" && msgs[i].View.Tone == "cached" {
			msgs[i].Text = recalledFallbackText
			msgs[i].View = plainRecalledView()
		}
	}
}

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
	BotName      string `json:"bot_name,omitempty"`
	ShowRecalled bool   `json:"show_recalled,omitempty"`
}

func (s *Server) inboxList(w http.ResponseWriter, r *http.Request) {
	convs := s.ext.store.list(r.URL.Query().Get("ext"))
	out := make([]convView, 0, len(convs))
	hides := map[string][]string{}
	iconURLs := map[string]string{}
	readBack := map[string]bool{} // extensions that mark what you read here read in the app too
	for _, c := range convs {
		if c.DocAlias != "" || !s.ext.showLarkDoc(c) {
			continue
		}
		v := s.convView(c)
		v.ReadTopics = nil // comment positions are scoped to an opened conversation
		if m := s.ext.manifest(c.Ext); m != nil {
			if _, ok := hides[c.Ext]; !ok {
				if m.IconURL != "" {
					iconURLs[c.Ext] = m.IconURL
				}
				cfg := s.ext.setting(c.Ext).Config
				hides[c.Ext] = m.hides(cfg)
				if m.readBack(cfg) {
					readBack[c.Ext] = true
				}
			}
		}
		v.Hidden = hiddenInInbox(c, hides[c.Ext])
		if c.On {
			v.Out = s.ext.store.lastOut(c.ID)
		}
		out = append(out, v)
	}
	now := time.Now()
	writeExtView(w, r, map[string]any{
		"convs": out, "trigger": s.ext.trigger(), "read_back": readBack, "doc_read_back": s.ext.larkDocReadBack(), "icon_urls": iconURLs,
		"channel_issues": s.ext.inboxChannelIssues(now), "channel_sync": s.ext.inboxChannelSync(now),
		"channels": s.ext.inboxItemChannels(r.Context()),
	})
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
	id := r.URL.Query().Get("id")
	c, ok := s.ext.store.conv(id)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "no conversation " + id})
		return
	}
	if c.Kind == "doc" && c.Ext == larkxID {
		s.inboxLarkDocDetail(w, r, c)
		return
	}
	if r.URL.Query().Get("preview") == "1" {
		s.inboxConvPreview(w, c)
		return
	}
	if before := r.URL.Query().Get("before"); before != "" {
		if len(before) > 128 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": inboxHistoryCursor, "error": "无效的历史位置，请重新打开会话"})
			return
		}
		page := s.inboxRecentWindow(r.Context(), &c, nil, nil, before)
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
		s.ext.store.scrubConvSnapshot(&c, page.msgs, nil)
		if c.Ext == larkxID && !s.ext.larkShowRecalled() {
			sanitizeHiddenRecalled(page.msgs)
		}
		writeJSON(w, http.StatusOK, map[string]any{"msgs": page.msgs, "history": page.history})
		return
	}
	outs := map[string]*OutboxItem{}
	for _, o := range s.ext.store.outs(`conv = ?`, id) {
		outs[o.Ref] = o
	}
	msgs := s.ext.store.msgs(id, time.Time{})
	if !c.On {
		// A closed conversation shows its source window plus any outbox sends
		// made from Collie, never saved incoming request context.
		var sent []InboxMsg
		for _, m := range msgs {
			if m.Ref != "" {
				sent = append(sent, m)
			}
		}
		msgs = sent
	}
	recent := s.inboxRecent(r.Context(), &c, msgs, outs)
	msgs = recent.msgs
	if recent.history != nil && recent.history.Read != nil {
		c = s.observeInboxRead(c, recent.history.Read)
	}
	for i := range msgs {
		s.inboxMessageURLs(c.ID, &msgs[i])
		if recent.history != nil && recent.history.Read != nil {
			s.signInboxRead(c, &msgs[i])
		}
	}
	s.ext.store.scrubConvSnapshot(&c, msgs, outs)
	if c.Ext == larkxID && !s.ext.larkShowRecalled() {
		sanitizeHiddenRecalled(msgs)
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
	s.sup.mu.Lock()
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
	s.sup.mu.Unlock()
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
	if c.Ext == larkxID {
		v.ShowRecalled = s.ext.larkShowRecalled()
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
