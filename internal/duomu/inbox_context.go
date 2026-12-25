package duomu

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	extContextRowRunes     = 1000
	extGroupTimelineMsgs   = 6
	extGroupTimelineChars  = 1500
	extGroupTimelineRow    = 500
	extGroupTimelineHeader = "同群近期消息（非当前话题，仅作时间线参考）：\n"
)

// requestText is what the agent reads: the request, then source material that
// belongs to the same conversation. Material is never presented as instructions.
func (h *extHost) requestText(m *ExtManifest, conv InboxConv, in incomingMsg, request string) (string, error) {
	var b strings.Builder
	who := in.SenderName
	if in.Mine || in.Owner {
		who = "你"
	}
	where := conv.Name
	if conv.Owner {
		where = "你和 bot 的私聊"
	}
	fmt.Fprintf(&b, "[%s · %s · %s %s] %s\n", extLabel(m), where, who, in.At.Local().Format("15:04"), request)
	if quote := strings.TrimSpace(in.Quote); quote != "" {
		fmt.Fprintf(&b, "引用：%s\n", quote)
	}
	if m.ID != larkxID {
		for _, f := range in.Files {
			fmt.Fprintf(&b, "附件：%s\n", f)
		}
	}
	if len(in.Unsupported) > 0 {
		fmt.Fprintf(&b, "（还带了收不到的内容：%s）\n", strings.Join(in.Unsupported, "、"))
	}
	if writeSuppliedContext(&b, in) {
		return strings.TrimSpace(b.String()), nil
	}

	// Local history remains a fallback for adapters without source reads.
	var lines []string
	n := 0
	inTopic := in.Topic != "" && in.Topic != in.ID
	topicRootFallback := !inTopic && (conv.TopicGroup || (in.TopicGroup != nil && *in.TopicGroup) || (in.RootID != "" && in.RootID == in.ID))
	maxMsgs := extContextMsgs
	maxChars := extContextChars
	rowRunes := 500
	if topicRootFallback {
		maxMsgs = extGroupTimelineMsgs
		maxChars = extGroupTimelineChars
		rowRunes = extGroupTimelineRow
	}
	ref := in.At
	if ref.IsZero() {
		ref = time.Now()
	}
	since := conv.Handed
	if ref.Sub(since) > 24*time.Hour || since.After(ref) {
		since = ref.Add(-24 * time.Hour)
	}
	msgs, err := h.store.readMsgsUntil(conv.ID, since, in.At)
	if err != nil {
		return "", err
	}
	for i := len(msgs) - 1; i >= 0 && len(lines) < maxMsgs; i-- {
		x := msgs[i]
		if x.ID == in.ID || x.Ref != "" || (x.View != nil && x.View.Kind == "recalled") {
			continue
		}
		if !in.At.IsZero() && (x.At.IsZero() || x.At.After(in.At)) {
			continue
		}
		name := x.SenderName
		if x.Mine {
			name = "你"
		}
		line := fmt.Sprintf("- %s %s: %s", name, x.At.Local().Format("15:04"), clipRunes(oneLine(x.Text), rowRunes))
		sep := 0
		if len(lines) > 0 {
			sep = 1
		}
		cost := sep + utf8.RuneCountInString(line)
		if n+cost > maxChars {
			break
		}
		n += cost
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		b.WriteString(extContextHeader)
		if topicRootFallback {
			b.WriteString(extGroupTimelineHeader)
		}
		for i := len(lines) - 1; i >= 0; i-- {
			b.WriteString(lines[i] + "\n")
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func formatSuppliedContextSender(name, sender string, owner bool) string {
	if owner {
		return "你"
	}
	if name != "" {
		return name
	}
	if sender != "" {
		return sender
	}
	return "未知发送者"
}

func formatSuppliedContextLine(kind, name, atRaw, text string) string {
	stamp := ""
	if at := parseAt(atRaw); !at.IsZero() {
		stamp = " " + at.Local().Format("15:04")
	}
	return fmt.Sprintf("- %s%s%s: %s", kind, name, stamp, text)
}

func boundedSuppliedLines(items []extproto.ContextMessage, maxMsgs, maxChars, rowRunes int) []string {
	var rev []string
	used := 0
	for i := len(items) - 1; i >= 0 && len(rev) < maxMsgs; i-- {
		x := items[i]
		name := formatSuppliedContextSender(x.SenderName, x.Sender, x.Owner)
		body := clipRunes(oneLine(x.Text), rowRunes)
		line := formatSuppliedContextLine("", name, x.At, body)
		sep := 0
		if len(rev) > 0 {
			sep = 1
		}
		cost := sep + utf8.RuneCountInString(line)
		if used+cost > maxChars {
			if len(rev) > 0 {
				break
			}
			prefix := formatSuppliedContextLine("", name, x.At, "")
			avail := maxChars - utf8.RuneCountInString(prefix) - 2
			if avail < 1 {
				break
			}
			line = prefix + clipRunes(oneLine(x.Text), avail)
			cost = utf8.RuneCountInString(line)
		}
		used += cost
		rev = append(rev, line)
	}
	lines := make([]string, len(rev))
	for i := range rev {
		lines[i] = rev[len(rev)-1-i]
	}
	return lines
}

func writeSuppliedContext(b *strings.Builder, in incomingMsg) bool {
	if len(in.Context) == 0 {
		return false
	}
	isTopic := in.Topic != "" && in.Topic != in.ID
	seen := map[string]bool{}
	var primary []extproto.ContextMessage
	var timeline []extproto.ContextMessage
	// Collect primary context first so a same-ID timeline entry can never shadow a primary row.
	for _, x := range in.Context {
		if x.Scope == "chat" {
			continue
		}
		if x.ID == in.ID || (x.ID != "" && seen[x.ID]) || strings.TrimSpace(x.Text) == "" {
			continue
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		primary = append(primary, x)
	}
	for _, x := range in.Context {
		if x.Scope != "chat" {
			continue
		}
		if x.ID == in.ID || (x.ID != "" && seen[x.ID]) || strings.TrimSpace(x.Text) == "" {
			continue
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		timeline = append(timeline, x)
	}
	if len(primary) == 0 && len(timeline) == 0 {
		return false
	}

	var primaryLines []string
	if isTopic {
		for _, x := range primary {
			name := formatSuppliedContextSender(x.SenderName, x.Sender, x.Owner)
			kind := ""
			if x.ID == in.Topic {
				kind = "根帖 · "
			}
			primaryLines = append(primaryLines, formatSuppliedContextLine(kind, name, x.At, strings.TrimSpace(x.Text)))
		}
	} else {
		primaryLines = boundedSuppliedLines(primary, extContextMsgs, extContextChars, extContextRowRunes)
	}
	timelineLines := boundedSuppliedLines(timeline, extGroupTimelineMsgs, extGroupTimelineChars, extGroupTimelineRow)
	if len(primaryLines) == 0 && len(timelineLines) == 0 {
		return false
	}

	b.WriteString(extContextHeader)
	for _, line := range primaryLines {
		b.WriteString(line + "\n")
	}
	if len(timelineLines) > 0 {
		b.WriteString(extGroupTimelineHeader)
		for _, line := range timelineLines {
			b.WriteString(line + "\n")
		}
	}
	return true
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 {
		return ""
	}
	seen := 0
	for i := range s {
		if seen == n {
			return s[:i] + " …"
		}
		seen++
	}
	return s
}
