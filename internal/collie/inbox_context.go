package collie

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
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
	if writeSuppliedTopicContext(&b, in) {
		return strings.TrimSpace(b.String()), nil
	}

	// Local history remains a fallback for adapters without source reads.
	var lines []string
	n := 0
	since := conv.Handed
	if time.Since(since) > 24*time.Hour {
		since = time.Now().Add(-24 * time.Hour)
	}
	msgs, err := h.store.readMsgs(conv.ID, since)
	if err != nil {
		return "", err
	}
	for i := len(msgs) - 1; i >= 0 && len(lines) < extContextMsgs; i-- {
		x := msgs[i]
		if x.ID == in.ID || x.Ref != "" {
			continue
		}
		name := x.SenderName
		if x.Mine {
			name = "你"
		}
		line := fmt.Sprintf("- %s %s: %s", name, x.At.Local().Format("15:04"), clipRunes(oneLine(x.Text), 500))
		if n += utf8.RuneCountInString(line); n > extContextChars {
			break
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		b.WriteString(extContextHeader)
		for i := len(lines) - 1; i >= 0; i-- {
			b.WriteString(lines[i] + "\n")
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func writeSuppliedTopicContext(b *strings.Builder, in incomingMsg) bool {
	if in.Topic == "" || len(in.Context) == 0 {
		return false
	}
	written := false
	seen := map[string]bool{}
	for _, x := range in.Context {
		if x.ID == in.ID || x.ID != "" && seen[x.ID] || strings.TrimSpace(x.Text) == "" {
			continue
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		name := x.SenderName
		if name == "" {
			name = x.Sender
		}
		if x.Owner {
			name = "你"
		}
		if name == "" {
			name = "未知发送者"
		}
		stamp := ""
		if at := parseAt(x.At); !at.IsZero() {
			stamp = at.Local().Format("15:04") + " "
		}
		kind := ""
		if x.ID == in.Topic {
			kind = "根帖 · "
		}
		if !written {
			b.WriteString(extContextHeader)
			written = true
		}
		fmt.Fprintf(b, "- %s%s %s: %s\n", kind, name, stamp, strings.TrimSpace(x.Text))
	}
	return written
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
