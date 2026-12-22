package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	defaultUsageProviderTTL = 900
	usagePayloadLimit       = 16 << 10
	usageListMaxIDs         = 64
	usageSectionTitle       = "订阅额度"
)

type usageProviderSnapshot struct {
	id      string
	iconURL string
	data    extproto.UsageProvider
	expires time.Time
}

func usageTextOK(s string, limit int, required bool) bool {
	return (!required || strings.TrimSpace(s) != "") &&
		utf8.RuneCountInString(s) <= limit && strings.IndexFunc(s, unicode.IsControl) < 0
}

func usageQuotaOK(q extproto.UsageQuota) bool {
	if !usageTextOK(q.Label, 48, true) || !usageTextOK(q.Unit, 8, false) {
		return false
	}
	if q.UsedPercent != nil && (*q.UsedPercent < 0 || *q.UsedPercent > 100) {
		return false
	}
	if q.Used != nil || q.Total != nil {
		return q.Used != nil && q.Total != nil && *q.Used >= 0 && *q.Total > 0 &&
			*q.Used <= 1e15 && *q.Total <= 1e15
	}
	return q.UsedPercent != nil
}

func decodeUsageProvider(params json.RawMessage) (extproto.UsageProvider, error) {
	var p extproto.UsageProvider
	if len(params) > usagePayloadLimit || json.Unmarshal(params, &p) != nil {
		return p, fmt.Errorf("invalid usage snapshot")
	}
	if p.Clear {
		return p, nil
	}
	if !usageTextOK(p.Name, 80, true) || !usageTextOK(p.Plan, 48, false) || !usageTextOK(p.Status, 48, false) ||
		p.Primary == nil || !usageQuotaOK(*p.Primary) || len(p.Supplemental) > 3 || len(p.Models) > 20 {
		return p, fmt.Errorf("invalid provider name, labels, quota or model count")
	}
	for _, q := range p.Supplemental {
		if !usageQuotaOK(q) {
			return p, fmt.Errorf("invalid supplemental quota")
		}
	}
	for _, m := range p.Models {
		if !usageTextOK(m.Name, 80, true) || (m.Multiplier != nil && (*m.Multiplier <= 0 || *m.Multiplier > 1e6)) {
			return p, fmt.Errorf("invalid model name or multiplier")
		}
		switch m.Load {
		case "low", "medium", "high", "unknown":
		default:
			return p, fmt.Errorf("invalid model load")
		}
	}
	if p.TTLSecs == 0 {
		p.TTLSecs = defaultUsageProviderTTL
	}
	if p.TTLSecs < 60 || p.TTLSecs > 3600 {
		return p, fmt.Errorf("ttl_s must be between 60 and 3600")
	}
	return p, nil
}

func (r *extRun) publishUsage(params json.RawMessage, now time.Time) (any, error) {
	if !r.man.has(extproto.CapUsageProvider) {
		return nil, extproto.Errorf(extproto.ErrNoContribution, "usage_provider is not declared")
	}
	p, err := decodeUsageProvider(params)
	if err != nil {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "%v", err)
	}
	h := r.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs[r.man.ID] != r || !h.settingLocked(r.man.ID).Enabled {
		return nil, extproto.Errorf(extproto.ErrNotRunning, "extension is no longer enabled")
	}
	if p.Clear {
		r.usageProvider = nil
	} else {
		iconURL := r.man.IconURL
		if m := h.cat[r.man.ID]; m != nil && m.IconURL != "" {
			iconURL = m.IconURL
		}
		r.usageProvider = &usageProviderSnapshot{"ext:" + r.man.ID, iconURL, p, now.Add(time.Duration(p.TTLSecs) * time.Second)}
	}
	return struct{}{}, nil
}

func (r *extRun) clearUsageProvider() {
	if r.man.has(extproto.CapUsageProvider) {
		r.h.mu.Lock()
		r.usageProvider = nil
		r.h.mu.Unlock()
	}
}

func decodeUsageProviderListParams(params json.RawMessage) (map[string]bool, error) {
	if len(params) > usagePayloadLimit {
		return nil, fmt.Errorf("invalid usage list params")
	}
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var in extproto.UsageProviderListParams
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid usage list params")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("invalid usage list params")
	}
	if len(in.IDs) > usageListMaxIDs {
		return nil, fmt.Errorf("too many provider ids")
	}
	if len(in.IDs) == 0 {
		return nil, nil
	}
	filter := make(map[string]bool, len(in.IDs))
	for _, raw := range in.IDs {
		id := strings.TrimSpace(raw)
		if id == "" || !usageTextOK(id, 80, true) {
			return nil, fmt.Errorf("invalid provider id")
		}
		filter[id] = true
	}
	return filter, nil
}

