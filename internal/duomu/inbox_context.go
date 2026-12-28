package duomu

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	extContextRowRunes     = 1000
	extGroupTimelineMsgs   = 6
	extGroupTimelineChars  = 1500
	extGroupTimelineRow    = 500
	extGroupTimelineHeader = "同群近期消息（非当前话题，仅作时间线参考）：\n"
	maxChatLinkLen         = 512
)

var meegoChatLinkRe = regexp.MustCompile(`^https?://(?:meego|project)\.[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*/[\w.-]+/(?:story|issue|bug|feature)/detail/\d+\S*$`)

func sanitizeChatLink(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxChatLinkLen || !meegoChatLinkRe.MatchString(s) {
		return ""
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return ""
	}
	return s
}

// requestText is what the agent reads: the request, then source material that
// belongs to the same conversation. Material is never presented as instructions.
func (h *extHost) requestText(m *ExtManifest, conv InboxConv, in incomingMsg, request string) (string, ContextWindow, error) {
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
	if conv.Kind == chatGroup {
		if link := sanitizeChatLink(firstNonEmpty(in.ChatLink, conv.ChatLink)); link != "" {
			fmt.Fprintf(&b, "群关联链接：%s\n", link)
		}
	}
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

	inTopic := in.Topic != "" && in.Topic != in.ID
	topicGroup := conv.TopicGroup || (in.TopicGroup != nil && *in.TopicGroup)
	topicRootFallback := !inTopic && (topicGroup || (in.RootID != "" && in.RootID == in.ID))
	scope := ScopeChat
	if inTopic {
		scope = ScopeTopic
	}
	var excludeIDs []string
	if strings.TrimSpace(in.Quote) != "" && in.LarkMessage.ReplyQuote != nil && in.LarkMessage.ReplyQuote.MessageID != "" {
		excludeIDs = append(excludeIDs, in.LarkMessage.ReplyQuote.MessageID)
	}

	// fileIncoming holds sp.mu and store.mu: resolve from supplied context or
	// local ext_msgs only, never performing live RPCs under locks.
	// Topic primary messages keep full lifecycle while chat and same-group
	// timeline fallbacks stay bounded to 24h.
	maxAge := 24 * time.Hour
	if inTopic {
		maxAge = 0
	}
	win, err := h.contextResolver().Resolve(context.Background(), ContextQuery{
		ConvID:           conv.ID,
		Conv:             &conv,
		Scope:            scope,
		TopicID:          in.Topic,
		ThreadID:         in.LarkMessage.ThreadID,
		TopicGroup:       topicGroup || topicRootFallback,
		AnchorMsgID:      in.ID,
		ExcludeIDs:       excludeIDs,
		AnchorAt:         in.At,
		MaxMsgs:          extContextMsgs,
		MaxChars:         extContextChars,
		RowRunes:         extContextRowRunes,
		UnboundedPrimary: inTopic,
		IncludeTimeline:  inTopic || topicRootFallback,
		TimelineMaxMsgs:  extGroupTimelineMsgs,
		TimelineMaxChars: extGroupTimelineChars,
		TimelineRowRunes: extGroupTimelineRow,
		TimelineMaxAge:   24 * time.Hour,
		MaxAge:           maxAge,
		AllowLive:           false,
		SkipOutbox:          true,
		Supplied:            in.Context,
		SuppliedHasMore:     in.ContextHasMore,
		SuppliedUnavailable: in.ContextUnavailable,
	})
	if err != nil {
		return "", ContextWindow{}, err
	}
	if block := formatContextWindowBlock(win, contextFormatOpts{
		includeRootTag:   inTopic,
		unboundedPrimary: inTopic && win.Source == contextSourceSupplied,
	}); block != "" {
		b.WriteString(block)
	}
	return strings.TrimSpace(b.String()), win, nil
}

func formatSuppliedContextLine(kind, name, atRaw, text string) string {
	stamp := ""
	if at := parseAt(atRaw); !at.IsZero() {
		stamp = " " + at.Local().Format("15:04")
	}
	return fmt.Sprintf("- %s%s%s: %s", kind, name, stamp, text)
}

func boundedSuppliedLines(items []extproto.ContextMessage, maxMsgs, maxChars, rowRunes int) []string {
	raw := make([]ContextItem, 0, len(items))
	for _, x := range items {
		role := "user"
		if x.Owner {
			role = "self"
		}
		raw = append(raw, ContextItem{
			ID:         x.ID,
			At:         parseAt(x.At),
			Sender:     strings.TrimSpace(larkPromptData(x.Sender)),
			SenderName: strings.TrimSpace(larkPromptData(x.SenderName)),
			Role:       role,
			Text:       strings.TrimSpace(larkPromptData(x.Text)),
		})
	}
	bounded, _ := boundContextItems(raw, maxMsgs, maxChars, rowRunes, contextFormatOpts{})
	lines := make([]string, len(bounded))
	for i, item := range bounded {
		lines[i] = formatContextItemLine(item, 0, false, contextFormatOpts{})
	}
	return lines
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
