package duomu

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func buildSubUsageHeaderStatus(snap subUsageSnapshot, cfg subUsageConfig, model string, now time.Time) extproto.HeaderStatus {
	return buildSubUsageHeaderStatusWithPace(snap, cfg, model, now, nil)
}

func buildSubUsageHeaderStatusWithPace(snap subUsageSnapshot, cfg subUsageConfig, model string, now time.Time, pace *usagePace) extproto.HeaderStatus {
	hs := extproto.HeaderStatus{
		Title:     "订阅用量",
		UpdatedAt: snap.CollectedAt.UTC().Format(time.RFC3339),
	}
	accounts := aggregateSubSnapshotAccounts(snap, cfg.DedupeAccounts, now)
	hs.UpdatedAt = headerStatusUpdatedAt(snap.CollectedAt, accounts)

	var totalToday tokenDayStats
	for _, m := range snap.Machines {
		st := machineTodayStats(m)
		totalToday.Tokens += st.Tokens
		totalToday.Requests += st.Requests
		totalToday.CacheRead += st.CacheRead
		totalToday.CacheWrite += st.CacheWrite
		totalToday.CacheInput += st.CacheInput
	}

	if len(accounts) == 0 {
		hs.Compact = "用量 · 未检测到订阅"
		hs.Tone = "muted"
		hs.Items = []extproto.HeaderStatusItem{
			{Label: "订阅用量", Value: "未检测到登录", Tone: "muted"},
		}
		if len(snap.Machines) > 0 {
			hs.Subline = fmt.Sprintf("已扫描 %d 台在线电脑", len(snap.Machines))
			if cfg.ShowTokens && (totalToday.Tokens > 0 || pace != nil) {
				if totalToday.Tokens > 0 {
					hs.Subline += " · 今日 " + subFormatCompactTokens(totalToday.Tokens)
				}
				hs.Sections = append(hs.Sections, buildSubTodaySection(snap.Machines, totalToday, pace))
			}
			machineSecs, otherNodes := buildSubMachineSections(snap.Machines)
			hs.Sections = append(hs.Sections, machineSecs...)
			if len(otherNodes) > 0 {
				hs.Sections = append(hs.Sections, buildSubOtherMachinesSection(otherNodes, len(machineSecs) > 0))
			}
		}
		return hs
	}

	focus := strings.ToLower(strings.TrimSpace(cfg.FocusOverride))
	isAllMode := focus == "all"
	poolModel := model
	if isAllMode {
		poolModel = ""
	}
	pools := summarizeSubPools(accounts, poolModel, now, false)
	pinnedProvider := ""
	if focus != "" && focus != "auto" && focus != "all" {
		pinnedProvider = focus
	}
	isAutoMode := !isAllMode && pinnedProvider == ""
	var primary *subPoolSummary
	if !strings.HasPrefix(pinnedProvider, "ext:") {
		primary = pickSubPrimaryPool(pools, model, pinnedProvider)
	}
	usedMode := cfg.PercentMode == "used"

	displayPct := func(avgUsed, remaining float64) float64 {
		if usedMode {
			return avgUsed
		}
		return remaining
	}
	pctWord := "剩"
	if usedMode {
		pctWord = "用"
	}

	var compactParts []string
	var subParts []string
	worstTone := ""
	bumpTone := func(t string) {
		rank := map[string]int{"": 0, "ok": 1, "info": 1, "warn": 2, "hot": 3, "danger": 4}
		if rank[t] > rank[worstTone] {
			worstTone = t
		}
	}

	switch {
	case isAllMode:
		for _, p := range pools {
			lbl := subProviderLabel(p.Provider, "")
			ico := subProviderIconKey(p.Provider)
			acc := subProviderAccentKey(p.Provider)
			if p.Available == 0 {
				val := subUnavailableShort(p.SingleStatus, p.Total)
				hs.Items = append(hs.Items, extproto.HeaderStatusItem{
					Label:   lbl,
					Value:   val,
					Icon:    ico,
					Accent:  acc,
					Tone:    "danger",
					Tooltip: fmt.Sprintf("%s %s", lbl, val),
				})
				compactParts = append(compactParts, fmt.Sprintf("%s %s", lbl, val))
				bumpTone("danger")
				continue
			}
			var tight *subPoolWindow
			var fallbackWin *subPoolWindow
			for i := range p.Windows {
				w := &p.Windows[i]
				if w.ExpiredStale || w.JustReset {
					if fallbackWin == nil {
						fallbackWin = w
					}
					continue
				}
				if tight == nil || w.AvgUsed >= tight.AvgUsed {
					tight = w
				}
			}
			if tight == nil {
				val := "可用"
				tone := "muted"
				if fallbackWin != nil {
					if fallbackWin.JustReset {
						val = "已重置"
						tone = "ok"
					} else {
						val = "待刷新"
					}
				} else if p.Total > 1 {
					val = fmt.Sprintf("%d/%d", p.Available, p.Total)
				}
				hs.Items = append(hs.Items, extproto.HeaderStatusItem{
					Label:  lbl,
					Value:  val,
					Icon:   ico,
					Accent: acc,
					Tone:   tone,
				})
				compactParts = append(compactParts, lbl+" "+val)
				continue
			}
			dp := displayPct(tight.AvgUsed, tight.Remaining)
			tone := subToneForUsed(tight.AvgUsed)
			bumpTone(tone)
			hs.Items = append(hs.Items, extproto.HeaderStatusItem{
				Label:   fmt.Sprintf("%s %s", lbl, tight.Label),
				Value:   fmt.Sprintf("%d%%", subPctWhole(dp)),
				Icon:    ico,
				Accent:  acc,
				Percent: subPtrFloat(dp),
				Tone:    tone,
				Tooltip: fmt.Sprintf("%s · %s 剩余 %d%%（已用 %d%%）", lbl, tight.Label, subPctWhole(tight.Remaining), subPctWhole(tight.AvgUsed)),
			})
			compactParts = append(compactParts, fmt.Sprintf("%s %s%d%%", lbl, pctWord, subPctWhole(dp)))
		}
		if len(snap.Machines) > 0 {
			subParts = append(subParts, fmt.Sprintf("%d 台电脑 · %d 个订阅", len(snap.Machines), len(accounts)))
		}
		allAnyStale, allAnyPartial := false, false
		for _, p := range pools {
			if p.Stale {
				allAnyStale = true
			} else if p.HasStaleWindow {
				allAnyPartial = true
			}
		}
		if allAnyStale {
			subParts = append(subParts, "缓存")
			compactParts = append(compactParts, "缓存")
		} else if allAnyPartial {
			subParts = append(subParts, "部分缓存")
			compactParts = append(compactParts, "部分缓存")
		}
	default:
		if primary != nil {
			lbl := subProviderLabel(primary.Provider, model)
			ico := subProviderIconKey(primary.Provider)
			acc := subProviderAccentKey(primary.Provider)
			availTone := "ok"
			headVal := ""
			if primary.Total > 1 {
				headVal = fmt.Sprintf("%d/%d", primary.Available, primary.Total)
				if primary.Available == 0 {
					availTone = "danger"
					bumpTone("danger")
				} else if primary.Available < primary.Total {
					availTone = "warn"
				}
			} else if primary.Available == 0 {
				headVal = subUnavailableShort(primary.SingleStatus, 1)
				availTone = "danger"
				bumpTone("danger")
			}
			tip := lbl
			if primary.SingleTier != "" {
				tip += " · " + primary.SingleTier
			}
			hs.Items = append(hs.Items, extproto.HeaderStatusItem{
				Label:   lbl,
				Value:   headVal,
				Icon:    ico,
				Accent:  acc,
				Tone:    availTone,
				Tooltip: tip,
			})
			if headVal != "" {
				compactParts = append(compactParts, lbl+" "+headVal)
			} else {
				compactParts = append(compactParts, lbl)
			}

			if primary.Available == 0 {
				if primary.NextAvailableAt != nil {
					msg := "预计 " + subFormatClock(*primary.NextAvailableAt, now) + " 恢复"
					hs.Items = append(hs.Items, extproto.HeaderStatusItem{Value: msg, Tone: "danger"})
					compactParts = append(compactParts, msg)
				}
				if primary.Stale {
					subParts = append(subParts, "缓存")
					compactParts = append(compactParts, "缓存")
				}
			} else {
				for i, w := range primary.Windows {
					if i >= 3 {
						break
					}
					if w.JustReset {
						hs.Items = append(hs.Items, extproto.HeaderStatusItem{Label: w.Label, Value: "已重置", Tone: "ok"})
						compactParts = append(compactParts, w.Label+" 已重置")
						continue
					}
					if w.ExpiredStale {
						hs.Items = append(hs.Items, extproto.HeaderStatusItem{Label: w.Label, Value: "待刷新", Tone: "muted", Tooltip: fmt.Sprintf("%s %s：缓存已过期，等待刷新", lbl, w.Label)})
						compactParts = append(compactParts, w.Label+" 待刷新")
						continue
					}
					dp := displayPct(w.AvgUsed, w.Remaining)
					tone := subToneForUsed(w.AvgUsed)
					bumpTone(tone)
					wtip := fmt.Sprintf("%s %s：剩余 %d%%（已用 %d%%）", lbl, w.Label, subPctWhole(w.Remaining), subPctWhole(w.AvgUsed))
					if w.NextResetAt != nil {
						wtip += " · 重置 " + subFormatClock(*w.NextResetAt, now)
					}
					if tag := subWindowStaleTag(w, now); tag != "" {
						wtip += " · " + tag
					}
					hs.Items = append(hs.Items, extproto.HeaderStatusItem{
						Label:   w.Label,
						Value:   fmt.Sprintf("%d%%", subPctWhole(dp)),
						Percent: subPtrFloat(dp),
						Tone:    tone,
						Tooltip: wtip,
					})
					compactParts = append(compactParts, fmt.Sprintf("%s %d%%", w.Label, subPctWhole(dp)))
				}
				if rst := subEarliestResetText(primary.Windows, now); rst != "" {
					subParts = append(subParts, rst)
				}
				if primary.Stale {
					subParts = append(subParts, "缓存")
					compactParts = append(compactParts, "缓存")
				} else if primary.HasStaleWindow {
					subParts = append(subParts, "部分缓存")
					compactParts = append(compactParts, "部分缓存")
				}
			}
		}
	}

	if cfg.ShowTokens && totalToday.Tokens > 0 {
		todayTok := "今日 " + subFormatCompactTokens(totalToday.Tokens)
		subParts = append(subParts, todayTok)
		compactParts = append(compactParts, todayTok)
		if totalToday.CacheInput > 0 {
			hit := clampPct(float64(totalToday.CacheRead) * 100 / float64(totalToday.CacheInput))
			hitStr := fmt.Sprintf("缓存 %.1f%%", hit)
			subParts = append(subParts, hitStr)
			compactParts = append(compactParts, hitStr)
		}
	}
	hs.Subline = strings.Join(subParts, " · ")
	hs.Compact = strings.Join(compactParts, " · ")
	if worstTone == "danger" || worstTone == "hot" {
		hs.Tone = worstTone
	}

	// Drawer sections.
	detailPools := summarizeSubPools(accounts, model, now, true)
	detailMeter := func(w subPoolWindow) extproto.HeaderStatusItem {
		dp := displayPct(w.AvgUsed, w.Remaining)
		remInt := subPctWhole(w.Remaining)
		usedInt := 100 - remInt
		if usedMode {
			usedInt = subPctWhole(w.AvgUsed)
			remInt = 100 - usedInt
		}
		val := fmt.Sprintf("剩 %d%%", remInt)
		if usedMode {
			val = fmt.Sprintf("用 %d%%", usedInt)
		}
		var mSub []string
		if w.NextResetAt != nil {
			mSub = append(mSub, subFormatResetDetail(*w.NextResetAt, now))
		}
		if tag := subWindowStaleTag(w, now); tag != "" {
			mSub = append(mSub, tag)
		}
		return extproto.HeaderStatusItem{
			Label:   w.Label,
			Value:   val,
			Sub:     strings.Join(mSub, " · "),
			Percent: subPtrFloat(dp),
			Tone:    subToneForUsed(w.AvgUsed),
		}
	}

	// 1. Top interactive subscription summary cards (NO machine names here).
	if len(detailPools) > 0 {
		sec := extproto.HeaderStatusSection{
			Title: usageSectionTitle,
			Meta:  "点击卡片切换顶栏显示",
			Chips: []extproto.HeaderStatusChip{
				{
					Label:    "跟随模型",
					Selected: isAutoMode,
					Action: &extproto.HeaderStatusAction{
						Name:  "set_header_focus",
						Args:  map[string]any{"focus": "auto"},
						Label: "顶栏自动跟随当前会话模型",
					},
				},
				{
					Label:    "全部",
					Selected: isAllMode,
					Action: &extproto.HeaderStatusAction{
						Name:  "set_header_focus",
						Args:  map[string]any{"focus": "all"},
						Label: "顶栏同时展示全部订阅",
					},
				},
			},
		}
		for _, p := range detailPools {
			lbl := subProviderLabel(p.Provider, model)
			isPinned := pinnedProvider != "" && p.Provider == pinnedProvider
			isCurrent := primary != nil && p.Provider == primary.Provider && !isAllMode
			nextFocus := p.Provider
			actLabel := fmt.Sprintf("点击在顶栏固定显示 %s", lbl)
			if isPinned {
				nextFocus = "auto"
				actLabel = fmt.Sprintf("点击取消固定 %s，恢复跟随当前会话模型", lbl)
			}

			var badges []extproto.HeaderStatusBadge
			if p.Total == 1 {
				if p.SingleTier != "" {
					badges = append(badges, extproto.HeaderStatusBadge{Text: p.SingleTier, Tone: subTierBadgeTone(p.SingleTier)})
				}
				if p.Available == 1 {
					badges = append(badges, extproto.HeaderStatusBadge{Text: "可用", Tone: "ok"})
				} else {
					badges = append(badges, extproto.HeaderStatusBadge{Text: subUnavailableShort(p.SingleStatus, 1), Tone: "danger"})
				}
			} else {
				availTone := "ok"
				if p.Available == 0 {
					availTone = "danger"
				} else if p.Available < p.Total {
					availTone = "warn"
				}
				badges = append(badges, extproto.HeaderStatusBadge{Text: fmt.Sprintf("%d/%d 可用", p.Available, p.Total), Tone: availTone})
			}
			if p.Stale {
				badges = append(badges, extproto.HeaderStatusBadge{Text: "缓存", Tone: "muted"})
			} else if p.HasStaleWindow {
				badges = append(badges, extproto.HeaderStatusBadge{Text: "部分缓存", Tone: "muted"})
			}

			row := extproto.HeaderStatusRow{
				Label:    lbl,
				Icon:     subProviderIconKey(p.Provider),
				Accent:   subProviderAccentKey(p.Provider),
				Badges:   badges,
				Current:  isCurrent,
				Selected: isPinned,
				Action: &extproto.HeaderStatusAction{
					Name:  "set_header_focus",
					Args:  map[string]any{"focus": nextFocus},
					Label: actLabel,
				},
			}
			creditNum := ""
			creditText := ""
			if p.CreditLeft > 0 {
				creditNum = subFormatCommas(int64(math.Round(p.CreditLeft)))
				creditText = "Credits " + creditNum
			}
			if p.Available == 0 {
				row.Value = subUnavailableShort(p.SingleStatus, p.Total)
				row.Tone = "danger"
				var dets []string
				if p.NextAvailableAt != nil {
					dets = append(dets, "预计 "+subFormatResetDetail(*p.NextAvailableAt, now)+" 恢复")
				} else if p.SingleStatus == "expired" {
					dets = append(dets, "等待本机 Agent 刷新")
				}
				if creditText != "" {
					dets = append(dets, "剩余 "+creditText)
				}
				if p.Stale && p.StaleNote != "" {
					dets = append(dets, p.StaleNote)
				} else if p.StaleWinNote != "" {
					dets = append(dets, p.StaleWinNote)
				}
				row.Detail = strings.Join(dets, " · ")
				if p.Provider == "antigravity" {
					for _, w := range p.Windows {
						if w.JustReset {
							row.Meters = append(row.Meters, extproto.HeaderStatusItem{Label: w.Label, Value: "已重置", Sub: "等待刷新", Tone: "ok"})
							continue
						}
						if w.ExpiredStale {
							row.Meters = append(row.Meters, expiredStaleMeter(w, now))
							continue
						}
						row.Meters = append(row.Meters, detailMeter(w))
					}
				}
			} else {
				if creditText != "" {
					row.Metric = &extproto.HeaderStatusItem{
						Label: "Credits",
						Value: creditNum,
						Tone:  "muted",
					}
					row.Value = creditText
					row.Tone = "muted"
				}
				for _, w := range p.Windows {
					if w.JustReset {
						row.Meters = append(row.Meters, extproto.HeaderStatusItem{Label: w.Label, Value: "已重置", Sub: "等待刷新", Tone: "ok"})
						continue
					}
					if w.ExpiredStale {
						row.Meters = append(row.Meters, expiredStaleMeter(w, now))
						continue
					}
					row.Meters = append(row.Meters, detailMeter(w))
				}
				if p.Stale && p.StaleNote != "" {
					row.Detail = p.StaleNote
				} else if p.StaleWinNote != "" {
					row.Detail = p.StaleWinNote
				}
			}
			sec.Rows = append(sec.Rows, row)
		}
		hs.Sections = append(hs.Sections, sec)
	}

	// 2. Today's token & cache stats (total + per-machine cards).
	if cfg.ShowTokens && (totalToday.Tokens > 0 || pace != nil) {
		hs.Sections = append(hs.Sections, buildSubTodaySection(snap.Machines, totalToday, pace))
	}

	// 3. Per-machine today token breakdown by model vendor (grouped by machine).
	machineSecs, otherNodes := buildSubMachineSections(snap.Machines)
	hs.Sections = append(hs.Sections, machineSecs...)

	// 4. Online machines with zero today usage or legacy/error state (only when non-empty).
	if len(otherNodes) > 0 {
		hs.Sections = append(hs.Sections, buildSubOtherMachinesSection(otherNodes, true))
	}

	return hs
}

func expiredStaleMeter(w subPoolWindow, now time.Time) extproto.HeaderStatusItem {
	sub := "缓存已过期 · 等待刷新"
	if w.ExpiredResetAt != nil {
		sub = fmt.Sprintf("原重置于 %s · 缓存已过期", subFormatClock(*w.ExpiredResetAt, now))
	}
	return extproto.HeaderStatusItem{
		Label: w.Label,
		Value: "待刷新",
		Sub:   sub,
		Tone:  "muted",
	}
}
