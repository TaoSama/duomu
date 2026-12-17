package duomu

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
)

// kbEnglishMentionAllMarkers are the ASCII broadcast markers the chat
// adapters preserve in message text. They require a trailing token boundary,
// otherwise ordinary direct mentions such as "@allison" or "@allen_pm" would
// be misclassified as broadcasts. The extension protocol only exposes a
// conflated AtMe flag, so message content is the available source of truth
// for distinguishing an @all broadcast from a direct @-mention.
var kbEnglishMentionAllMarkers = []string{"@all", "@channel", "@everyone"}

func kbDetectMentionAll(text string) bool {
	lower := strings.ToLower(text)
	// The Chinese marker has no identifier alphabet of its own: every byte
	// following it is either punctuation or a multibyte rune, so a plain
	// substring match cannot collide with a rendered user name.
	if strings.Contains(lower, strings.ToLower("@所有人")) {
		return true
	}
	for _, marker := range kbEnglishMentionAllMarkers {
		if kbMentionMarkerAtBoundary(lower, marker) {
			return true
		}
	}
	return false
}

// kbMentionMarkerAtBoundary reports whether marker appears in lower with a
// token boundary on both sides. The leading boundary rejects substrings of an
// identifier or address such as the "foo@all.com" email case; the trailing
// boundary rejects rendered user names such as "@allison".
func kbMentionMarkerAtBoundary(lower, marker string) bool {
	for start := 0; ; {
		rel := strings.Index(lower[start:], marker)
		if rel < 0 {
			return false
		}
		pos := start + rel
		after := pos + len(marker)
		leadingOK := pos == 0 || !kbMentionTokenByte(lower[pos-1])
		trailingOK := after == len(lower) || !kbMentionTokenByte(lower[after])
		if leadingOK && trailingOK {
			return true
		}
		start = after
	}
}

func kbMentionTokenByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '_':
		return true
	}
	return false
}

// kbNearMine scans the already-committed inbox window for the conversation:
// if one of the most recent messages (the mine-rule context size) was sent
// by the human, an incoming non-own message sits inside the mine context.
func (sp *Super) kbNearMine(convID string, contextWindow int) bool {
	near, err := kbReadNearMine(sp.db, convID, contextWindow)
	if err != nil {
		log.Printf("knowledge-base: near-mine window: %v", err)
	}
	return near
}

func kbReadNearMine(q kbQuerier, convID string, contextWindow int) (bool, error) {
	if contextWindow <= 0 || convID == "" {
		return false, nil
	}
	rows, err := q.Query(`SELECT data FROM ext_msgs WHERE conv=? ORDER BY at DESC LIMIT ?`, convID, contextWindow)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var msg InboxMsg
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			continue
		}
		if msg.Mine {
			return true, nil
		}
	}
	return false, rows.Err()
}

// kbEnqueueFromIngress maps a normalized extension event into the KB pipeline.
// It is called only after the origin event has committed and its locks
// released, and it never surfaces an error to the originating flow.
func (sp *Super) kbEnqueueFromIngress(ev IngressEvent) {
	if !sp.kbOn() {
		return
	}
	rules := sp.kb.currentRules()
	near := !ev.FromYou && sp.kbNearMine(ev.ConvID, rules.ChatRules[kbRuleMine].Context)
	if err := sp.kb.ingest.enqueue(kbIngressEvent(ev, near)); err != nil {
		log.Printf("knowledge-base: enqueue: %v", err)
	}
}

func kbIngressEvent(ev IngressEvent, near bool) kbEvent {
	kind := ev.ChatKind
	if ev.BotDedicated || slices.Contains(ev.ChatTags, "bot") {
		kind = "bot"
	}
	return kbEvent{
		Source: "ext:" + ev.Channel, Ref: ev.ConvID, ChatName: ev.ChatName,
		MsgID: ev.MsgID, Sender: ev.SenderName, SenderID: ev.Sender, HumanSender: ev.HumanSender,
		At: ev.At, Mine: ev.FromYou, Muted: ev.ChatMuted, Collapsed: ev.ChatFolded,
		ChatKind: kind, TopicGroup: ev.ChatKind == chatGroup && ev.ChatTopicGroup, Mentioned: ev.AtMe, MentionAll: kbDetectMentionAll(ev.Text),
		NearMine: near, Text: ev.Text, View: ev.View,
		SenderAvatar: ev.senderAvatar, ReplyQuote: ev.larkMessage.ReplyQuote, Topic: ev.larkMessage.RootID,
		ThreadID: ev.larkMessage.ThreadID, Reactions: ev.larkMessage.Reactions,
	}
}
