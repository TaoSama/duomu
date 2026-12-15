package collie

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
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
	ID         string                  `json:"id"` // <ext>:<chat>
	Ext        string                  `json:"ext"`
	Chat       string                  `json:"chat"`
	Name       string                  `json:"name"`
	Kind       string                  `json:"kind"` // dm | group | self
	LastAt     time.Time               `json:"last_at"`
	LastMsgID  string                  `json:"last_msg_id,omitempty"`
	Preview    string                  `json:"preview,omitempty"`
	Unread     int                     `json:"unread,omitempty"`
	Doc        *extproto.LarkDocSource `json:"doc_source,omitempty"`
	DocReadAt  time.Time               `json:"doc_read_at,omitzero"`
	DocAIEpoch uint64                  `json:"doc_ai_epoch,omitempty"`
	DocAIAll   bool                    `json:"doc_ai_all,omitempty"`
	DocAI      *larkDocWatch           `json:"doc_ai,omitempty"`
	DocAlias   string                  `json:"doc_alias,omitempty"`
	Pinned     bool                    `json:"pinned,omitempty"`
	// AtMe: an unread message @-mentions you, or everyone.
	AtMe bool `json:"at_me,omitempty"`
	// AppUnread: the chat app's own unread count (capability read), counted
	// up between its reports; ReadBase: how much of it you read in Collie
	// without the app knowing. Unread is AppUnread - ReadBase.
	AppUnread   int                               `json:"app_unread,omitempty"`
	ReadBase    int                               `json:"read_base,omitempty"`
	ReadSource  *extproto.InboxReadBoundary       `json:"read_source,omitempty"`
	ReadThrough *extproto.InboxPosition           `json:"read_through,omitempty"`
	ReadTopics  map[string]extproto.InboxPosition `json:"read_topics,omitempty"`
	// Muted in the chat app: never an alert in Collie, its unread count grey.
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
}

func (c *InboxConv) thread() string { return extThreadPrefix + c.ID }

// markRead: you have read it in Collie. The app's count stays where it is
// until the app is told or you read it there.
func (c *InboxConv) markRead() {
	if source := c.ReadSource; source != nil {
		// Push counts may include replies or duplicate badge events. Only the
		// source's confirmed badge tail can become a durable absolute position.
		c.advanceInboxRead(extproto.InboxPosition{Stream: source.Stream, Position: -1, Badge: source.LastBadge})
	}
	c.Unread, c.AtMe, c.ReadBase = 0, false, c.AppUnread
}

// appRead takes the chat app's unread count and, when it knows, whether an
// unread message @-mentions you; false when nothing changed.
// A count under what you read in Collie means you read on there: the base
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
	// Human: sent directly by the signed-in human from Collie's inbox (no AI badge).
	Human bool   `json:"human,omitempty"`
	Text  string `json:"text"`
	Ref   string `json:"ref,omitempty"` // a send of Collie's: its outbox ref
	// Bot: Collie's answer, sent from your account (it ends in the footer).
	Bot  bool                  `json:"bot,omitempty"`
	View *extproto.MessageView `json:"view,omitempty"`
}

type extStore struct {
	db          *sql.DB
	mu          sync.Mutex
	convs       map[string]*InboxConv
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
	st := &extStore{db: db, convs: map[string]*InboxConv{}}
	loadRows(db, `SELECT data FROM ext_convs`, func(c *InboxConv) { st.convs[c.ID] = c })
	// Saved before Collie's answers moved a chat's last message on: catch up with them.
	for id, c := range st.convs {
		if at, line := latestLine(st.msgs(id, c.LastAt)); at.After(c.LastAt) && line != "" {
			c.LastAt, c.Preview = at, line
			st.putConvLocked(c)
		}
	}
	return st
}

type inboxWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

type inboxDB interface {
	inboxWriter
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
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
	if m.View != nil && m.View.Kind == "recalled" && m.View.Tone == "cached" {
		m.Text = recalledFallbackText
		m.View = plainRecalledView()
	}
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
	st.noteLatestWithID(id, at, preview, "")
}

