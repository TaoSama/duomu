package duomu

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

const (
	extAutoInitialDelay    = 90 * time.Second
	extAutoSweepInterval   = 30 * time.Minute
	extUpdateDeferRetry    = 2 * time.Minute
	extUpdateDeferLimit    = 30 * time.Minute
	extMarketSWRStale      = 10 * time.Minute
	extUpdateActivityGuard = 30 * time.Second
	extUpdateManualDrain   = 15 * time.Second
	extUpdateIdlePoll      = 100 * time.Millisecond
)

type extAvailableUpdate struct {
	repo    string
	id      string
	version string
}

func (h *extHost) runAutoUpdates(ctx context.Context) {
	initial := time.NewTimer(extAutoInitialDelay)
	defer initial.Stop()
	retry := time.NewTicker(extUpdateDeferRetry)
	defer retry.Stop()
	lastFull := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
			h.autoUpdateSweep(ctx, true)
			lastFull = time.Now()
		case <-retry.C:
			full := time.Since(lastFull) >= extAutoSweepInterval
			h.autoUpdateSweep(ctx, full)
			if full {
				lastFull = time.Now()
			}
		case <-h.autoWake:
			if !initial.Stop() {
				select {
				case <-initial.C:
				default:
				}
			}
			h.autoUpdateSweep(ctx, true)
			lastFull = time.Now()
		}
	}
}

