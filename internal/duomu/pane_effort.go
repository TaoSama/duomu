package duomu

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	claudeEffortCommand   = "/effort"
	claudeEffortHint      = "←/→ to adjust · Enter to confirm · s for this session only · Esc to cancel"
	claudeEffortSaveHint  = "←/→ to adjust · s to use this session only · Enter to save · Esc to cancel"
	claudeEffortWait      = 3 * time.Second
	claudeEffortCloseWait = time.Second
)

var (
	claudeEffortSGR    = regexp.MustCompile(`\x1b\[([0-9:;]*)m`)
	claudeEffortTrack  = regexp.MustCompile(`^( *─*▲─*)(?: +Ultracode +(?:off|on))?$`)
	claudeEffortLevels = regexp.MustCompile(`\S+`)
	claudeEffortSaved  = regexp.MustCompile(`^Set effort level to ([a-z]+) \(this session only\)(?::|$)`)
	claudeEffortLocked = regexp.MustCompile(`^CLAUDE_CODE_EFFORT_LEVEL=([a-z]+) overrides this session`)
)

func claudeEffortError(message string) error {
	return &HerdrError{Code: "claude_effort", Message: message}
}

// The terminal can wrap the footer, so a picker we cannot automate can
// still be recognized as a picker rather than an approval.
func claudeEffortDialog(screen string) bool {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "Effort" {
			footer := strings.Join(strings.Fields(strings.Join(lines[i+1:], " ")), " ")
			return strings.HasSuffix(footer, "Esc to cancel") &&
				(strings.Contains(footer, "←/→ to adjust") || strings.Contains(footer, "Enter to save"))
		}
		if strings.HasPrefix(line, "❯") {
			break
		}
	}
	return false
}

// claudeEffortPicker reads the slider at the bottom of the visible screen.
// The selected level is the label whose center is nearest the marker.
func claudeEffortPicker(screen string) (levels []string, selected int) {
	selected = -1
	lines := strings.Split(screen, "\n")
	lines = slices.DeleteFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" })
	n := len(lines)
	if n < 5 || strings.TrimSpace(lines[n-5]) != "Effort" {
		return nil, -1
	}
	switch strings.TrimSpace(lines[n-1]) {
	case claudeEffortHint, claudeEffortSaveHint:
	default:
		return nil, -1
	}
	track := claudeEffortTrack.FindStringSubmatch(strings.TrimRight(lines[n-3], " \r"))
	if track == nil {
		return nil, -1
	}
	marker := utf8.RuneCountInString(strings.SplitN(track[1], "▲", 2)[0])
	closest := utf8.RuneCountInString(track[1])
	for _, pos := range claudeEffortLevels.FindAllStringIndex(lines[n-2], -1) {
		level := lines[n-2][pos[0]:pos[1]]
		if level == "Tab" {
			break
		}
		if !slices.Contains(allEfforts, level) || slices.Contains(levels, level) {
			return nil, -1
		}
		center := utf8.RuneCountInString(lines[n-2][:pos[0]]) + (utf8.RuneCountInString(level)-1)/2
		distance := max(center-marker, marker-center)
		if distance < closest {
			selected, closest = len(levels), distance
		}
		levels = append(levels, level)
	}
	if len(levels) < 2 {
		return nil, -1
	}
	return levels, selected
}

func plainClaudeEffort(screen string) string {
	return claudeEffortSGR.ReplaceAllString(screen, "")
}

// claudeEffortSuggestion reports whether the composer holds only a cursor
// and/or dim or gray suggestion text with no typed user input. Herdr may draw
// the cursor as one reversed cell, or newer Claude Code releases may render a
// gray suggestion without an inverse cursor cell.
func claudeEffortSuggestion(raw string) bool {
	cells := parseScreenLine(raw)
	start := -1
	for i, cell := range cells {
		if raw[cell.start:cell.end] == "❯" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return false
	}
	cells = cells[start:]
	var cursor, hasFaded, needsSuggestion bool
	for i, cell := range cells {
		blank := strings.TrimSpace(trimZeroWidthSpace(raw[cell.start:cell.end])) == ""
		faded := cell.dim || cell.gray
		if cell.inverse {
			if cursor || hasFaded || (i+1 < len(cells) && cells[i+1].inverse) {
				return false
			}
			cursor = true
			needsSuggestion = !blank && !faded
			continue
		}
		if !blank {
			if !faded {
				return false
			}
			hasFaded = true
			needsSuggestion = false
		}
	}
	return (cursor || hasFaded) && !needsSuggestion
}

