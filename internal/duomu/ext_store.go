package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What the hub keeps of extension conversations (extensions/README.md §4,
// §7): every conversation's name and one line of preview; the recent
// messages only of conversations you opened; and every send (the outbox).

const (
	inboxKeepMsgs    = 50
	inboxPreviewMost = 80
	outboxKeep       = 7 * 24 * time.Hour
)

// InboxConv is one chat of an extension.
type InboxConv struct {
	ID          string                  `json:"id"` // <ext>:<chat>
	Ext         string                  `json:"ext"`
	Chat        string                  `json:"chat"`
	Name        string                  `json:"name"`
	Kind        string                  `json:"kind"` // dm | group | self
	LastAt      time.Time               `json:"last_at"`
	Preview     string                  `json:"preview,omitempty"`
	Unread      int                     `json:"unread,omitempty"`
	Doc         *extproto.LarkDocSource `json:"doc_source,omitempty"`
	DocReadAt   time.Time               `json:"doc_read_at,omitzero"`
	DocAIEpoch  uint64                  `json:"doc_ai_epoch,omitempty"`
	DocAIAll    bool                    `json:"doc_ai_all,omitempty"`
	DocAI       *larkDocWatch           `json:"doc_ai,omitempty"`
	DocAlias    string                  `json:"doc_alias,omitempty"`
	Pinned      bool                    `json:"pinned,omitempty"`
	LatestTopic *inboxTopicTarget       `json:"latest_topic,omitempty"`
	// AtMe: an unread message @-mentions you, or everyone.
	AtMe bool `json:"at_me,omitempty"`
	// AppUnread: the chat app's own unread count (capability read), counted
	// up between its reports; ReadBase: how much of it you read in Duomu
	// without the app knowing. Unread is AppUnread - ReadBase.
	AppUnread   int                               `json:"app_unread,omitempty"`
	ReadBase    int                               `json:"read_base,omitempty"`
	ReadSource  *extproto.InboxReadBoundary       `json:"read_source,omitempty"`
	ReadThrough *extproto.InboxPosition           `json:"read_through,omitempty"`
	ReadTopics  map[string]extproto.InboxPosition `json:"read_topics,omitempty"`
	// Muted in the chat app: never an alert in Duomu, its unread count grey.
	Muted bool `json:"muted,omitempty"`
	// Folded away in the chat app's list: left out of the inbox list.
	Folded bool `json:"folded,omitempty"`
	// TopicGroup: group chat uses topic/thread mode in the chat app.
	TopicGroup bool `json:"topic_group,omitempty"`
	// Avatar: the chat's picture, an address the hub fetches (inbox_avatar.go).
	Avatar string `json:"avatar,omitempty"`
	// Tags: what the chat is besides its kind, as the extension tells it.
	Tags []string `json:"tags,omitempty"`
	// Owner: the signed-in person's own chat with the bot (WeChat).
	Owner bool `json:"owner,omitempty"`
	// What you set: handled at all, by anyone in it or only you, by whom.
	On              bool      `json:"on"`
	Anyone          bool      `json:"anyone,omitempty"`
	AllowDangerous  bool      `json:"allow_dangerous,omitempty"`
	LarkGrant       uint64    `json:"lark_grant,omitempty"`
	LarkPublicEpoch uint64    `json:"lark_public_epoch,omitempty"`
	BotOpenedAt     time.Time `json:"bot_opened_at,omitzero"`
	Handler         string    `json:"handler"` // collie | agent
	Worker          string    `json:"worker,omitempty"`
	// The request being answered: its message and when it came.
	AskMsg string    `json:"ask_msg,omitempty"`
	AskAt  time.Time `json:"ask_at,omitempty"`
	AskBy  string    `json:"ask_by,omitempty"`
	// Topics: a group's topics that are conversations of their own (the
	// Feishu switch 群话题各开对话), each with its request and agent.
	Topics map[string]*ConvAsk `json:"topics,omitempty"`
	// The messages handed over so far (the next request carries what came after).
	Handed time.Time `json:"handed,omitempty"`
	// LastSelfReplyAt records the human's latest manual reply in this
	// conversation (excluding Duomu's own echo), persisted even when On=false.
	LastSelfReplyAt  time.Time            `json:"last_self_reply_at,omitzero"`
	TopicSelfReplyAt map[string]time.Time `json:"topic_self_reply_at,omitempty"`

	lastLarkMessageID string // identifies the latest pushed message within its source timestamp
}

// inboxTopicTarget identifies the comment shown in the conversation's latest preview.
type inboxTopicTarget struct {
	ThreadID  string `json:"thread_id"`
	RootID    string `json:"root_id"`
	MessageID string `json:"message_id"`
}

func latestTopicTarget(id string, message extproto.LarkMessage) *inboxTopicTarget {
	if id == "" || message.ThreadID == "" || message.RootID == "" || message.RootID == id {
		return nil
	}
	return &inboxTopicTarget{ThreadID: message.ThreadID, RootID: message.RootID, MessageID: id}
}

func (c *InboxConv) thread() string { return extThreadPrefix + c.ID }

// markRead: you have read it in Duomu. The app's count stays where it is
// until the app is told or you read it there.
func (c *InboxConv) markRead() {
	if source := c.ReadSource; source != nil {
		// Push counts may include replies or duplicate badge events. Only the
		// source's confirmed badge tail can become a durable absolute position.
		pos := int64(-1)
		if source.LastPosition != nil {
			pos = *source.LastPosition
		}
		c.advanceInboxRead(extproto.InboxPosition{Stream: source.Stream, Position: pos, Badge: source.LastBadge})
	}
	c.Unread, c.AtMe, c.ReadBase = 0, false, c.AppUnread
}

// appRead takes the chat app's unread count and, when it knows, whether an
// unread message @-mentions you; false when nothing changed.
// A count under what you read in Duomu means you read on there: the base
// follows it down.
func (c *InboxConv) appRead(n int, atMe *bool) bool {
	was := *c
	n = max(n, 0)
	c.AppUnread, c.ReadBase = n, min(c.ReadBase, n)
	c.Unread = n - c.ReadBase
	if atMe != nil {
		c.AtMe = *atMe
	}
	if c.Unread == 0 {
		c.AtMe = false
	}
	return c.AppUnread != was.AppUnread || c.ReadBase != was.ReadBase || c.Unread != was.Unread || c.AtMe != was.AtMe
}

// threadOf is a topic's thread ("" the chat's own).
func (c *InboxConv) threadOf(topic string) string {
	if topic == "" {
		return c.thread()
	}
	return c.thread() + extTopicSep + topic
}

// convKey names a conversation with its own agent: the chat, or a topic of it.
func (c *InboxConv) convKey(topic string) string {
	if topic == "" {
		return c.ID
	}
	return c.ID + extTopicSep + topic
}

// ConvAsk is the request being answered in a conversation and its agent.
type ConvAsk struct {
	Worker string    `json:"worker,omitempty"`
	AskMsg string    `json:"ask_msg,omitempty"`
	AskAt  time.Time `json:"ask_at,omitempty"`
	AskBy  string    `json:"ask_by,omitempty"`
}

// topicsMost bounds the group topics a chat remembers, newest kept.
const topicsMost = 50

// askOf: the chat's own request and agent, or a topic's.
func (c *InboxConv) askOf(topic string) ConvAsk {
	if topic == "" {
		return ConvAsk{Worker: c.Worker, AskMsg: c.AskMsg, AskAt: c.AskAt, AskBy: c.AskBy}
	}
	if a := c.Topics[topic]; a != nil {
		return *a
	}
	return ConvAsk{}
}

// setAsk changes the chat's own request and agent, or a topic's.
func (c *InboxConv) setAsk(topic string, change func(*ConvAsk)) {
	a := c.askOf(topic)
	change(&a)
	if topic == "" {
		c.Worker, c.AskMsg, c.AskAt, c.AskBy = a.Worker, a.AskMsg, a.AskAt, a.AskBy
		return
	}
	// Readers keep snapshots of the old map, including during an incoming transaction.
	topics := maps.Clone(c.Topics)
	if topics == nil {
		topics = map[string]*ConvAsk{}
	}
	topics[topic] = &a
	c.Topics = topics
	for len(c.Topics) > topicsMost {
		oldest := ""
		for k, v := range c.Topics {
			if oldest == "" || v.AskAt.Before(c.Topics[oldest].AskAt) {
				oldest = k
			}
		}
		delete(c.Topics, oldest)
	}
}

// recordSelfReply updates the latest manual reply timestamp for the
// conversation or topic without mutating an existing map in place.
func (c *InboxConv) recordSelfReply(topic string, at time.Time) {
	if at.IsZero() {
		return
	}
	if topic == "" {
		if at.After(c.LastSelfReplyAt) {
			c.LastSelfReplyAt = at
		}
		return
	}
	if prev := c.TopicSelfReplyAt[topic]; !at.After(prev) {
		return
	}
	topics := maps.Clone(c.TopicSelfReplyAt)
	if topics == nil {
		topics = map[string]time.Time{}
	}
	topics[topic] = at
	c.TopicSelfReplyAt = topics
	for len(c.TopicSelfReplyAt) > topicsMost {
		oldest := ""
		for k, v := range c.TopicSelfReplyAt {
			if oldest == "" || v.Before(c.TopicSelfReplyAt[oldest]) {
				oldest = k
			}
		}
		delete(c.TopicSelfReplyAt, oldest)
	}
}

func (c *InboxConv) selfReplyAt(topic string) time.Time {
	if c == nil {
		return time.Time{}
	}
	if topic == "" {
		return c.LastSelfReplyAt
	}
	return c.TopicSelfReplyAt[topic]
}

// InboxMsg is one message of an open conversation.
type InboxMsg struct {
	extproto.LarkMessage
	DocNotice  *extproto.LarkDocNotice `json:"doc_notice,omitempty"`
	SourceID   string                  `json:"source_id,omitempty"` // real ID when a recent message matches a local outbox item
	ID         string                  `json:"id"`
	Conv       string                  `json:"conv"`
	At         time.Time               `json:"at"`
	Sender     string                  `json:"sender,omitempty"`
	SenderName string                  `json:"sender_name,omitempty"`
	Avatar     string                  `json:"avatar,omitempty"` // the sender's picture: the source's address, the hub's on the page
	Mine       bool                    `json:"mine,omitempty"`
	AtMe       bool                    `json:"at_me,omitempty"`
	// Human: sent directly by the signed-in human from Duomu's inbox (no AI badge).
	Human bool   `json:"human,omitempty"`
	Text  string `json:"text"`
	Ref   string `json:"ref,omitempty"` // a send of Duomu's: its outbox ref
	// Bot: Duomu's answer, sent from your account (it ends in the footer).
	Bot  bool                  `json:"bot,omitempty"`
	View *extproto.MessageView `json:"view,omitempty"`
}

type pendingMarkRead struct {
	seq             uint64
	at              time.Time
	lastAt          time.Time
	lastMessage     string
	reconciling     bool
	sourceSeq       uint64
	afterSourceAtMe bool
	hasSourceAtMe   bool
	sourceAtMe      bool
	hasMaxBadge     bool
	maxBadge        int64
	account         string
	stream          string
}

type markReadPlan struct {
	conv           InboxConv
	had            bool
	localOnly      bool
	needsReconcile bool
	pending        pendingMarkRead
	hasMaxUnread   bool
	maxUnread      int
	hasTarget      bool
	target         extproto.ReadTarget
}

type extStore struct {
	searchCache inboxSearchCache
	db          *sql.DB
	mu          sync.Mutex
	convs       map[string]*InboxConv
	pushSeq     map[string]uint64
	pendingRead map[string]pendingMarkRead
	botPersonal larkBotPersonalState
	docWake     map[string]docWakeEntry
	onPending   func() // invoked after st.mu unlocks when inbox_pending may have changed
}

func (st *extStore) notifyPending() {
	if st != nil && st.onPending != nil {
		st.onPending()
	}
}

func newExtStore(db *sql.DB) *extStore {
	st := &extStore{
		db: db, convs: map[string]*InboxConv{},
		pushSeq:     map[string]uint64{},
		pendingRead: map[string]pendingMarkRead{},
		searchCache: inboxSearchCache{gate: make(chan struct{}, 1)},
	}
	loadRows(db, `SELECT data FROM ext_convs`, func(c *InboxConv) { st.convs[c.ID] = c })
	// Saved before Duomu's answers moved a chat's last message on: catch up with them.
	for id, c := range st.convs {
		if at, line := latestLine(st.msgs(id, c.LastAt)); at.After(c.LastAt) && line != "" {
			c.LastAt, c.Preview, c.LatestTopic = at, line, nil
			st.putConvLocked(c)
		}
	}
	return st
}

type inboxWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

func putInboxConv(w inboxWriter, c *InboxConv) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = w.Exec(`INSERT INTO ext_convs(id,ext,last_at,data) VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET last_at=excluded.last_at, data=excluded.data`, c.ID, c.Ext, c.LastAt.Unix(), string(b))
	return err
}

