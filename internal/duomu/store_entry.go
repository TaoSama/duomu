package duomu

import "time"

// Entry is one line of the human-facing super-agent conversation.
type Entry struct {
	ID      string         `json:"id"`
	Role    string         `json:"role"` // user | collie | event
	Thread  string         `json:"thread"`
	Text    string         `json:"text"`
	At      time.Time      `json:"at"`
	Ref     string         `json:"ref,omitempty"`
	PaneID  string         `json:"pane_id,omitempty"` // the original terminal for a worker error
	Failure *launchFailure `json:"launch_failure,omitempty"`
	Tone    string         `json:"tone,omitempty"` // event flavour: spawn | done | blocked | info | error
	// What a reply is about, when Duomu said (duomu reply --re): copied at
	// the time, so it still reads right after the original is trimmed away.
	Re *Quote `json:"re,omitempty"`
	// TurnReplyTo records the latest human chat entry delivered in the active
	// Router turn when Duomu replies in the main thread without an explicit --re.
	// Kept separate from Re so main-chat quote blocks and reminders stay unchanged.
	TurnReplyTo string `json:"turn_reply_to,omitempty"`
	// Answer marks a quoted human reply as settling an --opt card, even when
	// its text is not one of the preset options (free-text reply or delegate).
	Answer bool `json:"answer,omitempty"`
	// Quick-reply choices Duomu offered with its question; tapped to answer.
	Options []string `json:"options,omitempty"`
	// Recovery choices for the main conversation's exhausted channels.
	SwitchOptions []RouterSwitchOption `json:"switch_options,omitempty"`
	SwitchChoice  string               `json:"switch_choice,omitempty"`
	// AutoPick persists the optional Hub-owned countdown and its automatic outcome.
	AutoPick  *AutoPick  `json:"auto_pick,omitempty"`
	ResumedAt *time.Time `json:"resumed_at,omitempty"` // renews a parked option’s lifetime when restored after expiry
	// Marked by Duomu (--check) when a reply without options still awaits the human's review or action.
	Check         bool           `json:"check,omitempty"`
	InboxReminder *inboxReminder `json:"inbox_reminder,omitempty"`
	Machine       string         `json:"machine,omitempty"` // originating node for file links
	Cwd           string         `json:"cwd,omitempty"`     // working directory on the originating machine
	Files         []replyFile    `json:"files,omitempty"`
	// The dialog a "等你确认" event is about (decisions.go).
	Ask          *DialogAsk `json:"ask,omitempty"`
	TriggerID    string     `json:"trigger_id,omitempty"`
	RetryTrigger string     `json:"retry_trigger,omitempty"`
	RetryExt     string     `json:"retry_ext,omitempty"`
	RetryConv    string     `json:"retry_conv,omitempty"`
	// Verified trigger replied to, for cold-switch transcript provenance.
	TailSourceTrigger string `json:"tail_source_trigger,omitempty"`
	ClientID          string `json:"client_id,omitempty"`
	ModelRefused      bool   `json:"model_refused,omitempty"`
	SilentAck         bool   `json:"silent_ack,omitempty"`
	ClearedAck        string `json:"cleared_ack,omitempty"` // message whose quiet marker this reply removes
	// StashedWith is the human message this background entry was delivered with.
	// It stays out of the standalone timeline and renders as attached context.
	StashedWith string               `json:"stashed_with,omitempty"`
	Removed     bool                 `json:"removed,omitempty"`
	Receipt     *deliveryReceipt     `json:"receipt,omitempty"`      // populated only in the chat view
	FailedItems []failedDeliveryItem `json:"failed_items,omitempty"` // per-message details & resend targets for coalesced send failures
	// Topic files it under a topic (topics.go).
	Topic        string          `json:"topic,omitempty"`
	ReportSource *reportSource   `json:"report_source,omitempty"`
	AutoRecall   *AutoRecallMeta `json:"auto_recall,omitempty"`
}

const toneQuotaSwitch = "quota-switch"

type RouterSwitchOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

func (e *Entry) requiresChoice() bool {
	return e.Tone == "leader-decision" || e.Tone == dreamSkillCard
}

type failedDeliveryItem struct {
	EntryID   string           `json:"entry_id,omitempty"`
	TriggerID string           `json:"trigger_id"`
	Preview   string           `json:"preview,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	Retries   int              `json:"retries,omitempty"`
	Receipt   *deliveryReceipt `json:"receipt,omitempty"`
}
