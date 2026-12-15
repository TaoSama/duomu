package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	inboxChannelCheck   = 15 * time.Second
	inboxChannelSettle  = 2 * time.Minute
	inboxChannelStartup = 5 * time.Minute // 接入 gives a newly started extension time to prepare.
)

const (
	channelOff      = "off"
	channelPending  = "pending"
	channelHealthy  = "healthy"
	channelLogin    = "login"
	channelError    = "error"
	channelNotified = "notified"
)

var inboxStatusChannels = [...]string{larkxID, wechatBuiltin}

func inboxStatusChannel(id string) bool {
	return id == larkxID || id == wechatBuiltin
}

// channelHealth classifies a sample for the inbox and its outage notification.
// The connection supplies health only after a fresh status reply.
func channelHealth(enabled bool, proc *extProcState, status *extproto.Status, problem string, now time.Time) string {
	switch {
	case !enabled:
		return channelOff
	case problem != "" || (proc != nil && proc.State == extFailed):
		return channelError
	case proc == nil || proc.State != extRunning || status == nil || status.State == "":
		return channelPending
	case status.State == extproto.StateNotSignedIn:
		return channelLogin
	case status.SyncState == extproto.SyncDisconnected:
		return channelError
	case status.State == extproto.StateOK && status.SyncState == extproto.SyncPending:
		return channelPending
	case status.State == extproto.StateOK:
		return channelHealthy
	}
	if since, err := time.Parse(time.RFC3339Nano, proc.Since); err == nil && now.Sub(since) < inboxChannelStartup {
		return channelPending
	}
	return channelError
}

func (h *extHost) inboxChannelHealthLocked(id string, now time.Time) (state string, recovered, checked time.Time, account string) {
	run := h.runs[id]
	enabled := h.cat[id] != nil && h.settingLocked(id).Enabled
	if run == nil || !enabled {
		return channelHealth(enabled, nil, nil, "", now), time.Time{}, time.Time{}, ""
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	var status *extproto.Status
	// An empty sample or one from an earlier connection doesn't count as a check.
	if !run.statusAt.Before(run.channelAttachedAt) && run.status.State != "" {
		status = &run.status
		checked = run.statusAt
		if id == larkxID {
			account = status.AccountID
		}
	}
	return channelHealth(true, &run.proc, status, run.dialErr, now), run.channelHealthyAt, checked, account
}

type inboxChannelSyncView struct {
	State      string    `json:"state"`
	CheckedAt  time.Time `json:"checked_at,omitzero"` // most recent connector status check on this connection
	Machine    string    `json:"machine,omitempty"`
	AccountKey string    `json:"account_key,omitempty"`
}

func (h *extHost) inboxChannelSync(now time.Time) map[string]inboxChannelSyncView {
	sync := make(map[string]inboxChannelSyncView, len(inboxStatusChannels))
	machines := make(map[string]string, len(inboxStatusChannels))
	h.mu.Lock()
	for _, id := range inboxStatusChannels {
		state, _, checked, account := h.inboxChannelHealthLocked(id, now)
		view := inboxChannelSyncView{State: state, CheckedAt: checked}
		if account != "" {
			digest := sha256.Sum256([]byte(account))
			view.AccountKey = hex.EncodeToString(digest[:])
		}
		sync[id] = view
		if run := h.runs[id]; state != channelOff && run != nil {
			machines[id] = run.set.Machine
		}
	}
	h.mu.Unlock()
	for id, machine := range machines {
		view := sync[id]
		view.Machine = h.sp.machineLabel(machine)
		sync[id] = view
	}
	return sync
}

// larkLinkStates gives the connection state of every Feishu extension that
// drives the sidebar task folder, keyed by ext id. It reads cached status only
// and issues no RPCs, so it is safe on the snapshot path. Unlike
// inboxChannelSync it is not limited to inbox-status channels: the built-in
// lark-bot connector reports through the same extRun/rememberStatus path and
// must surface its reconnect state here too.
func (h *extHost) larkLinkStates(now time.Time) map[string]string {
	if h == nil {
		return nil
	}
	out := make(map[string]string)
	h.mu.Lock()
	for _, id := range []string{larkxID, larkBotID} {
		enabled := h.cat[id] != nil && h.settingLocked(id).Enabled
		state, _, _, _ := h.inboxChannelHealthLocked(id, now)
		if !enabled {
			state = channelOff
		}
		out[id] = state
	}
	h.mu.Unlock()
	return out
}

func (h *extHost) inboxChannelIssues(now time.Time) map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	issues := make(map[string]string)
	for _, id := range inboxStatusChannels {
		outage := h.inboxOutages[id]
		if outage == nil || !outage.settled(now) {
			continue
		}
		state, recovered, _, _ := h.inboxChannelHealthLocked(id, now)
		if (state == channelLogin || state == channelError) && !recovered.After(outage.lastRecovery) {
			issues[id] = state
		}
	}
	return issues
}

