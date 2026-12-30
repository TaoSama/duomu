package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkActionListChats      = "list_chats"
	larkActionSearchMessages = "search_messages"
	larkActionDraftMessage   = "draft_message"
	larkActionGetDraft       = "get_draft"
	larkActionDraftDocReply  = "draft_doc_reply"
)

// These actions reuse the hub's inbox rather than the Feishu websocket client.
func isLarkInboxAction(name string) bool {
	switch name {
	case larkActionListChats, larkActionSearchMessages, larkActionDraftMessage, larkActionGetDraft, larkActionDraftDocReply:
		return true
	}
	return false
}

func (h *extHost) larkAccountID() string {
	if run := h.run(larkxID); run != nil {
		run.mu.Lock()
		defer run.mu.Unlock()
		return run.status.AccountID
	}
	return ""
}

func (h *extHost) doLarkInboxAction(ctx context.Context, name string, args map[string]any, c *draftContinuation, scope *extCallerScope) (*actionOut, error) {
	draftMachine := ""
	if scope != nil {
		draftMachine = scope.draftMachine
	}
	switch name {
	case larkActionListChats:
		return h.listLarkChats(args)
	case larkActionSearchMessages:
		return h.searchLarkMessages(ctx, args)
	case larkActionDraftMessage:
		return h.draftLarkMessage(ctx, args, c, scope, draftMachine)
	case larkActionGetDraft:
		return h.getLarkDraft(args, draftMachine)
	case larkActionDraftDocReply:
		return h.draftLarkDocReply(ctx, args)
	default:
		return nil, extproto.Errorf(errRefused, "unknown larkx hub action %q", name)
	}
}

type larkChatView struct {
	ID      string                  `json:"id"`
	Chat    string                  `json:"chat"`
	Name    string                  `json:"name"`
	Kind    string                  `json:"kind"`
	Preview string                  `json:"preview,omitempty"`
	LastAt  time.Time               `json:"last_at"`
	Unread  int                     `json:"unread,omitempty"`
	Muted   bool                    `json:"muted,omitempty"`
	On      bool                    `json:"on"`
	Doc     *extproto.LarkDocSource `json:"doc_source,omitempty"`
}

func (h *extHost) listLarkChats(args map[string]any) (*actionOut, error) {
	query := strings.ToLower(strings.TrimSpace(actionString(args, "query")))
	kind := actionString(args, "kind")
	limit := actionLimit(args, 50, 200)
	out := make([]larkChatView, 0, limit)
	for _, c := range h.store.list(larkxID) {
		if c.DocAlias != "" || !h.showLarkDoc(c) || (kind != "" && c.Kind != kind) {
			continue
		}
		haystack := strings.ToLower(c.Name + "\n" + c.Chat + "\n" + c.Preview)
		if query != "" && !strings.Contains(haystack, query) {
			continue
		}
		out = append(out, larkChatView{ID: c.ID, Chat: c.Chat, Name: c.Name, Kind: c.Kind,
			Preview: c.Preview, LastAt: c.LastAt, Unread: c.Unread, Muted: c.Muted, On: c.On, Doc: c.Doc})
		if len(out) >= limit {
			break
		}
	}
	return larkActionJSON(map[string]any{"chats": out, "count": len(out), "scope": "collie_inbox"})
}

type larkMessageMatch struct {
	Conv       string    `json:"conv"`
	Chat       string    `json:"chat"`
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	SenderName string    `json:"sender_name,omitempty"`
	Mine       bool      `json:"mine,omitempty"`
	Text       string    `json:"text"`
	Ref        string    `json:"ref,omitempty"`
}

