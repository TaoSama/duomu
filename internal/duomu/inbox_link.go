package duomu

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const inboxLinkPrefix = "#/inbox/"

const inboxLinkID = `((?:[A-Za-z0-9_.~-]|%[0-9A-Fa-f]{2})+)`

var inboxLinkPattern = regexp.MustCompile(`^#/inbox/(github|larkx|lark-bot)/` + inboxLinkID + `(?:/([^/]+))?$`)
var githubThreadItem = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)

type inboxReminder struct {
	Href            string `json:"href"`
	Draft           string `json:"draft,omitempty"`
	WatchRuleID     string `json:"watch_rule_id,omitempty"`
	WatchMsgKey     string `json:"watch_msg_key,omitempty"`
	WatchNoAIFooter bool   `json:"watch_no_ai_footer,omitempty"`
	// WatchBatchID marks a draft that answers a merged batch; a batch takes
	// one reply in total, draft or direct send.
	WatchBatchID string `json:"watch_batch_id,omitempty"`
	// WatchDeliveryGroup links a draft to a coalesced Router watch turn so all
	// member triggers share one reply boundary.
	WatchDeliveryGroup string `json:"watch_delivery_group,omitempty"`
	// DirectSend lets the chat send the draft. Only writing a new draft sets it:
	// without it nothing recorded whether the draft went out, so it may have.
	DirectSend bool `json:"direct_send,omitempty"`
	// DraftID is the assistant's draft_message draft this came from (assistant_draft.go).
	DraftID string `json:"draft_id,omitempty"`
	// DraftFor is the request it was written for, which gets one answer.
	DraftFor string `json:"draft_for,omitempty"`
	// Rev counts changes to the draft and its sending (draft_send.go).
	Rev int `json:"rev,omitempty"`
	// TextRev counts changes to the text alone; an edit names the one it started from.
	TextRev int       `json:"text_rev,omitempty"`
	Send    draftSend `json:"send,omitzero"`
	// Run is who wrote the draft and when they started; By asked for it.
	Run runInfo `json:"run,omitzero"`
	By  string  `json:"by,omitempty"`
	// RepliedAt is when a check of the source found that you had answered.
	RepliedAt time.Time `json:"replied_at,omitzero"`
}

// splitInboxLink reads the channel, conversation and message out of an inbox link.
func splitInboxLink(href string) (ext, id, topic string, ok bool) {
	match := inboxLinkPattern.FindStringSubmatch(href)
	if match == nil {
		return "", "", "", false
	}
	id, idErr := url.PathUnescape(match[2])
	topic, topicErr := url.PathUnescape(match[3])
	if idErr != nil || topicErr != nil {
		return "", "", "", false
	}
	return match[1], id, topic, true
}

func sameInboxTarget(left, right string) bool {
	parse := func(href string) (string, bool) {
		ext, id, topic, ok := splitInboxLink(href)
		return ext + "/" + id + "/" + topic, ok
	}
	a, aOK := parse(left)
	b, bOK := parse(right)
	return aOK && bOK && a == b
}

func validateInboxReminder(href, draft, thread, to string, progress bool, files int) error {
	if href == "" && draft == "" {
		return nil
	}
	if (thread != "" && thread != mainThread) || to != "" || progress || files != 0 {
		return fmt.Errorf("--inbox only attaches to a main chat reply")
	}
	match := inboxLinkPattern.FindStringSubmatch(href)
	if match == nil || (match[3] != "" && (match[1] != larkxID || !larkInboxID.MatchString(match[3]))) {
		return fmt.Errorf("--inbox requires a #/inbox/<channel>/<id> [/<topic-root>] link")
	}
	id, err := url.PathUnescape(match[2])
	if err != nil || !utf8.ValidString(id) || strings.TrimSpace(id) == "" || strings.ContainsFunc(id, unicode.IsControl) {
		return fmt.Errorf("--inbox has an invalid target ID")
	}
	return nil
}

func writeInboxHref(b *strings.Builder, thread string) {
	ext, conv, ok := channelOf(thread)
	var id, topic string
	switch {
	case ok && (ext == larkxID || ext == larkBotID):
		id = strings.TrimPrefix(conv, ext+":")
		topic = topicOf(thread)
		if topic != "" && (ext != larkxID || !larkInboxID.MatchString(topic)) {
			return
		}
	case strings.HasPrefix(thread, "github:"):
		ext, id = "github", strings.TrimPrefix(thread, "github:")
		if !githubThreadItem.MatchString(id) {
			return
		}
	}
	if id != "" {
		href := inboxLinkPrefix + ext + "/" + strings.ReplaceAll(url.QueryEscape(id), "+", "%20")
		if topic != "" {
			href += "/" + topic
		}
		fmt.Fprintf(b, "inbox: %s\n", href)
	}
}

func (s *Server) inboxReminderDraft(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sup := s.currentSuper()
	sup.mu.Lock()
	entry, _ := sup.entryLocked(id)
	var reminder *inboxReminder
	if entry != nil && !entry.Removed && entry.Role == "collie" && entry.Thread == mainThread && entry.InboxReminder != nil {
		cp := *entry.InboxReminder
		reminder = &cp
	}
	sup.mu.Unlock()
	if reminder == nil || reminder.Draft == "" {
		writeJSON(w, 404, map[string]string{"error": "找不到这条草稿"})
		return
	}
	reminder.WatchNoAIFooter = s.currentSuper().resolveWatchNoAIFooter(reminder.WatchRuleID, reminder.WatchNoAIFooter)
	writeJSON(w, 200, reminder)
}
