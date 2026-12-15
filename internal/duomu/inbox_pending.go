package duomu

import (
	"encoding/json"
	"sort"
	"time"
)

// Hub-only larkx switches (extensions/larkx/collie-extension.json,
// x-collie-only): which Feishu unread items may join the main chat's pending
// bar and selective clear-all sheet. Both default to off, so with neither
// switched on the hub exposes no external inbox items and issues no related
// extension calls.
const (
	larkMainPendingChatKey = "main_pending_chat" // direct chats and @me mentions
	larkMainPendingDocKey  = "main_pending_doc"  // document comment notices
)

// InboxPendingItem summarizes an unread Feishu conversation that still needs
// the user's attention in the pending bar and clear-all sheet.
type InboxPendingItem struct {
	ID      string    `json:"id"`
	Ext     string    `json:"ext"`
	Source  string    `json:"source"`
	Kind    string    `json:"kind"`
	Name    string    `json:"name"`
	Preview string    `json:"preview,omitempty"`
	At      time.Time `json:"at"`
	Unread  int       `json:"unread"`
	AtMe    bool      `json:"at_me,omitempty"`
}

// larkPendingEnabled reports the two hub-only Feishu pending switches. The
// cached atomics are refreshed under h.mu whenever larkx settings change, so
// the hot path needs no lock.
func (h *extHost) larkPendingEnabled() (chat, doc bool) {
	if h == nil {
		return false, false
	}
	return h.pendingChatOn.Load(), h.pendingDocOn.Load()
}

// refreshLarkPendingLocked updates the cached Feishu pending switches and
// reports whether either changed. The caller must hold h.mu (or run during
// single-threaded startup).
func (h *extHost) refreshLarkPendingLocked() bool {
	cfg := h.settingLocked(larkxID).Config
	chat, _ := cfg[larkMainPendingChatKey].(bool)
	doc, _ := cfg[larkMainPendingDocKey].(bool)
	changed := chat != h.pendingChatOn.Load() || doc != h.pendingDocOn.Load()
	h.pendingChatOn.Store(chat)
	h.pendingDocOn.Store(doc)
	return changed
}

// notifyPendingChanged is the store callback fired after the store lock
// releases. It recomputes the Feishu pending summary and only wakes main chat
// SSE subscribers when the summary actually changed, so traffic on other
// channels or switched-off categories stays completely silent.
func (h *extHost) notifyPendingChanged() { h.notifyPending(false) }

// notifyPending recomputes the summary and pushes only when its signature
// changed. force (used when a switch itself flips, or a trigger already pushed
// and invalidated the cache) skips both the switches-off early return and the
// signature equality check, so the frame that clears the UI always goes out.
func (h *extHost) notifyPending(force bool) {
	if h == nil || h.sp == nil || h.s == nil {
		return
	}
	if !force && !h.pendingChatOn.Load() && !h.pendingDocOn.Load() {
		return
	}
	raw, err := json.Marshal(h.s.inboxPending())
	if err != nil {
		return
	}
	sig := string(raw)
	if !force {
		if prev, _ := h.lastPendingSig.Load().(string); prev == sig {
			return
		}
	}
	h.lastPendingSig.Store(sig)
	h.sp.mu.Lock()
	h.sp.notifySubscribersLocked()
	h.sp.mu.Unlock()
}

// inboxPending returns the unread Feishu conversations selected by the two
// hub-only switches, without issuing any extension RPCs.
func (s *Server) inboxPending() []InboxPendingItem {
	if s == nil || s.ext == nil || s.ext.store == nil {
		return nil
	}
	chatOn, docOn := s.ext.larkPendingEnabled()
	if !chatOn && !docOn {
		return nil
	}
	convs := s.ext.store.list("")
	if len(convs) == 0 {
		return nil
	}
	var hides []string
	label := larkxID
	if m := s.ext.manifest(larkxID); m != nil {
		hides = m.hides(s.ext.setting(larkxID).Config)
		if l := extLabel(m); l != "" {
			label = l
		}
	}
	var out []InboxPendingItem
	for _, c := range convs {
		if c.Ext != larkxID || c.Unread <= 0 || c.Muted || hiddenInInbox(c, hides) {
			continue
		}
		if c.Kind == "doc" {
			if !docOn || c.DocAlias != "" || !s.ext.showLarkDoc(c) {
				continue
			}
		} else if !chatOn || !(c.Kind == "dm" || c.AtMe) {
			continue
		}
		out = append(out, InboxPendingItem{
			ID:      c.ID,
			Ext:     c.Ext,
			Source:  label,
			Kind:    c.Kind,
			Name:    c.Name,
			Preview: c.Preview,
			At:      c.LastAt,
			Unread:  c.Unread,
			AtMe:    c.AtMe,
		})
	}
	// Always return nil for an empty summary so its JSON signature is the same
	// "null" regardless of whether the store held any ineligible conversations.
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// larkPendingMaybeDiffers is the store-level coarse test for whether a
// conversation change could affect the Feishu pending summary. The switch
// state lives in extHost and is applied by the onPending callback, so the
// store only filters by stable conversation attributes.
func larkPendingMaybeDiffers(before, after *InboxConv) bool {
	candidate := func(c *InboxConv) bool {
		return c != nil && c.Ext == larkxID && c.DocAlias == "" &&
			c.Unread > 0 && !c.Muted && !c.Folded
	}
	was, now := candidate(before), candidate(after)
	if was != now {
		return true
	}
	if !now {
		return false
	}
	return before.Unread != after.Unread ||
		before.AtMe != after.AtMe ||
		before.Name != after.Name ||
		before.Preview != after.Preview ||
		before.Kind != after.Kind ||
		!before.LastAt.Equal(after.LastAt)
}

// larkPendingClearable is the server-side admission check used by the
// clear-pending API: the requested conversation must currently be one of the
// Feishu items the switches expose. Everything else (WeChat, GitHub, ordinary
// group unread, documents while their switch is off) is refused.
func (h *extHost) larkPendingClearable(c InboxConv) bool {
	if h == nil || c.Ext != larkxID || c.Unread <= 0 || c.Muted {
		return false
	}
	chatOn, docOn := h.larkPendingEnabled()
	if c.Kind == "doc" {
		return docOn && c.DocAlias == "" && h.showLarkDoc(c)
	}
	return chatOn && (c.Kind == "dm" || c.AtMe)
}
