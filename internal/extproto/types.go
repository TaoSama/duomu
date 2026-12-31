package extproto

import "encoding/json"

// Error codes. Extensions may add their own for their methods.
const (
	ErrNotInitialized    = "not_initialized"
	ErrUnknownMethod     = "unknown_method"
	ErrWrongProtocol     = "wrong_protocol"
	ErrNoContribution    = "no_contribution"
	ErrInvalidParams     = "invalid_params"
	ErrTimeout           = "timeout"
	ErrClosed            = "closed"
	ErrInternal          = "internal"
	ErrNotReady          = "not_ready" // channel.send: the connector is starting
	ErrNotSignedIn       = "not_signed_in"
	ErrCannotSend        = "cannot_send"
	ErrHubUnavailable    = "hub_unavailable"
	ErrNotRunning        = "not_running"        // the extension's program isn't up (the process side answers)
	ErrUncertain         = "uncertain"          // channel.send: it may have gone out; never sent again
	ErrMessageRecalled   = "message_recalled"   // authoritative: message was recalled or removed on source platform
	ErrMessageNotFound   = "message_not_found"  // authoritative: message does not exist or was no-trace removed
	ErrMessageUnreadable = "message_unreadable" // authoritative: message cannot be read or is outside this chat
)

// Methods the host calls.
const (
	MInitialize        = "initialize"
	MPing              = "ping"
	MStatus            = "connector.status"
	MLoginStep         = "connector.login.step"
	MLogout            = "connector.logout"
	MArchiveChanges    = "connector.archive.changes"
	MActionsDo         = "connector.actions.do"
	MHeaderStatus      = "connector.header_status"
	MChannelSend       = "channel.send"
	MChannelSendStatus = "channel.send_status"
	MInboxRecent       = "connector.inbox.recent"
	MInboxMedia        = "connector.inbox.media"
	MInboxAction       = "connector.inbox.action"
)

// Methods and events the extension sends.
const (
	MSecretsLoad     = "connector.secrets.load"
	MSecretsSave     = "connector.secrets.save"
	MSecretsDelete   = "connector.secrets.delete"
	MChannelReceive  = "channel.receive"
	MChannelReaction = "channel.reaction"
	MChannelSending  = "channel.sending"
	MDecisionRespond = "channel.decision.respond"
	EChanged         = "connector.changed"
	EDelivery        = "channel.delivery" // legacy notification
	MChannelDelivery = EDelivery
)

// InitializeParams is the first call after the program starts.
type InitializeParams struct {
	Protocol  int            `json:"protocol"`
	Host      HostInfo       `json:"hub"`
	Extension ExtensionInfo  `json:"extension"`
	Config    map[string]any `json:"config"`
}

type HostInfo struct {
	Name         string   `json:"name"`    // "duomu"
	Version      string   `json:"version"` // Duomu's version
	Capabilities []string `json:"capabilities,omitempty"`
}

type ExtensionInfo struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Dir     string `json:"dir"`      // the package directory
	DataDir string `json:"data_dir"` // its own data, kept across upgrades
}