func (st *extStore) putConvLocked(c *InboxConv) {
	if err := putInboxConv(st.db, c); err != nil {
		log.Printf("ext: save conversation: %v", err)
	}
}

// conv returns a copy of a conversation.
func (st *extStore) conv(id string) (InboxConv, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	c := st.conversationLocked(id)
	if c == nil {
		return InboxConv{}, false
	}
	return *c, true
}

// ensureConv returns the existing conversation or persists a minimal entry when
// an event (such as a reaction push) arrives before any message was stored.
func (st *extStore) ensureConv(c InboxConv) InboxConv {
	st.mu.Lock()
	defer st.mu.Unlock()
	if existing := st.conversationLocked(c.ID); existing != nil {
		return *existing
	}
	cp := c
	st.convs[cp.ID] = &cp
	st.putConvLocked(&cp)
	return cp
}

func (st *extStore) conversationLocked(id string) *InboxConv {
	c := st.convs[id]
	if c != nil && c.DocAlias != "" {
		return st.convs[c.DocAlias]
	}
	return c
}

// syncConvSelfReplyInMemory merges committed self-reply watermarks into the
// in-memory conversation cache without clobbering concurrent unread/preview edits.
func (st *extStore) syncConvSelfReplyInMemory(src *InboxConv) {
	if st == nil || src == nil || src.ID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	dst := st.conversationLocked(src.ID)
	if dst == nil {
		return
	}
	if src.LastSelfReplyAt.After(dst.LastSelfReplyAt) {
		dst.LastSelfReplyAt = src.LastSelfReplyAt
	}
	for sc, at := range src.TopicSelfReplyAt {
		dst.recordSelfReply(sc, at)
	}
}

