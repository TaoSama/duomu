package extproto

const (
	MInboxLarkDoc  = "connector.inbox.lark_doc"
	MLarkLinkCards = "connector.lark.link_cards"
)

// LarkLinkCardsRequest asks for the inbox preview of Feishu links shown in chat.
type LarkLinkCardsRequest struct {
	Contribution
	URLs []string `json:"urls"`
}

type LarkDocSource struct {
	Account string `json:"account"`
	FeedID  string `json:"feed_id"`
	Token   string `json:"token"`
	Type    int    `json:"type"`
	URL     string `json:"url,omitempty"`
}

type LarkDocNotice struct {
	ID        string             `json:"id"`
	Kind      string             `json:"kind"`
	FeedID    string             `json:"feed_id"`
	CommentID string             `json:"comment_id,omitempty"`
	ReplyID   string             `json:"reply_id,omitempty"`
	Unread    bool               `json:"unread"`
	Seen      bool               `json:"seen,omitempty"`
	Parts     []LarkDocReplyPart `json:"parts,omitempty"`
}

type LarkDocEvent struct {
	Live   bool          `json:"live,omitempty"`
	Source LarkDocSource `json:"source"`
	Notice LarkDocNotice `json:"notice"`
}

type LarkDocRequest struct {
	Source       LarkDocSource  `json:"source"`
	Action       string         `json:"action"`
	Comment      string         `json:"comment,omitempty"`
	Notice       string         `json:"notice,omitempty"`
	Notices      []string       `json:"notices,omitempty"`
	Cursor       string         `json:"cursor,omitempty"`
	Text         string         `json:"text,omitempty"`
	DraftContext string         `json:"draft_context,omitempty"`
	Target       *LarkDocTarget `json:"target,omitempty"`
	Ref          string         `json:"ref,omitempty"`
}

// LarkDocTarget identifies the web comment object after resolving its link.
type LarkDocTarget struct {
	Type  int    `json:"type"`
	Token string `json:"token"`
	Kind  string `json:"kind"`
}

type LarkDocReplyPart struct {
	Text    string `json:"text"`
	URL     string `json:"url,omitempty"`
	Mention string `json:"mention,omitempty"`
	Literal bool   `json:"literal,omitempty"`
}

type LarkDocReply struct {
	ID       string             `json:"id"`
	AuthorID string             `json:"author_id,omitempty"`
	Author   string             `json:"author,omitempty"`
	Avatar   string             `json:"avatar,omitempty"`
	Text     string             `json:"text"`
	Parts    []LarkDocReplyPart `json:"parts,omitempty"`
	At       int64              `json:"at,omitempty"`
	AtMe     bool               `json:"at_me,omitempty"`
	Mine     bool               `json:"mine,omitempty"`
}

type LarkDocComment struct {
	ID      string         `json:"id"`
	Title   string         `json:"title,omitempty"`
	Quote   string         `json:"quote,omitempty"`
	Block   string         `json:"block,omitempty"`
	Whole   bool           `json:"whole,omitempty"`
	Solved  bool           `json:"solved"`
	Replies []LarkDocReply `json:"replies"`
	Next    string         `json:"next,omitempty"`
}

type LarkDocResult struct {
	Lark          *LarkInbox       `json:"lark,omitempty"`
	Target        *LarkDocTarget   `json:"target,omitempty"`
	TargetType    string           `json:"target_type,omitempty"`
	Comments      []LarkDocComment `json:"comments,omitempty"`
	Replies       []LarkDocReply   `json:"replies,omitempty"`
	Next          string           `json:"next,omitempty"`
	Status        string           `json:"status,omitempty"`
	Account       string           `json:"account,omitempty"`
	CanReplyWhole bool             `json:"can_reply_whole,omitempty"`
	CanReply      bool             `json:"can_reply,omitempty"`
	CanResolve    bool             `json:"can_resolve,omitempty"`
	Draft         string           `json:"draft,omitempty"`
	CanDraft      bool             `json:"can_draft,omitempty"`
	Reply         *LarkDocReply    `json:"reply,omitempty"`
	Solved        *bool            `json:"solved,omitempty"`
}
