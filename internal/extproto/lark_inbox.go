package extproto

const MInboxLarkAction = "connector.inbox.lark_action"

// LarkInbox describes the current signed-in account's emoji picker and chat mode.
type LarkInbox struct {
	TopicMode   bool        `json:"topic_mode"`
	Emoji       []LarkEmoji `json:"emoji"`
	RecentEmoji []string    `json:"recent_emoji,omitempty"`
}

type LarkEmoji struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
}

type LarkReaction struct {
	Key   string   `json:"key"`
	Count int      `json:"count"`
	Names []string `json:"names,omitempty"`
	Mine  bool     `json:"mine"`
}

// LarkForward contains the original entries in a merged forward.
type LarkForward struct {
	Type    string             `json:"type,omitempty"` // topic or messages, empty if undetermined
	Count   int                `json:"count"`
	Entries []LarkForwardEntry `json:"entries"`
}

type LarkForwardEntry struct {
	SenderName   string       `json:"sender_name,omitempty"`
	SenderAvatar string       `json:"sender_avatar,omitempty"` // source HTTPS URL, signed by the hub on output
	Text         string       `json:"text"`
	View         *MessageView `json:"view,omitempty"`
}

// InboxPosition identifies a row in the conversation's badge stream. Replies
// inside topics use a separate r:<thread ID> stream.
type InboxPosition struct {
	Stream   string `json:"stream"`
	Position int64  `json:"position"`
	Badge    int64  `json:"badge"`
	Badged   bool   `json:"badged,omitempty"`
	Proof    string `json:"proof,omitempty"`
}

type LarkReplyQuote struct {
	MessageID  string `json:"message_id"`
	SenderName string `json:"sender_name"`
	Summary    string `json:"summary"`
}

type LarkMessage struct {
	ProfileSender   bool               `json:"profile_sender,omitempty"` // Verified personal account in native Lark chats.
	ReplyQuote      *LarkReplyQuote    `json:"reply_quote,omitempty"`
	QuotedID        string             `json:"quoted_id,omitempty"` // The message the sender chose to quote, even when ReplyQuote could not be read.
	InboxPosition   *InboxPosition     `json:"inbox_position,omitempty"`
	CommentBoundary *InboxReadBoundary `json:"comment_boundary,omitempty"`
	UnreadComments  bool               `json:"unread_comments,omitempty"`
	CanRecall       bool               `json:"can_recall,omitempty"`
	CanUrgent       bool               `json:"can_urgent,omitempty"`
	AtUserIDs       []string           `json:"at_user_ids,omitempty"`
	Reactions       []LarkReaction     `json:"reactions,omitempty"`
	ThreadID        string             `json:"thread_id,omitempty"`
	RootID          string             `json:"root_id,omitempty"`
	ReplyCount      int                `json:"reply_count,omitempty"`
	Subscribed      *bool              `json:"subscribed,omitempty"`
}

type InboxLarkActionRequest struct {
	Lang       string   `json:"lang,omitempty"`    // Duomu UI language for read projections (zh or en).
	Leaders    []string `json:"leaders,omitempty"` // Path from a verified avatar to the requested manager.
	ChatID     string   `json:"chat_id"`
	Action     string   `json:"action"`
	MessageID  string   `json:"message_id,omitempty"`
	CommentID  string   `json:"comment_id,omitempty"`
	ThreadID   string   `json:"thread_id,omitempty"`
	Key        string   `json:"key,omitempty"`
	Active     *bool    `json:"active,omitempty"`
	Target     string   `json:"target,omitempty"`
	UrgentType string   `json:"urgent_type,omitempty"`
	UserIDs    []string `json:"user_ids,omitempty"`
	Query      string   `json:"query,omitempty"`
	Limit      int      `json:"limit,omitempty"`

	Departments []string `json:"departments,omitempty"` // asker_in_department: the full names that count
}