func (st *extStore) noteIncomingUnreadLocked(id string, atMe bool) {
	if st.pushSeq == nil {
		st.pushSeq = map[string]uint64{}
	}
	st.pushSeq[id]++
	if atMe {
		if cur, ok := st.pendingRead[id]; ok && !cur.hasMaxBadge && cur.reconciling {
			cur.afterSourceAtMe = true
			st.pendingRead[id] = cur
		}
	}
}

func (st *extStore) clearPendingRead(id string) {
	st.mu.Lock()
	delete(st.pendingRead, id)
	st.mu.Unlock()
}

func (st *extStore) noteSnapshotReadSeq(id string, at time.Time) uint64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	seq := st.pushSeq[id]
	cur, ok := st.pendingRead[id]
	if ok && cur.at == at && !cur.hasMaxBadge && cur.reconciling {
		if c := st.convs[id]; c != nil && c.ReadSource == nil {
			cur.sourceSeq = seq
			cur.afterSourceAtMe = false
			st.pendingRead[id] = cur
		}
	}
	return seq
}

func (st *extStore) holdPendingSourceAtMeLocked(id string, sourceUpdated, atMe bool) bool {
	cur, ok := st.activeMarkReadLocked(id)
	if !ok || cur.hasMaxBadge || !cur.reconciling {
		return false
	}
	if sourceUpdated {
		cur.hasSourceAtMe = true
		cur.sourceAtMe = atMe
		st.pendingRead[id] = cur
	}
	return true
}

