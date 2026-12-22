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
	ProfileSender   bool               `json:"profile_sender,omitempty"` // Verified personal account in native group history.
	ReplyQuote      *LarkReplyQuote    `json:"reply_quote,omitempty"`
	InboxPosition   *InboxPosition     `json:"inbox_position,omitempty"`
	CommentBoundary *InboxReadBoundary `json:"comment_boundary,omitempty"`
	UnreadComments  bool               `json:"unread_comments,omitempty"`
	CanRecall       bool               `json:"can_recall,omitempty"`
	Reactions       []LarkReaction     `json:"reactions,omitempty"`
	ThreadID        string             `json:"thread_id,omitempty"`
	RootID          string             `json:"root_id,omitempty"`
	ReplyCount      int                `json:"reply_count,omitempty"`
	Subscribed      *bool              `json:"subscribed,omitempty"`
}

type InboxLarkActionRequest struct {
	Lang      string   `json:"lang,omitempty"`    // Duomu UI language for read projections (zh or en).
	Leaders   []string `json:"leaders,omitempty"` // Path from a verified avatar to the requested manager.
	UserID    string   `json:"user_id,omitempty"` // Hub-internal target user ID for directory checks.
	ChatID    string   `json:"chat_id"`
	Action    string   `json:"action"`
	MessageID string   `json:"message_id,omitempty"`
	CommentID string   `json:"comment_id,omitempty"`
	ThreadID  string   `json:"thread_id,omitempty"`
	Key       string   `json:"key,omitempty"`
	Active    *bool    `json:"active,omitempty"`
	Target    string   `json:"target,omitempty"`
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
	Profile      *LarkUserProfile     `json:"profile,omitempty"`
	Departments  *LarkUserDepartments `json:"departments,omitempty"`
	Messages     []Message            `json:"messages,omitempty"`
	GroupReaders *LarkGroupReaders    `json:"group_readers,omitempty"`
}

// LarkUserDepartments reports a user's Feishu directory department IDs and
// display names across all ancestor paths (including parent departments and
// sub-departments), plus the directory observation timestamp. Hub-internal only.
type LarkUserDepartments struct {
	UserID          string   `json:"user_id,omitempty"`
	DepartmentIDs   []string `json:"department_ids,omitempty"`
	DepartmentNames []string `json:"department_names,omitempty"`
	ObservedAt      int64    `json:"observed_at,omitempty"`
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
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

type LarkProfileLeader struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type LarkProfileLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}
