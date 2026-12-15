package duomu

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)
func machineTodayStats(m subUsageMachineNode) tokenDayStats {
	st := m.Today
	if st.Tokens == 0 && m.Report.Today.Tokens > 0 {
		st = m.Report.Today
	}
	if st.Tokens == 0 && m.Report.TodayTokens > 0 {
		st.Tokens = m.Report.TodayTokens
	}
	return st
}


func buildSubTokenRow(label string, st tokenDayStats, valTone string) extproto.HeaderStatusRow {
	var badges []extproto.HeaderStatusBadge
	var detailParts []string
	if st.Requests > 0 {
		detailParts = append(detailParts, fmt.Sprintf("%s 次请求", subFormatCommas(st.Requests)))
	}
	if st.CacheInput > 0 {
		hit := clampPct(float64(st.CacheRead) * 100 / float64(st.CacheInput))
		hitTone := "ok"
		if hit < 50 {
			hitTone = "warn"
		}
		badges = append(badges, extproto.HeaderStatusBadge{Text: fmt.Sprintf("缓存 %.1f%%", hit), Tone: hitTone})
		if st.CacheRead > 0 && st.CacheWrite > 0 {
			detailParts = append(detailParts, fmt.Sprintf("读 %s / 写 %s", subFormatCompactTokens(st.CacheRead), subFormatCompactTokens(st.CacheWrite)))
		} else if st.CacheRead > 0 {
			detailParts = append(detailParts, fmt.Sprintf("读 %s", subFormatCompactTokens(st.CacheRead)))
		} else if st.CacheWrite > 0 {
			detailParts = append(detailParts, fmt.Sprintf("写 %s", subFormatCompactTokens(st.CacheWrite)))
		}
	}
	return extproto.HeaderStatusRow{
		Label:  label,
		Badges: badges,
		Value:  subFormatCompactTokens(st.Tokens) + " tok",
		Tone:   valTone,
		Detail: strings.Join(detailParts, " · "),
	}
}

func buildSubTodaySection(nodes []subUsageMachineNode, total tokenDayStats, pace *usagePace) extproto.HeaderStatusSection {
	type mTok struct {
		name string
		st   tokenDayStats
	}
	var perMachine []mTok
	for _, n := range nodes {
		st := machineTodayStats(n)
		if st.Tokens > 0 {
			perMachine = append(perMachine, mTok{name: subMachineDisplayName(n), st: st})
		}
	}
	sort.SliceStable(perMachine, func(i, j int) bool {
		if perMachine[i].st.Tokens != perMachine[j].st.Tokens {
			return perMachine[i].st.Tokens > perMachine[j].st.Tokens
		}
		return strings.ToLower(perMachine[i].name) < strings.ToLower(perMachine[j].name)
	})

	sec := extproto.HeaderStatusSection{
		Title: "今日用量",
		Meta:  fmt.Sprintf("%d 台在线电脑", len(nodes)),
		Link:  &extproto.HeaderStatusLink{Label: "查看明细", Href: "#/devices/stats"},
	}
	todayRow := buildSubTokenRow("今日", total, "info")
	if pace != nil {
		switch {
		case pace.PartialCoverage:
			todayRow.Badges = append(todayRow.Badges, extproto.HeaderStatusBadge{
				Text: fmt.Sprintf("部分覆盖 %d/%d", pace.OnlineMachines, pace.TotalMachines),
				Tone: "warn",
			})
			note := "今日仅统计在线电脑（离线前已同步数据待重新上线后合并），暂不与全量基线预测"
			if todayRow.Detail != "" {
				todayRow.Detail = note + " · " + todayRow.Detail
			} else {
				todayRow.Detail = note
			}
		case !pace.HasBaseline:
			todayRow.Badges = append(todayRow.Badges, extproto.HeaderStatusBadge{
				Text: "历史不足",
				Tone: "muted",
			})
			note := "首日无完整历史日，暂不预测"
			if todayRow.Detail != "" {
				todayRow.Detail = note + " · " + todayRow.Detail
			} else {
				todayRow.Detail = note
			}
		default:
			remUsual := max(int64(0), pace.UsualDay-pace.UsualByNow)
			projected := total.Tokens + remUsual
			if pace.UsualByNow > 0 {
				aheadPct := int(math.Round((float64(total.Tokens)/float64(pace.UsualByNow) - 1.0) * 100.0))
				paceText := "较平时 持平"
				paceTone := "muted"
				if aheadPct > 3 {
					paceText = fmt.Sprintf("较平时 ↑%d%%", aheadPct)
					paceTone = "warn"
				} else if aheadPct < -3 {
					paceText = fmt.Sprintf("较平时 ↓%d%%", -aheadPct)
					paceTone = "ok"
				}
				todayRow.Badges = append(todayRow.Badges, extproto.HeaderStatusBadge{Text: paceText, Tone: paceTone})
			}
			projNote := fmt.Sprintf("预计全天 ≈ %s · 平时全天 %s", subFormatCompactTokens(projected), subFormatCompactTokens(pace.UsualDay))
			if todayRow.Detail != "" {
				todayRow.Detail = projNote + " · " + todayRow.Detail
			} else {
				todayRow.Detail = projNote
			}
		}
	}
	sec.Rows = append(sec.Rows, todayRow)
	if len(perMachine) > 1 {
		for _, pm := range perMachine {
			sec.Rows = append(sec.Rows, buildSubTokenRow(pm.name, pm.st, ""))
		}
	}
	return sec
}

