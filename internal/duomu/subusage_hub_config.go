package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	featureUsage          = "usage"
	usageFocusKVKey       = "ext_usage_focus"
	subUsageInventoryWait = 4 * time.Second
	subUsageProbeWait     = 25 * time.Second
	subUsageDefaultTTL    = 300 // 5 minutes default to avoid upstream 429s
	subUsageMinTTL        = 60
	subUsageMaxTTL        = 600
	subUsageManualCool    = 30 * time.Second
	subUsageHubStaleMax   = 30 * time.Minute
)

type subUsageConfig struct {
	PercentMode    string // remaining | used
	ShowTokens     bool
	DedupeAccounts bool
	RefreshEvery   time.Duration
	ProxyURL       string // optional proxy URL or machine=url list
	FocusOverride  string // "" | auto | all | claude | codex | antigravity
}

func parseSubUsageConfig(raw map[string]any) subUsageConfig {
	cfg := subUsageConfig{
		PercentMode:    "remaining",
		ShowTokens:     true,
		DedupeAccounts: true,
		RefreshEvery:   subUsageDefaultTTL * time.Second,
	}
	if s, _ := raw["percent_mode"].(string); strings.EqualFold(s, "used") {
		cfg.PercentMode = "used"
	}
	if b, ok := raw["show_tokens"].(bool); ok {
		cfg.ShowTokens = b
	}
	if b, ok := raw["dedupe_accounts"].(bool); ok {
		cfg.DedupeAccounts = b
	}
	if n, ok := subUsageInt(raw["refresh_s"]); ok {
		if n < subUsageMinTTL {
			n = subUsageMinTTL
		}
		if n > subUsageMaxTTL {
			n = subUsageMaxTTL
		}
		cfg.RefreshEvery = time.Duration(n) * time.Second
	}
	if s, _ := raw["proxy_url"].(string); strings.TrimSpace(s) != "" {
		cfg.ProxyURL = strings.TrimSpace(s)
	}
	return cfg
}

func normalizeSubUsageProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.EqualFold(s, "direct") || strings.EqualFold(s, "none") {
		return "direct"
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return u.String()
	default:
		return ""
	}
}

// resolveSubUsageProxy resolves either a global proxy URL or a comma/newline
// list of machine=url entries (with optional *=url or bare url fallback).
func resolveSubUsageProxy(spec, machineID, machineName string, local bool) string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return ""
	}
	var fallback string
	for _, part := range strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '\n'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, v, ok := strings.Cut(part, "="); ok && !strings.Contains(k, "://") {
			k = strings.TrimSpace(k)
			norm := normalizeSubUsageProxyURL(v)
			if k == "" || norm == "" {
				continue
			}
			if k == "*" || strings.EqualFold(k, "default") {
				fallback = norm
				continue
			}
			if (machineName != "" && strings.EqualFold(k, machineName)) ||
				(machineID != "" && strings.EqualFold(k, machineID)) ||
				(local && (strings.EqualFold(k, "hub") || strings.EqualFold(k, "local"))) {
				return norm
			}
			continue
		}
		if norm := normalizeSubUsageProxyURL(part); norm != "" {
			fallback = norm
		}
	}
	return fallback
}

func subUsageInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	default:
		return 0, false
	}
}

func rateLimitBackoff(count, retryAfterSec int) time.Duration {
	steps := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute}
	idx := count - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	d := steps[idx]
	if retryAfterSec > 0 {
		ra := time.Duration(retryAfterSec) * time.Second
		if ra > d {
			d = ra
		}
		if d > 30*time.Minute {
			d = 30 * time.Minute
		}
	}
	return d
}

func transientBackoff(count int) time.Duration {
	steps := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}
	idx := count - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	return steps[idx]
}