func (st *extStore) recomputeFromSourceLocked(c *InboxConv, pending pendingMarkRead) {
	if c == nil || c.ReadSource == nil {
		return
	}
	confirmed := inboxSourceUnread(c.ReadSource, nil)
	afterSource := 0
	if curSeq := st.pushSeq[c.ID]; curSeq > pending.sourceSeq {
		afterSource = int(curSeq - pending.sourceSeq)
	}
	c.AppUnread = confirmed + afterSource
	c.applyInboxRead()
	if c.Unread == 0 {
		c.AtMe = false
		return
	}
	if afterSource > 0 && pending.afterSourceAtMe {
		c.AtMe = true
	} else if confirmed == 0 {
		c.AtMe = false
	} else if pending.hasSourceAtMe {
		c.AtMe = pending.sourceAtMe
	}
}

func (st *extStore) finishPendingReconcile(id string, at time.Time) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	c := st.convs[id]
	var before InboxConv
	if c != nil {
		before = *c
	}
	if st.finishPendingReconcileLocked(c, id, at) && c != nil {
		st.putConvLocked(c)
		if larkPendingMaybeDiffers(&before, c) {
			notify = true
		}
	}
}

func (st *extStore) finishPendingReconcileLocked(c *InboxConv, id string, at time.Time) bool {
	cur, ok := st.pendingRead[id]
	if !ok || cur.at != at || cur.hasMaxBadge {
		return false
	}
	if c != nil && c.ReadSource != nil {
		changed := false
		if cur.reconciling {
			before := *c
			st.recomputeFromSourceLocked(c, cur)
			changed = c.Unread != before.Unread || c.AppUnread != before.AppUnread ||
				c.ReadBase != before.ReadBase || c.AtMe != before.AtMe
		}
		delete(st.pendingRead, id)
		return changed
	}
	cur.reconciling = false
	st.pendingRead[id] = cur
	return false
}

