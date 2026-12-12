package collie

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

const (
	// outboundPreviewMaxBodyRunes caps the previewed body; a longer body is cut
	// and flagged, never presented as the complete message.
	outboundPreviewMaxBodyRunes  = 2000
	outboundPreviewMaxMentions   = 20
	outboundPreviewMaxMentionLen = 80
)

var (
	// outboundAtTagRe reads the display name inside a Feishu <at> mention tag.
	outboundAtTagRe = regexp.MustCompile(`<at\b[^>]*>([^<]*)</at>`)
	// outboundAtNameRe reads a plain @name at the start or after whitespace, so
	// addresses such as a@b.example are not treated as mentions.
	outboundAtNameRe = regexp.MustCompile(`(?:^|\s)@([\p{L}\p{N}_.\-]{1,64})`)
)

// OutboundPreview is the real content of one static send/reply call, shown on
// the approval card before the human allows it. Display only; it never changes
// the allow/deny choices.
type OutboundPreview struct {
	TargetName string   `json:"target_name,omitempty"`
	TargetID   string   `json:"target_id,omitempty"`
	TargetKind string   `json:"target_kind,omitempty"` // group | dm | reply
	Mentions   []string `json:"mentions,omitempty"`
	Body       string   `json:"body"`
	Truncated  bool     `json:"truncated,omitempty"`
}

// outboundMessagePreview extracts what the message would say from an outbound
// lark-cli approval. It returns nil unless the command is exactly one static,
// unambiguously readable send or reply: the classifier has already rejected
// multiple commands, wrappers, substitutions, expansions and shell operators,
// and the content must be plain text rather than a file or raw payload.
func outboundMessagePreview(a *Approval) *OutboundPreview {
	if classifyLarkApproval(a).Class != larkCommandOutbound {
		return nil
	}
	question := strings.ReplaceAll(strings.ReplaceAll(a.Question, "\r\n", "\n"), "\r", "\n")
	var rawLine string
	for _, line := range strings.Split(question, "\n") {
		if strings.Contains(line, larkCLIName) {
			rawLine = strings.TrimRight(line, " \t")
			break
		}
	}
	words, reason := lexLarkSimpleLine(stripLarkPrompt(rawLine))
	if reason != "" || len(words) == 0 {
		return nil
	}
	at := slices.Index(words, "im")
	if at < 0 || at+1 >= len(words) {
		return nil
	}
	action := words[at+1]
	if action != "+messages-send" && action != "+messages-reply" {
		return nil
	}
	flags, ok := collectOutboundFlags(words[at+2:])
	if !ok {
		return nil
	}
	body, ok := outboundBody(flags)
	if !ok || strings.TrimSpace(body) == "" {
		return nil
	}
	p := &OutboundPreview{Mentions: outboundMentions(flags["at-chatter-ids"], body)}
	if action == "+messages-reply" {
		messageID := firstFlag(flags, "message-id")
		if messageID == "" {
			return nil
		}
		p.TargetID, p.TargetKind = messageID, "reply"
	} else {
		chatID, userID := firstFlag(flags, "chat-id"), firstFlag(flags, "user-id")
		if (chatID == "" && userID == "") || (chatID != "" && userID != "") {
			return nil
		}
		if chatID != "" {
			p.TargetID, p.TargetKind = chatID, "group"
		} else {
			p.TargetID, p.TargetKind = userID, "dm"
		}
	}
	p.Body, p.Truncated = clipOutboundBody(body, outboundPreviewMaxBodyRunes)
	return p
}

// outboundContentCarriers are flags whose payload cannot be read as one plain
// text message: raw JSON, card DSL or file-backed content may send anything.
var outboundContentCarriers = map[string]bool{
	"data": true, "dsl": true, "attachment": true, "file": true,
	"image": true, "audio": true, "video": true,
}

