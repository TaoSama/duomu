package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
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
	// Feishu keeps pending deliveries for one day. Allow another day for late pushes.
	inboxRecallKeep = 48 * time.Hour
)

// InboxConv is one chat of an extension.
type InboxConv struct {
	ID          string                  `json:"id"` // <ext>:<chat>
	Ext         string                  `json:"ext"`
	Chat        string                  `json:"chat"`
	Name        string                  `json:"name"`
	Named       bool                    `json:"named,omitempty"` // Name is the chat's own, as the app told it, not a sender's
	Kind        string                  `json:"kind"`            // dm | group | self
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
	AppUnread          int                               `json:"app_unread,omitempty"`
	ReadBase           int                               `json:"read_base,omitempty"`
	ReadSource         *extproto.InboxReadBoundary       `json:"read_source,omitempty"`
	ReadThrough        *extproto.InboxPosition           `json:"read_through,omitempty"`
	PendingReadThrough *pendingReadThrough               `json:"pending_read_through,omitempty"`
	ReadTopics         map[string]extproto.InboxPosition `json:"read_topics,omitempty"`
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
	// ChatLink: a whitelisted project/issue link from a group's description.
	ChatLink string `json:"chat_link,omitempty"`
	// Owner: the signed-in person's own chat with the bot (WeChat).
	Owner bool `json:"owner,omitempty"`
	// What you set: handled at all, by anyone in it or only you, by whom.
	On                 bool      `json:"on"`
	Anyone             bool      `json:"anyone,omitempty"`
	AllowDangerous     bool      `json:"allow_dangerous,omitempty"`
	LarkGrant          uint64    `json:"lark_grant,omitempty"`
	LarkPublicEpoch    uint64    `json:"lark_public_epoch,omitempty"`
	LarkPublicOpenedAt time.Time `json:"lark_public_opened_at,omitzero"`
	BotOpenedAt        time.Time `json:"bot_opened_at,omitzero"`
	Handler            string    `json:"handler"` // collie | agent
	Worker             string    `json:"worker,omitempty"`
	// The request being answered: its message and when it came.
	AskMsg string    `json:"ask_msg,omitempty"`
	AskAt  time.Time `json:"ask_at,omitempty"`
	AskBy  string    `json:"ask_by,omitempty"`
	// Topics: a group's topics that are conversations of their own (the
	// Feishu switch 群话题各开对话), each with its request and agent.
	Topics        map[string]*ConvAsk `json:"topics,omitempty"`
	Confirms      []ownerConfirm      `json:"confirms,omitempty"`       // see ConvAsk
	ConfirmStates []ownerConfirmState `json:"confirm_states,omitempty"` // see ConvAsk
	OwnerWorker   string              `json:"owner_worker,omitempty"`   // see ConvAsk
	// The messages handed over so far (the next request carries what came after).
	Handed time.Time `json:"handed,omitempty"`
	// LastSelfReplyAt records the human's latest manual reply in this
	// conversation (excluding Duomu's own echo), persisted even when On=false.
	LastSelfReplyAt  time.Time            `json:"last_self_reply_at,omitzero"`
	TopicSelfReplyAt map[string]time.Time `json:"topic_self_reply_at,omitempty"`

	lastLarkMessageID string // identifies the latest pushed message within its source timestamp
	readPushSeq       uint64
	readPushThrough   uint64
	readPushes        []inboxReadPush
	sourceAtMe        bool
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
	c.readPushThrough = c.readPushSeq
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
	c.sourceAtMe = false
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
	Worker      string    `json:"worker,omitempty"`
	OwnerWorker string    `json:"owner_worker,omitempty"` // see servesOwner
	AskMsg      string    `json:"ask_msg,omitempty"`
	AskAt       time.Time `json:"ask_at,omitempty"`
	AskBy       string    `json:"ask_by,omitempty"`
	// Actions waiting for the account owner's yes, see owner_confirm.go.
	Confirms      []ownerConfirm      `json:"confirms,omitempty"`
	ConfirmStates []ownerConfirmState `json:"confirm_states,omitempty"`
}

