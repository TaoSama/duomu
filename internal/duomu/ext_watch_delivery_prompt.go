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

// formatCompactWatchDeliveryText fits an oversized watch trigger prompt inside
// the delivery inline budget without letting one long message, quote, or
// summary push out later msg_keys/bodies, reply constraints, or the
// instruction to inspect full user rules via `duomu show`.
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
	header = clipRunes(header, 72)

	hasUserInstr := strings.Contains(trimmed, "【用户配置的处理指令】")
	modeHint := "回复策略：人工审批（严禁直发飞书，用 --draft 提交审批）"
	if t.WatchReplyMode == watchReplyModeAuto {
		modeHint = "回复策略：允许自动回复（常规可直发，高风险转 --draft）"
	}
	var tail string
	if hasUserInstr {
		tail = fmt.Sprintf("\n[%s；原文或处理指令已裁切，起草前运行 `%s show %s` 读完整原文与处理指令]", modeHint, bin, t.ID)
	} else {
		tail = fmt.Sprintf("\n[%s；正文已裁切，完整原文运行 `%s show %s`]", modeHint, bin, t.ID)
	}

	entries := parseWatchPromptEntries(trimmed)
	if len(entries) == 0 {
		avail := limit - utf8.RuneCountInString(tail)
		if avail < 60 {
			avail = 60
		}
		return clipRunes(trimmed, avail) + tail
	}

	var b strings.Builder
	b.WriteString(header)
	b.WriteByte('\n')

	fixedRunes := utf8.RuneCountInString(header) + 1 + utf8.RuneCountInString(tail)
	budget := limit - fixedRunes
	if budget < len(entries)*36 {
		budget = len(entries) * 36
	}
	perItem := budget / len(entries)
	for i, e := range entries {
		prefix := ""
		if len(entries) > 1 {
			prefix = fmt.Sprintf("[%d] ", i+1)
		}
		meta := prefix + "msg_key=" + e.msgKey
		if e.source != "" {
			meta += " · " + clipRunes(e.source, 24)
		}
		lineBudget := perItem - utf8.RuneCountInString(meta) - 4 // ": " + "\n" + margin
		if lineBudget < 16 {
			lineBudget = 16
		}
		body := oneLine(e.body)
		if body == "" {
			body = "（无正文）"
		}
		body = clipRunes(body, lineBudget)
		fmt.Fprintf(&b, "%s：%s\n", meta, body)
	}
	return strings.TrimRight(b.String(), "\n") + tail
}

func parseWatchPromptEntries(text string) []watchCompactEntry {
	// Cut before the trailing constraint/instruction sections so body parsing
	// never leaks rule instructions into message text.
	mainPart := text
	for _, marker := range []string{"\n【回复方式约束】", "\n【用户配置的处理指令】"} {
		if idx := strings.Index(mainPart, marker); idx >= 0 {
			mainPart = mainPart[:idx]
		}
	}
	if idx := strings.Index(mainPart, "\n[1] msg_key="); idx >= 0 {
		return parseBatchPromptEntries(mainPart[idx+1:])
	}
	if idx := strings.Index(mainPart, "msg_key="); idx >= 0 {
		e := parseSinglePromptEntry(mainPart[idx:])
		if e.msgKey != "" {
			return []watchCompactEntry{e}
		}
	}
	return nil
}

func parseBatchPromptEntries(section string) []watchCompactEntry {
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
				flush()
				cur = &watchCompactEntry{msgKey: strings.TrimSpace(line[pos+len("] msg_key="):])}
				continue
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