type LarkChatMember struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Nickname       string `json:"nickname,omitempty"`
	Pinyin         string `json:"pinyin,omitempty"`
	Avatar         string `json:"avatar,omitempty"`
	Role           string `json:"role,omitempty"`
	Recent         bool   `json:"recent,omitempty"`
	Bot            bool   `json:"bot,omitempty"`
	SMSPhone       bool   `json:"sms_phone"`
	SMSPhoneReason string `json:"sms_phone_reason,omitempty"`
	Mentioned      bool   `json:"mentioned,omitempty"`
	Unread         *bool  `json:"unread,omitempty"`
}

type LarkUrgentTargets struct {
	Kind                string           `json:"kind"` // group or dm
	CanUrgent           bool             `json:"can_urgent"`
	ReadStateKnown      bool             `json:"read_state_known"`
	RestrictionsUnknown bool             `json:"restrictions_unknown,omitempty"`
	Peer                *LarkChatMember  `json:"peer,omitempty"`
	Members             []LarkChatMember `json:"members,omitempty"`
	AtUserIDs           []string         `json:"at_user_ids,omitempty"`
	UnreadIDs           []string         `json:"unread_ids,omitempty"`
	ReadIDs             []string         `json:"read_ids,omitempty"`
}

type LarkUrgentResult struct {
	Status         string   `json:"status"` // ok or partial
	Type           string   `json:"type"`
	ChatterIDs     []string `json:"chatter_ids"`
	SkippedIDs     []string `json:"skipped_ids,omitempty"`
	UnconfirmedIDs []string `json:"unconfirmed_ids,omitempty"`
}

type LarkGroupRead struct {
	Read   int `json:"read"`
	Unread int `json:"unread"`
}

type LarkGroupReader struct {
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
}

type LarkGroupReaders struct {
	Read   []LarkGroupReader `json:"read"`
	Unread []LarkGroupReader `json:"unread"`
}

type InboxLarkActionResult struct {
	Profile       *LarkUserProfile   `json:"profile,omitempty"`
	Messages      []Message          `json:"messages,omitempty"`
	GroupReaders  *LarkGroupReaders  `json:"group_readers,omitempty"`
	UrgentTargets *LarkUrgentTargets `json:"urgent_targets,omitempty"`
	Urgent        *LarkUrgentResult  `json:"urgent,omitempty"`
	Members       []LarkChatMember   `json:"members,omitempty"`
	CanAtAll      bool               `json:"can_at_all,omitempty"`
	Total         int                `json:"total,omitempty"`
	InDepartment  bool               `json:"in_department,omitempty"` // asker_in_department
	RecallStatus  string             `json:"recall_status,omitempty"` // recalled | present (read-only recall_status action)
}

// LarkUserProfile is the read-only card projection. Values are transient.
type LarkUserProfile struct {
	Name           string             `json:"name,omitempty"`
	Avatar         string             `json:"avatar,omitempty"`
	Cover          string             `json:"cover,omitempty"`
	Medal          string             `json:"medal,omitempty"`
	Status         string             `json:"status,omitempty"`
	Signature      string             `json:"signature,omitempty"`
	SignatureURL   string             `json:"signature_url,omitempty"`
	SignatureParts []LarkProfileText  `json:"signature_parts,omitempty"`
	SignatureLabel string             `json:"signature_label,omitempty"`
	Department     string             `json:"department,omitempty"`
	Leader         *LarkProfileLeader `json:"leader,omitempty"`
	EmployeeType   string             `json:"employee_type,omitempty"`
	Email          string             `json:"email,omitempty"`
	City           string             `json:"city,omitempty"`
	Links          []LarkProfileLink  `json:"links,omitempty"`
	OpenURL        string             `json:"open_url,omitempty"`
	DMID           string             `json:"dm_id,omitempty"` // Native chat on RPC, inbox conversation ID on HTTP.
}

type LarkProfileText struct {
	Text       string           `json:"text"`
	URL        string           `json:"url,omitempty"`
	Icon       string           `json:"icon,omitempty"`
	IconCipher *LarkMediaCipher `json:"icon_cipher,omitempty"`
}

type LarkMediaCipher struct {
	Type   int    `json:"type"`
	Secret string `json:"secret"`
	Nonce  string `json:"nonce"`
	AAD    string `json:"aad,omitempty"`
}

type LarkProfileLeader struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type LarkProfileLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}