func claudePromptRules(lines []string) (top, bottom int, ok bool) {
	last := -1
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.Trim(line, "─") != "" {
			continue
		}
		if last == -1 {
			last = i
			continue
		}
		return i, last, true
	}
	return 0, 0, false
}

func claudeEffortPrompt(screen string) (above string, empty, ok bool) {
	raw := strings.Split(screen, "\n")
	lines := make([]string, len(raw))
	for i, row := range raw {
		lines[i] = plainScreenLine(row, parseScreenLine(row))
	}
	top, bottom, ok := claudePromptRules(lines)
	if !ok {
		return "", false, false
	}
	// If another Claude prompt sits below the matched rule pair (for example,
	// the composer's bottom rule carries status text or scrolled off), the pair
	// frames historical scrollback rather than the active composer.
	for i := len(lines) - 1; i > bottom; i-- {
		if isClaudePromptLine(lines[i]) {
			return "", false, false
		}
	}
	input := trimZeroWidthSpace(strings.TrimSpace(strings.Join(lines[top+1:bottom], "\n")))
	empty = input == "❯" || claudeEffortSuggestion(strings.Join(raw[top+1:bottom], "\n"))
	return strings.TrimSpace(strings.Join(lines[:top], "\n")), empty, strings.HasPrefix(input, "❯")
}

// claudeEffortReceipt accepts a reply to the latest submitted command.
func claudeEffortReceipt(screen string) (above, effort string, err error) {
	above, empty, ok := claudeEffortPrompt(screen)
	if !ok || !empty {
		return "", "", nil
	}
	lines := strings.Split(above, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		command, prompt := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯")
		if !prompt {
			continue
		}
		if strings.TrimSpace(command) != claudeEffortCommand {
			break
		}
		reply, ok := strings.CutPrefix(strings.TrimSpace(strings.Join(lines[i+1:], "\n")), "⎿")
		if !ok {
			break
		}
		reply = strings.TrimSpace(reply)
		if reply == "Cancelled" {
			return above, "", claudeEffortError("Claude 取消了这次思考强度切换")
		}
		if m := claudeEffortLocked.FindStringSubmatch(reply); m != nil {
			return above, "", claudeEffortError("CLAUDE_CODE_EFFORT_LEVEL 锁定了这个会话的思考强度（" + m[1] + "）")
		}
		if m := claudeEffortSaved.FindStringSubmatch(reply); m != nil && slices.Contains(allEfforts, m[1]) {
			return above, m[1], nil
		}
		break
	}
	return above, "", nil
}