func buildSubMachineSections(nodes []subUsageMachineNode) (sections []extproto.HeaderStatusSection, others []subUsageMachineNode) {
	for _, n := range nodes {
		if n.Error != "" || n.Unsupported {
			others = append(others, n)
			continue
		}
		st := machineTodayStats(n)
		subsByProv := map[string]subUsageAccount{}
		for _, a := range n.Report.Accounts {
			p := strings.ToLower(strings.TrimSpace(a.Provider))
			if p == "" {
				continue
			}
			if _, exists := subsByProv[p]; !exists {
				subsByProv[p] = a
			}
		}

		var rows []extproto.HeaderStatusRow
		if len(st.ByProvider) > 0 {
			provs := make([]string, 0, len(st.ByProvider))
			for p, pst := range st.ByProvider {
				if pst.Tokens > 0 {
					provs = append(provs, strings.ToLower(strings.TrimSpace(p)))
				}
			}
			sort.Slice(provs, func(i, j int) bool {
				oi, oj := subProviderOrder(provs[i]), subProviderOrder(provs[j])
				if oi != oj {
					return oi < oj
				}
				return provs[i] < provs[j]
			})
			for _, prov := range provs {
				pst := st.ByProvider[prov]
				if pst.Tokens <= 0 {
					continue
				}
				sub, hasSub := subsByProv[prov]
				rows = append(rows, buildSubMachineVendorTokenRow(prov, pst, sub, hasSub))
			}
		} else if st.Tokens > 0 {
			// Fallback for older nodes that report aggregate today tokens without by_provider.
			rows = append(rows, buildSubTokenRow("今日用量", st, ""))
		}

		if len(rows) == 0 {
			others = append(others, n)
			continue
		}

		var metaParts []string
		if len(n.Report.Accounts) > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%d 个订阅", len(n.Report.Accounts)))
		}
		if st.Tokens > 0 {
			metaParts = append(metaParts, "今日 "+subFormatCompactTokens(st.Tokens))
		}
		sections = append(sections, extproto.HeaderStatusSection{
			Title:       subMachineDisplayName(n),
			Meta:        strings.Join(metaParts, " · "),
			Icon:        "machine",
			Collapsible: true,
			Rows:        rows,
		})
	}
	return sections, others
}

func buildSubMachineVendorTokenRow(prov string, st tokenDayStats, sub subUsageAccount, hasSub bool) extproto.HeaderStatusRow {
	row := buildSubTokenRow(subProviderLabel(prov, ""), st, "")
	row.Icon = subProviderIconKey(prov)
	row.Accent = subProviderAccentKey(prov)
	if hasSub {
		if e := strings.TrimSpace(sub.Email); e != "" {
			row.Sublabel = e
		}
		if tierDisp := formatSubPlanDisplay(prov, sub.Plan, sub.PlanRaw, sub.PlanDisplay); tierDisp != "" {
			tierBadge := extproto.HeaderStatusBadge{Text: tierDisp, Tone: subTierBadgeTone(tierDisp)}
			row.Badges = append([]extproto.HeaderStatusBadge{tierBadge}, row.Badges...)
		}
	}
	return row
}