// A notice waiting behind the shared notification batch is stale once the
// channel recovers or is explicitly disabled.
func (h *extHost) inboxChannelStillDown(id string, detected time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	state, recovered, _, _ := h.inboxChannelHealthLocked(id, time.Now())
	return (state == channelLogin || state == channelError) && !recovered.After(detected)
}

type channelOutage struct {
	last         string
	since        time.Time
	lastRecovery time.Time
}

func (o *channelOutage) settled(now time.Time) bool {
	return !o.since.IsZero() && now.Sub(o.since) >= inboxChannelSettle
}

// observe returns the persisted state and whether to announce a new outage.
func (o *channelOutage) observe(health string, now time.Time) (string, bool) {
	switch health {
	case channelOff, channelHealthy:
		o.since = time.Time{}
		return health, false
	case channelPending:
		o.since = time.Time{}
	case channelLogin, channelError:
		if o.since.IsZero() {
			o.since = now
		}
		if o.last == channelHealthy && o.settled(now) {
			return channelNotified, true
		}
	}
	return o.last, false
}

func inboxOutageKey(id string) string { return "inbox_channel_outage:" + id }

func (h *extHost) watchInboxChannels(ctx context.Context) {
	tick := time.NewTicker(inboxChannelCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			for _, id := range inboxStatusChannels {
				if state := h.observeInboxChannel(id, now); state != "" {
					h.sp.queueInboxChannelNotice(id, state, now)
				}
			}
		}
	}
}

func (h *extHost) observeInboxChannel(id string, now time.Time) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	state, recovered, _, _ := h.inboxChannelHealthLocked(id, now)
	key := inboxOutageKey(id)
	o := h.inboxOutages[id]
	if o == nil {
		last, err := h.store.readKV(key)
		if err != nil {
			log.Printf("ext %s: read inbox channel outage: %v", id, err)
			return ""
		}
		o = &channelOutage{last: last}
		if h.inboxOutages == nil {
			h.inboxOutages = make(map[string]*channelOutage)
		}
		h.inboxOutages[id] = o
	}
	if recovered.After(o.lastRecovery) {
		if o.last != channelHealthy {
			if err := h.store.writeKV(key, channelHealthy); err != nil {
				log.Printf("ext %s: save inbox channel recovery: %v", id, err)
				return ""
			}
			o.last = channelHealthy
		}
		o.since, o.lastRecovery = time.Time{}, recovered
	}
	next, notify := o.observe(state, now)
	if next != o.last {
		if err := h.store.writeKV(key, next); err != nil {
			log.Printf("ext %s: save inbox channel outage: %v", id, err)
			return ""
		}
		o.last = next
	}
	if notify {
		return state
	}
	return ""
}

func (sp *Super) queueInboxChannelNotice(id, state string, detected time.Time) {
	name := "微信"
	if id == larkxID {
		name = "飞书"
	}
	text := name + "出错，消息已停止同步。点此查看接入。"
	if state == channelLogin {
		text = name + "未登录，消息已停止同步。点此重新登录。"
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.hasPushTargets() {
		sp.notifyBuf = append(sp.notifyBuf, notice{channel: id, channelDetected: detected, tone: "blocked", text: text})
	}
}
