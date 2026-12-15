package duomu

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

func parseSubWindows(raws []subUsageWindow, acctStale bool) []parsedSubWindow {
	out := make([]parsedSubWindow, 0, len(raws))
	for _, rw := range raws {
		lbl := strings.TrimSpace(rw.Label)
		if lbl == "" {
			continue
		}
		var rst *time.Time
		if t, ok := parseSubTime(rw.ResetsAt); ok {
			rst = &t
		}
		checked, _ := parseSubTime(rw.CheckedAt)
		out = append(out, parsedSubWindow{
			Label:    lbl,
			Model:    strings.ToLower(strings.TrimSpace(rw.ScopedModel)),
			PctUsed:  clampPct(rw.UsedPercent),
			ResetsAt: rst,
			Checked:  checked,
			Rank:     subWindowRank(lbl, rw.ScopedModel),
			Stale:    rw.Stale || acctStale,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rank != out[j].Rank {
			return out[i].Rank < out[j].Rank
		}
		return out[i].Label < out[j].Label
	})
	return out
}

func subWindowRank(label, scopedModel string) float64 {
	if scopedModel == "partner" || strings.HasPrefix(label, "Partner") {
		if strings.Contains(label, "7D") {
			return 2.3
		}
		return 2.2
	}
	switch label {
	case "3H":
		return -0.2
	case "5H":
		return 0
	case "1D":
		return 0.5
	case "7D":
		return 1
	case "月":
		return 1.5
	case "加量":
		return 3.5
	default:
		if scopedModel != "" {
			return 2.5
		}
		return 2
	}
}

func parseSubTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func subWindowStaleTag(w subPoolWindow, now time.Time) string {
	if !w.Stale {
		return ""
	}
	if w.CheckedAt != nil {
		if age := formatSubUsageAge(*w.CheckedAt, now); age != "" {
			return fmt.Sprintf("缓存 %s 前", age)
		}
	}
	return "缓存"
}
func subToneForUsed(usedPct float64) string {
	remaining := 100 - usedPct
	switch {
	case remaining < 12:
		return "danger"
	case remaining < 30:
		return "hot"
	case remaining < 55:
		return "warn"
	default:
		return "ok"
	}
}

func subPctWhole(pct float64) int {
	if pct >= 100 {
		return 100
	}
	r := int(math.Round(pct))
	if r >= 100 {
		return 99
	}
	if r < 0 {
		return 0
	}
	return r
}

func subFormatClock(at, now time.Time) string {
	locAt := at.In(now.Location())
	y1, m1, d1 := locAt.Date()
	y2, m2, d2 := now.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return locAt.Format("15:04")
	}
	return locAt.Format("01-02 15:04")
}

func subFormatRelCompact(at, now time.Time) string {
	d := at.Sub(now)
	if d <= 0 {
		return "now"
	}
	if d < time.Minute {
		return "<1m"
	}
	mins := int(math.Round(d.Minutes()))
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMin := mins % 60
	if hours < 24 {
		if remMin == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%dm", hours, remMin)
	}
	days := hours / 24
	remHr := hours % 24
	if remHr == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd%dh", days, remHr)
}

func subFormatResetDetail(at, now time.Time) string {
	rel := subFormatRelCompact(at, now)
	clk := subFormatClock(at, now)
	if rel == "now" {
		return "即将重置（" + clk + "）"
	}
	return fmt.Sprintf("%s 后（%s）", rel, clk)
}

func subFormatCompactTokens(n int64) string {
	switch {
	case n >= 1_000_000_000_000:
		return fmt.Sprintf("%.2fT", float64(n)/1_000_000_000_000)
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.2fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func subFormatCommas(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func subEarliestResetText(ws []subPoolWindow, now time.Time) string {
	for _, w := range ws {
		if w.NextResetAt != nil {
			rel := subFormatRelCompact(*w.NextResetAt, now)
			if rel == "now" {
				return "即将重置"
			}
			return fmt.Sprintf("%s 后重置", rel)
		}
	}
	return ""
}

func subPtrFloat(v float64) *float64 { return &v }


func subUnavailableShort(status string, total int) string {
	if total > 1 {
		return fmt.Sprintf("0/%d", total)
	}
	switch status {
	case "expired":
		return "等待刷新"
	case "limited":
		return "已限流"
	case "error":
		return "读取失败"
	default:
		return "暂不可用"
	}
}

func subTierBadgeTone(tier string) string {
	lt := strings.ToLower(tier)
	switch {
	case strings.Contains(lt, "20x") || strings.Contains(lt, "ultra"):
		return "info"
	case strings.Contains(lt, "free"):
		return "muted"
	default:
		return ""
	}
}

func stripSubUsageCachePrefix(errMsg string) string {
	s := strings.TrimSpace(errMsg)
	for strings.HasPrefix(s, "使用缓存") {
		rest := strings.TrimPrefix(s, "使用缓存")
		if strings.HasPrefix(rest, "（") {
			if idx := strings.Index(rest, "）"); idx >= 0 {
				rest = rest[idx+len("）"):]
			}
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, "·") {
			s = strings.TrimSpace(strings.TrimPrefix(rest, "·"))
			continue
		}
		if strings.HasPrefix(rest, "：") {
			s = strings.TrimSpace(strings.TrimPrefix(rest, "："))
			continue
		}
		if strings.HasPrefix(rest, ":") {
			s = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
			continue
		}
		return ""
	}
	return s
}

func formatSubUsageAge(at, now time.Time) string {
	if at.IsZero() || !now.After(at) {
		return ""
	}
	mins := int(now.Sub(at) / time.Minute)
	if mins < 1 {
		return ""
	}
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMin := mins % 60
	if hours < 24 {
		if remMin == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%dm", hours, remMin)
	}
	days := hours / 24
	remHr := hours % 24
	if remHr == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd%dh", days, remHr)
}

func formatSubUsageStaleError(savedAt, now time.Time, reason string) string {
	clean := stripSubUsageCachePrefix(reason)
	prefix := "使用缓存"
	if age := formatSubUsageAge(savedAt, now); age != "" {
		prefix = fmt.Sprintf("使用缓存（%s 前）", age)
	}
	if clean == "" {
		return prefix
	}
	return prefix + " · " + clean
}

func headerStatusUpdatedAt(collectedAt time.Time, accounts []aggSubAccount) string {
	if len(accounts) > 0 {
		allStale := true
		var latestCached time.Time
		for _, a := range accounts {
			if !a.Stale {
				allStale = false
				break
			}
			if !a.CachedAt.IsZero() && a.CachedAt.After(latestCached) {
				latestCached = a.CachedAt
			}
		}
		if allStale && !latestCached.IsZero() {
			return latestCached.UTC().Format(time.RFC3339)
		}
	}
	return collectedAt.UTC().Format(time.RFC3339)
}
