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
const (
	inboxItemsRefreshEvery = 3 * time.Second
	inboxItemsRefreshWait  = time.Second
)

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
	pending  chan struct{}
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
	ctx = h.inboxItemsContextLocked(ctx)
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

func (h *extHost) inboxItemsContextLocked(ctx context.Context) context.Context {
	if h.ctx != nil {
		return h.ctx
	}
	return context.WithoutCancel(ctx)
}

func (h *extHost) inboxItemViewLocked(ctx context.Context, id string, config map[string]any, now time.Time) (json.RawMessage, string) {
	snap := h.inboxItemSnapshotLocked(id, config)
	if snap != nil {
		if snap.pending == nil && now.Sub(snap.at) >= inboxItemsRefreshEvery {
			h.startInboxItemRefreshLocked(ctx, id, snap)
		}
		if now.Sub(snap.loadedAt) <= 2*inboxItemsRefreshEvery {
			return snap.view, ""
		}
	}
	return nil, "正在连接扩展"
}

func (h *extHost) inboxItemSnapshotLocked(id string, config map[string]any) *inboxItemSnapshot {
	run := h.runs[id]
	if run == nil {
		delete(h.inboxItems, id)
		return nil
	}
	identity := run.inboxItemIdentity()
	if identity.peer == nil {
		delete(h.inboxItems, id)
		return nil
	}
	snap := h.inboxItems[id]
	if snap == nil || snap.run != run || snap.identity != identity || !reflect.DeepEqual(snap.config, config) {
		snap = &inboxItemSnapshot{run: run, identity: identity, config: config}
		if h.inboxItems == nil {
			h.inboxItems = make(map[string]*inboxItemSnapshot)
		}
		h.inboxItems[id] = snap
	}
	return snap
}

func (h *extHost) startInboxItemRefreshLocked(ctx context.Context, id string, snap *inboxItemSnapshot) {
	snap.pending = make(chan struct{})
	snap.at = time.Now()
	go h.refreshInboxItemView(ctx, id, snap, snap.epoch)
}

func (h *extHost) refreshInboxItemView(ctx context.Context, id string, snap *inboxItemSnapshot, epoch uint64) {
	for {
		callCtx, cancel := context.WithTimeout(ctx, inboxItemsRefreshWait)
		var view json.RawMessage
		err := snap.identity.peer.Call(callCtx, extproto.MInboxItems, nil, &view)
		cancel()

		h.mu.Lock()
		current := h.inboxItems[id] == snap && h.runs[id] == snap.run && snap.run.inboxItemIdentity() == snap.identity
		if current && snap.epoch != epoch && ctx.Err() == nil {
			// A write completed during the call. Keep the same waiters
			// and request a view of the new generation immediately.
			epoch, snap.at = snap.epoch, time.Now()
			h.mu.Unlock()
			continue
		}
		if current && snap.epoch == epoch && err == nil {
			snap.view, snap.loadedAt = view, time.Now()
		}
		close(snap.pending)
		snap.pending = nil
		h.mu.Unlock()
		return
	}
}

func (h *extHost) refreshInboxItemsAfterWrite(ctx context.Context, id string) {
	h.mu.Lock()
	set := h.settingLocked(id)
	if !set.Enabled {
		h.mu.Unlock()
		return
	}
	snap := h.inboxItemSnapshotLocked(id, set.Config)
	if snap == nil {
		h.mu.Unlock()
		return
	}
	snap.epoch++
	snap.view, snap.loadedAt = nil, time.Time{}
	if snap.pending == nil {
		h.startInboxItemRefreshLocked(h.inboxItemsContextLocked(ctx), id, snap)
	}
	done := snap.pending
	h.mu.Unlock()

	// Give the next list poll a fresh view whenever the connector responds
	// promptly. If it stalls, the list can still serve its other channels.
	wait, cancel := context.WithTimeout(ctx, inboxItemsRefreshWait)
	defer cancel()
	select {
	case <-done:
	case <-wait.Done():
	}
}