func (h *extHost) searchLarkMessages(ctx context.Context, args map[string]any) (*actionOut, error) {
	query := strings.ToLower(strings.TrimSpace(actionString(args, "query")))
	if query == "" {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "query 不能为空")
	}
	account := h.larkAccountID()
	limit := actionLimit(args, 20, 100)
	rows, err := h.store.searchMessageRows(ctx, larkxID, query, account, limit)
	if err != nil {
		return nil, fmt.Errorf("搜索收件箱消息: %w", err)
	}
	out := make([]larkMessageMatch, 0, len(rows))
	for _, m := range rows {
		out = append(out, larkMessageMatch{Conv: m.Conv, Chat: strings.TrimPrefix(m.Conv, larkxID+":"), ID: m.ID, At: m.At,
			SenderName: m.SenderName, Mine: m.Mine, Text: m.Text, Ref: m.Ref})
	}
	return larkActionJSON(map[string]any{"messages": out, "count": len(out), "scope": "collie_inbox"})
}

func (h *extHost) draftLarkMessage(ctx context.Context, args map[string]any, c *draftContinuation, scope *extCallerScope, draftMachine string) (*actionOut, error) {
	chat := strings.TrimSpace(actionString(args, "chat"))
	if chat == "" {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "chat 不能为空")
	}
	if run := h.run(larkxID); run == nil || !run.running() {
		return nil, extproto.Errorf(extproto.ErrNotReady, "飞书扩展没在运行，无法起草")
	}
	d, status, err := h.s.startInboxDraft(ctx, inboxDraftRequest{ID: convID(larkxID, chat), action: true, continuation: c, callerScope: scope, draftMachine: draftMachine,
		Hint: actionString(args, "hint"), Tone: actionString(args, "tone"), CurrentDraft: actionString(args, "current_draft")})
	if err != nil {
		var pe *extproto.Error
		if errors.As(err, &pe) {
			return nil, pe
		}
		code := errRefused
		if status == http.StatusForbidden {
			code = errScopeRefused
		} else if status >= 400 && status < 500 {
			code = extproto.ErrInvalidParams
		}
		return nil, extproto.Errorf(code, "%v", err)
	}
	return larkActionJSON(d)
}

func (h *extHost) getLarkDraft(args map[string]any, draftMachine string) (*actionOut, error) {
	id := strings.TrimSpace(actionString(args, "id"))
	if id == "" {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "id 不能为空")
	}
	d, err := h.lookupDraft(id)
	if err != nil {
		return nil, fmt.Errorf("读取草稿 %s: %w", id, err)
	}
	if d == nil || draftMachine != "" && d.machine != draftMachine {
		return nil, extproto.Errorf(errRefused, "草稿不存在或已过期")
	}
	return larkActionJSON(d)
}

// normalizeLarkConfirmChatArgs checks the conversation arguments before saving
// the action for approval. Sending to a topic requires a separate reply anchor.
func (h *extHost) normalizeLarkConfirmChatArgs(args map[string]any) error {
	for _, key := range []string{"chat", "target"} {
		if _, present := args[key]; !present {
			continue
		}
		raw := strings.TrimSpace(actionString(args, key))
		chat := raw
		if ext, conv, ok := channelOf(extThreadPrefix + raw); ok && ext == larkxID && conv == raw {
			chat = strings.TrimPrefix(conv, convID(ext, ""))
		}
		var valid bool
		switch {
		case isDigitsASCII(chat):
			valid = chat != "0" && len(chat) <= 20
		case raw == chat && chat != "" && !strings.ContainsAny(chat, ":"+extTopicSep):
			// Accept exact conversation IDs already supplied by the connector.
			c, found := h.store.conv(convID(larkxID, chat))
			valid = found && c.Chat == chat && c.Kind != "doc"
		}
		if !valid {
			return extproto.Errorf(extproto.ErrInvalidParams, "%s 会话 ID 无效，请使用飞书会话 ID", key)
		}
		args[key] = chat
	}
	return nil
}

func actionString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func actionLimit(args map[string]any, fallback, most int) int {
	value, ok := args["limit"].(float64)
	if !ok || value <= 0 {
		return fallback
	}
	return min(int(value), most)
}

func larkActionJSON(value any) (*actionOut, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &actionOut{ActionResult: extproto.ActionResult{
		Text: string(raw), Items: []json.RawMessage{raw},
	}}, nil
}