type InitializeResult struct {
	Protocol     int      `json:"protocol"`
	ID           string   `json:"id"`
	Version      string   `json:"version"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// Contribution names the connector a call is about.
type Contribution struct {
	Contribution string `json:"contribution,omitempty"`
}

// Status is connector.status's answer.
type Status struct {
	State   string `json:"state"` // ok | not_signed_in | error
	Error   string `json:"error,omitempty"`
	Account string `json:"account,omitempty"`
	// AccountID: the account's id, when Account is a name for people
	// (shown on hover).
	AccountID string   `json:"account_id,omitempty"`
	Guide     []string `json:"guide,omitempty"`
	LastSync  string   `json:"last_sync,omitempty"`
	SyncState string   `json:"sync_state,omitempty"` // incoming sync readiness, independent of login state
	// Extensions may add their own fields: the host shows Detail as is.
	Detail  map[string]any  `json:"detail,omitempty"`
	Binding *ChannelBinding `json:"binding,omitempty"`
	Bots    []BotStatus     `json:"bots,omitempty"`
}

const (
	SyncPending      = "pending"
	SyncDisconnected = "disconnected"
)

// BotStatus is one application managed by a multi_bot connector.
type BotStatus struct {
	ID          string          `json:"id"`
	State       string          `json:"state"`
	Error       string          `json:"error,omitempty"`
	Account     string          `json:"account,omitempty"`
	AppID       string          `json:"app_id,omitempty"`
	LoginMethod string          `json:"login_method,omitempty"`
	Name        string          `json:"name,omitempty"`
	AvatarURL   string          `json:"avatar_url,omitempty"`
	Detail      map[string]any  `json:"detail,omitempty"`
	Binding     *ChannelBinding `json:"binding,omitempty"`
}

// ChannelBinding identifies one verified application and owner pairing.
type ChannelBinding struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
}

const (
	StateOK          = "ok"
	StateNotSignedIn = "not_signed_in"
	StateError       = "error"
)

// LoginStep is connector.login.step's answer: a QR code to scan (Kind "qr",
// URL the text to encode), or Done.
type LoginStep struct {
	Step     string `json:"step,omitempty"`
	Kind     string `json:"kind,omitempty"`
	URL      string `json:"url,omitempty"`
	Interval int    `json:"interval,omitempty"` // seconds until the next step call
	Hint     string `json:"hint,omitempty"`
	Error    string `json:"error,omitempty"`
	Done     bool   `json:"done,omitempty"`
	Account  any    `json:"account,omitempty"`
	// Kind "secret": ask for a key to paste. Label names it; the next step
	// call carries it as "secret".
	Label string `json:"label,omitempty"`
	// Signup avatar leases can end when the app is created, before binding finishes.
	RegistrationComplete bool `json:"registration_complete,omitempty"`
	RegistrationTTL      int  `json:"registration_ttl,omitempty"`
}

// Secrets is what connector.secrets.load answers and save takes: the
// extension's own opaque blob, base64.
type Secrets struct {
	Contribution string `json:"contribution,omitempty"`
	Data         string `json:"data,omitempty"`
}

// ArchiveChanges is connector.archive.changes's answer.
type ArchiveChanges struct {
	Batches []ArchiveBatch `json:"batches"`
	Next    string         `json:"next"`
	More    bool           `json:"more"`
}

type ArchiveBatch struct {
	Chat     ArchiveChat      `json:"chat"`
	Messages []ArchiveMessage `json:"messages"`
}

type ArchiveChat struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // dm | group | self
	UpdatedAt string `json:"updated_at,omitempty"`
	Muted     *bool  `json:"muted,omitempty"`
}

type ArchiveMessage struct {
	ID         string   `json:"id"`
	SenderID   string   `json:"sender_id"`
	SenderName string   `json:"sender_name"`
	Mine       bool     `json:"mine,omitempty"`
	Type       string   `json:"type"`
	Text       string   `json:"text"`
	At         string   `json:"at"` // RFC 3339
	Media      []string `json:"media,omitempty"`
}

// ActionsDo calls one of the extension's actions; RequestID makes it run once.
type ActionsDo struct {
	Contribution   string         `json:"contribution,omitempty"`
	Name           string         `json:"name"`
	Args           map[string]any `json:"args"`
	Footer         string         `json:"footer,omitempty"`
	FooterPrefix   string         `json:"footer_prefix,omitempty"`
	RecordedFooter string         `json:"recorded_footer,omitempty"`
	RequestID      string         `json:"request_id"`
	BadgeApp       string         `json:"badge_app,omitempty"` // as in Send
}

type ActionResult struct {
	Text  string            `json:"text"`
	Files []ActionFile      `json:"files,omitempty"` // on the computer the extension runs on
	Items []json.RawMessage `json:"items,omitempty"` // structured, passed on as they are
}

type ActionFile struct {
	Path string `json:"path"`
	Mime string `json:"mime,omitempty"`
}

// Login kinds.
const (
	LoginQR     = "qr"
	LoginSecret = "secret"
)

// Blob is a picture or file, base64, or a cached file path on the extension's host.
type Blob struct {
	Name string `json:"name,omitempty"`
	Mime string `json:"mime"`
	Data string `json:"data,omitempty"`
	Path string `json:"path,omitempty"`
	Size int64  `json:"size,omitempty"`
}

// MediaRef points to an inbound attachment that the hub can fetch on demand
// through connector.inbox.media instead of inlining base64 in channel.receive.
type MediaRef struct {
	ChatID    string `json:"chat_id,omitempty"`
	MessageID string `json:"message_id"`
	Kind      string `json:"kind"` // "image" | "file"
	Key       string `json:"key"`
	Name      string `json:"name,omitempty"`
}

// MessageMention locates a structured @-mention in Message.Text. Start and End
// are Unicode code-point offsets, with End exclusive. Target is self, other or
// all relative to the signed-in account; display names are not identities.
type MessageMention struct {
	Target string `json:"target"`
	Start  int    `json:"start"`
	End    int    `json:"end"`
}

// Message is what channel.receive hands to the host.
type Message struct {
	ID         string `json:"id"` // the chat app's id: delivered again, it is taken once
	Text       string `json:"text"`
	ChatID     string `json:"chat_id,omitempty"`
	Chat       string `json:"chat,omitempty"`      // display name
	ChatKind   string `json:"chat_kind,omitempty"` // dm | group | self | doc (a document's comments)
	Sender     string `json:"sender,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	Owner      *bool  `json:"owner,omitempty"`       // sent by the signed-in person
	Muted      *bool  `json:"muted,omitempty"`       // the chat is muted in the chat app (nil: not known)
	Folded     *bool  `json:"folded,omitempty"`      // folded away in the chat app's list (nil: not known)
	TopicGroup *bool  `json:"topic_group,omitempty"` // group chat uses topic/thread mode (nil: not known)
	// ChatTags: what the chat is besides its kind, for the 收件箱 rules
	// (x-hide "tag:<tag>"), e.g. a group a project tool opened for one issue.
	ChatTags []string `json:"chat_tags,omitempty"`
	// ChatLink: a whitelisted project/issue link from the group's description
	// (e.g. a Meego story or issue URL), carried as read-only request material.
	ChatLink string `json:"chat_link,omitempty"`
	// ChatAvatar: the chat's picture, an https address on one of the
	// manifest's permissions.network hosts; Duomu fetches and keeps it.
	ChatAvatar string `json:"chat_avatar,omitempty"`
	// SenderAvatar: the sender's picture, the same kind of address, in a
	// recent window (inbox.recent).
	SenderAvatar string `json:"sender_avatar,omitempty"`
	// AtMe: someone else @-mentioned the signed-in person, or everyone.
	AtMe bool `json:"at_me,omitempty"`
	// Mention: the signed-in person @-mentioned themselves (the @ already
	// taken out of Text): a request like the trigger word.
	// Addressed is a structured mention of the receiving bot, removed from Text.
	Addressed bool `json:"addressed,omitempty"`
	// OtherMention is nil when the adapter could not classify the mentions.
	OtherMention *bool `json:"other_mention,omitempty"`
	// HumanSender is nil when the adapter could not verify the sender type.
	HumanSender *bool `json:"human_sender,omitempty"`
	// NotPerson: Feishu says the sender is no person, or hides who it is. It
	// stands also when HumanSender, which can come from a cache, says otherwise.
	NotPerson bool `json:"not_person,omitempty"`
	Mention   bool `json:"mention,omitempty"`
	// Mentions preserves structured mention positions for directed requests.
	Mentions           []MessageMention `json:"mentions,omitempty"`
	At                 string           `json:"at,omitempty"`
	Quote              string           `json:"quote,omitempty"`
	Forward            string           `json:"forward,omitempty"`
	Thread             string           `json:"thread,omitempty"`
	Context            []ContextMessage `json:"context,omitempty"`
	ContextHasMore     bool             `json:"context_has_more,omitempty"`
	ContextUnavailable bool             `json:"context_unavailable,omitempty"`
	Images             []Blob           `json:"images,omitempty"`
	Files              []Blob           `json:"files,omitempty"`
	MediaRefs          []MediaRef       `json:"media_refs,omitempty"`
	Unsupported        []string         `json:"unsupported,omitempty"`
	Preview            string           `json:"preview,omitempty"`
	View               *MessageView     `json:"view,omitempty"`
	Updated            bool             `json:"updated,omitempty"` // in-place update of an existing message (e.g. card state changed)

	// PreviewFallback is the cold link summary that Preview can replace in the inbox list.
	PreviewFallback string `json:"preview_fallback,omitempty"`
	LarkMessage
	Doc *LarkDocEvent `json:"doc,omitempty"`
}