// markConvRead marks one conversation read locally and captures the click-time
// source boundary so remote write-back and async reconciliation never swallow
// messages that arrive after the click.
func (st *extStore) markConvRead(id string) (markReadPlan, bool) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	current := st.conversationLocked(id)
	if current == nil {
		return markReadPlan{}, false
	}
	before := *current
	c := before
	had := c.Unread > 0 || c.AppUnread > 0
	plan := markReadPlan{had: had}
	if had && c.Ext == larkxID && c.Kind != "doc" {
		plan.pending = pendingMarkRead{at: time.Now()}
		if source := c.ReadSource; source != nil {
			confirmed := inboxSourceUnread(source, nil)
			pushDelta := max(0, c.AppUnread-confirmed)
			maxBadge := source.LastBadge + int64(pushDelta)
			plan.hasMaxUnread = true
			plan.maxUnread = c.AppUnread
			if source.Stream == "m" {
				plan.hasTarget = true
				plan.target = extproto.ReadTarget{Account: source.Account, MaxBadge: &maxBadge}
				if pushDelta == 0 && source.LastPosition != nil {
					pos := *source.LastPosition
					plan.target.Position = &pos
				}
			}
			plan.needsReconcile = pushDelta > 0
			plan.pending.hasMaxBadge = true
			plan.pending.maxBadge = maxBadge
			plan.pending.account = source.Account
			plan.pending.stream = source.Stream
		} else {
			plan.localOnly = true
			plan.needsReconcile = true
			plan.pending.reconciling = true
			plan.pending.lastAt = c.LastAt
			plan.pending.lastMessage = c.lastLarkMessageID
		}
	}
	c.markRead()
	if err := putInboxConv(st.db, &c); err != nil {
		log.Printf("ext: save conversation: %v", err)
		return markReadPlan{conv: before}, false
	}
	st.convs[c.ID] = &c
	plan.conv = c
	if !plan.pending.at.IsZero() {
		plan.pending.seq = st.pushSeq[c.ID]
		if st.pendingRead == nil {
			st.pendingRead = map[string]pendingMarkRead{}
		}
		st.pendingRead[c.ID] = plan.pending
	} else {
		delete(st.pendingRead, c.ID)
	}
	notify = larkPendingMaybeDiffers(&before, &c)
	return plan, true
}

// applyMarkReadThrough advances c.ReadThrough to cover the newly observed source
// boundary while staying capped to the click-time boundary ceiling and preserving
// any incoming pushes that arrived after pending.seq.
func (c *InboxConv) applyMarkReadThrough(before InboxConv, curPushSeq uint64, pending pendingMarkRead) {
	source := c.ReadSource
	if source == nil || !pending.hasMaxBadge {
		return
	}
	if source.Account != pending.account || source.Stream != pending.stream {
		return
	}
	targetBadge := min(source.LastBadge, pending.maxBadge)
	c.advanceInboxRead(extproto.InboxPosition{Stream: source.Stream, Position: -1, Badge: targetBadge})
	coveredRead := max(0, source.Badge-pending.maxBadge)
	if source.LastPosition != nil && source.Position >= *source.LastPosition {
		coveredRead = max(coveredRead, source.LastBadge-pending.maxBadge)
	}
	if curPushSeq <= pending.seq {
		return
	}
	// A source watermark at the click-time tail cannot acknowledge newer pushes.
	missing := max(int64(0), int64(curPushSeq-pending.seq)-coveredRead)
	if unread := min(before.Unread, int(missing)); unread > c.Unread {
		c.AppUnread += unread - c.Unread
		c.Unread = unread
		c.AtMe = c.AtMe || before.AtMe
	}
}

func (st *extStore) activeMarkReadLocked(id string) (pendingMarkRead, bool) {
	pending, ok := st.pendingRead[id]
	if ok && time.Since(pending.at) > markReadReconcileTTL {
		delete(st.pendingRead, id)
		ok = false
	}
	return pending, ok
}

func (st *extStore) observeMarkReadLocked(c *InboxConv, boundary *extproto.InboxReadBoundary) bool {
	return st.observeMarkReadWithReapplyLocked(c, boundary, false)
}