func (st *extStore) noteLatestWithID(id string, at time.Time, preview, msgID string) {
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
	if msgID != "" && st.isRecalledMsgLocked(id, msgID) {
		if !strings.Contains(preview, recalledFallbackText) {
			if c.LastMsgID == msgID && strings.Contains(c.Preview, recalledFallbackText) {
				return
			}
			preview = recalledFallbackText
		}
	}
	if c.LastAt.Equal(at) && c.Preview == preview && (msgID == "" || c.LastMsgID == msgID) {
		return
	}
	before := *c
	c.LastAt, c.Preview = at, preview
	if msgID != "" {
		c.LastMsgID = msgID
	}
	st.putConvLocked(c)
	notify = larkPendingMaybeDiffers(&before, c)
}

func (st *extStore) addMsg(m InboxMsg) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if m.Ref != "" && m.SourceID == "" {
		var rawOut string
		if err := st.db.QueryRow(`SELECT data FROM ext_outbox WHERE ref = ?`, m.Ref).Scan(&rawOut); err == nil && rawOut != "" {
			var o OutboxItem
			if json.Unmarshal([]byte(rawOut), &o) == nil && o.MessageID != "" {
				m.SourceID = o.MessageID
			}
		}
	}
	if m.ID != "" && st.isRecalledMsgLocked(m.Conv, m.ID) {
		m.Text = recalledFallbackText
		m.View = plainRecalledView()
	}
	added, err := putInboxMsg(st.db, m)
	if err != nil {
		log.Printf("ext: save message: %v", err)
	} else if added {
		if err := trimInboxMsgs(st.db, m.Conv); err != nil {
			log.Printf("ext: trim messages: %v", err)
		}
	}
}

func (st *extStore) noteLatestTxLocked(tx inboxWriter, id string, at time.Time, preview, msgID string) (*InboxConv, *InboxConv, error) {
	if preview == "" {
		return nil, nil, nil
	}
	c := st.convs[id]
	if c == nil || at.Before(c.LastAt) {
		return nil, nil, nil
	}
	if c.LastAt.Equal(at) && c.Preview == preview && (msgID == "" || c.LastMsgID == msgID) {
		return nil, nil, nil
	}
	before := *c
	updated := *c
	updated.LastAt, updated.Preview = at, preview
	if msgID != "" {
		updated.LastMsgID = msgID
	}
	if err := putInboxConv(tx, &updated); err != nil {
		return nil, nil, err
	}
	return &updated, &before, nil
}

func (st *extStore) putOutWithMsgAndPreview(o *OutboxItem, msg *InboxMsg, preview string) error {
	notify, err := st.putOutWithMsgAndPreviewNoNotify(o, msg, preview)
	if err == nil && notify {
		st.notifyPending()
	}
	return err
}

func (st *extStore) putOutWithMsgAndPreviewNoNotify(o *OutboxItem, msg *InboxMsg, preview string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	tx, err := st.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := putOut(tx, o); err != nil {
		return false, err
	}
	if msg != nil {
		added, err := putInboxMsg(tx, *msg)
		if err != nil {
			return false, err
		}
		if added {
			if err := trimInboxMsgs(tx, msg.Conv); err != nil {
				return false, err
			}
		}
	}
	updated, before, err := st.noteLatestTxLocked(tx, o.Conv, o.At, preview, "out:"+o.Ref)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if updated != nil {
		if c := st.convs[o.Conv]; c != nil {
			c.LastAt, c.Preview, c.LastMsgID = updated.LastAt, updated.Preview, updated.LastMsgID
			return larkPendingMaybeDiffers(before, c), nil
		}
	}
	return false, nil
}

func (st *extStore) updateMsgView(conv, id, text string, view *extproto.MessageView) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.updateMsgViewLocked(conv, id, text, view); err != nil {
		log.Printf("ext: update message: %v", err)
	}
}