// MessageView carries readable content independently of the text used for requests.
type MessageView struct {
	Kind     string        `json:"kind"`
	Title    string        `json:"title,omitempty"`
	Subtitle string        `json:"subtitle,omitempty"`
	Tone     string        `json:"tone,omitempty"`
	URL      string        `json:"url,omitempty"`
	Start    string        `json:"start,omitempty"`
	End      string        `json:"end,omitempty"`
	AllDay   bool          `json:"all_day,omitempty"`
	Conflict bool          `json:"conflict,omitempty"` // calendar: overlaps another busy event
	Status   string        `json:"status,omitempty"`   // calendar: needs_action | accept | decline | tentative | cancelled | removed
	Action   string        `json:"action,omitempty"`   // calendar: interactive action id, signed by hub into Sig
	Sig      string        `json:"sig,omitempty"`      // hub HMAC signature authorizing POST /api/inbox/action
	Nodes    []MessageNode `json:"nodes,omitempty"`
	Forward  *LarkForward  `json:"forward,omitempty"`
	// Original: a recalled message's content as the extension kept it
	// locally before the recall. It only rides on history responses; the hub
	// stores the recalled placeholder without it.
	Original *MessageView `json:"original,omitempty"`
}

type MessageNode struct {
	Kind          string          `json:"kind"`
	Text          string          `json:"text,omitempty"`
	Tone          string          `json:"tone,omitempty"`
	URL           string          `json:"url,omitempty"`
	Key           string          `json:"key,omitempty"` // source-specific attachment key, converted to a hub URL
	Action        string          `json:"action,omitempty"`
	Sig           string          `json:"sig,omitempty"`
	Value         string          `json:"value,omitempty"`
	Placeholder   string          `json:"placeholder,omitempty"`
	Name          string          `json:"name,omitempty"`
	Meta          string          `json:"meta,omitempty"`
	UpdatedAt     string          `json:"updated_at,omitempty"`
	Disabled      bool            `json:"disabled,omitempty"`
	Background    string          `json:"background,omitempty"`
	Border        string          `json:"border,omitempty"`
	Layout        string          `json:"layout,omitempty"`
	Weight        int             `json:"weight,omitempty"`
	Expanded      bool            `json:"expanded,omitempty"`
	ExpandedTitle string          `json:"expanded_title,omitempty"`
	ConfirmTitle  string          `json:"confirm_title,omitempty"`
	ConfirmText   string          `json:"confirm_text,omitempty"`
	Options       []MessageOption `json:"options,omitempty"`
	Children      []MessageNode   `json:"children,omitempty"`
}

