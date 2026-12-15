package duomu

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"
)

// msgSync sends a transcript to one viewer as patches: the first carries the
// whole view, later ones only the messages from the first one that changed
// (a tool call gets its output, a new message lands), so a long conversation
// is not sent again on every line.
type msgSync struct {
	sent       map[int]messageSnapshot
	tailDelta  bool
	last       int
	generation string
	earlier    int64
	plan       []planStep
}

type msgPatch struct {
	Generation    string     `json:"generation,omitempty"`
	SourceUpdated time.Time  `json:"source_updated,omitzero"`
	AppendText    string     `json:"append_text,omitempty"` // extends the message immediately before From
	Base          int        `json:"base"`                  // position of the first message in the view
	From          int        `json:"from"`                  // position of msgs[0]
	Msgs          []*Message `json:"msgs"`
	Earlier       int64      `json:"earlier,omitempty"` // cursor for older messages (see earlier)
	Plan          []planStep `json:"plan"`
}

type messageSnapshot struct {
	text, metadata string
}

// patch: what changed since the last call, or nil.
func (m *msgSync) patch(t *transcript) *msgPatch {
	if m.generation != t.generation {
		m.sent = nil
		m.generation = t.generation
	}
	page, base := t.publicPage()
	view := page.Messages
	enc := make([]messageSnapshot, len(view))
	for i, msg := range view {
		copy := *msg
		enc[i].text, copy.Text = copy.Text, ""
		// Keep fields with mutable tool results by value, and compare long text
		// separately to avoid encoding it just to find the changed suffix.
		data, err := json.Marshal(&copy)
		if err != nil {
			log.Printf("duomu: encoding transcript message: %v", err)
		}
		enc[i].metadata = string(data)
	}
	from := base + len(view)
	if m.sent == nil {
		from = base
	} else {
		for i, s := range enc {
			if m.sent[base+i] != s {
				from = base + i
				break
			}
		}
		if from == base+len(view) && len(m.sent) == len(view) && m.earlier == page.Earlier && slices.Equal(m.plan, page.Plan) {
			if _, ok := m.sent[base]; ok || len(view) == 0 {
				return nil
			}
		}
	}
	var suffix string
	if m.tailDelta && m.sent != nil && from == m.last && from < base+len(view) {
		old, next := m.sent[from], enc[from-base]
		if old.metadata == next.metadata && view[from-base].Kind == "assistant" &&
			len(next.text) > len(old.text) && strings.HasPrefix(next.text, old.text) {
			suffix = next.text[len(old.text):]
			from++
		}
	}
	m.sent = make(map[int]messageSnapshot, len(enc))
	m.last = base + len(view) - 1
	for i, s := range enc {
		m.sent[base+i] = s
	}
	m.earlier, m.plan = page.Earlier, page.Plan
	return &msgPatch{Generation: t.generation, Base: base, From: from, AppendText: suffix, Msgs: append([]*Message{}, view[from-base:]...), Earlier: page.Earlier, Plan: page.Plan}
}