func (st *extStore) updateMsgViewLocked(conv, id, text string, view *extproto.MessageView) error {
	return updateMsgViewDB(st.db, conv, id, text, view)
}

func updateMsgViewDB(db inboxDB, conv, id, text string, view *extproto.MessageView) error {
	if view != nil && view.Kind == "recalled" && view.Tone == "cached" {
		text = recalledFallbackText
		view = plainRecalledView()
	}
	var raw string
	err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var m InboxMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	if view != nil {
		m.View = view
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
	_, err = db.Exec(`UPDATE ext_msgs SET data = ? WHERE conv = ? AND id = ?`, string(b), conv, id)
	return err
}

const (
	recalledTombstonePrefix = "recalled:"
	recalledTombstoneKeep   = 7 * 24 * time.Hour
	recalledTombstoneMax    = 2000
)

func recalledTombstoneKey(conv, mid string) string {
	return recalledTombstonePrefix + conv + ":" + mid
}

func markRecalledDB(db inboxDB, conv, mid string, at time.Time) error {
	if conv == "" || mid == "" {
		return nil
	}
	ts := time.Now().Unix()
	if !at.IsZero() && at.Unix() > ts {
		ts = at.Unix()
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`,
		recalledTombstoneKey(conv, mid), json.Number(time.Unix(ts, 0).UTC().Format("20060102150405"))); err != nil {
		return err
	}
	cutoff := time.Now().UTC().Add(-recalledTombstoneKeep).Format("20060102150405")
	_, _ = db.Exec(`DELETE FROM kv WHERE k GLOB 'recalled:*' AND v < ?`, cutoff)
	_, _ = db.Exec(`DELETE FROM kv WHERE k IN (SELECT k FROM kv WHERE k GLOB 'recalled:*' ORDER BY v DESC LIMIT -1 OFFSET ?)`, recalledTombstoneMax)
	return nil
}

func (st *extStore) markRecalledLocked(conv, mid string, at time.Time) {
	if err := markRecalledDB(st.db, conv, mid, at); err != nil {
		log.Printf("ext: save recall tombstone: %v", err)
	}
}

func isRecalledDB(db inboxDB, conv, mid string) bool {
	if conv == "" || mid == "" {
		return false
	}
	var v string
	err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, recalledTombstoneKey(conv, mid)).Scan(&v)
	return err == nil && v != ""
}

func (st *extStore) isRecalledLocked(conv, mid string) bool {
	return isRecalledDB(st.db, conv, mid)
}

func (st *extStore) isRecalled(conv, mid string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.isRecalledLocked(conv, mid)
}

func (st *extStore) isRecalledMsgLocked(conv, msgID string) bool {
	if conv == "" || msgID == "" {
		return false
	}
	if isRecalledDB(st.db, conv, msgID) {
		return true
	}
	if ref, ok := strings.CutPrefix(msgID, "out:"); ok && ref != "" {
		var rawOut string
		if err := st.db.QueryRow(`SELECT data FROM ext_outbox WHERE ref = ?`, ref).Scan(&rawOut); err == nil && rawOut != "" {
			var o OutboxItem
			if json.Unmarshal([]byte(rawOut), &o) == nil && o.MessageID != "" && isRecalledDB(st.db, conv, o.MessageID) {
				return true
			}
		}
		var rawMsg string
		if err := st.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, msgID).Scan(&rawMsg); err == nil && rawMsg != "" {
			var m InboxMsg
			if json.Unmarshal([]byte(rawMsg), &m) == nil {
				if (m.View != nil && m.View.Kind == "recalled") || (m.SourceID != "" && isRecalledDB(st.db, conv, m.SourceID)) {
					return true
				}
			}
		}
	}
	return false
}

func (st *extStore) scrubKnownRecalled(conv string, msgs []extproto.Message) {
	if conv == "" || len(msgs) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	plain := plainRecalledView()
	for i := range msgs {
		m := &msgs[i]
		if m.ID == "" || (m.View != nil && m.View.Kind == "recalled") {
			continue
		}
		if st.isRecalledLocked(conv, m.ID) {
			m.Text = recalledFallbackText
			m.Preview = recalledFallbackText
			m.View = plain
		}
	}
}

// scrubConvSnapshot rechecks a detail response snapshot (conv preview, messages,
// and outbox items) against the latest persisted recall state right before
// encoding, catching recalls committed while the extension RPC was in flight or
// after RPC failure / window rollover.
func (st *extStore) scrubConvSnapshot(c *InboxConv, msgs []InboxMsg, outs map[string]*OutboxItem) {
	if c == nil || c.ID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if cur := st.convs[c.ID]; cur != nil {
		c.Preview = cur.Preview
		c.LastMsgID = cur.LastMsgID
	}
	plain := plainRecalledView()
	recalledRefs := map[string]bool{}
	for ref, o := range outs {
		if o == nil {
			continue
		}
		if o.MessageID != "" && st.isRecalledLocked(c.ID, o.MessageID) {
			recalledRefs[ref] = true
			o.Text = ""
			o.Footer = ""
			o.Feedback = nil
			o.MalformedFeedback = nil
		} else if o.Text == "" && o.Footer == "" && st.isRecalledMsgLocked(c.ID, "out:"+ref) {
			recalledRefs[ref] = true
		}
	}
	for i := range msgs {
		m := &msgs[i]
		if m.View != nil && m.View.Kind == "recalled" {
			continue
		}
		recalled := (m.ID != "" && st.isRecalledMsgLocked(c.ID, m.ID)) ||
			(m.SourceID != "" && st.isRecalledLocked(c.ID, m.SourceID)) ||
			(m.Ref != "" && recalledRefs[m.Ref])
		if recalled {
			m.Text = recalledFallbackText
			m.View = plain
		}
	}
}

func stampMsgSourceIDDB(db inboxDB, conv, id, sourceID string) error {
	if conv == "" || id == "" || sourceID == "" {
		return nil
	}
	var raw string
	err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, conv, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var m InboxMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	if m.SourceID == sourceID {
		return nil
	}
	m.SourceID = sourceID
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE ext_msgs SET data = ? WHERE conv = ? AND id = ?`, string(b), conv, id)
	return err
}

// scrubRecalledOutboxDB strips original text from persisted outbox rows and
// stored out:<ref> message rows matching a recalled source message ID (both
// via ext_outbox.message_id and via persisted ext_msgs.source_id so recall
// scrubbing still succeeds even after outbox retention trims ext_outbox).
func scrubRecalledOutboxDB(db inboxDB, conv, mid string) ([]string, error) {
	if conv == "" || mid == "" {
		return nil, nil
	}
	rows, err := db.Query(`SELECT ref, data FROM ext_outbox WHERE conv = ? AND json_extract(data, '$.message_id') = ?`, conv, mid)
	if err != nil {
		return nil, err
	}
	type outRow struct {
		ref, data string
	}
	var found []outRow
	for rows.Next() {
		var r outRow
		if err := rows.Scan(&r.ref, &r.data); err == nil && r.ref != "" {
			found = append(found, r)
		}
	}
	rows.Close()
	var outIDs []string
	seen := map[string]bool{}
	plain := plainRecalledView()
	for _, r := range found {
		outID := "out:" + r.ref
		if !seen[outID] {
			seen[outID] = true
			outIDs = append(outIDs, outID)
		}
		var o OutboxItem
		if err := json.Unmarshal([]byte(r.data), &o); err == nil {
			if o.Text != "" || o.Footer != "" || len(o.Feedback) > 0 || len(o.MalformedFeedback) > 0 {
				o.Text = ""
				o.Footer = ""
				o.Feedback = nil
				o.MalformedFeedback = nil
				if b, err := json.Marshal(&o); err == nil {
					if _, err := db.Exec(`UPDATE ext_outbox SET data = ? WHERE ref = ?`, string(b), r.ref); err != nil {
						return outIDs, err
					}
				}
			}
		}
		if err := updateMsgViewDB(db, conv, outID, recalledFallbackText, plain); err != nil {
			return outIDs, err
		}
	}
	srcRows, err := db.Query(`SELECT id FROM ext_msgs WHERE conv = ? AND json_extract(data, '$.source_id') = ?`, conv, mid)
	if err != nil {
		return outIDs, err
	}
	var srcIDs []string
	for srcRows.Next() {
		var id string
		if err := srcRows.Scan(&id); err == nil && id != "" {
			srcIDs = append(srcIDs, id)
		}
	}
	srcRows.Close()
	for _, id := range srcIDs {
		if !seen[id] {
			seen[id] = true
			outIDs = append(outIDs, id)
		}
		if err := updateMsgViewDB(db, conv, id, recalledFallbackText, plain); err != nil {
			return outIDs, err
		}
	}
	return outIDs, nil
}

func (st *extStore) scrubRecalledOutboxLocked(conv, mid string) ([]string, error) {
	return scrubRecalledOutboxDB(st.db, conv, mid)
}

func (st *extStore) scrubRecalledOutbox(conv, mid string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, err := st.scrubRecalledOutboxLocked(conv, mid); err != nil {
		log.Printf("ext: scrub recalled outbox: %v", err)
	}
}

// recordRecalledLocked is the unified persistence path for recalled messages
// discovered from push events, recent/older history pages, topic detail, or
// explicit recall actions. It records the recall tombstone, scrubs stored
// ext_msgs and ext_outbox rows, and updates the conversation preview if the
// recalled message is the conversation's latest line, all in one transaction.
func (st *extStore) recordRecalledLocked(convID, msgID string, at time.Time, senderName string, mine bool) (bool, error) {
	if convID == "" || msgID == "" {
		return false, nil
	}
	tx, err := st.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := markRecalledDB(tx, convID, msgID, at); err != nil {
		return false, err
	}
	plain := plainRecalledView()
	if err := updateMsgViewDB(tx, convID, msgID, recalledFallbackText, plain); err != nil {
		return false, err
	}
	outIDs, err := scrubRecalledOutboxDB(tx, convID, msgID)
	if err != nil {
		return false, err
	}

	prev := st.convs[convID]
	var prevSnapshot *InboxConv
	var newPreview string
	if prev != nil {
		cp := *prev
		prevSnapshot = &cp
		matchesLatest := false
		if prev.LastMsgID != "" {
			matchesLatest = prev.LastMsgID == msgID || slices.Contains(outIDs, prev.LastMsgID)
		} else if !at.IsZero() && !at.Before(prev.LastAt) {
			matchesLatest = true
		} else {
			var lastID string
			if err := tx.QueryRow(`SELECT id FROM ext_msgs WHERE conv = ? ORDER BY at DESC LIMIT 1`, convID).Scan(&lastID); err == nil && lastID != "" {
				matchesLatest = lastID == msgID || slices.Contains(outIDs, lastID)
			}
		}
		if matchesLatest {
			if line := inboxPreview(recalledFallbackText, senderName, mine); line != "" && prev.Preview != line {
				updated := *prev
				updated.Preview = line
				if err := putInboxConv(tx, &updated); err != nil {
					return false, err
				}
				newPreview = line
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if prev != nil && newPreview != "" {
		prev.Preview = newPreview
		return larkPendingMaybeDiffers(prevSnapshot, prev), nil
	}
	return false, nil
}

func (st *extStore) recordRecalled(convID, msgID string, at time.Time, senderName string, mine bool) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	var err error
	notify, err = st.recordRecalledLocked(convID, msgID, at, senderName, mine)
	if err != nil {
		log.Printf("ext: record recalled %s/%s: %v", convID, msgID, err)
	}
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
