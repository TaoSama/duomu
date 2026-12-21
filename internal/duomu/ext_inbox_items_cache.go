package duomu

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The inbox polls every four seconds. Each connector refreshes independently
// and list requests use its most recently completed view.
const inboxItemsRefreshEvery = 3 * time.Second

type inboxItemIdentity struct {
	peer    *extproto.Peer
	account string
	state   string
}

type inboxItemSnapshot struct {
	run      *extRun
	identity inboxItemIdentity
	config   map[string]any
	view     json.RawMessage
	pending  bool
	at       time.Time
	loadedAt time.Time
	epoch    uint64
}

func (r *extRun) inboxItemIdentity() inboxItemIdentity {
	r.mu.Lock()
	defer r.mu.Unlock()
	return inboxItemIdentity{r.peer, r.status.AccountID, r.status.State}
}

func (h *extHost) inboxItemChannels(ctx context.Context) map[string]inboxItemChannel {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx != nil {
		ctx = h.ctx
	} else {
		ctx = context.WithoutCancel(ctx)
	}

	now := time.Now()
	channels := make(map[string]inboxItemChannel)
	for id, m := range h.cat {
		if !m.has(capInboxItems) {
			continue
		}
		set := h.settingLocked(id)
		ch := inboxItemChannel{Label: extLabel(m), IconURL: m.IconURL, On: set.Enabled, Settings: set.Config,
			CanRead: m.has(extproto.CapInboxItemsRead), ReadBack: inboxItemReadBack(m, set)}
		if set.Enabled {
			ch.View, ch.Error = h.inboxItemViewLocked(ctx, id, set.Config, now)
		}
		channels[id] = ch
	}
	for id := range h.inboxItems {
		if !channels[id].On {
			delete(h.inboxItems, id)
		}
	}
	return channels
}

func (h *extHost) inboxItemViewLocked(ctx context.Context, id string, config map[string]any, now time.Time) (json.RawMessage, string) {
	const connecting = "正在连接扩展"
	run := h.runs[id]
	if run == nil {
		delete(h.inboxItems, id)
		return nil, connecting
	}
	identity := run.inboxItemIdentity()
	if identity.peer == nil {
		delete(h.inboxItems, id)
		return nil, connecting
	}
	snap := h.inboxItems[id]
	if snap == nil || snap.run != run || snap.identity != identity || !reflect.DeepEqual(snap.config, config) {
		snap = &inboxItemSnapshot{run: run, identity: identity, config: config}
		if h.inboxItems == nil {
			h.inboxItems = make(map[string]*inboxItemSnapshot)
		}
		h.inboxItems[id] = snap
	}
	if !snap.pending && now.Sub(snap.at) >= inboxItemsRefreshEvery {
		snap.pending = true
		snap.at = now
		go h.refreshInboxItemView(ctx, id, snap, snap.epoch)
	}
	if now.Sub(snap.loadedAt) > 2*inboxItemsRefreshEvery {
		return nil, connecting
	}
	return snap.view, ""
}

func (h *extHost) refreshInboxItemView(ctx context.Context, id string, snap *inboxItemSnapshot, epoch uint64) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var view json.RawMessage
	err := snap.identity.peer.Call(ctx, extproto.MInboxItems, nil, &view)

	h.mu.Lock()
	defer h.mu.Unlock()
	snap.pending = false
	if h.inboxItems[id] != snap || snap.epoch != epoch || h.runs[id] != snap.run || snap.run.inboxItemIdentity() != snap.identity {
		return
	}
	if err == nil {
		snap.view, snap.loadedAt = view, time.Now()
	}
}

func (h *extHost) invalidateInboxItems(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if snap := h.inboxItems[id]; snap != nil {
		snap.epoch++
		snap.at = time.Time{}
	}
}