func (r *extRun) listUsageProviders(params json.RawMessage, now time.Time) (any, error) {
	if !r.man.has(extproto.CapUsageProviderRead) {
		return nil, extproto.Errorf(extproto.ErrNoContribution, "usage_provider_read is not declared")
	}
	filter, err := decodeUsageProviderListParams(params)
	if err != nil {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "%v", err)
	}
	h := r.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs[r.man.ID] != r || !h.settingLocked(r.man.ID).Enabled {
		return nil, extproto.Errorf(extproto.ErrNotRunning, "extension is no longer enabled")
	}
	entries := make([]extproto.UsageProviderEntry, 0)
	for id, run := range h.runs {
		p := run.usageProvider
		if p == nil {
			continue
		}
		if !p.expires.After(now) || !h.settingLocked(id).Enabled {
			continue
		}
		if id == r.man.ID {
			continue
		}
		if filter != nil && !filter[id] {
			continue
		}
		iconURL := ""
		if m := h.cat[id]; m != nil {
			iconURL = m.IconURL
		}
		entries = append(entries, extproto.UsageProviderEntry{
			ID:      id,
			IconURL: iconURL,
			Data:    p.data,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return extproto.UsageProviderListResult{Providers: entries}, nil
}

func (h *extHost) usageProviders(now time.Time) []usageProviderSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	var result []usageProviderSnapshot
	for id, r := range h.runs {
		if p := r.usageProvider; p != nil {
			if !p.expires.After(now) || !h.settingLocked(id).Enabled {
				r.usageProvider = nil
			} else {
				result = append(result, *p)
			}
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].id < result[j].id })
	return result
}

func formatUsageAmount(v float64) string {
	whole, fraction, _ := strings.Cut(strconv.FormatFloat(v, 'f', 4, 64), ".")
	digits, _ := strconv.ParseInt(whole, 10, 64) // nonnegative, at most 1e15
	formatted := subFormatCommas(digits)
	if fraction = strings.TrimRight(fraction, "0"); fraction != "" {
		formatted += "." + fraction
	}
	return formatted
}

func providerMeter(q extproto.UsageQuota, usedMode bool, now time.Time) extproto.HeaderStatusItem {
	m := extproto.HeaderStatusItem{Label: q.Label}
	var used float64
	amount := ""
	if q.Used != nil {
		amount = q.Unit + formatUsageAmount(*q.Used) + " / " + q.Unit + formatUsageAmount(*q.Total)
	}
	if q.UsedPercent != nil {
		used = *q.UsedPercent
	} else {
		used = min(*q.Used, *q.Total) / *q.Total * 100
	}
	pct := used
	if !usedMode {
		pct = 100 - pct
	}
	m.Percent, m.Tone = subPtrFloat(pct), subToneForUsed(used)
	pctText := fmt.Sprintf("剩 %d%%", subPctWhole(pct))
	if usedMode {
		pctText = fmt.Sprintf("用 %d%%", subPctWhole(pct))
	}
	if amount != "" {
		m.Value = fmt.Sprintf("%s (%s)", pctText, amount)
		m.Tooltip = fmt.Sprintf("%s：%s（已用 %d%%）", q.Label, m.Value, subPctWhole(used))
	} else {
		m.Value = pctText
	}
	if q.ResetsAt != nil {
		m.Sub = subFormatResetDetail(*q.ResetsAt, now)
	}
	return m
}

func providerStatusBadge(raw string) (extproto.HeaderStatusBadge, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return extproto.HeaderStatusBadge{}, false
	}
	s = strings.NewReplacer("-", "_", " ", "_").Replace(s)
	switch s {
	case "ok", "available", "active", "normal", "healthy", "ready", "enabled", "可用", "正常":
		return extproto.HeaderStatusBadge{Text: "可用", Tone: "ok"}, true
	case "limited", "rate_limited", "throttled", "restricted", "degraded", "warning", "warn", "受限", "已限流", "限流":
		return extproto.HeaderStatusBadge{Text: "受限", Tone: "warn"}, true
	case "exhausted", "depleted", "exceeded", "quota_exceeded", "out_of_quota", "empty", "耗尽", "已耗尽", "用尽", "已用尽":
		return extproto.HeaderStatusBadge{Text: "耗尽", Tone: "danger"}, true
	case "stale", "cached", "outdated", "缓存", "数据过期":
		return extproto.HeaderStatusBadge{Text: "缓存", Tone: "muted"}, true
	case "partial_stale", "partial_cache", "部分缓存":
		return extproto.HeaderStatusBadge{Text: "部分缓存", Tone: "muted"}, true
	case "expired", "refresh_needed", "已过期", "过期", "等待刷新":
		return extproto.HeaderStatusBadge{Text: "等待刷新", Tone: "danger"}, true
	case "error", "failed", "读取失败", "异常", "错误":
		return extproto.HeaderStatusBadge{Text: "读取失败", Tone: "danger"}, true
	case "unavailable", "offline", "disabled", "inactive", "unactivated", "pending", "suspended", "blocked", "暂不可用", "不可用", "停用", "已停用", "未激活", "待生效":
		return extproto.HeaderStatusBadge{Text: "暂不可用", Tone: "danger"}, true
	default:
		return extproto.HeaderStatusBadge{Text: "未知", Tone: "muted"}, true
	}
}

