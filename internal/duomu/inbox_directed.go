package duomu

import (
	"strings"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	defaultOtherTrigger = "/aiq"
	mentionTargetSelf   = "self"
	mentionTargetOther  = "other"
	mentionTargetAll    = "all"
	mentionPartPerson   = "person"
)

func (h *extHost) triggerSettings() Settings {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	return h.sp.st.Settings
}

func (h *extHost) otherTriggerActive() bool {
	set := h.triggerSettings()
	_, other := set.triggerWords()
	return set.ExtOtherTriggerEnabled && other != ""
}

func (s Settings) triggerWords() (main, other string) {
	main = triggerWord(s.ExtTrigger)
	return main, otherTriggerWord(s.ExtOtherTrigger, main)
}

// otherTriggerWord returns "" for an unsafe configured value. In particular,
// another hub running the main trigger must not consume the directed prefix.
func otherTriggerWord(raw, main string) string {
	word := strings.TrimSpace(raw)
	if word == "" {
		word = defaultOtherTrigger
	}
	if triggerWord(word) != word {
		return ""
	}
	if _, swallowed := afterTrigger(word, triggerWord(main)); swallowed {
		return ""
	}
	return word
}

// requestWithSettings applies directed Feishu triggers without changing the
// legacy path for other extensions or for the switch being off. byOther
// reports that another sender matched the dedicated other-person trigger word.
func (in incomingMsg) requestWithSettings(ext string, set Settings) (request string, triggered, byOther bool) {
	main, other := set.triggerWords()
	if ext != larkxID || !set.ExtOtherTriggerEnabled {
		req, ok := in.addressedRequest(ext, main)
		return req, ok, false
	}
	if in.fromYou() {
		req, ok := in.addressedRequest(ext, main)
		if ok && mentionAfterTrigger(in.Text, in.Mentions, main, mentionTargetOther) {
			return "", false, false
		}
		return req, ok, false
	}
	if in.ChatKind != chatGroup {
		if other == "" {
			return "", false, false
		}
		req, ok := afterTrigger(trimLeadingLarkMedia(in.Text), other)
		return req, ok, ok
	}
	return directedMentionRequest(in.Text, in.Mentions, main, other)
}

// directedMentionRequest accepts @me+trigger and trigger+@me in either order.
// The two parts may touch or be separated by whitespace and either colon.
func directedMentionRequest(text string, mentions []extproto.MessageMention, main, other string) (request string, triggered, byOther bool) {
	for _, mention := range mentions {
		if mention.Target != mentionTargetSelf {
			continue
		}
		before, after, ok := textAroundMention(text, mention)
		if !ok {
			continue
		}
		before = trimLeadingLarkMedia(before)
		for _, entry := range []struct {
			word  string
			other bool
		}{
			{word: main, other: false},
			{word: other, other: true},
		} {
			if entry.word == "" {
				continue
			}
			if entry.other && main != "" {
				if _, swallowed := afterTrigger(entry.word, main); swallowed {
					continue
				}
			}
			if onlyDirectedSeparators(before) {
				if req, ok := afterTrigger(strings.TrimLeftFunc(after, isTriggerSeparator), entry.word); ok {
					return req, true, entry.other
				}
			}
			if triggerBeforeMention(before, entry.word) {
				return strings.TrimSpace(strings.TrimLeftFunc(after, isTriggerSeparator)), true, entry.other
			}
		}
	}
	return "", false, false
}

// mentionAfterTrigger reports a real, immediately following mention. A mention
// later in the sentence must not change the sender's own request routing.
func mentionAfterTrigger(text string, mentions []extproto.MessageMention, word, target string) bool {
	for _, mention := range mentions {
		if mention.Target != target {
			continue
		}
		before, _, ok := textAroundMention(text, mention)
		if ok && triggerBeforeMention(trimLeadingLarkMedia(before), word) {
			return true
		}
	}
	return false
}

func textAroundMention(text string, mention extproto.MessageMention) (before, after string, ok bool) {
	runes := []rune(text)
	if mention.Start < 0 || mention.End <= mention.Start || mention.End > len(runes) {
		return "", "", false
	}
	return string(runes[:mention.Start]), string(runes[mention.End:]), true
}

func triggerBeforeMention(before, word string) bool {
	before = strings.TrimLeftFunc(before, unicode.IsSpace)
	if len(before) < len(word) || !strings.EqualFold(before[:len(word)], word) {
		return false
	}
	return onlyDirectedSeparators(before[len(word):])
}

// trimLeadingLarkMedia skips the adapter's leading media placeholders only
// for matching. Keep the original text and mention offsets for storage.
func trimLeadingLarkMedia(text string) string {
	const image, video = "[图片]", "[视频]"
	s := strings.TrimLeftFunc(text, isTriggerSeparator)
	for {
		switch {
		case strings.HasPrefix(s, image):
			s = s[len(image):]
		case strings.HasPrefix(s, video):
			s = s[len(video):]
		default:
			return text
		}
		s = strings.TrimLeftFunc(s, isTriggerSeparator)
		text = s
	}
}

func onlyDirectedSeparators(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !isTriggerSeparator(r) })
}

func isTriggerSeparator(r rune) bool {
	return unicode.IsSpace(r) || r == ':' || r == '：'
}

// docReplyMentions carries the document's structured parts into the same
// matcher. A mismatched snapshot is treated as having no usable positions.
func docReplyMentions(reply extproto.LarkDocReply) []extproto.MessageMention {
	if len(reply.Parts) == 0 {
		return nil
	}
	var text strings.Builder
	var mentions []extproto.MessageMention
	pos := 0
	for _, part := range reply.Parts {
		text.WriteString(part.Text)
		length := len([]rune(part.Text))
		target := ""
		switch part.Mention {
		case mentionTargetSelf:
			target = mentionTargetSelf
		case mentionPartPerson:
			target = mentionTargetOther
		case mentionTargetAll:
			target = mentionTargetAll
		}
		if target != "" && length > 0 {
			mentions = append(mentions, extproto.MessageMention{Target: target, Start: pos, End: pos + length})
		}
		pos += length
	}
	if text.String() != reply.Text {
		return nil
	}
	return mentions
}