func (u *subUsageHub) fetchNodeInventory(ctx context.Context, machineID string) (subUsageInventory, int, error) {
	client, err := u.s.herdr.Client(machineID)
	if err != nil {
		return subUsageInventory{}, 0, err
	}
	nctx, cancel := context.WithTimeout(ctx, subUsageInventoryWait)
	defer cancel()
	req, err := http.NewRequestWithContext(nctx, http.MethodGet, "http://node/api/sub-usage/inventory", nil)
	if err != nil {
		return subUsageInventory{}, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return subUsageInventory{}, 0, err
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, subUsageMaxRespBytes))
	resp.Body.Close()
	if rerr != nil {
		return subUsageInventory{}, resp.StatusCode, rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return subUsageInventory{}, resp.StatusCode, nil
	}
	var inv subUsageInventory
	if err := json.Unmarshal(body, &inv); err != nil {
		return subUsageInventory{}, resp.StatusCode, err
	}
	return inv, resp.StatusCode, nil
}

func (u *subUsageHub) probeMachine(ctx context.Context, cand probeCandidate, proxyURL string) (subUsageProbeResult, error) {
	provider := cand.item.Provider
	if cand.claudeEndpoint {
		provider = claudeEndpointProvider
	}
	if cand.local {
		return u.s.localSubUsageCollector().probeOne(ctx, provider, cand.item.AccountHash, proxyURL), nil
	}
	client, err := u.s.herdr.Client(cand.machineID)
	if err != nil {
		return subUsageProbeResult{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, subUsageProbeWait)
	defer cancel()
	qs := url.Values{}
	qs.Set("provider", provider)
	if cand.item.AccountHash != "" {
		qs.Set("account_hash", cand.item.AccountHash)
	}
	if proxyURL != "" {
		qs.Set("proxy", proxyURL)
	}
	if dl, ok := pctx.Deadline(); ok {
		if ms := time.Until(dl).Milliseconds(); ms > 0 {
			qs.Set("timeout_ms", strconv.FormatInt(ms, 10))
		}
	}
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, "http://node/api/sub-usage/probe?"+qs.Encode(), nil)
	if err != nil {
		return subUsageProbeResult{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return subUsageProbeResult{}, err
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, subUsageMaxRespBytes))
	resp.Body.Close()
	if rerr != nil {
		return subUsageProbeResult{}, rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return subUsageProbeResult{}, fmt.Errorf("probe HTTP %d", resp.StatusCode)
	}
	var out subUsageProbeResult
	if err := json.Unmarshal(body, &out); err != nil {
		return subUsageProbeResult{}, err
	}
	return out, nil
}

func cloneUsageSnapshot(s subUsageSnapshot) subUsageSnapshot {
	out := subUsageSnapshot{
		CollectedAt:    s.CollectedAt,
		Machines:       make([]subUsageMachineNode, len(s.Machines)),
		TransientEmpty: s.TransientEmpty,
	}
	for i, n := range s.Machines {
		out.Machines[i] = cloneMachineNode(n)
	}
	if len(s.CachedAccounts) > 0 {
		out.CachedAccounts = make([]subUsageAccount, len(s.CachedAccounts))
		for i, a := range s.CachedAccounts {
			out.CachedAccounts[i] = cloneSubAccount(a)
		}
	}
	return out
}

func cloneMachineNode(n subUsageMachineNode) subUsageMachineNode {
	out := n
	out.Today = cloneTokenDayStats(n.Today)
	out.Report = cloneMachineReport(n.Report)
	return out
}

func (h *extHost) usageConfigLocked() subUsageConfig {
	set := h.settingLocked(featureUsage)
	cfg := parseSubUsageConfig(set.Config)
	if h.store != nil {
		cfg.FocusOverride = strings.ToLower(strings.TrimSpace(h.store.kv(usageFocusKVKey)))
	}
	return cfg
}

const subUsageFreshTimeoutMsg = "强制刷新超时，请稍后重试"