func (st *extStore) observeMarkReadWithReapplyLocked(c *InboxConv, boundary *extproto.InboxReadBoundary, reapply bool) bool {
	pending, ok := st.activeMarkReadLocked(c.ID)
	before := *c
	changed := c.observeInboxReadWithBase(boundary, !ok)
	if ok && !pending.hasMaxBadge && pending.reconciling {
		if c.ReadSource != before.ReadSource {
			pending.sourceSeq = st.pushSeq[c.ID]
			pending.afterSourceAtMe = false
			st.pendingRead[c.ID] = pending
		}
		// Keep the post-click display state intact until click-time history
		// confirms maxBadge or falls back.
		c.AppUnread, c.ReadBase, c.Unread, c.AtMe = before.AppUnread, before.ReadBase, before.Unread, before.AtMe
		return !sameInboxReadBoundary(before.ReadSource, c.ReadSource) ||
			(before.ReadSource != nil && c.ReadSource != nil &&
				(before.ReadSource.SampleSource != c.ReadSource.SampleSource || before.ReadSource.SampledMS != c.ReadSource.SampledMS)) ||
			!sameInboxPosition(c.ReadThrough, before.ReadThrough)
	}
	if ok && c.ReadSource != nil && (c.ReadSource != before.ReadSource || reapply) {
		if reapply && c.ReadSource == before.ReadSource && pending.hasMaxBadge &&
			c.ReadSource.Account == pending.account && c.ReadSource.Stream == pending.stream {
			// Re-evaluate against the newer existing boundary without carrying
			// forward post-click display counts held during reconciliation.
			c.AppUnread = inboxSourceUnread(c.ReadSource, nil)
			c.applyInboxRead()
		}
		seq := st.pushSeq[c.ID]
		c.applyMarkReadThrough(before, seq, pending)
		if pending.hasMaxBadge {
			if c.ReadSource.Account == pending.account && c.ReadSource.Stream == pending.stream &&
				seq > pending.seq && c.ReadSource.LastBadge-pending.maxBadge >= int64(seq-pending.seq) {
				delete(st.pendingRead, c.ID)
			}
		} else if !pending.reconciling {
			delete(st.pendingRead, c.ID)
		}
	}
	return changed || c.Unread != before.Unread || c.AppUnread != before.AppUnread ||
		c.ReadBase != before.ReadBase || c.AtMe != before.AtMe ||
		!sameInboxPosition(c.ReadThrough, before.ReadThrough)
}

// reconcileMarkRead applies a source boundary sampled during mark-read so
// subsequent periodic syncRead calls do not resurrect conversations whose
// external read-back was skipped (topic groups), disabled, or temporarily failed,
// without ever advancing ReadThrough past the click-time ceiling.
func (st *extStore) reconcileMarkRead(ext, chat string, boundary *extproto.InboxReadBoundary, pending *pendingMarkRead) {
	if boundary == nil {
		return
	}
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	c := st.convs[convID(ext, chat)]
	if c == nil {
		return
	}
	upgraded := false
	clearUnresolved := false
	if pending != nil {
		cur, ok := st.activeMarkReadLocked(c.ID)
		if !ok || cur.at != pending.at {
			return
		}
		if pending.hasMaxBadge && !cur.hasMaxBadge {
			resolved := *pending
			resolved.reconciling = false
			st.pendingRead[c.ID] = resolved
			upgraded = true
		} else if !pending.hasMaxBadge {
			clearUnresolved = true
		}
	}
	before := *c
	changed := false
	if clearUnresolved {
		c.observeInboxReadWithBase(boundary, false)
		if c.ReadSource != before.ReadSource {
			if cur, ok := st.pendingRead[c.ID]; ok && cur.at == pending.at && !cur.hasMaxBadge {
				cur.sourceSeq = pending.sourceSeq
				cur.hasSourceAtMe = false
				st.pendingRead[c.ID] = cur
			}
		}
		st.finishPendingReconcileLocked(c, c.ID, pending.at)
		changed = !sameInboxReadBoundary(before.ReadSource, c.ReadSource) ||
			(before.ReadSource != nil && c.ReadSource != nil &&
				(before.ReadSource.SampleSource != c.ReadSource.SampleSource || before.ReadSource.SampledMS != c.ReadSource.SampledMS)) ||
			c.Unread != before.Unread || c.AppUnread != before.AppUnread ||
			c.ReadBase != before.ReadBase || c.AtMe != before.AtMe ||
			!sameInboxPosition(c.ReadThrough, before.ReadThrough)
	} else {
		changed = st.observeMarkReadWithReapplyLocked(c, boundary, upgraded)
	}
	if changed {
		st.putConvLocked(c)
		if larkPendingMaybeDiffers(&before, c) {
			notify = true
		}
	}
}

