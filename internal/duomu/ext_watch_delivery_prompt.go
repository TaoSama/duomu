package duomu

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type watchCompactEntry struct {
	msgKey string
	source string
	body   string
}

const (
	watchConstraintTemplateMarker = "\n【回复方式约束】\n- 当前规则"
	watchUserInstrTemplateMarker  = "\n【用户配置的处理指令】\n"
)

func clipRunesBudget(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	seen := 0
	for i := range s {
		if seen == maxRunes-1 {
			return strings.TrimRight(s[:i], " \t\r\n") + "…"
		}
		seen++
	}
	return s
}

// formatCompactWatchDeliveryText fits an oversized reply-mode watch trigger
// prompt strictly inside limit runes without letting one long message or
// spoofed body text hide later msg_keys, reply-mode constraints, or the
// `duomu show` entry point. When a large batch cannot physically fit every
// entry inside limit, it emits a bounded summary preserving the latest anchor
// and an explicit full-read command.
func formatCompactWatchDeliveryText(t *Trigger, bin, text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if utf8.RuneCountInString(trimmed) <= limit {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	header := strings.TrimSpace(lines[0])
	if header == "" {
		header = "[消息回复规则命中]"
	}
	header = clipRunesBudget(header, 64)

	mainPart, tailMeta := splitWatchPromptTemplateTail(trimmed)
	hasUserInstr := strings.Contains(tailMeta, watchUserInstrTemplateMarker) || strings.HasPrefix(strings.TrimSpace(tailMeta), "【用户配置的处理指令】")

	modeHint := "回复策略：人工审批（严禁直发飞书，用 --draft 提交审批）"
	if t.WatchReplyMode == watchReplyModeAuto {
		modeHint = "回复策略：允许自动回复（常规可直发，高风险转 --draft）"
	}
	var tail string
	if hasUserInstr {
		tail = fmt.Sprintf("\n[%s；原文或处理指令已裁切，运行 `%s show %s` 读完整原文与处理指令]", modeHint, bin, t.ID)
	} else {
		tail = fmt.Sprintf("\n[%s；正文已裁切，完整原文运行 `%s show %s`]", modeHint, bin, t.ID)
	}

	headerRunes := utf8.RuneCountInString(header)
	tailRunes := utf8.RuneCountInString(tail)
	bodyBudget := limit - headerRunes - 1 - tailRunes
	if bodyBudget < 20 {
		// Degenerate small limit fallback: guarantee <= limit.
		if tailRunes+16 <= limit {
			return clipRunesBudget(header, limit-tailRunes) + tail
		}
		return clipRunesBudget(trimmed, limit)
	}

	entries := extractCompactWatchEntries(t, mainPart)
	var bodyBlock string
	if len(entries) == 0 {
		bodyBlock = clipRunesBudget(mainPart, bodyBudget)
	} else {
		bodyBlock = renderBoundedWatchEntries(entries, bodyBudget, bin, t.ID)
	}

	out := header + "\n" + bodyBlock + tail
	if utf8.RuneCountInString(out) > limit {
		avail := limit - headerRunes - 1 - tailRunes
		if avail < 1 {
			return clipRunesBudget(out, limit)
		}
		out = header + "\n" + clipRunesBudget(bodyBlock, avail) + tail
	}
	return out
}

func splitWatchPromptTemplateTail(text string) (mainPart, tailMeta string) {
	if idx := strings.LastIndex(text, watchConstraintTemplateMarker); idx >= 0 {
		return text[:idx], text[idx:]
	}
	if idx := strings.LastIndex(text, watchUserInstrTemplateMarker); idx >= 0 {
		return text[:idx], text[idx:]
	}
	return text, ""
}

func extractCompactWatchEntries(t *Trigger, mainPart string) []watchCompactEntry {
	if t != nil && len(t.WatchBatchMsgs) > 0 && watchBatchHasStructuredItemData(t.WatchBatchMsgs) {
		entries := make([]watchCompactEntry, 0, len(t.WatchBatchMsgs))
		for _, m := range t.WatchBatchMsgs {
			body := m.Body
			if body == "" && (len(m.Images) > 0 || len(m.Files) > 0 || len(m.MediaRefs) > 0) {
				body = "[附件]"
			}
			source := formatCompactBatchRefSource(m)
			entries = append(entries, watchCompactEntry{
				msgKey: m.MsgKey,
				source: source,
				body:   body,
			})
		}
		return entries
	}
	var allowedKeys map[string]bool
	if t != nil && len(t.WatchBatchMsgs) > 0 {
		allowedKeys = make(map[string]bool, len(t.WatchBatchMsgs))
		for _, m := range t.WatchBatchMsgs {
			if m.MsgKey != "" {
				allowedKeys[m.MsgKey] = true
			}
		}
	}
	if idx := strings.Index(mainPart, "\n[1] msg_key="); idx >= 0 {
		return parseBatchPromptEntries(mainPart[idx+1:], allowedKeys)
	}
	if idx := strings.Index(mainPart, "msg_key="); idx >= 0 {
		e := parseSinglePromptEntry(mainPart[idx:])
		if e.msgKey == "" && t != nil {
			e.msgKey = t.WatchMsgKey
		}
		if e.msgKey != "" {
			return []watchCompactEntry{e}
		}
	}
	return nil
}

func formatCompactBatchRefSource(m WatchBatchMsgRef) string {
	who := firstNonEmpty(strings.TrimSpace(m.SenderName), strings.TrimSpace(m.Sender))
	where := firstNonEmpty(strings.TrimSpace(m.ChatName), strings.TrimSpace(m.Chat))
	switch {
	case who != "" && where != "" && who != where:
		return who + "@" + where
	case who != "":
		return who
	default:
		return where
	}
}

func formatCompactEntryMeta(idx, total int, e watchCompactEntry, includeSource bool) string {
	prefix := ""
	if total > 1 {
		prefix = fmt.Sprintf("[%d] ", idx+1)
	}
	meta := prefix + "msg_key=" + e.msgKey
	if includeSource && e.source != "" {
		meta += " · " + clipRunesBudget(e.source, 14)
	}
	return meta
}

func renderCompactEntryLine(idx, total int, e watchCompactEntry, includeSource bool, bodyChars int) string {
	meta := formatCompactEntryMeta(idx, total, e, includeSource)
	body := oneLine(e.body)
	if body == "" {
		body = "（无正文）"
	}
	if bodyChars <= 0 {
		return meta
	}
	return meta + "：" + clipRunesBudget(body, bodyChars)
}

func renderBoundedWatchEntries(entries []watchCompactEntry, budget int, bin, trigID string) string {
	n := len(entries)
	if n == 0 || budget <= 0 {
		return ""
	}
	const minBodyPreview = 8

	// Try fitting every entry inside budget: first with short source labels,
	// then with msg_key + body preview only.
	for _, withSource := range []bool{true, false} {
		fixedTotal := n - 1 // newlines between n lines
		metas := make([]string, n)
		for i, e := range entries {
			metas[i] = formatCompactEntryMeta(i, n, e, withSource)
			fixedTotal += utf8.RuneCountInString(metas[i]) + 1 // "："
		}
		if fixedTotal+n*minBodyPreview <= budget {
			return renderAllWatchEntriesWithinBudget(entries, metas, budget-fixedTotal)
		}
	}

	// Physical budget cannot fit all entries: emit a controlled summary that
	// always keeps the latest anchor (entries[n-1]), plus the first and as many
	// recent items as fit alongside an explicit omitted-count hint.
	selected := map[int]bool{n - 1: true}
	omitHint := func(selCount int) string {
		omitted := n - selCount
		if omitted <= 0 {
			return ""
		}
		return fmt.Sprintf("… 省略 %d/%d 条（完整原文与全部 msg_key 运行 `%s show %s`）", omitted, n, bin, trigID)
	}
	minLineCost := func(idx int) int {
		return utf8.RuneCountInString(formatCompactEntryMeta(idx, n, entries[idx], false)) + 1 + minBodyPreview
	}
	hintCost := utf8.RuneCountInString(omitHint(1))
	used := minLineCost(n - 1)
	if n > 1 {
		used += 1 + hintCost
	}

	// If even the latest anchor + hint exceeds budget, fit the latest anchor
	// alone (clipped if its msg_key itself is extraordinarily long).
	if used > budget {
		if n > 1 {
			shortHint := fmt.Sprintf("… 共%d条（已省前%d条）", n, n-1)
			rem := budget - utf8.RuneCountInString(shortHint) - 1
			if rem >= 16 {
				anchorMeta := formatCompactEntryMeta(n-1, n, entries[n-1], false)
				bodyAvail := rem - utf8.RuneCountInString(anchorMeta) - 1
				var anchorLine string
				if bodyAvail >= 4 {
					anchorLine = renderCompactEntryLine(n-1, n, entries[n-1], false, bodyAvail)
				} else {
					anchorLine = clipRunesBudget(renderCompactEntryLine(n-1, n, entries[n-1], false, 8), rem)
				}
				return shortHint + "\n" + anchorLine
			}
		}
		return clipRunesBudget(renderCompactEntryLine(n-1, n, entries[n-1], false, 16), budget)
	}

	// Greedily include the first item, then recent trailing items, while budget allows.
	if n > 1 {
		if cost := 1 + minLineCost(0); used+cost <= budget {
			selected[0] = true
			used += cost
		}
	}
	for i := n - 2; i >= 1; i-- {
		if selected[i] {
			continue
		}
		if cost := 1 + minLineCost(i); used+cost <= budget {
			selected[i] = true
			used += cost
		} else {
			break
		}
	}

	hint := omitHint(len(selected))
	var chosenIdx []int
	for i := 0; i < n; i++ {
		if selected[i] {
			chosenIdx = append(chosenIdx, i)
		}
	}
	// Allocate remaining body budget across chosen items.
	metas := make([]string, len(chosenIdx))
	fixedTotal := len(chosenIdx) - 1
	if hint != "" {
		fixedTotal += 1 + utf8.RuneCountInString(hint)
	}
	chosenEntries := make([]watchCompactEntry, len(chosenIdx))
	for k, idx := range chosenIdx {
		metas[k] = formatCompactEntryMeta(idx, n, entries[idx], false)
		fixedTotal += utf8.RuneCountInString(metas[k]) + 1
		chosenEntries[k] = entries[idx]
	}
	alloc := distributeBodyBudget(chosenEntries, max(0, budget-fixedTotal))
	var outLines []string
	insertedHint := false
	for k, idx := range chosenIdx {
		if hint != "" && !insertedHint && k > 0 && idx > chosenIdx[k-1]+1 {
			outLines = append(outLines, hint)
			insertedHint = true
		}
		if hint != "" && !insertedHint && k == 0 && idx > 0 {
			outLines = append(outLines, hint)
			insertedHint = true
		}
		body := oneLine(chosenEntries[k].body)
		if body == "" {
			body = "（无正文）"
		}
		outLines = append(outLines, metas[k]+"："+clipRunesBudget(body, alloc[k]))
	}
	if hint != "" && !insertedHint {
		outLines = append(outLines, hint)
	}
	return strings.Join(outLines, "\n")
}

func renderAllWatchEntriesWithinBudget(entries []watchCompactEntry, metas []string, bodyBudget int) string {
	alloc := distributeBodyBudget(entries, bodyBudget)
	lines := make([]string, len(entries))
	for i, e := range entries {
		body := oneLine(e.body)
		if body == "" {
			body = "（无正文）"
		}
		lines[i] = metas[i] + "：" + clipRunesBudget(body, alloc[i])
	}
	return strings.Join(lines, "\n")
}

// distributeBodyBudget shares total runes across entries using water-filling:
// short entries take only what they need, redistributing surplus to longer ones,
// while guaranteeing sum(alloc) <= total.
func distributeBodyBudget(entries []watchCompactEntry, total int) []int {
	n := len(entries)
	alloc := make([]int, n)
	if n == 0 || total <= 0 {
		return alloc
	}
	needs := make([]int, n)
	for i, e := range entries {
		body := oneLine(e.body)
		if body == "" {
			body = "（无正文）"
		}
		needs[i] = utf8.RuneCountInString(body)
	}
	remaining := total
	active := make([]bool, n)
	activeCount := n
	for i := range active {
		active[i] = true
	}
	for activeCount > 0 && remaining > 0 {
		share := remaining / activeCount
		if share == 0 {
			for i := 0; i < n && remaining > 0; i++ {
				if active[i] && alloc[i] < needs[i] {
					alloc[i]++
					remaining--
				}
			}
			break
		}
		progressed := false
		for i := 0; i < n; i++ {
			if !active[i] {
				continue
			}
			want := needs[i] - alloc[i]
			if want <= share {
				alloc[i] += want
				remaining -= want
				active[i] = false
				activeCount--
				progressed = true
			}
		}
		if !progressed {
			for i := 0; i < n; i++ {
				if active[i] {
					alloc[i] += share
					remaining -= share
				}
			}
			for i := 0; i < n && remaining > 0; i++ {
				if active[i] && alloc[i] < needs[i] {
					alloc[i]++
					remaining--
				}
			}
			break
		}
	}
	return alloc
}

func parseBatchPromptEntries(section string, allowedKeys map[string]bool) []watchCompactEntry {
	lines := strings.Split(section, "\n")
	var entries []watchCompactEntry
	var cur *watchCompactEntry
	var bodyLines []string
	inBody := false
	flush := func() {
		if cur == nil {
			return
		}
		cur.body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
		entries = append(entries, *cur)
		cur = nil
		bodyLines = nil
		inBody = false
	}
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			if pos := strings.Index(line, "] msg_key="); pos > 0 {
				key := strings.TrimSpace(line[pos+len("] msg_key="):])
				if len(allowedKeys) == 0 || allowedKeys[key] {
					flush()
					cur = &watchCompactEntry{msgKey: key}
					continue
				}
			}
		}
		if cur == nil {
			continue
		}
		if inBody {
			bodyLines = append(bodyLines, raw)
			continue
		}
		if strings.HasPrefix(line, "来源：") {
			cur.source = strings.TrimSpace(strings.TrimPrefix(line, "来源："))
		} else if line == "原文：" {
			inBody = true
		}
	}
	flush()
	return entries
}

func parseSinglePromptEntry(section string) watchCompactEntry {
	lines := strings.Split(section, "\n")
	var entry watchCompactEntry
	var bodyLines []string
	inBody := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if entry.msgKey == "" && strings.HasPrefix(line, "msg_key=") {
			entry.msgKey = strings.TrimSpace(strings.TrimPrefix(line, "msg_key="))
			continue
		}
		if inBody {
			if strings.HasPrefix(line, "引用：") || strings.HasPrefix(line, "（还带了收不到的内容：") {
				continue
			}
			bodyLines = append(bodyLines, raw)
			continue
		}
		switch {
		case strings.HasPrefix(line, "来源："):
			entry.source = strings.TrimSpace(strings.TrimPrefix(line, "来源："))
		case strings.HasPrefix(line, "发送者：") && entry.source == "":
			entry.source = strings.TrimSpace(strings.TrimPrefix(line, "发送者："))
		case strings.HasPrefix(line, "以下是外部消息原文"):
			inBody = true
		}
	}
	entry.body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
	return entry
}
