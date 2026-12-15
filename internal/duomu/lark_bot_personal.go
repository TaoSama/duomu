package duomu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkBotPersonalCap = "bot_dm_text"
	personalProofCode  = "Collie-DM-"
	personalProofTTL   = 5 * time.Minute
	personalSendTTL    = 5 * time.Minute
)

type larkBotPersonalRoute struct {
	Account string `json:"account"`
	Chat    string `json:"chat"`     // raw larkx chat ID
	BotChat string `json:"bot_chat"` // full lark-bot binding/chat ID
}

type larkBotPersonalLink struct {
	larkBotPersonalRoute
	Enabled bool `json:"enabled"`
}

type larkBotPersonalProof struct {
	owner, account, chat, code string
	botChat                    string
	at, until                  time.Time
}

type larkBotPersonalState struct {
	mu     sync.Mutex
	proofs map[string]larkBotPersonalProof
}

type larkBotPersonalCandidate struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type larkBotPersonalView struct {
	Available     bool                       `json:"available"`
	Linked        bool                       `json:"linked"`
	Enabled       bool                       `json:"enabled"`
	Challenge     string                     `json:"challenge,omitempty"`
	Conversation  string                     `json:"conversation,omitempty"`
	Conversations []larkBotPersonalCandidate `json:"conversations,omitempty"`
}

func (h *extHost) larkxPersonal() (*extRun, string) {
	r := h.run(larkxID)
	if r == nil || !h.setting(larkxID).Enabled || !r.man.has(capSend) || !r.man.has(larkBotPersonalCap) {
		return nil, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc.State != extRunning || r.peer == nil || r.status.State != extproto.StateOK || r.status.AccountID == "" {
		return nil, ""
	}
	return r, r.status.AccountID
}

func botPersonalKey(binding string) string { return "lark_bot_personal:" + binding }

func (h *extHost) readBotPersonal(binding string) (larkBotPersonalLink, error) {
	var link larkBotPersonalLink
	raw, err := h.store.readKV(botPersonalKey(binding))
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &link)
	}
	return link, err
}

func (h *extHost) writeBotPersonal(binding string, link larkBotPersonalLink) error {
	raw, err := json.Marshal(link)
	if err != nil {
		return err
	}
	return h.store.writeKV(botPersonalKey(binding), string(raw))
}

func (c InboxConv) isLarkxBotDM() bool {
	return c.Ext == larkxID && c.Kind == "dm" && slices.Contains(c.Tags, "bot")
}

func personalBotBinding(bot *extproto.BotStatus) *extproto.ChannelBinding {
	if bot == nil || bot.Detail["connected"] == false {
		return nil
	}
	return verifiedBotBinding(bot)
}

func (h *extHost) personalBindingForBot(id string) *extproto.ChannelBinding {
	for _, bot := range h.larkBotStatus().Bots {
		if bot.ID == id {
			return personalBotBinding(&bot)
		}
	}
	return nil
}

func (h *extHost) personalRoute(c InboxConv) *larkBotPersonalRoute {
	if !c.isBotOwnerDM() || !h.setting(larkBotID).Enabled {
		return nil
	}
	r, account := h.larkxPersonal()
	if r == nil {
		return nil
	}
	binding := personalBotBinding(botStatusForChat(h.larkBotStatus(), c.Chat))
	if binding == nil {
		return nil
	}
	return h.boundPersonalRoute(c, account, binding.ID)
}

func (c InboxConv) isBotOwnerDM() bool {
	return c.Ext == larkBotID && c.Kind == "dm" && c.Owner
}

func (h *extHost) boundPersonalRoute(c InboxConv, account, binding string) *larkBotPersonalRoute {
	link, err := h.readBotPersonal(binding)
	if err != nil {
		log.Printf("lark-bot: read personal DM: %v", err)
		return nil
	}
	if !link.Enabled || link.Account != account || link.BotChat != c.Chat {
		return nil
	}
	target, ok := h.store.conv(convID(larkxID, link.Chat))
	if !ok || !target.isLarkxBotDM() {
		return nil
	}
	return &link.larkBotPersonalRoute
}