func sameInboxPosition(a, b *extproto.InboxPosition) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Stream == b.Stream && a.Position == b.Position && a.Badge == b.Badge
}

// update changes one conversation under the lock and saves it.
func (st *extStore) update(id string, fn func(c *InboxConv)) (InboxConv, bool) {
	c, ok, err := st.changeConv(id, func(c *InboxConv) error {
		fn(c)
		return nil
	})
	if err != nil {
		log.Printf("ext: save conversation: %v", err)
	}
	return c, ok && err == nil
}

// changeConv publishes the new settings only after SQLite accepts them.
func (st *extStore) changeConv(id string, fn func(*InboxConv) error) (InboxConv, bool, error) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	current := st.conversationLocked(id)
	if current == nil {
		return InboxConv{}, false, nil
	}
	before := *current
	c := before
	if err := fn(&c); err != nil {
		return before, true, err
	}
	if err := putInboxConv(st.db, &c); err != nil {
		return before, true, err
	}
	st.convs[c.ID] = &c
	notify = larkPendingMaybeDiffers(&before, &c)
	return c, true, nil
}

func (st *extStore) list(ext string) []InboxConv {
	st.mu.Lock()
	out := make([]InboxConv, 0, len(st.convs))
	for _, c := range st.convs {
		if ext == "" || c.Ext == ext {
			out = append(out, *c)
		}
	}
	st.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastAt.Equal(out[j].LastAt) {
			return out[i].LastAt.After(out[j].LastAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// putInboxMsg returns false with no error only for an existing message.
func putInboxMsg(w inboxWriter, m InboxMsg) (bool, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	res, err := w.Exec(`INSERT INTO ext_msgs(conv,id,at,data) VALUES(?,?,?,?) ON CONFLICT(conv,id) DO NOTHING`, m.Conv, m.ID, m.At.UnixMilli(), string(b))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func trimInboxMsgs(w inboxWriter, conv string) error {
	_, err := w.Exec(`DELETE FROM ext_msgs WHERE conv = ? AND id NOT IN (SELECT id FROM ext_msgs WHERE conv = ? ORDER BY at DESC LIMIT ?)`,
		conv, conv, inboxKeepMsgs)
	return err
}

// noteLatest moves a conversation's last message on, when at is not older
// than the one it shows.
func (st *extStore) noteLatest(id string, at time.Time, preview string) {
	st.setLatest(id, at, preview, nil, false)
}

// noteLatestTopic records the latest preview found by a history read.
func (st *extStore) noteLatestTopic(id string, at time.Time, preview string, topic *inboxTopicTarget) {
	st.setLatest(id, at, preview, topic, true)
}

func (st *extStore) setLatest(id string, at time.Time, preview string, topic *inboxTopicTarget, fromHistory bool) {
	if preview == "" {
		return
	}
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	c := st.convs[id]
	if c == nil || at.Before(c.LastAt) {
		return
	}
	if c.LastAt.Equal(at) {
		if fromHistory && (topic == nil || c.LatestTopic != nil || c.Preview != preview) {
			return
		}
		if topic == nil && c.LatestTopic == nil && c.Preview == preview {
			return
		}
	}
	before := *c
	c.LastAt, c.Preview, c.LatestTopic = at, preview, topic
	st.putConvLocked(c)
	notify = larkPendingMaybeDiffers(&before, c)
}

func (st *extStore) addMsg(m InboxMsg) {
	added, err := putInboxMsg(st.db, m)
	if err != nil {
		log.Printf("ext: save message: %v", err)
	} else if added {
		if err := trimInboxMsgs(st.db, m.Conv); err != nil {
			log.Printf("ext: trim messages: %v", err)
		}
	}
}

func (st *extStore) updateMsgView(conv, id, text string, view *extproto.MessageView) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.updateMsgViewLocked(conv, id, text, view); err != nil {
		log.Printf("ext: update message: %v", err)
	}
}

func (st *extStore) updateMsgViewLocked(conv, id, text string, view *extproto.MessageView) error {
	rowID := id
	var raw string
	err := st.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, rowID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		var ref string
		err = st.db.QueryRow(`SELECT ref FROM ext_outbox WHERE conv = ? AND json_extract(data, '$.message_id') = ? ORDER BY at DESC LIMIT 1`, conv, id).Scan(&ref)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rowID = "out:" + ref
		err = st.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, rowID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	var m InboxMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	// A late history response must not restore an edited copy of a recalled message.
	if m.View != nil && m.View.Kind == "recalled" && (view == nil || view.Kind != "recalled") {
		return nil
	}
	if view != nil {
		m.View = view
	} else if text != "" && m.View != nil && m.View.Kind == "post" {
		m.View = nil
	}
	if text != "" {
		m.Text = text
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if string(b) == raw {
		return nil
	}
	_, err = st.db.Exec(`UPDATE ext_msgs SET data = ? WHERE conv = ? AND id = ?`, string(b), conv, rowID)
	return err
}

func (st *extStore) hasMsg(conv, id string) bool {
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM ext_msgs WHERE conv = ? AND id = ?`, conv, id).Scan(&n); err != nil {
		log.Printf("ext: read messages: %v", err)
	}
	return n > 0
}

// msgConv returns the unique Feishu conversation that stores the message ID.
// An id missing or stored under more than one conversation cannot be resolved
// unambiguously, so it returns ok=false and the caller leaves the id visible.
func (st *extStore) msgConv(id string) (string, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rows, err := st.db.Query(`SELECT conv FROM ext_msgs WHERE id = ?`, id)
	if err != nil {
		log.Printf("ext: read message conversation: %v", err)
		return "", false
	}
	defer rows.Close()
	conv := ""
	for rows.Next() {
		var candidate string
		if err := rows.Scan(&candidate); err != nil {
			log.Printf("ext: read message conversation: %v", err)
			return "", false
		}
		if c := st.convs[candidate]; c != nil && c.Ext == outboundLarkExtension {
			if conv != "" {
				return "", false
			}
			conv = candidate
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("ext: read message conversation: %v", err)
		return "", false
	}
	return conv, conv != ""
}

// msgs is a conversation's stored messages, oldest first.
func (st *extStore) msgs(conv string, since time.Time) []InboxMsg {
	out, err := st.readMsgs(conv, since)
	if err != nil {
		log.Printf("ext: read messages: %v", err)
	}
	return out
}

func (st *extStore) readMsgs(conv string, since time.Time) ([]InboxMsg, error) {
	var out []InboxMsg
	err := loadRows(st.db, `SELECT data FROM ext_msgs WHERE conv = ? AND at > ? ORDER BY at`,
		func(m *InboxMsg) { out = append(out, *m) }, conv, since.UnixMilli())
	return out, err
}

func (st *extStore) larkDocNotices(conv string) []InboxMsg {
	var out []InboxMsg
	if err := loadRows(st.db, `SELECT data FROM ext_msgs WHERE conv = ? AND at > ? AND id NOT GLOB 'doc-content:*' ORDER BY at`,
		func(m *InboxMsg) { out = append(out, *m) }, conv, time.Time{}.UnixMilli()); err != nil {
		log.Printf("inbox: read document notices: %v", err)
	}
	return out
}

func (st *extStore) larkDocNotice(conv, id string) *extproto.LarkDocNotice {
	var notice *extproto.LarkDocNotice
	if err := loadRows(st.db, `SELECT data FROM ext_msgs WHERE conv = ? AND id = ? AND at > ?`,
		func(m *InboxMsg) { notice = m.DocNotice }, conv, "doc:"+id, time.Time{}.UnixMilli()); err != nil {
		log.Printf("inbox: read document notice: %v", err)
	}
	return notice
}

func (st *extStore) dropMsgs(conv string) {
	if _, err := st.db.Exec(`DELETE FROM ext_msgs WHERE conv = ?`, conv); err != nil {
		log.Printf("ext: drop messages: %v", err)
	}
}

func (st *extStore) kv(k string) string {
	v, err := st.readKV(k)
	if err != nil {
		log.Printf("ext: read %s: %v", k, err)
	}
	return v
}

func (st *extStore) readKV(k string) (string, error) {
	var v string
	err := st.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, k).Scan(&v)
	if err == sql.ErrNoRows {
		err = nil
	}
	return v, err
}

func (st *extStore) setKV(k, v string) {
	if err := st.writeKV(k, v); err != nil {
		log.Printf("ext: save %s: %v", k, err)
	}
}

func (st *extStore) writeKV(k, v string) error {
	_, err := st.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

func (st *extStore) deleteKV(k string) error {
	_, err := st.db.Exec(`DELETE FROM kv WHERE k = ?`, k)
	return err
}