func (h *Herdr) waitEffortScreen(ctx context.Context, pane, timeoutMessage string, match func(string) bool) error {
	for until := time.Now().Add(claudeEffortWait); ; {
		screen, err := h.Read(ctx, pane, "visible", "ansi", 0)
		if err != nil {
			return err
		}
		if match(screen.Text) {
			return nil
		}
		if time.Now().After(until) {
			return claudeEffortError(timeoutMessage)
		}
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func (h *Herdr) closeClaudeEffort(ctx context.Context, pane string, opened bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeEffortCloseWait)
	defer cancel()
	screen, err := h.Read(ctx, pane, "visible", "ansi", 0)
	if err != nil && !opened {
		return nil
	}
	if err == nil {
		plain := plainClaudeEffort(screen.Text)
		_, _, atPrompt := claudeEffortPrompt(screen.Text)
		if !claudeEffortDialog(plain) && (!opened || atPrompt || screenAsks(plain)) {
			return nil
		}
	}
	if err := h.SendKeys(ctx, pane, "esc"); err != nil {
		return fmt.Errorf("收起 Claude 思考强度选择器: %w", err)
	}
	return h.waitEffortScreen(ctx, pane, "Claude 思考强度选择器尚未收起，请查看会话终端", func(screen string) bool {
		_, _, ok := claudeEffortPrompt(screen)
		return ok
	})
}

func (h *Herdr) switchClaudeEffort(ctx context.Context, pane, effort string) (_ string, err error) {
	var found struct {
		Agent Agent `json:"agent"`
	}
	if err := h.Call(ctx, "agent.get", map[string]any{"target": pane}, &found); err != nil {
		return "", err
	}
	if deref(found.Agent.Agent) != "claude" {
		return "", claudeEffortError("只有 herdr 托管的 Claude Code 会话可以切换思考强度")
	}
	switch found.Agent.AgentStatus {
	case "idle", "done":
	case "blocked":
		return "", &HerdrError{Code: "agent_blocked", Message: "Claude 正在等你确认，请先处理终端里的问题"}
	default:
		return "", &HerdrError{Code: "agent_busy", Message: "Claude 还没有空闲，请等这轮结束再换思考强度"}
	}
	before, err := h.Read(ctx, pane, "visible", "ansi", 0)
	if err != nil {
		return "", err
	}
	if screenAsks(plainClaudeEffort(before.Text)) {
		return "", &HerdrError{Code: "agent_blocked", Message: "Claude 正在等你确认，请先处理终端里的问题"}
	}
	if screenWorking("claude", before.Text) || screenCompacting("claude", before.Text) || hasBackground(before.Text) {
		return "", &HerdrError{Code: "agent_busy", Message: "Claude 还没有空闲，请等这轮结束再换思考强度"}
	}
	beforeAbove, empty, ok := claudeEffortPrompt(before.Text)
	if !ok {
		return "", claudeEffortError("没认出 Claude 的空闲输入框，请查看会话终端")
	}
	if !empty {
		return "", &HerdrError{Code: "agent_busy", Message: "Claude 终端有输入草稿，请先发送或清空"}
	}
	opened := false
	defer func() {
		if err != nil {
			if closeErr := h.closeClaudeEffort(ctx, pane, opened); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	// Read the picker ourselves. Prompt's normal retry can press Enter,
	// which would save the default if a picker did open.
	if err := h.submit(ctx, pane, pane, claudeEffortCommand); err != nil {
		return "", err
	}
	var levels []string
	var selected int
	if err := h.waitEffortScreen(ctx, pane, "没认出 Claude 的会话专用思考强度选择器，请查看会话终端", func(screen string) bool {
		plain := plainClaudeEffort(screen)
		opened = opened || claudeEffortDialog(plain)
		levels, selected = claudeEffortPicker(plain)
		return selected >= 0
	}); err != nil {
		return "", err
	}
	target := slices.Index(levels, effort)
	if target < 0 {
		return "", claudeEffortError("Claude 当前模型不提供这个思考强度（" + effort + "）")
	}
	if target != selected {
		key := "right"
		if target < selected {
			key = "left"
		}
		keys := make([]string, max(target-selected, selected-target))
		for i := range keys {
			keys[i] = key
		}
		if err := h.SendKeys(ctx, pane, keys...); err != nil {
			return "", err
		}
		if err := h.waitEffortScreen(ctx, pane, "未能确认 Claude 选择了这个档位，请查看会话终端", func(screen string) bool {
			now, selected := claudeEffortPicker(plainClaudeEffort(screen))
			return selected == target && slices.Equal(now, levels)
		}); err != nil {
			return "", err
		}
	}
	// The picker's only session-scoped commit key is s.
	if err := h.SendKeys(ctx, pane, "s"); err != nil {
		return "", err
	}
	var actual string
	var refused error
	if err := h.waitEffortScreen(ctx, pane, "未读到 Claude 的思考强度生效回执，请查看会话终端", func(screen string) bool {
		above, level, err := claudeEffortReceipt(screen)
		if above == beforeAbove {
			return false
		}
		actual, refused = level, err
		return actual != "" || refused != nil
	}); err != nil {
		return "", err
	}
	if refused != nil {
		return "", refused
	}
	if actual != effort {
		return "", claudeEffortError("Claude 回执显示思考强度为 " + actual + "，请求的是 " + effort)
	}
	return actual, nil
}