func (h *extHost) autoUpdateSweep(ctx context.Context, refresh bool) {
	if !h.autoUpdateSettings().Enabled {
		return
	}
	if !refresh && !h.hasDeferredUpdates() {
		return
	}
	if refresh {
		if _, err := h.refreshMarketsAutomatic(ctx); err != nil {
			log.Printf("ext: automatic market refresh: %v", err)
		}
	}
	for _, update := range h.availableUpdates() {
		if h.setting(update.id).AutoUpdate == "off" || h.updateBlocked(update.id, update.version) {
			continue
		}
		if !h.updateDue(update.id, time.Now(), refresh) {
			continue
		}
		_, _, err := h.updateExtension(ctx, update.repo, update.id, extUpdateOptions{trigger: extUpdateTriggerAuto})
		if err != nil && !errors.Is(err, errExtUpdateDeferred) && ctx.Err() == nil {
			log.Printf("ext %s: automatic update to %s: %v", update.id, update.version, err)
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (h *extHost) availableUpdates() []extAvailableUpdate {
	ms, err := h.readMarkets()
	if err != nil {
		log.Printf("ext: list updates: %v", err)
		return nil
	}
	out := []extAvailableUpdate{}
	for _, mk := range ms {
		if mk.Disabled || mk.Error != "" {
			continue
		}
		for _, entry := range mk.Index {
			installed := h.manifest(entry.ID)
			if installed != nil && installed.Market != nil && sameMarketRepo(installed.Market.Repo, mk.Repo) && versionLess(installed.Version, entry.Version) {
				out = append(out, extAvailableUpdate{repo: mk.Repo, id: entry.ID, version: entry.Version})
			}
		}
	}
	return out
}

// refreshMarketsAutomatic honors each market's persisted backoff window.
func (h *extHost) refreshMarketsAutomatic(ctx context.Context) ([]ExtMarket, error) {
	h.marketMu.Lock()
	defer h.marketMu.Unlock()
	ms, err := h.readMarkets()
	if err != nil {
		return nil, err
	}
	now, attempted := time.Now(), false
	for i := range ms {
		if ms[i].Disabled || now.Before(ms[i].NextCheckAt) {
			continue
		}
		attempted = true
		h.readIndex(ctx, &ms[i])
		if ctx.Err() != nil {
			break
		}
	}
	if err := h.saveMarkets(ms); err != nil {
		return ms, err
	}
	if attempted {
		h.recordMarketCheck(ms, nil)
	}
	return ms, nil
}

func (h *extHost) recordMarketCheck(ms []ExtMarket, checkErr error) {
	set := h.autoUpdateSettings()
	set.LastCheckAt = time.Now()
	set.LastCheckError = ""
	if checkErr != nil {
		set.LastCheckError = checkErr.Error()
	} else {
		var failures []string
		for _, mk := range ms {
			if !mk.Disabled && mk.Error != "" {
				failures = append(failures, mk.Repo+": "+mk.Error)
			}
		}
		set.LastCheckError = strings.Join(failures, "; ")
	}
	if err := h.saveAutoUpdateSettings(set); err != nil {
		log.Printf("ext: save market check state: %v", err)
	}
}

func (h *extHost) refreshMarketsBackground() {
	if !h.marketRefresh.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.marketRefresh.Store(false)
		h.mu.Lock()
		ctx := h.ctx
		h.mu.Unlock()
		if ctx == nil {
			ctx = context.Background()
		}
		if _, err := h.refreshMarketsAutomatic(ctx); err != nil {
			log.Printf("ext: background market refresh: %v", err)
		}
	}()
}

func marketsStale(ms []ExtMarket, now time.Time) bool {
	for _, mk := range ms {
		if !mk.Disabled && now.Sub(mk.Checked) >= extMarketSWRStale && !now.Before(mk.NextCheckAt) {
			return true
		}
	}
	return false
}

func (h *extHost) extensionLoginBusy(id string) bool {
	busy := false
	h.logins.Range(func(key, _ any) bool {
		name, _ := key.(string)
		if name == id || strings.HasPrefix(name, id+"/") {
			busy = true
			return false
		}
		return true
	})
	if busy {
		return true
	}
	if h.s != nil {
		h.s.signupAvatars.mu.Lock()
		defer h.s.signupAvatars.mu.Unlock()
		for _, entry := range h.s.signupAvatars.byToken {
			if entry.ext == id || strings.HasPrefix(entry.ext, id+"/") {
				return true
			}
		}
	}
	return false
}

func (h *extHost) isExtensionBusy(id string) (bool, string) {
	if h.extensionLoginBusy(id) {
		return true, "正在登录，等登录完成或取消后再更新"
	}
	if r := h.run(id); r != nil {
		if !r.pulling.TryLock() {
			return true, "正在同步消息，等这一批完成后再更新"
		}
		r.pulling.Unlock()
	}
	pending := h.store.pendingOutsFor(id)
	for _, out := range pending {
		if _, sending := h.sending.Load(out.Ref); sending {
			return true, "正在发送消息，等发送完成后再更新"
		}
	}
	if len(pending) > 0 {
		return true, "还有消息等待发送，等发送完成后再更新"
	}
	ownedSend := false
	h.sending.Range(func(key, _ any) bool {
		ref, _ := key.(string)
		if out := h.store.out(ref); out != nil && strings.HasPrefix(out.Conv, id+":") {
			ownedSend = true
			return false
		}
		return true
	})
	if ownedSend {
		return true, "正在完成消息发送"
	}
	busy := false
	h.starting.Range(func(key, _ any) bool {
		name, _ := key.(string)
		if strings.HasPrefix(name, id+":") {
			busy = true
			return false
		}
		return true
	})
	if busy {
		return true, "正在派发扩展会话"
	}
	h.draftMu.Lock()
	for _, draft := range h.drafts {
		if draft.Status == "pending" && strings.HasPrefix(draft.Conv, id+":") {
			busy = true
			break
		}
	}
	h.draftMu.Unlock()
	if busy {
		return true, "正在生成会话草稿"
	}
	h.deciding.Range(func(key, _ any) bool {
		ref, _ := key.(string)
		if out := h.store.out(ref); out != nil && strings.HasPrefix(out.Conv, id+":") {
			busy = true
			return false
		}
		return true
	})
	if busy {
		return true, "正在提交决策选择"
	}
	if at, ok := h.lastActivity.Load(id); ok {
		if when, ok := at.(time.Time); ok && time.Since(when) < extUpdateActivityGuard {
			return true, "刚刚收到新的交互，稍等空闲后再更新"
		}
	}
	return false, ""
}

func (h *extHost) waitExtensionIdle(ctx context.Context, id string) error {
	deadline := time.Now().Add(extUpdateManualDrain)
	for {
		if h.extensionLoginBusy(id) {
			return errors.New("请先完成或取消当前登录再更新")
		}
		busy, _ := h.isExtensionBusy(id)
		if !busy || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(extUpdateIdlePoll):
		}
	}
}