// collectOutboundFlags turns the post-action words into flag-name → values.
// ok is false when a content carrier, an unexpected positional or a
// value-taking flag cut off at the end makes the message unprovable.
func collectOutboundFlags(rest []string) (map[string][]string, bool) {
	flags := map[string][]string{}
	flagsEnded := false
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if flagsEnded {
			return nil, false
		}
		switch {
		case w == "--":
			flagsEnded = true
		case strings.HasPrefix(w, "--"):
			name := strings.TrimPrefix(w, "--")
			value := ""
			eq := strings.IndexByte(name, '=')
			if eq >= 0 {
				name, value = name[:eq], name[eq+1:]
			}
			if name == "" || !larkKnownFlags[name] {
				return nil, false
			}
			if outboundContentCarriers[name] {
				return nil, false
			}
			if eq < 0 && !larkBoolFlags[name] {
				if i+1 >= len(rest) {
					return nil, false
				}
				i++
				value = rest[i]
			}
			flags[name] = append(flags[name], value)
		case strings.HasPrefix(w, "-") && w != "-":
			// Short flags only shape output (h/v are booleans, q/o take a
			// value); an attached value lives inside the token, a standalone
			// q/o consumes the next word.
			for j := 1; j < len(w); j++ {
				if !larkKnownShortFlags[w[j]] {
					return nil, false
				}
				if w[j] == 'q' || w[j] == 'o' {
					if j == len(w)-1 {
						i++
					}
					break
				}
			}
		default:
			return nil, false
		}
	}
	return flags, true
}

// outboundBody reads the message text from --text/--markdown or a --content
// JSON object's text field. The three forms are mutually exclusive.
func outboundBody(flags map[string][]string) (string, bool) {
	body := ""
	for _, name := range []string{"text", "markdown"} {
		for _, v := range flags[name] {
			if body != "" {
				return "", false
			}
			body = v
		}
	}
	for _, content := range flags["content"] {
		if body != "" {
			return "", false
		}
		var parsed struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(content), &parsed) != nil || strings.TrimSpace(parsed.Text) == "" {
			return "", false
		}
		body = parsed.Text
	}
	return body, true
}

func firstFlag(flags map[string][]string, name string) string {
	if len(flags[name]) == 0 {
		return ""
	}
	return flags[name][0]
}

// outboundMentions merges explicit at-chatter IDs with <at> tag names and
// plain @name words in the body, de-duplicated and bounded in count and size.
func outboundMentions(explicitIDs []string, body string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label string) {
		label = strings.TrimSpace(strings.TrimPrefix(label, "@"))
		if label == "" || len(out) >= outboundPreviewMaxMentions || seen[label] {
			return
		}
		if r := []rune(label); len(r) > outboundPreviewMaxMentionLen {
			label = string(r[:outboundPreviewMaxMentionLen])
		}
		if seen[label] {
			return
		}
		seen[label] = true
		out = append(out, label)
	}
	for _, joined := range explicitIDs {
		for _, id := range strings.Split(joined, ",") {
			add(id)
		}
	}
	for _, m := range outboundAtTagRe.FindAllStringSubmatch(body, -1) {
		add(m[1])
	}
	for _, m := range outboundAtNameRe.FindAllStringSubmatch(body, -1) {
		add(m[1])
	}
	return out
}

func clipOutboundBody(body string, maxRunes int) (string, bool) {
	body = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
	if r := []rune(body); len(r) > maxRunes {
		return string(r[:maxRunes]), true
	}
	return body, false
}

// enrichOutboundPreview resolves IDs to locally known conversation names when
// the hub has extension data; unknown IDs stay visible as-is.
func (s *Server) enrichOutboundPreview(p *OutboundPreview) {
	if s.ext == nil || p == nil {
		return
	}
	if p.TargetKind == "reply" {
		convID, ok := s.ext.store.msgConv(p.TargetID)
		if !ok {
			return
		}
		if c, ok := s.ext.store.conv(convID); ok {
			p.TargetName, p.TargetID, p.TargetKind = c.Name, c.Chat, inboundPreviewKind(c.Kind)
		}
		return
	}
	for _, c := range s.ext.store.list("") {
		if c.Chat == p.TargetID {
			p.TargetName = c.Name
			return
		}
	}
}

func inboundPreviewKind(kind string) string {
	if kind == "group" {
		return "group"
	}
	return "dm"
}