type MessageOption struct {
	Text     string `json:"text"`
	Value    string `json:"value,omitempty"`
	URL      string `json:"url,omitempty"`
	Action   string `json:"action,omitempty"`
	Sig      string `json:"sig,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// InboxRecentKnown identifies one locally saved message whose sender display
// identity the Hub could not fully save. The extension answers with the same
// id and sender plus non-empty sender_name/sender_avatar; it must not return
// history bodies or messages the Hub did not know.
type InboxRecentKnown struct {
	ID     string `json:"id"`
	Sender string `json:"sender,omitempty"` // the source open id already saved locally
}

// InboxRecentChat carries optional session-level profile metadata learned from
// the chat app (the real group name and picture).
type InboxRecentChat struct {
	Name   string `json:"name,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

type InboxRecentRequest struct {
	ChatID string `json:"chat_id"`
	Before string `json:"before,omitempty"` // opaque cursor from history.next
	Lang   string `json:"lang,omitempty"`   // requested display language, zh or en
	// Prefetch asks for a chat nobody has opened: the extension must not write
	// what it read to its computer. A chat that is not handled is only asked for
	// where the running program offers it.
	Prefetch bool `json:"prefetch,omitempty"`
	// Known lists saved messages missing a name or avatar. Newer extensions
	// fill their identities without reading group history; older extensions
	// ignore the field.
	Known []InboxRecentKnown `json:"known,omitempty"`
}

type InboxHistory struct {
	PeerReads      map[string]*bool          `json:"peer_reads,omitempty"`  // native direct-chat receipts, nil when unknown
	GroupReads     map[string]*LarkGroupRead `json:"group_reads,omitempty"` // native group-chat receipts, nil when unknown
	Next           string                    `json:"next,omitempty"`
	Read           *InboxReadBoundary        `json:"read,omitempty"`
	PreviewPending bool                      `json:"preview_pending,omitempty"`
}

// InboxReadBoundary is the source read watermark and badge counters in one chat stream.
type InboxReadBoundary struct {
	Stream       string `json:"stream"` // m: ordinary messages, t: topic roots
	Account      string `json:"account,omitempty"`
	Position     int64  `json:"position"`
	LastPosition *int64 `json:"last_position,omitempty"`
	Badge        int64  `json:"badge"`
	LastBadge    int64  `json:"last_badge"`
	SampleSource string `json:"sample_source,omitempty"` // connector process that fetched the snapshot
	SampledMS    int64  `json:"sampled_ms,omitempty"`    // monotonic milliseconds within the process
}

type InboxRecentResult struct {
	Messages     []Message        `json:"messages"`
	Chat         *InboxRecentChat `json:"chat,omitempty"`
	History      *InboxHistory    `json:"history,omitempty"`
	Lark         *LarkInbox       `json:"lark,omitempty"`
	ProcessingMS float64          `json:"processing_ms,omitempty"`
	RateLimited  bool             `json:"rate_limited,omitempty"` // part of this read was limited; its messages stand
}

type InboxMediaRequest struct {
	ChatID     string `json:"chat_id"`
	MessageID  string `json:"message_id"`
	Key        string `json:"key"`
	PreferPath bool   `json:"prefer_path,omitempty"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}

type InboxActionRequest struct {
	ChatID    string            `json:"chat_id"`
	MessageID string            `json:"message_id"`
	ActionID  string            `json:"action_id"`
	Kind      string            `json:"kind,omitempty"`
	Value     string            `json:"value,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
}

type InboxActionResult struct {
	Toast   string   `json:"toast,omitempty"`
	Message *Message `json:"message,omitempty"`
}

type Receive struct {
	Contribution string  `json:"contribution,omitempty"`
	Message      Message `json:"message"`
}

// Send kinds.
const (
	KindAnswer   = "answer"   // the answer to a message
	KindProgress = "progress" // a note while still working
	KindResult   = "result"   // a timer's or task's result
	KindPush     = "push"     // sent on the human's explicit ask
)

// Send is channel.send's params. Ref is the host's key for this send: the
// same Ref is sent at most once.
type Send struct {
	Contribution string `json:"contribution,omitempty"`
	Ref          string `json:"ref"`
	Chat         string `json:"chat,omitempty"`
	Text         string `json:"text"`
	// Footer is the footer Text ends with, for a channel that sets it apart
	// (larkx shows it as a quote); a plain channel just sends Text.
	Footer    string `json:"footer,omitempty"`
	Kind      string `json:"kind"`
	ReplyTo   string `json:"reply_to,omitempty"`
	ReplyMode string `json:"reply_mode,omitempty"`
	// ExpectedAccount selects text-only delivery from the verified larkx account.
	ExpectedAccount string `json:"expected_account,omitempty"`
	Images          []Blob `json:"images,omitempty"`
	Files           []Blob `json:"files,omitempty"`
	// Link is a download address for a file too big to send (result kind).
	Link     string        `json:"link,omitempty"`
	Decision *DecisionCard `json:"decision,omitempty"`
	// BadgeApp is the Feishu app to send it through, which Feishu then names
	// under it. A message it cannot carry goes out as usual.
	BadgeApp string `json:"badge_app,omitempty"`
}

// SendResult is channel.send's answer. A send that has to wait (WeChat's
// reply window) answers Deferred and reports later with a delivery event.
type SendResult struct {
	MessageID string `json:"message_id,omitempty"`
	Deferred  bool   `json:"deferred,omitempty"`
	Reason    string `json:"reason,omitempty"`
	NoBadge   string `json:"no_badge,omitempty"` // why it went out without BadgeApp
}

// MBadgeStatus asks which apps of its computer the extension can send through.
const MBadgeStatus = "connector.badge.status"

type BadgeStatusRequest struct {
	Contribution string `json:"contribution,omitempty"`
}

// BadgeStatus is its answer. Code says what keeps every app from working.
type BadgeStatus struct {
	Code    string     `json:"code,omitempty"` // unsupported | no_cli | old_cli | unreachable
	Error   string     `json:"error,omitempty"`
	Version string     `json:"version,omitempty"`
	Oldest  string     `json:"oldest,omitempty"`
	Program string     `json:"program,omitempty"` // where the lark-cli that sends belongs
	Setup   string     `json:"setup,omitempty"`   // the command that adds an app to it
	Bots    []BadgeBot `json:"bots"`
	// Reading is what the computer's own lark-cli lacks to tell who you are and which
	// chat is which. Every message goes out without the badge until then.
	Reading *BadgeReading `json:"reading,omitempty"`
}

type BadgeReading struct {
	Code    string   `json:"code"` // no_cli | no_bot | not_authorized | expired | scope | unreachable
	Profile string   `json:"profile,omitempty"`
	Login   string   `json:"login,omitempty"`
	Missing []string `json:"missing,omitempty"`
	Error   string   `json:"error,omitempty"`
}

type BadgeBot struct {
	App     string   `json:"app"`
	Name    string   `json:"name"`
	Login   string   `json:"login,omitempty"` // the command that signs you in to it
	Code    string   `json:"code,omitempty"`  // "" works | not_authorized | expired | scope | other_account | unreachable
	Missing []string `json:"missing,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// SendStatusRequest queries an extension's persisted receipt for Ref without
// claiming the ref or performing any outbound send.
type SendStatusRequest struct {
	Contribution string `json:"contribution,omitempty"`
	Ref          string `json:"ref"`
}

// SendStatusResult is channel.send_status's strictly read-only answer.
type SendStatusResult struct {
	State     string `json:"state"` // sent | pending | uncertain | not_found
	MessageID string `json:"message_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

const SendStatusNotFound = "not_found"

// Delivery is the channel.delivery receipt: what became of a send.
type Delivery struct {
	Contribution string `json:"contribution,omitempty"`
	Ref          string `json:"ref"`
	State        string `json:"state"` // sent | deferred | uncertain | failed | expired
	MessageID    string `json:"message_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

const (
	DeliverySent      = "sent"
	DeliveryDeferred  = "deferred"
	DeliveryUncertain = "uncertain"
	DeliveryFailed    = "failed"
	DeliveryExpired   = "expired"
)

// ChannelSending carries the connector's actual rendered visible text for an
// in-flight send BEFORE the message is submitted to the remote platform, so
// the host can hold an early live echo and reconcile it by receipt message_id.
type ChannelSending struct {
	Contribution string `json:"contribution,omitempty"`
	Ref          string `json:"ref"`
	ChatID       string `json:"chat_id"`
	Text         string `json:"text"`
}

// Changed is the connector.changed event.
type Changed struct {
	Contribution string `json:"contribution,omitempty"`
	Scope        string `json:"scope"` // inbox | chats | status | outbox | header_status
}

// HeaderStatusParams asks a header_status-capable extension for its current
// session-header summary. Model is the active session's model id when known;
// Fresh asks the extension to bypass any short-lived cache.
type HeaderStatusParams struct {
	Contribution string `json:"contribution,omitempty"`
	Model        string `json:"model,omitempty"`
	Fresh        bool   `json:"fresh,omitempty"`
}

// HeaderStatus is connector.header_status's answer: compact items for the
// session header bar and optional structured sections for its detail popover.
type HeaderStatus struct {
	Title     string                `json:"title,omitempty"`
	Compact   string                `json:"compact,omitempty"`
	Subline   string                `json:"subline,omitempty"`
	Tone      string                `json:"tone,omitempty"` // "" | ok | warn | danger | muted
	UpdatedAt string                `json:"updated_at,omitempty"`
	Error     string                `json:"error,omitempty"`
	Items     []HeaderStatusItem    `json:"items,omitempty"`
	Sections  []HeaderStatusSection `json:"sections,omitempty"`
}

// HeaderStatusItem is one compact metric shown in the header bar or a detail row.
type HeaderStatusItem struct {
	Label   string   `json:"label,omitempty"`
	Value   string   `json:"value,omitempty"`
	Sub     string   `json:"sub,omitempty"`
	Icon    string   `json:"icon,omitempty"`     // optional built-in icon key (claude, codex, agy, gemini, provider)
	IconURL string   `json:"icon_url,omitempty"` // optional extension icon URL (/api/ext/<id>/icon?v=...)
	Accent  string   `json:"accent,omitempty"`   // optional brand accent (claude, codex, agy, gemini)
	Percent *float64 `json:"percent,omitempty"`  // 0..100 when a mini bar should be drawn
	Tone    string   `json:"tone,omitempty"`     // "" | ok | info | warn | hot | danger | muted
	Tooltip string   `json:"tooltip,omitempty"`
}

// HeaderStatusBadge is a compact semantic tag attached to a detail row.
type HeaderStatusBadge struct {
	Text string `json:"text"`
	Tone string `json:"tone,omitempty"` // "" | ok | info | warn | hot | danger | muted
}

// HeaderStatusAction describes an extension action triggered by clicking a
// selectable row or section chip inside the header status panel.
type HeaderStatusAction struct {
	Name  string         `json:"name"`
	Args  map[string]any `json:"args,omitempty"`
	Label string         `json:"label,omitempty"`
}

// HeaderStatusChip is a compact interactive toggle pill in a section header.
type HeaderStatusChip struct {
	Label    string              `json:"label"`
	Selected bool                `json:"selected,omitempty"`
	Tone     string              `json:"tone,omitempty"`
	Action   *HeaderStatusAction `json:"action,omitempty"`
}

// HeaderStatusSection is one group of detail rows inside the header status popover.
// HeaderStatusLink is an optional navigation link shown in a section header.
type HeaderStatusLink struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type HeaderStatusSection struct {
	Title       string             `json:"title,omitempty"`
	Meta        string             `json:"meta,omitempty"`
	Link        *HeaderStatusLink  `json:"link,omitempty"`        // optional right-aligned navigation link (e.g. 查看明细)
	Icon        string             `json:"icon,omitempty"`        // optional built-in icon key (e.g. claude, codex, agy, gemini)
	Accent      string             `json:"accent,omitempty"`      // optional brand accent
	Collapsible bool               `json:"collapsible,omitempty"` // allow collapsing/expanding this group
	Collapsed   bool               `json:"collapsed,omitempty"`   // initial collapsed state when Collapsible is true
	Chips       []HeaderStatusChip `json:"chips,omitempty"`       // optional quick toggle pills in the header
	Rows        []HeaderStatusRow  `json:"rows,omitempty"`
}

// HeaderStatusRow is one row inside a HeaderStatusSection.
type HeaderStatusRow struct {
	Label      string              `json:"label"`
	Sublabel   string              `json:"sublabel,omitempty"`
	Icon       string              `json:"icon,omitempty"`
	IconURL    string              `json:"icon_url,omitempty"`
	Accent     string              `json:"accent,omitempty"`
	Badge      string              `json:"badge,omitempty"`
	Badges     []HeaderStatusBadge `json:"badges,omitempty"`
	Value      string              `json:"value,omitempty"`
	Metric     *HeaderStatusItem   `json:"metric,omitempty"`
	Detail     string              `json:"detail,omitempty"`
	Tone       string              `json:"tone,omitempty"`
	Current    bool                `json:"current,omitempty"`
	Selected   bool                `json:"selected,omitempty"`
	Action     *HeaderStatusAction `json:"action,omitempty"`
	Meters     []HeaderStatusItem  `json:"meters,omitempty"`
	Key        string              `json:"key,omitempty"`      // stable fold identity within a section
	Expanded   bool                `json:"expanded,omitempty"` // default for a folded row
	FoldedRows []HeaderStatusRow   `json:"folded_rows,omitempty"`
	Fold       *HeaderStatusRow    `json:"fold,omitempty"` // optional collapsible sub-group rendered inside this card
}

// MChannelWorking marks a message Duomu took as a request: the chat app
// shows it is being worked on (larkx: a reaction).
const MChannelWorking = "channel.working"

// Working is channel.working's params.
type Working struct {
	Contribution string `json:"contribution,omitempty"`
	Chat         string `json:"chat"`
	MessageID    string `json:"message_id"`
}

// MChannelSettings tells a working-capable extension the trigger word, so
// it can mark your own request at once, before Duomu's answer to it.
const MChannelSettings = "channel.settings"

// ChannelSettings is channel.settings's params.
type ChannelSettings struct {
	DeferGroup   bool   `json:"defer_group,omitempty"`
	Contribution string `json:"contribution,omitempty"`
	Trigger      string `json:"trigger"`
	// OtherTriggerEnabled also suppresses the local working marker when the
	// owner addresses another person immediately after the main trigger.
	OtherTriggerEnabled bool   `json:"other_trigger_enabled,omitempty"`
	OtherTrigger        string `json:"other_trigger,omitempty"`
	// WorkingReaction is the reaction key to add when work starts.
	WorkingReaction string `json:"working_reaction,omitempty"`
	// Ignored: 来源策略 ignores this extension's requests, so none is taken
	// and none may be marked as being worked on.
	Ignored bool `json:"ignored,omitempty"`
	// WatchReactions lists emoji keys watched by active reaction-count rules
	// and the minimum count required to forward an event to the hub. Empty or
	// omitted disables reaction event forwarding.
	WatchReactions map[string]int `json:"watch_reactions,omitempty"`
	// WatchReactionScope is a conservative chat-scope union of active
	// reaction-count rules so the extension can skip detail pulls for
	// chats that no rule could possibly match.
	WatchReactionScope *ReactionWatchScope `json:"watch_reaction_scope,omitempty"`
}

// ReactionWatchScope summarizes which chats active reaction-count rules care about.
type ReactionWatchScope struct {
	DM                 bool     `json:"dm,omitempty"`
	AllGroups          bool     `json:"all_groups,omitempty"`
	Chats              []string `json:"chats,omitempty"`
	IncludeMuted       bool     `json:"include_muted,omitempty"`
	IncludeFolded      bool     `json:"include_folded,omitempty"`
	IncludeTopicGroups bool     `json:"include_topic_groups,omitempty"`
}

// ReactionActor identifies one person who added a reaction.
type ReactionActor struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// ReactionEvent is one message's reaction snapshot pushed by an extension.
type ReactionEvent struct {
	ChatID       string          `json:"chat_id"`
	Chat         string          `json:"chat,omitempty"`
	ChatKind     string          `json:"chat_kind,omitempty"`
	Muted        *bool           `json:"muted,omitempty"`
	Folded       *bool           `json:"folded,omitempty"`
	TopicGroup   *bool           `json:"topic_group,omitempty"`
	ChatTags     []string        `json:"chat_tags,omitempty"`
	MessageID    string          `json:"message_id"`
	Thread       string          `json:"thread,omitempty"`
	RootID       string          `json:"root_id,omitempty"`
	Sender       string          `json:"sender,omitempty"`
	SenderName   string          `json:"sender_name,omitempty"`
	MessageOwner bool            `json:"message_owner,omitempty"`
	Preview      string          `json:"preview,omitempty"`
	MessageAt    string          `json:"message_at,omitempty"`
	At           string          `json:"at,omitempty"`
	Key          string          `json:"key"`
	Count        int             `json:"count"`
	Mine         bool            `json:"mine,omitempty"`
	ActorID      string          `json:"actor_id,omitempty"`
	Reactors     []ReactionActor `json:"reactors,omitempty"`
}

// ChannelReaction is channel.reaction's params.
type ChannelReaction struct {
	Contribution string        `json:"contribution"`
	Event        ReactionEvent `json:"event"`
}

// MChannelInterest tells the extension which chats wait for results.
const MChannelInterest = "channel.interest"

// Interest is channel.interest's params.
type Interest struct {
	Contribution string   `json:"contribution,omitempty"`
	Chats        []string `json:"chats"`
}

// MReadState asks a read-capable extension how many messages each chat has
// unread in the chat app itself.
const MReadState = "connector.read.state"

// MReadMark marks chats read in the chat app.
const MReadMark = "connector.read.mark"

// ReadTarget pins connector.read.mark for one chat to the source boundary
// known when the user acted, so messages arriving afterward are not marked read.
type ReadTarget struct {
	Account  string `json:"account,omitempty"`
	Position *int64 `json:"position,omitempty"`
	MaxBadge *int64 `json:"max_badge,omitempty"`
}

// ReadChats is the params of connector.read.state and connector.read.mark.
type ReadChats struct {
	Contribution string                `json:"contribution,omitempty"`
	Chats        []string              `json:"chats"`
	MaxUnread    map[string]int        `json:"max_unread,omitempty"` // mark only: skip chats with more unread messages
	Targets      map[string]ReadTarget `json:"targets,omitempty"`    // mark only: cap write-back to click-time position
}

// MReadThrough marks only the messages up to a verified position in a chat.
const MReadThrough = "connector.read.through"

// MReadSeen reports explicitly viewed peer message IDs without advancing maxPosition.
const MReadSeen = "connector.read.seen"

type ReadThrough struct {
	Contribution string   `json:"contribution,omitempty"`
	Chat         string   `json:"chat"`
	Account      string   `json:"account"`
	Position     int64    `json:"position"`
	MessageIDs   []string `json:"message_ids,omitempty"`
}

type ReadSeen struct {
	Contribution string   `json:"contribution,omitempty"`
	Chat         string   `json:"chat"`
	Account      string   `json:"account"`
	MessageIDs   []string `json:"message_ids,omitempty"`
}

// ReadStates is connector.read.state's result: the chats it could read,
// the rest left as they are.
type ReadStates struct {
	Chats map[string]ChatRead `json:"chats"`
}

type ChatRead struct {
	Unread   int                `json:"unread"`
	Boundary *InboxReadBoundary `json:"boundary,omitempty"`
	// AtMe: an unread message there @-mentions the signed-in person or
	// everyone, as the app keeps it (nil: not known).
	AtMe *bool `json:"at_me,omitempty"`
	// Avatar: the chat's picture, as chat_avatar ("" not known).
	Avatar string `json:"avatar,omitempty"`
	// Name: the chat's name as the app shows it now ("" not known), so a
	// name given before (or by an older extension) is put right.
	Name string `json:"name,omitempty"`
	// Tags: as chat_tags, so a chat that has been there all along gets them (nil: not known).
	Tags []string `json:"tags,omitempty"`
	// Muted: the chat is muted in the chat app (nil: not known).
	Muted *bool `json:"muted,omitempty"`
	// Folded: folded away in the chat app's list (nil: not known).
	Folded *bool `json:"folded,omitempty"`
	// TopicGroup: group chat uses topic/thread mode (nil: not known).
	TopicGroup *bool `json:"topic_group,omitempty"`
}

// ReadMarked is connector.read.mark's result: the chats marked, any chats
// intentionally skipped as local-only (e.g. topic groups), why the rest
// failed, and the source boundaries sampled during the call.
type ReadMarked struct {
	Marked     []string                      `json:"marked"`
	Skipped    map[string]string             `json:"skipped,omitempty"`
	Failed     map[string]string             `json:"failed,omitempty"`
	Boundaries map[string]*InboxReadBoundary `json:"boundaries,omitempty"`
}