func (h *extHost) usageHeaderStatus(ctx context.Context, model string, fresh bool) headerStatusSlot {
	m := h.manifest(featureUsage)
	slot := headerStatusSlot{
		ID:    featureUsage,
		Name:  "订阅用量",
		Label: "用量",
		State: "ok",
	}
	if m != nil {
		slot.Name = m.Name
		slot.Label = extLabel(m)
		slot.IconURL = m.IconURL
	}
	h.mu.Lock()
	cfg := h.usageConfigLocked()
	h.mu.Unlock()

	uh := h.s.usageHub()
	snap := uh.collect(ctx, cfg, fresh)
	if fresh && snap.FreshTimedOut {
		slot.State = "error"
		slot.Error = subUsageFreshTimeoutMsg
		return slot
	}
	now := uh.now()
	var pace *usagePace
	if h.s != nil && h.s.usage != nil {
		paceCtx, cancel := context.WithTimeout(ctx, uh.waitBudget())
		pace = h.s.usage.TodayPace(paceCtx, now)
		cancel()
	}
	providers := h.usageProviders(now)
	if strings.HasPrefix(cfg.FocusOverride, "ext:") {
		active := false
		for _, p := range providers {
			active = active || p.id == cfg.FocusOverride
		}
		if !active {
			cfg.FocusOverride = "auto"
		}
	}
	hs := buildSubUsageHeaderStatusWithPace(snap, cfg, model, now, pace)
	if snap.TransientEmpty && (len(aggregateSubSnapshotAccounts(snap, cfg.DedupeAccounts, now)) == 0 || hs.Compact == "用量 · 未检测到订阅") {
		slot.State = "error"
		slot.Error = "暂不可达，稍后自动重试"
		hs.Compact = "用量 · 暂不可用"
		hs.Error = "暂不可达，稍后自动重试"
		hs.Items = []extproto.HeaderStatusItem{
			{Label: "订阅用量", Value: "暂不可用", Tone: "warn"},
		}
	}
	if len(providers) > 0 {
		slot.LiveOnly = true
		noBuiltin := len(aggregateSubSnapshotAccounts(snap, cfg.DedupeAccounts, now)) == 0
		mergeUsageProviders(&hs, cfg, providers, noBuiltin, now)
		if noBuiltin {
			slot.State, slot.Error = "ok", ""
		}
	}
	slot.Status = &hs
	return slot
}

func (h *extHost) usageStatus(ctx context.Context) *extproto.Status {
	h.mu.Lock()
	cfg := h.usageConfigLocked()
	h.mu.Unlock()
	snap := h.s.usageHub().collect(ctx, cfg, false)
	accts := aggregateSubSnapshotAccounts(snap, cfg.DedupeAccounts, h.s.usageHub().now())
	return &extproto.Status{
		State:    extproto.StateOK,
		Account:  fmt.Sprintf("%d 台在线电脑 · %d 个订阅", len(snap.Machines), len(accts)),
		LastSync: snap.CollectedAt.UTC().Format(time.RFC3339),
	}
}

func (h *extHost) doUsageAction(ctx context.Context, name string, args map[string]any) (*actionOut, error) {
	switch name {
	case "subscription_usage":
		model, _ := args["model"].(string)
		fresh, _ := args["fresh"].(bool)
		h.mu.Lock()
		cfg := h.usageConfigLocked()
		h.mu.Unlock()
		snap := h.s.usageHub().collect(ctx, cfg, fresh)
		if fresh && snap.FreshTimedOut {
			return nil, extproto.Errorf(extproto.ErrTimeout, subUsageFreshTimeoutMsg)
		}
		text := formatSubUsageText(snap, cfg, model, h.s.usageHub().now())
		return &actionOut{ActionResult: extproto.ActionResult{Text: text}}, nil
	case "set_header_focus":
		focus, _ := args["focus"].(string)
		focus = strings.ToLower(strings.TrimSpace(focus))
		var providerName string
		switch focus {
		case "", "auto", "all", "claude", "codex", "antigravity":
		default:
			for _, p := range h.usageProviders(time.Now()) {
				if p.id == focus {
					providerName = p.data.Name
					break
				}
			}
			if providerName == "" {
				return nil, extproto.Errorf(extproto.ErrInvalidParams, "unsupported focus %q", focus)
			}
		}
		if err := h.store.writeKV(usageFocusKVKey, focus); err != nil {
			return nil, extproto.Errorf(extproto.ErrInternal, "保存展示偏好失败：%v", err)
		}
		label := "跟随当前会话模型"
		switch focus {
		case "", "auto":
			label = "跟随当前会话模型"
		case "all":
			label = "展示全部订阅"
		default:
			if providerName == "" {
				providerName = subProviderGroupTitle(focus)
			}
			label = "顶栏固定显示 " + providerName
		}
		return &actionOut{ActionResult: extproto.ActionResult{Text: label}}, nil
	default:
		return nil, extproto.Errorf(errRefused, "%s has no action %q", featureUsage, name)
	}
}