func buildSubOtherMachinesSection(nodes []subUsageMachineNode, collapsed bool) extproto.HeaderStatusSection {
	sec := extproto.HeaderStatusSection{
		Title:       "其他在线电脑",
		Meta:        fmt.Sprintf("%d 台今日无用量", len(nodes)),
		Icon:        "machine",
		Collapsible: true,
		Collapsed:   collapsed,
	}
	for _, n := range nodes {
		row := extproto.HeaderStatusRow{Label: subMachineDisplayName(n)}
		if n.Local {
			row.Badges = append(row.Badges, extproto.HeaderStatusBadge{Text: "hub", Tone: "muted"})
		}
		for _, a := range n.Report.Accounts {
			prov := strings.ToLower(strings.TrimSpace(a.Provider))
			lbl := subProviderLabel(prov, "")
			if tierDisp := formatSubPlanDisplay(prov, a.Plan, a.PlanRaw, a.PlanDisplay); tierDisp != "" {
				lbl += " " + tierDisp
			}
			row.Badges = append(row.Badges, extproto.HeaderStatusBadge{Text: lbl, Tone: "muted"})
		}
		switch {
		case n.Unsupported:
			row.Value = "需升级节点"
			row.Tone = "muted"
			row.Detail = n.Error
		case n.Error != "":
			row.Value = "采集失败"
			row.Tone = "warn"
			row.Detail = n.Error
		default:
			row.Value = "今日无用量"
			row.Tone = "muted"
		}
		sec.Rows = append(sec.Rows, row)
	}
	return sec
}


func formatSubUsageText(snap subUsageSnapshot, cfg subUsageConfig, model string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "订阅用量（%s，共 %d 台在线电脑）\n", snap.CollectedAt.In(now.Location()).Format("2006-01-02 15:04:05"), len(snap.Machines))
	accounts := aggregateSubSnapshotAccounts(snap, cfg.DedupeAccounts, now)
	if len(accounts) == 0 {
		b.WriteString("- 暂未检测到已登录的本地订阅\n")
		return strings.TrimSpace(b.String())
	}
	pools := summarizeSubPools(accounts, model, now, true)
	for _, p := range pools {
		lbl := subProviderLabel(p.Provider, model)
		var parts []string
		for _, w := range p.Windows {
			if w.JustReset {
				parts = append(parts, w.Label+" 已重置")
				continue
			}
			if w.ExpiredStale {
				parts = append(parts, w.Label+" 待刷新")
				continue
			}
			seg := fmt.Sprintf("%s 剩 %d%%（已用 %d%%）", w.Label, subPctWhole(w.Remaining), subPctWhole(w.AvgUsed))
			if w.NextResetAt != nil {
				seg += " 重置 " + subFormatClock(*w.NextResetAt, now)
			}
			if tag := subWindowStaleTag(w, now); tag != "" {
				seg += "（" + tag + "）"
			}
			parts = append(parts, seg)
		}
		if p.CreditLeft > 0 {
			parts = append(parts, "Credits "+subFormatCommas(int64(math.Round(p.CreditLeft))))
		}
		if len(parts) == 0 {
			parts = append(parts, subUnavailableShort(p.SingleStatus, p.Total))
		}
		if p.Stale {
			parts = append(parts, "缓存")
		} else if p.HasStaleWindow {
			parts = append(parts, "部分缓存")
		}
		fmt.Fprintf(&b, "- %s (%d/%d)：%s\n", lbl, p.Available, p.Total, strings.Join(parts, " · "))
	}
	var totalTokens int64
	for _, m := range snap.Machines {
		totalTokens += machineTodayStats(m).Tokens
	}
	if totalTokens > 0 {
		fmt.Fprintf(&b, "- 今日合计：%s tokens\n", subFormatCompactTokens(totalTokens))
	}
	return strings.TrimSpace(b.String())
}