// topicsMost bounds the group topics a chat remembers, newest kept.
const topicsMost = 50

// askOf: the chat's own request and agent, or a topic's.
func (c *InboxConv) askOf(topic string) ConvAsk {
	if topic == "" {
		return ConvAsk{
			Worker: c.Worker, OwnerWorker: c.OwnerWorker, AskMsg: c.AskMsg, AskAt: c.AskAt, AskBy: c.AskBy,
			Confirms: c.Confirms, ConfirmStates: c.ConfirmStates,
		}
	}
	if a := c.Topics[topic]; a != nil {
		return *a
	}
	return ConvAsk{}
}

func (a *ConvAsk) dropWorkers(gone map[string]bool) {
	if gone[a.Worker] {
		a.Worker = ""
	}
	if gone[a.OwnerWorker] {
		a.OwnerWorker = ""
	}
}

// lastAt is when the topic was last used, a confirmation included.
func (a *ConvAsk) lastAt() time.Time {
	at := a.AskAt
	for _, c := range a.Confirms {
		at = maxTime(at, c.At)
	}
	return at
}

// askTopics are the topics with something open, and "" for the conversation itself.
func (c *InboxConv) askTopics() []string {
	return append(slices.Collect(maps.Keys(c.Topics)), "")
}

// setAsk changes the chat's own request and agent, or a topic's.
func (c *InboxConv) setAsk(topic string, change func(*ConvAsk)) {
	a := c.askOf(topic)
	change(&a)
	if topic == "" {
		c.Worker, c.OwnerWorker, c.AskMsg, c.AskAt, c.AskBy = a.Worker, a.OwnerWorker, a.AskMsg, a.AskAt, a.AskBy
		c.Confirms, c.ConfirmStates = a.Confirms, a.ConfirmStates
		return
	}
	// Readers keep snapshots of the old map, including during an incoming transaction.
	topics := maps.Clone(c.Topics)
	ensureMap(&topics)
	topics[topic] = &a
	c.Topics = topics
	for len(c.Topics) > topicsMost {
		oldest := ""
		for k, v := range c.Topics {
			if oldest == "" || v.lastAt().Before(c.Topics[oldest].lastAt()) {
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
	ensureMap(&topics)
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

type extStore struct {
	searchCache     inboxSearchCache
	db              *sql.DB
	mu              sync.Mutex
	convs           map[string]*InboxConv
	unreadableConvs map[string]string // id -> decode error; preserved on disk, writes refused
	pendingRead     map[string]pendingMarkRead
	botPersonal     larkBotPersonalState
	docWake         map[string]docWakeEntry
	onPending       func() // invoked after st.mu unlocks when inbox_pending may have changed

	// recallMu is independent of st.mu so newly observed live recalls become
	// immediately visible to all reads and watch transactions even while st.mu
	// is contended or durable SQLite persistence is still pending.
	recallMu        sync.Mutex
	observedRecalls map[string]map[string]time.Time
	recallPending   *observedRecallBatch
	recallWriter    chan struct{}
	recallCancel    context.CancelFunc
	recallClosed    bool
}

func (st *extStore) notifyPending() {
	if st != nil && st.onPending != nil {
		st.onPending()
	}
}

var errUnreadableConv = errors.New("conversation row is unreadable on disk; refusing overwrite")

func (st *extStore) unreadableConvErrLocked(id string) error {
	if st == nil || id == "" {
		return nil
	}
	if reason, bad := st.unreadableConvs[id]; bad {
		return fmt.Errorf("ext_convs row %q is unreadable (%s): %w", id, reason, errUnreadableConv)
	}
	return nil
}

func (st *extStore) putConvTxLocked(w inboxWriter, c *InboxConv) error {
	if c == nil {
		return nil
	}
	if err := st.unreadableConvErrLocked(c.ID); err != nil {
		return err
	}
	return putInboxConv(w, c)
}

func newExtStore(db *sql.DB) *extStore {
	st, err := newExtStoreWithMode(db, false)
	if err != nil {
		log.Printf("ext: load conversations: %v", err)
		return &extStore{
			db: db, convs: map[string]*InboxConv{},
			unreadableConvs: map[string]string{},
			pendingRead:     map[string]pendingMarkRead{},
			searchCache:     inboxSearchCache{gate: make(chan struct{}, 1)},
		}
	}
	return st
}

func newExtStoreStrict(db *sql.DB) (*extStore, error) {
	return newExtStoreWithMode(db, true)
}

func newExtStoreWithMode(db *sql.DB, strictDecode bool) (*extStore, error) {
	st := &extStore{
		db: db, convs: map[string]*InboxConv{},
		unreadableConvs: map[string]string{},
		pendingRead:     map[string]pendingMarkRead{},
		searchCache:     inboxSearchCache{gate: make(chan struct{}, 1)},
	}
	rows, err := db.Query(`SELECT id, data FROM ext_convs`)
	if err != nil {
		return nil, fmt.Errorf("load ext_convs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, fmt.Errorf("scan ext_convs: %w", err)
		}
		c := new(InboxConv)
		if err := json.Unmarshal([]byte(data), c); err != nil {
			log.Printf("ext: unreadable ext_convs row %q (preserving on disk; writes to this row are blocked): %v", id, err)
			if strictDecode {
				return nil, fmt.Errorf("decode ext_convs row %q: %w", id, err)
			}
			st.unreadableConvs[id] = err.Error()
			continue
		}
		if c.ID == "" {
			c.ID = id
		}
		c.sourceAtMe = c.AtMe
		st.convs[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ext_convs: %w", err)
	}
	// Saved before Duomu's answers moved a chat's last message on: catch up with them.
	for id, c := range st.convs {
		if at, line := latestLine(st.msgs(id, c.LastAt)); at.After(c.LastAt) && line != "" {
			c.LastAt, c.Preview, c.LatestTopic = at, line, nil
			st.putConvLocked(c)
		}
	}
	return st, nil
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
	if err := st.putConvTxLocked(st.db, c); err != nil {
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

// convContext returns a copy of a conversation while obeying ctx cancellation
// or deadline if st.mu is contended.
func (st *extStore) convContext(ctx context.Context, id string) (InboxConv, bool, error) {
	if st == nil || id == "" {
		return InboxConv{}, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return InboxConv{}, false, err
	}
	if st.mu.TryLock() {
		c := st.conversationLocked(id)
		var out InboxConv
		ok := false
		if c != nil {
			out = *c
			ok = true
		}
		st.mu.Unlock()
		return out, ok, nil
	}
	if ctx.Done() == nil {
		c, ok := st.conv(id)
		return c, ok, nil
	}
	type result struct {
		c  InboxConv
		ok bool
	}
	ch := make(chan result, 1)
	go func() {
		st.mu.Lock()
		c := st.conversationLocked(id)
		var out result
		if c != nil {
			out = result{c: *c, ok: true}
		}
		st.mu.Unlock()
		ch <- out
	}()
	select {
	case r := <-ch:
		return r.c, r.ok, nil
	case <-ctx.Done():
		return InboxConv{}, false, ctx.Err()
	}
}

// ensureConv returns the existing conversation or persists a minimal entry when
// an event (such as a reaction push) arrives before any message was stored.
func (st *extStore) ensureConv(c InboxConv) (InboxConv, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.unreadableConvErrLocked(c.ID); err != nil {
		return InboxConv{}, err
	}
	if existing := st.conversationLocked(c.ID); existing != nil {
		return *existing, nil
	}
	cp := c
	if err := st.putConvTxLocked(st.db, &cp); err != nil {
		log.Printf("ext: save conversation: %v", err)
		return InboxConv{}, err
	}
	st.convs[cp.ID] = &cp
	return cp, nil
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
	if err := st.unreadableConvErrLocked(id); err != nil {
		return InboxConv{}, false, err
	}
	current := st.conversationLocked(id)
	if current == nil {
		return InboxConv{}, false, nil
	}
	before := *current
	c := before
	c.PendingReadThrough = c.PendingReadThrough.clone()
	if err := fn(&c); err != nil {
		return before, true, err
	}
	if err := st.putConvTxLocked(st.db, &c); err != nil {
		return before, true, err
	}
	st.convs[c.ID] = &c
	notify = larkPendingMaybeDiffers(&before, &c)
	return c, true, nil
}

func (st *extStore) clearPendingReadThroughExt(ext string) {
	if st == nil || ext == "" {
		return
	}
	st.mu.Lock()
	var ids []string
	for id, c := range st.convs {
		if c.Ext == ext && c.PendingReadThrough != nil {
			ids = append(ids, id)
		}
	}
	st.mu.Unlock()
	for _, id := range ids {
		if _, _, err := st.changeConv(id, func(c *InboxConv) error {
			if c.PendingReadThrough == nil {
				return errInboxReadUnchanged
			}
			c.PendingReadThrough = nil
			return nil
		}); err != nil && !errors.Is(err, errInboxReadUnchanged) {
			log.Printf("ext %s: clear pending read through %s: %v", ext, id, err)
		}
	}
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
	next := before
	next.LastAt, next.Preview, next.LatestTopic = at, preview, topic
	if err := st.putConvTxLocked(st.db, &next); err != nil {
		log.Printf("ext: save conversation: %v", err)
		return
	}
	st.convs[id] = &next
	notify = larkPendingMaybeDiffers(&before, &next)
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
	_, err := updateInboxMsgView(st.db, conv, id, text, view)
	return err
}

type inboxMessageStore interface {
	inboxWriter
	QueryRow(string, ...any) *sql.Row
}

func updateInboxMsgView(db inboxMessageStore, conv, id, text string, view *extproto.MessageView) (bool, error) {
	rowID, data, err := changedInboxMsgView(db, conv, id, text, view)
	if err != nil || data == "" {
		return rowID != "", err
	}
	_, err = db.Exec(`UPDATE ext_msgs SET data = ? WHERE conv = ? AND id = ?`, data, conv, rowID)
	return true, err
}

// msgViewDiffers reports whether updateMsgView would change what is stored. A
// message that is not stored has nothing to change.
func (st *extStore) msgViewDiffers(conv, id, text string, view *extproto.MessageView) bool {
	_, data, err := changedInboxMsgView(st.db, conv, id, text, view)
	if err != nil {
		log.Printf("ext: compare message: %v", err)
		return true
	}
	return data != ""
}

// changedInboxMsgView finds the row that keeps a message (empty when none does)
// and what it should hold after an edit (empty when it already does).
func changedInboxMsgView(db inboxMessageStore, conv, id, text string, view *extproto.MessageView) (rowID, data string, err error) {
	rowID = id
	var raw string
	err = db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, rowID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		var ref string
		err = db.QueryRow(`SELECT ref FROM ext_outbox WHERE conv = ? AND json_extract(data, '$.message_id') = ? ORDER BY at DESC LIMIT 1`, conv, id).Scan(&ref)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		if err != nil {
			return "", "", err
		}
		rowID = "out:" + ref
		err = db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, rowID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
	}
	if err != nil {
		return "", "", err
	}
	var m InboxMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return "", "", err
	}
	// A late history response must not restore an edited copy of a recalled message.
	if m.View != nil && m.View.Kind == "recalled" && (view == nil || view.Kind != "recalled") {
		return rowID, "", nil
	}
	if view != nil {
		clean := *view
		clean.Original = nil
		m.View = &clean
	} else if text != "" && m.View != nil && m.View.Kind == "post" {
		m.View = nil
	}
	clearRecalledLarkPerms(m.View, &m.LarkMessage)
	if text != "" {
		m.Text = text
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", "", err
	}
	if string(b) == raw {
		return rowID, "", nil
	}
	return rowID, string(b), nil
}

func (st *extStore) recordRecalledLocked(conv string, in incomingMsg) error {
	if conv == "" || in.ID == "" {
		return nil
	}
	view := &extproto.MessageView{Kind: "recalled"}
	if in.View != nil {
		cp := *in.View
		cp.Kind = "recalled"
		cp.Original = nil
		view = &cp
	}
	text := in.Text
	if text == "" {
		text = "撤回了一条消息"
	}
	c := st.withoutConfirmsLocked(conv, func(p ownerConfirm) bool { return p.By == in.ID })
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	if _, err := tx.Exec(`INSERT INTO ext_msg_recalls(conv,id,at) VALUES(?,?,?)
		ON CONFLICT(conv,id) DO UPDATE SET at=excluded.at`, conv, in.ID, now.UnixMilli()); err != nil {
		return err
	}
	found, err := updateInboxMsgView(tx, conv, in.ID, text, view)
	if err != nil {
		return err
	}
	if !found {
		at := in.At
		if at.IsZero() {
			at = now
		}
		added, err := putInboxMsg(tx, InboxMsg{
			ID: in.ID, Conv: conv, At: at, Sender: in.Sender, SenderName: in.SenderName,
			Mine: in.Mine, Text: text, View: view,
		})
		if err != nil {
			return err
		}
		if added {
			if err := trimInboxMsgs(tx, conv); err != nil {
				return err
			}
		}
	}
	return st.commitWithConvLocked(tx, c)
}

func (st *extStore) trimRecallTombstones(now time.Time) {
	cutoff := now.Add(-inboxRecallKeep)
	st.recallMu.Lock()
	for conv, ids := range st.observedRecalls {
		maps.DeleteFunc(ids, func(_ string, at time.Time) bool { return !at.After(cutoff) })
		if len(ids) == 0 {
			delete(st.observedRecalls, conv)
		}
	}
	st.recallMu.Unlock()
	if _, err := st.db.Exec(`DELETE FROM ext_msg_recalls WHERE at <= ?`, cutoff.UnixMilli()); err != nil {
		log.Printf("ext: trim recall tombstones: %v", err)
	}
}

func (st *extStore) observedRecallIDs(conv string, now time.Time) map[string]bool {
	if st == nil || conv == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-inboxRecallKeep)
	st.recallMu.Lock()
	defer st.recallMu.Unlock()
	m := st.observedRecalls[conv]
	if len(m) == 0 {
		return nil
	}
	var out map[string]bool
	for id, at := range m {
		if !at.After(cutoff) {
			delete(m, id)
			continue
		}
		ensureMap(&out)
		out[id] = true
	}
	if len(m) == 0 {
		delete(st.observedRecalls, conv)
	}
	return out
}

func (st *extStore) hasObservedRecall(conv, id string, now time.Time) bool {
	if st == nil || conv == "" || id == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-inboxRecallKeep)
	st.recallMu.Lock()
	defer st.recallMu.Unlock()
	m := st.observedRecalls[conv]
	if m == nil {
		return false
	}
	at, ok := m[id]
	if !ok {
		return false
	}
	if !at.After(cutoff) {
		delete(m, id)
		return false
	}
	return true
}

func (st *extStore) isMsgRecalledLocked(conv, id string) (bool, error) {
	if conv == "" || id == "" {
		return false, nil
	}
	if st.hasObservedRecall(conv, id, time.Now()) {
		return true, nil
	}
	var recalled bool
	// Also honor placeholders written before independent tombstones were introduced,
	// including recalled outbox echoes mapped to native message_id via ext_outbox.
	err := st.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ext_msg_recalls WHERE conv=? AND id=? AND at>?)
		OR EXISTS (SELECT 1 FROM ext_msgs WHERE conv=? AND id=? AND json_extract(data,'$.view.kind')='recalled')
		OR EXISTS (
			SELECT 1 FROM ext_msgs m
			JOIN ext_outbox o ON o.conv = m.conv AND (m.id = 'out:' || o.ref OR json_extract(m.data, '$.ref') = o.ref)
			WHERE m.conv = ? AND json_extract(m.data, '$.view.kind') = 'recalled' AND json_extract(o.data, '$.message_id') = ?
		)`,
		conv, id, time.Now().Add(-inboxRecallKeep).UnixMilli(), conv, id, conv, id).Scan(&recalled)
	return recalled, err
}

// recalledMsgIDs returns the set of message IDs recalled for conv within the
// 48h recall retention window, plus any recalled placeholders persisted in
// ext_msgs, their outbox-associated native/internal ID pairs, and any in-memory
// observed recalls pending durable persistence. Callers may invoke it with or
// without st.mu held, but never inside an open SQLite transaction on the
// single-connection pool (use recalledMsgIDsWithStore(ctx, tx, st, ...)).
func (st *extStore) recalledMsgIDs(conv string, now time.Time) (map[string]bool, error) {
	return st.recalledMsgIDsContext(context.Background(), conv, now)
}

func (st *extStore) recalledMsgIDsContext(ctx context.Context, conv string, now time.Time) (map[string]bool, error) {
	if st == nil || st.db == nil || conv == "" {
		return nil, nil
	}
	return recalledMsgIDsWithStore(ctx, st.db, st, conv, now)
}

func recalledMsgIDsWithStore(ctx context.Context, q rowContextQuerier, st *extStore, conv string, now time.Time) (map[string]bool, error) {
	recalled, err := recalledMsgIDsQuery(ctx, q, conv, now)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return recalled, nil
	}
	obs := st.observedRecallIDs(conv, now)
	if len(obs) == 0 {
		return recalled, nil
	}
	if recalled == nil {
		recalled = make(map[string]bool, len(obs))
	}
	for id := range obs {
		recalled[id] = true
	}
	// Also expand any observed native/outbox IDs against ext_outbox on q so
	// out:<ref> <-> native message_id pairs match before durable write commits.
	if q != nil {
		if outMap, err := outboxNativeIDMapQuery(ctx, q, conv); err == nil {
			for id := range obs {
				if outID := outMap.nativeToOut[id]; outID != "" {
					recalled[outID] = true
				}
				if ref, ok := strings.CutPrefix(id, "out:"); ok {
					if nativeID := outMap.refToNative[ref]; nativeID != "" {
						recalled[nativeID] = true
					}
				}
			}
		}
	}
	return recalled, nil
}

func recalledMsgIDsQuery(ctx context.Context, q rowContextQuerier, conv string, now time.Time) (map[string]bool, error) {
	if q == nil || conv == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-inboxRecallKeep).UnixMilli()
	rows, err := q.QueryContext(ctx, `SELECT id FROM ext_msg_recalls WHERE conv = ? AND at > ?
		UNION
		SELECT 'out:' || o.ref FROM ext_outbox o
		  JOIN ext_msg_recalls r ON r.conv = o.conv AND r.id = json_extract(o.data, '$.message_id')
		  WHERE o.conv = ? AND r.at > ? AND o.ref <> ''
		UNION
		SELECT json_extract(o.data, '$.message_id') FROM ext_msg_recalls r
		  JOIN ext_outbox o ON o.conv = r.conv AND r.id = 'out:' || o.ref
		  WHERE r.conv = ? AND r.at > ? AND COALESCE(json_extract(o.data, '$.message_id'), '') <> ''
		UNION
		SELECT id FROM ext_msgs WHERE conv = ? AND json_extract(data, '$.view.kind') = 'recalled'
		UNION
		SELECT json_extract(data, '$.source_id') FROM ext_msgs
		  WHERE conv = ? AND json_extract(data, '$.view.kind') = 'recalled'
		    AND COALESCE(json_extract(data, '$.source_id'), '') <> ''
		UNION
		SELECT json_extract(o.data, '$.message_id') FROM ext_msgs m
		  JOIN ext_outbox o ON o.conv = m.conv AND (m.id = 'out:' || o.ref OR json_extract(m.data, '$.ref') = o.ref)
		  WHERE m.conv = ? AND json_extract(m.data, '$.view.kind') = 'recalled'
		    AND COALESCE(json_extract(o.data, '$.message_id'), '') <> ''
		UNION
		SELECT 'out:' || o.ref FROM ext_outbox o
		  JOIN ext_msgs m ON m.conv = o.conv AND m.id = json_extract(o.data, '$.message_id')
		  WHERE o.conv = ? AND json_extract(m.data, '$.view.kind') = 'recalled' AND o.ref <> ''`,
		conv, cutoff, conv, cutoff, conv, cutoff, conv, conv, conv, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var recalled map[string]bool
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id == "" {
			continue
		}
		ensureMap(&recalled)
		recalled[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return recalled, nil
}

type outboxIDMap struct {
	refToNative map[string]string // outbox ref -> native message_id
	nativeToOut map[string]string // native message_id -> "out:"+ref
}

func (st *extStore) outboxNativeIDMapContext(ctx context.Context, conv string) (outboxIDMap, error) {
	if st == nil || st.db == nil || conv == "" {
		return outboxIDMap{}, nil
	}
	return outboxNativeIDMapQuery(ctx, st.db, conv)
}

func outboxNativeIDMapQuery(ctx context.Context, q rowContextQuerier, conv string) (outboxIDMap, error) {
	if q == nil || conv == "" {
		return outboxIDMap{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := q.QueryContext(ctx, `SELECT ref, COALESCE(json_extract(data, '$.message_id'), '')
		FROM ext_outbox WHERE conv = ? AND COALESCE(json_extract(data, '$.message_id'), '') <> ''`, conv)
	if err != nil {
		return outboxIDMap{}, err
	}
	defer rows.Close()
	var m outboxIDMap
	for rows.Next() {
		var ref, msgID string
		if err := rows.Scan(&ref, &msgID); err != nil {
			return outboxIDMap{}, err
		}
		if ref == "" || msgID == "" {
			continue
		}
		if m.refToNative == nil {
			m.refToNative = map[string]string{}
			m.nativeToOut = map[string]string{}
		}
		m.refToNative[ref] = msgID
		m.nativeToOut[msgID] = "out:" + ref
	}
	return m, rows.Err()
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
	return st.readMsgsContext(context.Background(), conv, since)
}

func (st *extStore) readMsgsContext(ctx context.Context, conv string, since time.Time) ([]InboxMsg, error) {
	var out []InboxMsg
	err := loadRowsContext(ctx, st.db, `SELECT data FROM ext_msgs WHERE conv = ? AND at > ? ORDER BY at`,
		func(m *InboxMsg) { out = append(out, *m) }, conv, since.UnixMilli())
	return out, err
}

func (st *extStore) readMsgsUntil(conv string, since, until time.Time) ([]InboxMsg, error) {
	return st.readMsgsUntilContext(context.Background(), conv, since, until)
}

func (st *extStore) readMsgsUntilContext(ctx context.Context, conv string, since, until time.Time) ([]InboxMsg, error) {
	if until.IsZero() {
		return st.readMsgsContext(ctx, conv, since)
	}
	var out []InboxMsg
	err := loadRowsContext(ctx, st.db, `SELECT data FROM ext_msgs WHERE conv = ? AND at > ? AND at <= ? ORDER BY at`,
		func(m *InboxMsg) { out = append(out, *m) }, conv, since.UnixMilli(), until.UnixMilli())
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