func providerFocusAction(focus, label string) *extproto.HeaderStatusAction {
	return &extproto.HeaderStatusAction{Name: "set_header_focus", Args: map[string]any{"focus": focus}, Label: label}
}

func providerModelRow(m extproto.ModelLoad, now time.Time) extproto.HeaderStatusRow {
	tone, label := "muted", "未知"
	switch m.Load {
	case "low":
		tone, label = "ok", "低负载"
	case "medium":
		tone, label = "warn", "中负载"
	case "high":
		tone, label = "danger", "高负载"
	}
	r := extproto.HeaderStatusRow{Label: m.Name, Badges: []extproto.HeaderStatusBadge{{Text: label, Tone: tone}}}
	if m.Multiplier != nil {
		r.Value = strconv.FormatFloat(*m.Multiplier, 'g', 4, 64) + "x"
	}
	if m.UpdatedAt != nil {
		r.Sublabel = subFormatClock(*m.UpdatedAt, now)
	}
	return r
}

func mergeUsageProviders(hs *extproto.HeaderStatus, cfg subUsageConfig, providers []usageProviderSnapshot, noBuiltin bool, now time.Time) {
	if len(providers) == 0 {
		return
	}
	if len(hs.Sections) == 0 || hs.Sections[0].Title != usageSectionTitle {
		section := extproto.HeaderStatusSection{Title: usageSectionTitle, Meta: "点击卡片切换顶栏显示"}
		for _, chip := range []struct{ focus, label, tip string }{
			{"auto", "跟随模型", "顶栏自动跟随当前会话模型"},
			{"all", "全部", "顶栏同时展示全部订阅"},
		} {
			selected := cfg.FocusOverride == chip.focus || (chip.focus == "auto" && cfg.FocusOverride == "")
			section.Chips = append(section.Chips, extproto.HeaderStatusChip{
				Label: chip.label, Selected: selected, Action: providerFocusAction(chip.focus, chip.tip),
			})
		}
		hs.Sections = append([]extproto.HeaderStatusSection{section}, hs.Sections...)
	}
	sec := &hs.Sections[0]
	for i, p := range providers {
		data := p.data
		primary := providerMeter(*data.Primary, cfg.PercentMode == "used", now)
		pinned := cfg.FocusOverride == p.id
		isCurrent := pinned || (noBuiltin && i == 0 && cfg.FocusOverride != "all")
		action := providerFocusAction(p.id, fmt.Sprintf("点击在顶栏固定显示 %s", data.Name))
		if pinned {
			action = providerFocusAction("auto", fmt.Sprintf("点击取消固定 %s，恢复跟随当前会话模型", data.Name))
		}
		row := extproto.HeaderStatusRow{
			Label:    data.Name,
			Key:      p.id,
			Icon:     "provider",
			IconURL:  p.iconURL,
			Current:  isCurrent,
			Selected: pinned,
			Action:   action,
			Meters:   []extproto.HeaderStatusItem{primary},
		}
		if data.Plan != "" {
			row.Badges = append(row.Badges, extproto.HeaderStatusBadge{Text: data.Plan, Tone: subTierBadgeTone(data.Plan)})
		}
		if badge, ok := providerStatusBadge(data.Status); ok {
			row.Badges = append(row.Badges, badge)
		}
		if data.UpdatedAt != nil {
			row.Value = subFormatClock(*data.UpdatedAt, now)
			row.Tone = "muted"
		}
		for _, q := range data.Supplemental {
			row.Meters = append(row.Meters, providerMeter(q, cfg.PercentMode == "used", now))
		}
		if len(data.Models) > 0 {
			fold := &extproto.HeaderStatusRow{
				Label: "模型负载", Key: p.id + ":models", Expanded: data.ModelsExpanded,
			}
			for _, model := range data.Models {
				fold.FoldedRows = append(fold.FoldedRows, providerModelRow(model, now))
			}
			row.Fold = fold
		}
		sec.Rows = append(sec.Rows, row)
		if cfg.FocusOverride == "all" || pinned || (noBuiltin && i == 0) {
			if pinned || (noBuiltin && i == 0) {
				hs.Items, hs.Compact, hs.Error, hs.Tone = nil, "", "", primary.Tone
			}
			primary.Label, primary.Sub, primary.Icon, primary.IconURL = data.Name, "", "provider", p.iconURL
			hs.Items = append(hs.Items, primary)
			if hs.Compact != "" {
				hs.Compact += " · "
			}
			hs.Compact += data.Name + " " + primary.Value
		}
	}
}
