package duomu

import (
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// kbEvent is the normalized, model-free fact the selection engine decides on.
// It is built after an origin event has already committed, so a KB decision
// can never block or roll back that commit.
type kbEvent struct {
	Source      string
	Ref         string // conversation or document id
	ChatName    string // human-readable conversation/document title when the origin provides one
	MsgID       string
	Sender      string    // display name
	SenderID    string    `json:",omitempty"`
	HumanSender *bool     `json:",omitempty"` // false when platform marks sender as a bot/app
	At          time.Time `json:",omitzero"`  // when the message was sent
	Mine        bool
	Muted       bool
	ChatKind    string // dm | group | bot | official | ...
	TopicGroup  bool   `json:",omitempty"`
	Collapsed   bool
	Done        bool
	Mentioned   bool
	MentionAll  bool
	NearMine    bool // inside the mine-rule context window
	IsDoc       bool
	DocSignals  map[string]bool
	Text        string
	Attachment  bool
	// View keeps the message as the inbox renders it, so the archive can
	// show the original formatting after the inbox window drops the line.
	View         *extproto.MessageView    `json:",omitempty"`
	SenderAvatar string                   `json:",omitempty"`
	ReplyQuote   *extproto.LarkReplyQuote `json:",omitempty"`
	Topic        string                   `json:",omitempty"`
	ThreadID     string                   `json:",omitempty"`
	Reactions    []extproto.LarkReaction  `json:",omitempty"`
}

// kbDecision is the outcome of evaluating one event.
type kbDecision struct {
	Read  bool
	Store bool
	Days  int // 0 = fall back to the global retention default
	Rule  string
}

// kbSelection evaluates collection rules. It is deterministic and never calls
// a model: the first layer with any matching rule decides, a layer whose
// rules are all off blocks without falling through, and a per-source override
// always wins.
type kbSelection struct {
	rules kbRules
}

func newKBSelection(rules kbRules) *kbSelection {
	return &kbSelection{rules: rules}
}

func (sel *kbSelection) overrideFor(source, ref string) *kbOverride {
	for i := range sel.rules.Overrides {
		ov := sel.rules.Overrides[i]
		if ov.Source == source && ov.Ref == ref {
			return &ov
		}
	}
	return nil
}

// Evaluate decides one conversation event.
func (sel *kbSelection) Evaluate(ev kbEvent) kbDecision {
	if ov := sel.overrideFor(ev.Source, ev.Ref); ov != nil {
		switch ov.Mode {
		case "skip":
			return kbDecision{Rule: "override:skip"}
		case "personal":
			return kbDecision{Read: true, Store: ev.Mine || ev.Mentioned, Days: ov.Days, Rule: "override:personal"}
		case "keep":
			return kbDecision{Read: true, Store: true, Days: ov.Days, Rule: "override:keep"}
		}
	}

	matchedRules := sel.matchingChatRules(ev)
	for _, layer := range sel.rules.ChatLayers {
		var inLayer []string
		for _, name := range layer {
			if slices.Contains(matchedRules, name) {
				inLayer = append(inLayer, name)
			}
		}
		if len(inLayer) == 0 {
			continue
		}
		// First matching layer decides. If every rule there is off, block.
		anyOn := false
		days := 0
		for _, name := range inLayer {
			rule := sel.rules.ChatRules[name]
			if rule.Enabled {
				anyOn = true
				if rule.Days > days {
					days = rule.Days // same layer: largest retention wins
				}
			}
		}
		if !anyOn {
			return kbDecision{Rule: strings.Join(inLayer, "+") + ":off"}
		}
		return kbDecision{Read: true, Store: true, Days: days, Rule: strings.Join(inLayer, "+")}
	}
	return kbDecision{Rule: "no-match"}
}

// matchingChatRules returns the rule names whose facts hold for this event.
func (sel *kbSelection) matchingChatRules(ev kbEvent) []string {
	var out []string
	add := func(name string, ok bool) {
		if ok {
			out = append(out, name)
		}
	}
	mentions := sel.rules.ChatRules[kbRuleMentions]
	add(kbRuleMentions, ev.Mentioned && (!ev.MentionAll || mentions.IncludeAll))
	add(kbRuleMine, ev.Mine || ev.NearMine)
	add(kbRuleDM, ev.ChatKind == "dm")
	add(kbRuleGroup, ev.ChatKind == "group" && !ev.TopicGroup && !ev.Muted && !ev.Collapsed)
	add(kbRuleBot, ev.ChatKind == "bot")
	add(kbRuleOfficial, ev.ChatKind == "official")
	add(kbRuleMuted, ev.Muted)
	add(kbRuleTopicGroup, ev.TopicGroup)
	add(kbRuleCollapsed, ev.Collapsed)
	add(kbRuleDone, ev.Done)
	return out
}

// EvaluateDoc decides one document event and returns its retention override.
func (sel *kbSelection) EvaluateDoc(ev kbEvent) kbDecision {
	if ov := sel.overrideFor(ev.Source, ev.Ref); ov != nil {
		switch ov.Mode {
		case "skip":
			return kbDecision{Rule: "override:skip"}
		case "keep":
			return kbDecision{Read: true, Store: true, Days: ov.Days, Rule: "override:keep"}
		}
	}
	// Collect every signal the document actually carries first, regardless of
	// whether its rule is enabled: a layer whose signals all match but whose
	// rules are all switched off must block instead of falling through.
	matched := []string{}
	for signal, on := range ev.DocSignals {
		if on {
			matched = append(matched, signal)
		}
	}
	for _, layer := range sel.rules.DocLayers {
		var inLayer []string
		for _, name := range layer {
			if slices.Contains(matched, name) {
				inLayer = append(inLayer, name)
			}
		}
		if len(inLayer) == 0 {
			continue
		}
		anyOn := false
		days := 0
		for _, name := range inLayer {
			rule := sel.rules.DocRules[name]
			if rule.Enabled {
				anyOn = true
				if rule.Days > days {
					days = rule.Days
				}
			}
		}
		if !anyOn {
			return kbDecision{Rule: "doc:off"}
		}
		return kbDecision{Read: true, Store: true, Days: days, Rule: "doc:" + strings.Join(inLayer, "+")}
	}
	return kbDecision{Rule: "doc:no-match"}
}

// effectiveDays resolves a rule's 0 day to the global text default, then caps
// any attachment retention at the text lifetime.
func (sel *kbSelection) effectiveTextDays(ruleDays int) int {
	if ruleDays > 0 {
		return ruleDays
	}
	return sel.rules.Retention.TextDays
}

func (sel *kbSelection) attachmentDays(textDays int) int {
	att := sel.rules.Retention.AttachmentDays
	if att > textDays {
		return textDays
	}
	return att
}