// currentPersonalRoute checks both live connectors before a queued send. A
// restart can leave account status empty briefly. A different account, disabled
// link or revoked bot binding ends the queued send instead of changing identity.
func (h *extHost) currentPersonalRoute(ctx context.Context, r *extRun, c InboxConv, saved larkBotPersonalRoute) (*larkBotPersonalRoute, error) {
	bot := h.run(larkBotID)
	if !c.isBotOwnerDM() || bot == nil || !h.setting(larkBotID).Enabled ||
		!h.setting(larkxID).Enabled || h.run(larkxID) != r || r.man.ID != larkxID || !r.man.has(larkBotPersonalCap) {
		return nil, errors.New("飞书本人私聊连接已变更")
	}
	actual, account := h.larkxPersonal()
	if actual == nil {
		r.mu.Lock()
		state := r.status.State
		r.mu.Unlock()
		if state == extproto.StateNotSignedIn {
			return nil, errors.New("飞书个人号已退出")
		}
		return nil, extproto.Errorf(extproto.ErrNotReady, "正在连接飞书个人号")
	}
	if account != saved.Account {
		return nil, errors.New("飞书个人号已变更")
	}
	binding, err := bot.larkBotBinding(ctx, c.Chat)
	if err != nil {
		if extproto.IsCode(err, extproto.ErrCannotSend) {
			return nil, errors.New("飞书机器人会话授权已变更")
		}
		return nil, extproto.Errorf(extproto.ErrNotReady, "正在连接飞书机器人")
	}
	if live := personalBotBinding(botStatusForChat(h.larkBotStatus(), c.Chat)); live == nil || *live != binding {
		return nil, extproto.Errorf(extproto.ErrNotReady, "正在连接飞书机器人")
	}
	route := h.boundPersonalRoute(c, account, binding.ID)
	if route == nil || *route != saved {
		return nil, errors.New("飞书本人私聊连接已变更")
	}
	return route, nil
}

func (h *extHost) acceptLarkBotPersonalChallenge(in incomingMsg) bool {
	if !in.Owner || in.Updated || in.ChatKind != "dm" {
		return false
	}
	binding, _, ok := strings.Cut(in.Chat, "/")
	raw, code := strings.CutPrefix(in.Text, personalProofCode)
	if !ok || !code || len(raw) != 32 {
		return false
	}
	if _, err := hex.DecodeString(raw); err != nil {
		return false
	}
	p := &h.store.botPersonal
	p.mu.Lock()
	defer p.mu.Unlock()
	proof, ok := p.proofs[binding]
	if ok && in.Sender == proof.owner && in.Text == proof.code &&
		!in.At.Before(proof.at.Add(-time.Second)) && !in.At.After(proof.until) && !time.Now().After(proof.until) &&
		(proof.botChat == "" || proof.botChat == in.Chat) {
		proof.botChat = in.Chat
		p.proofs[binding] = proof
	}
	// The reserved verification format stays out of prompts even if the event
	// is retried after the proof was consumed or expired.
	return true
}

func (h *extHost) personalView(binding, account string) (larkBotPersonalView, error) {
	var view larkBotPersonalView
	if link, err := h.readBotPersonal(binding); err != nil {
		return view, err
	} else if link.Chat != "" {
		view.Linked = account == "" || account == link.Account
		view.Enabled = view.Linked && link.Enabled
	}
	view.Available = account != ""
	if view.Available {
		for _, c := range h.store.list(larkxID) {
			if c.isLarkxBotDM() {
				view.Conversations = append(view.Conversations, larkBotPersonalCandidate{ID: c.ID, Name: c.Name})
			}
		}
	}
	p := &h.store.botPersonal
	p.mu.Lock()
	defer p.mu.Unlock()
	if proof, ok := p.proofs[binding]; ok && proof.account == account && time.Now().Before(proof.until) {
		view.Challenge, view.Conversation = proof.code, convID(larkxID, proof.chat)
	}
	return view, nil
}

