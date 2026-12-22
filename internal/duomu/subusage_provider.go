package duomu

import (
	"encoding/json"
	"fmt"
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
	usageSectionTitle       = "订阅额度"
)

type usageProviderSnapshot struct {
	id      string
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
		r.usageProvider = &usageProviderSnapshot{"ext:" + r.man.ID, p, now.Add(time.Duration(p.TTLSecs) * time.Second)}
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
	used := q.UsedPercent
	if q.Used != nil {
		m.Value = q.Unit + formatUsageAmount(*q.Used) + " / " + q.Unit + formatUsageAmount(*q.Total)
		if used == nil {
			used = subPtrFloat(min(*q.Used, *q.Total) / *q.Total * 100)
		}
	}
	pct := *used
	if !usedMode {
		pct = 100 - pct
	}
	m.Percent, m.Tone = subPtrFloat(pct), subToneForUsed(*used)
	if m.Value == "" {
		if usedMode {
			m.Value = fmt.Sprintf("用 %d%%", subPctWhole(pct))
		} else {
			m.Value = fmt.Sprintf("剩 %d%%", subPctWhole(pct))
		}
	}
	if q.ResetsAt != nil {
		m.Sub = subFormatResetDetail(*q.ResetsAt, now)
	}
	return m
}

func providerFocusAction(focus string) *extproto.HeaderStatusAction {
	return &extproto.HeaderStatusAction{Name: "set_header_focus", Args: map[string]any{"focus": focus}}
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
		for _, chip := range []struct{ focus, label string }{{"auto", "跟随模型"}, {"all", "全部"}} {
			selected := cfg.FocusOverride == chip.focus || (chip.focus == "auto" && cfg.FocusOverride == "")
			section.Chips = append(section.Chips, extproto.HeaderStatusChip{
				Label: chip.label, Selected: selected, Action: providerFocusAction(chip.focus),
			})
		}
		hs.Sections = append([]extproto.HeaderStatusSection{section}, hs.Sections...)
	}
	sec := &hs.Sections[0]
	for i, p := range providers {
		data := p.data
		primary := providerMeter(*data.Primary, cfg.PercentMode == "used", now)
		pinned := cfg.FocusOverride == p.id
		action := providerFocusAction(p.id)
		if pinned {
			action = providerFocusAction("auto")
		}
		row := extproto.HeaderStatusRow{
			Label: data.Name, Key: p.id, Selected: pinned, Action: action, Meters: []extproto.HeaderStatusItem{primary},
		}
		for _, badge := range []string{data.Plan, data.Status} {
			if badge != "" {
				row.Badges = append(row.Badges, extproto.HeaderStatusBadge{Text: badge, Tone: "muted"})
			}
		}
		if data.UpdatedAt != nil {
			row.Sublabel = subFormatClock(*data.UpdatedAt, now)
		}
		for _, q := range data.Supplemental {
			row.Meters = append(row.Meters, providerMeter(q, cfg.PercentMode == "used", now))
		}
		sec.Rows = append(sec.Rows, row)
		if len(data.Models) > 0 {
			fold := extproto.HeaderStatusRow{
				Label: "模型负载", Key: p.id + ":models", Expanded: data.ModelsExpanded,
			}
			for _, model := range data.Models {
				fold.FoldedRows = append(fold.FoldedRows, providerModelRow(model, now))
			}
			sec.Rows = append(sec.Rows, fold)
		}
		if cfg.FocusOverride == "all" || pinned || (noBuiltin && i == 0) {
			if pinned || (noBuiltin && i == 0) {
				hs.Items, hs.Compact, hs.Error, hs.Tone = nil, "", "", primary.Tone
			}
			primary.Label, primary.Sub = data.Name, ""
			hs.Items = append(hs.Items, primary)
			if hs.Compact != "" {
				hs.Compact += " · "
			}
			hs.Compact += data.Name + " " + primary.Value
		}
	}
}