func (h *extHost) startPersonalProof(binding *extproto.ChannelBinding, account, target string) error {
	c, ok := h.store.conv(target)
	if !ok || !c.isLarkxBotDM() {
		return errors.New("请选择已在收件箱显示的飞书机器人私聊")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	now := time.Now()
	p := &h.store.botPersonal
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proofs == nil {
		p.proofs = make(map[string]larkBotPersonalProof)
	}
	for id, proof := range p.proofs {
		if now.After(proof.until) {
			delete(p.proofs, id)
		}
	}
	p.proofs[binding.ID] = larkBotPersonalProof{owner: binding.Owner, account: account, chat: c.Chat,
		code: personalProofCode + hex.EncodeToString(nonce[:]), at: now, until: now.Add(personalProofTTL)}
	return nil
}

func (h *extHost) verifyPersonalProof(ctx context.Context, r *extRun, botID string, binding *extproto.ChannelBinding, account string) error {
	p := &h.store.botPersonal
	p.mu.Lock()
	proof := p.proofs[binding.ID]
	p.mu.Unlock()
	if proof.account != account || proof.owner != binding.Owner || time.Now().After(proof.until) {
		return errors.New("验证码已失效，请重新绑定")
	}
	if proof.botChat == "" {
		return errors.New("机器人尚未收到验证码，请从选中的飞书私聊发送后重试")
	}
	var result struct {
		Verified bool `json:"verified"`
	}
	args := map[string]any{"account": account, "chat": proof.chat, "code": proof.code}
	if err := r.call(ctx, "connector.bot_dm.verify", args, &result); err != nil {
		return errors.New("读取飞书私聊失败，请重试")
	}
	if !result.Verified {
		return errors.New("飞书个人号未在选中的机器人私聊中发出该验证码")
	}
	current, currentAccount := h.larkxPersonal()
	active := h.personalBindingForBot(botID)
	if current != r || currentAccount != account || active == nil || *active != *binding {
		return errors.New("飞书账号或机器人已变更，请重新绑定")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proofs[binding.ID] != proof || time.Now().After(proof.until) {
		return errors.New("验证码已失效，请重新绑定")
	}
	link := larkBotPersonalLink{larkBotPersonalRoute: larkBotPersonalRoute{
		Account: account, Chat: proof.chat, BotChat: proof.botChat,
	}, Enabled: true}
	if err := h.writeBotPersonal(binding.ID, link); err != nil {
		return err
	}
	delete(p.proofs, binding.ID)
	return nil
}

func (s *Server) larkBotPersonal(w http.ResponseWriter, r *http.Request) {
	h := s.ext
	var body struct {
		BotID        string `json:"bot_id"`
		Action       string `json:"action"`
		Conversation string `json:"conversation"`
	}
	if r.Method == http.MethodPost {
		if !decode(w, r, &body) {
			return
		}
	} else {
		body.BotID = r.URL.Query().Get("bot_id")
	}
	run, account := h.larkxPersonal()
	binding := h.personalBindingForBot(body.BotID)
	if binding == nil {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, larkBotPersonalView{})
		} else {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "请先连接飞书机器人"})
		}
		return
	}
	var err error
	if r.Method == http.MethodPost {
		if run == nil && body.Action != "disable" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "请先在接入中启用并登录飞书个人号"})
			return
		}
		switch body.Action {
		case "begin":
			err = h.startPersonalProof(binding, account, body.Conversation)
		case "verify":
			ctx, cancel := context.WithTimeout(r.Context(), inboxRecentWait)
			defer cancel()
			err = h.verifyPersonalProof(ctx, run, body.BotID, binding, account)
		case "enable", "disable":
			p := &h.store.botPersonal
			p.mu.Lock()
			link, readErr := h.readBotPersonal(binding.ID)
			err = readErr
			if err == nil {
				if link.Chat == "" || (body.Action == "enable" && link.Account != account) {
					err = errors.New("请先验证当前飞书个人号的机器人私聊")
				} else {
					link.Enabled = body.Action == "enable"
					err = h.writeBotPersonal(binding.ID, link)
				}
			}
			p.mu.Unlock()
		default:
			err = errors.New("未知的本人私聊操作")
		}
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	view, err := h.personalView(binding.ID, account)
	if err != nil {
		log.Printf("lark-bot: personal DM settings: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法读取本人私聊设置"})
		return
	}
	writeJSON(w, http.StatusOK, view)
}
