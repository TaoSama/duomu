package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A reply draft attached to a main chat message goes out at most once, from
// whichever page sends it: every send names the message and claims its draft
// here, in the database, before anything leaves the hub. Only a platform that
// says it took nothing frees the claim. Whatever else happens to a claimed send
// (no answer, a restart, a crash, a receipt that does not fit) leaves the result
// unknown: nothing works it out later and the draft is not sent again.

const (
	draftSending   = "sending"
	draftSent      = "sent"
	draftUncertain = "uncertain" // it may be out there: never sent again
	draftFailed    = "failed"    // the platform refused it: may be sent again
	draftDiscarded = "discarded" // dropped in the inbox; editing it there brings it back
	draftReplaced  = "replaced"  // its request has a newer draft: never sent

	draftCodeChanged = "draft_changed"
	draftCodeReplied = "draft_replied"
	draftCodeMissing = "draft_missing"
	draftCodeTarget  = "draft_target"
	draftCodeManual  = "draft_manual"

	draftTextMost  = 20000
	draftViewsMost = 100
)

var gitHubItemURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/(?:issues|pull)/([1-9][0-9]*)$`)

type draftSend struct {
	State string    `json:"state,omitempty"`
	At    time.Time `json:"at,omitzero"`
	Error string    `json:"error,omitempty"`
	Try   int       `json:"try,omitempty"` // counts claims, never back, so a receipt is matched to its own
	// Footer is what the sent message carried below the draft. The view's footer is
	// worked out from today's settings, so it cannot say this afterwards.
	Footer string `json:"footer,omitempty"`
}

type draftSendError struct{ Code, Message string }

func (e *draftSendError) Error() string { return e.Message }

var (
	errDraftMissing = &draftSendError{draftCodeMissing, "找不到这条草稿"}
	errDraftReplied = &draftSendError{draftCodeReplied, "起草之后你已经回复过，还要发就再点一次"}
	errDraftTarget  = &draftSendError{draftCodeTarget, "要发往的位置和草稿上写的不一致，没有发出"}
	errDraftMoved   = &draftSendError{draftCodeTarget, "原消息已变成话题，请刷新后再发"}
	errDraftChanged = &draftSendError{draftCodeChanged, "草稿刚被改过，请核对后再发"}
	errDraftStale   = &draftSendError{draftCodeChanged, "草稿在别处改过，请刷新后再发"}
	errDraftManual  = &draftSendError{draftCodeManual, "这条草稿只能到收件箱里发送"}
	errDraftUnclear = &draftSendError{"draft_" + draftUncertain, "这条草稿可能已经发出，请先到原会话核对"}
)

// draftRef is the ref of the draft's latest claimed send, "" before the first.
func draftRef(e *Entry) string {
	send := e.InboxReminder.Send
	if send.Try == 0 {
		return ""
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "draft|%s|%d|%s|%d", e.ID, e.At.UnixNano(), e.InboxReminder.Href, send.Try))
	return "o" + hex.EncodeToString(sum[:8])
}

// sendRefused says whether err is a connector's word that nothing was sent. Any
// other error may have come after the platform took the message.
func sendRefused(err error) bool {
	for _, code := range []string{extproto.ErrCannotSend, extproto.ErrNotReady, extproto.ErrNotSignedIn, extproto.ErrInvalidParams,
		extproto.ErrUnknownMethod, extproto.ErrNoContribution} {
		if extproto.IsCode(err, code) {
			return true
		}
	}
	return false
}

// docReplyRefused adds the refusals of a document comment. A write whose answer
// was lost or made no sense comes back as "uncertain" or "unavailable" instead.
func docReplyRefused(err error) bool {
	return sendRefused(err) || slices.Contains([]string{"account_mismatch", "permission", "missing", "rate_limited", "rejected",
		"web_unavailable", "unsupported", "disabled", "invalid_document_url"}, larkDocErrorCode(err))
}

// gitHubRefusal is how the GitHub extension words a 4xx answer; it sends those as
// "internal", like its own faults, and a lost connection or a 5xx as "uncertain".
var gitHubRefusal = regexp.MustCompile(`^GitHub (返回 4\d\d$|限流)`)

func commentRefused(err error) bool {
	var e *extproto.Error
	return sendRefused(err) || errors.As(err, &e) && e.Code == extproto.ErrInternal && gitHubRefusal.MatchString(e.Message)
}

func (d draftSend) taken() *draftSendError {
	switch d.State {
	case draftSending:
		return &draftSendError{"draft_" + draftSending, "这条草稿正在发送"}
	case draftSent:
		return &draftSendError{"draft_" + draftSent, "这条草稿已经发送过了"}
	case draftUncertain:
		return errDraftUnclear
	case draftReplaced:
		return &draftSendError{"draft_" + draftReplaced, "已有新的草稿，这一份不再发送"}
	}
	return nil
}

func writeDraftError(w http.ResponseWriter, err error) {
	var refused *draftSendError
	if errors.As(err, &refused) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": refused.Message, "code": refused.Code})
		return
	}
	queuedWriteError(w, err)
}

// draftEntryLocked is the live main chat message that carries a draft.
func (sp *Super) draftEntryLocked(id string) (*Entry, error) {
	e, _, err := sp.lookupEntryLocked(strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if e == nil || e.Removed || e.Role != "collie" || e.Thread != mainThread || e.InboxReminder == nil || e.InboxReminder.Draft == "" {
		return nil, errDraftMissing
	}
	return e, nil
}

// changedDraft is e with change made to its draft, nil when nothing changed.
func changedDraft(e *Entry, change func(*inboxReminder) error) (*Entry, error) {
	next := cloneEntry(e)
	if err := change(next.InboxReminder); err != nil {
		return nil, err
	}
	next.InboxReminder.Send.Try = max(next.InboxReminder.Send.Try, e.InboxReminder.Send.Try) // a used ref is never used again
	if *next.InboxReminder == *e.InboxReminder {
		return nil, nil
	}
	next.InboxReminder.Rev++
	if was, now := e.InboxReminder, next.InboxReminder; was.Draft != now.Draft || (was.Send.State == draftDiscarded) != (now.Send.State == draftDiscarded) {
		now.TextRev++
	}
	return next, nil
}

// updateDraftLocked commits a change to a draft before anyone can act on it.
func (sp *Super) updateDraftLocked(id string, change func(*inboxReminder) error) error {
	e, err := sp.draftEntryLocked(id)
	if err != nil {
		return err
	}
	next, err := changedDraft(e, change)
	if err != nil || next == nil {
		return err
	}
	if sp.db != nil {
		tx, err := sp.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := writeEntry(tx, next); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	sp.applyAutoPickChangesLocked(&autoPickChanges{Entries: []*Entry{next}})
	sp.notifySubscribersLocked()
	return nil
}

// draftClaim is what a page adds to an inbox send to say which draft it sends.
type draftClaim struct {
	ReminderEntryID  string `json:"reminder_entry_id"`
	DraftDirect      bool   `json:"draft_direct"`       // the chat's button
	DraftRepliedSeen bool   `json:"draft_replied_seen"` // the page showed that you had answered
	DraftTextRev     int    `json:"draft_text_rev"`     // of the text the inbox editor started from
}

// draftDest is where a request sends a draft.
type draftDest struct {
	Conv  string // conversation, with its channel
	Reply string // message or document comment it answers
	Mode  string // how, for a chat message
}

// draftGoesTo checks a request against the link saved with the draft, which is
// what the page showed. The chat's button must also answer the same message the
// same way; in the inbox you may pick another one of that conversation yourself.
// It returns the root of the topic the answer goes to, "" outside a topic.
func (s *Server) draftGoesTo(ctx context.Context, e *Entry, direct bool, to draftDest) (root string, err error) {
	t, ok := s.draftTarget(e.InboxReminder.Href)
	if !ok {
		if direct {
			return "", errDraftTarget
		}
		return "", nil // no page opens such a link: you picked the conversation yourself
	}
	if to.Conv != t.ext+":"+t.id {
		return "", errDraftTarget
	}
	if t.conv.Kind == "doc" {
		comment := t.topic
		if notice, ok := strings.CutPrefix(t.topic, "n-"); ok {
			comment = ""
			if n := s.ext.store.larkDocNotice(t.conv.ID, notice); n != nil {
				comment = n.CommentID
			}
		}
		if comment == "" || to.Reply != comment {
			return "", errDraftTarget
		}
		return "", nil
	}
	if !direct {
		return "", nil
	}
	switch {
	case t.topic == "":
		ok = to.Reply == "" && (to.Mode == "" || to.Mode == "publish")
	case to.Reply == t.topic && to.Mode == "comment":
		root = t.topic
	case to.Reply == t.topic:
		if ok = to.Mode == "quote" && !t.conv.TopicGroup; ok {
			m, err := s.linkedMessage(ctx, t) // the page may have looked it up before it became a topic
			if err != nil {
				log.Printf("draft %s: read the message it answers: %v", e.ID, err)
			}
			if m.ThreadID != "" {
				return "", errDraftMoved
			}
		}
	default:
		if root, err = s.draftTopicRoot(ctx, t); err != nil {
			log.Printf("draft %s: read the message it answers: %v", e.ID, err)
		}
		ok = root != "" && to.Reply == root && to.Mode == "comment"
	}
	if !ok {
		return "", errDraftTarget
	}
	return root, nil
}

// draftTopicRoot is the first message of the topic the linked message is a
// comment in, "" when it is none.
func (s *Server) draftTopicRoot(ctx context.Context, t draftTarget) (string, error) {
	root, err := lookupMsgRootIDErr(s.ext.store.db, t.conv.ID, t.topic)
	if err != nil || root != "" {
		return root, err
	}
	m, err := s.linkedMessage(ctx, t)
	return m.RootID, err
}

// linkedMessage is the message the draft answers as Feishu has it now, empty
// when it cannot be read.
func (s *Server) linkedMessage(ctx context.Context, t draftTarget) (extproto.Message, error) {
	msgs, err := s.readLarkMessages(ctx, t.conv, "read_message", t.topic)
	for _, m := range msgs {
		if m.ID == t.topic {
			return m, nil
		}
	}
	return extproto.Message{}, err
}

// readLarkMessages asks Feishu for a message, or for the topic it starts.
func (s *Server) readLarkMessages(ctx context.Context, c InboxConv, action, id string) ([]extproto.Message, error) {
	run := s.larkInboxRun(c)
	if run == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, contextLiveTimeout)
	defer cancel()
	var res extproto.InboxLarkActionResult
	err := run.call(ctx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{Action: action, ChatID: c.Chat, MessageID: id}, &res)
	return res.Messages, err
}

// repliedInTopic says whether you answered in topic root since the draft was
// written, by what the hub recorded and by what Feishu shows now. Comments often
// are not stored here. What cannot be read does not hold the send back.
func (s *Server) repliedInTopic(ctx context.Context, e *Entry, root string) bool {
	t, ok := s.draftTarget(e.InboxReminder.Href)
	if !ok || t.conv.ID == "" {
		return false
	}
	since := e.draftSince(t.conv)
	replied, err := s.repliedSince(t.conv, root, since)
	if err != nil {
		log.Printf("draft %s: your replies in %s: %v", e.ID, t.conv.ID, err)
	}
	if replied {
		return true
	}
	msgs, err := s.readLarkMessages(ctx, t.conv, "topic", root)
	if err != nil {
		log.Printf("draft %s: read the topic: %v", e.ID, err)
	}
	return slices.ContainsFunc(msgs, func(m extproto.Message) bool {
		return m.Owner != nil && *m.Owner && parseAt(m.At).After(since)
	})
}

// liveDraft is the message a request names, nil when it carries no draft.
func (s *Server) liveDraft(id string) (*Entry, error) {
	sup := s.currentSuper()
	sup.mu.Lock()
	defer sup.mu.Unlock()
	e, err := sup.draftEntryLocked(id)
	if errors.Is(err, errDraftMissing) {
		return nil, nil
	}
	return e, err
}

// claimDraft is claimDraftSend for a request from a page, sending to dest. The
// chat's button also stops once when you answered there yourself and the page
// had not said so yet. It returns the ref of the claimed send, "" for a message
// without a draft.
func (s *Server) claimDraft(ctx context.Context, c draftClaim, text string, to draftDest) (string, error) {
	id := strings.TrimSpace(c.ReminderEntryID)
	s.sup.doubtAbandonedDraft(id)
	e, err := s.liveDraft(id)
	if err != nil {
		return "", err
	}
	if e != nil {
		if taken := e.InboxReminder.Send.taken(); taken != nil {
			return "", taken
		}
		if c.DraftDirect && !e.InboxReminder.DirectSend {
			return "", errDraftManual
		}
		root, err := s.draftGoesTo(ctx, e, c.DraftDirect, to)
		if err != nil {
			return "", err
		}
		if c.DraftDirect && !c.DraftRepliedSeen {
			v, _ := s.draftView(id)
			if !v.Replied && root != "" && s.repliedInTopic(ctx, e, root) {
				s.sup.noteDraftReplied(id)
				v.Replied = true
			}
			if v.Replied {
				return "", errDraftReplied
			}
		}
	}
	return s.sup.claimDraftSend(c, text)
}

// claimDraftSend takes a draft for one send of text and returns its ref. The
// chat's button sends the draft exactly as the hub holds it; the inbox may send
// an edited one, made on the text the hub still holds. A message without a draft
// needs no claim.
func (sp *Super) claimDraftSend(c draftClaim, text string) (ref string, err error) {
	id := strings.TrimSpace(c.ReminderEntryID)
	if id == "" {
		if c.DraftDirect {
			return "", errDraftMissing
		}
		return "", nil
	}
	text = strings.TrimSpace(text)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	err = sp.updateDraftLocked(id, func(rem *inboxReminder) error {
		if taken := rem.Send.taken(); taken != nil {
			return taken
		}
		switch dropped := rem.Send.State == draftDiscarded; {
		case c.DraftDirect && dropped:
			return errDraftMissing
		case c.DraftDirect && !rem.DirectSend:
			return errDraftManual
		case c.DraftDirect && text != rem.Draft:
			return errDraftChanged
		case !c.DraftDirect && (dropped || c.DraftTextRev != rem.TextRev):
			return errDraftStale
		}
		if c.DraftDirect {
			if prior, err := sp.priorDraftLocked(id, rem); err != nil {
				return err
			} else if prior != "" {
				return errDraftManual
			}
		}
		if text != "" {
			rem.Draft = text
		}
		rem.Send = draftSend{State: draftSending, At: sp.now(), Try: rem.Send.Try + 1}
		return nil
	})
	if errors.Is(err, errDraftMissing) && !c.DraftDirect {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	e, err := sp.draftEntryLocked(id)
	if err != nil {
		return "", err
	}
	ensureMap(&sp.draftSends)
	sp.draftSends[id] = true
	return draftRef(e), nil
}

// settleDraftSend records how the claimed send ref ended; draftSending keeps
// waiting for the extension's delivery event. A receipt of another send says
// nothing about this one.
func (sp *Super) settleDraftSend(id, ref string, end draftSend) {
	if id = strings.TrimSpace(id); id == "" || end.State == draftSending {
		return
	}
	sp.mu.Lock()
	err := sp.settleDraftSendLocked(id, ref, end)
	syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
	sp.mu.Unlock()
	if err != nil && !errors.Is(err, errDraftMissing) {
		log.Printf("draft %s: record %s: %v", id, end.State, err)
	}
	if syncTaskIndex {
		sp.triggerRouterSync()
	}
}

func (sp *Super) settleDraftSendLocked(id, ref string, end draftSend) error {
	e, err := sp.draftEntryLocked(id)
	if err != nil || ref != draftRef(e) {
		return err
	}
	settled := false
	err = sp.updateDraftLocked(id, func(rem *inboxReminder) error {
		if rem.Send.State != draftSending && rem.Send.State != draftUncertain {
			return nil
		}
		if rem.Send.State != end.State {
			rem.Send.At = sp.now()
		}
		rem.Send.State, rem.Send.Error, rem.Send.Footer = end.State, "", ""
		switch end.State {
		case draftSent:
			settled, rem.Send.Footer = true, end.Footer
		case draftFailed:
			rem.Send.Error = end.Error
		}
		return nil
	})
	if err != nil {
		return err
	}
	delete(sp.draftSends, id)
	if !settled {
		return nil
	}
	return sp.dismissDraftLocked(id)
}

// dismissDraftLocked: nobody has to act on the message for its draft any more.
func (sp *Super) dismissDraftLocked(id string) error {
	if e, _ := sp.entryLocked(id); askEntry(e) && !e.requiresChoice() {
		return sp.dismissLocked(id)
	}
	return nil
}

// doubtAbandonedDraft settles a claim no request of this process holds: the hub
// stopped in the middle of it.
func (sp *Super) doubtAbandonedDraft(id string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	e, err := sp.draftEntryLocked(id)
	if err != nil || sp.draftSends[id] || e.InboxReminder.Send.State != draftSending {
		return
	}
	if err := sp.settleDraftSendLocked(id, draftRef(e), draftSend{State: draftUncertain}); err != nil {
		log.Printf("draft %s: record an abandoned send: %v", id, err)
	}
}

// doubtUnsentDrafts runs when a standby takes over from a hub that is gone: its
// copy may be older than what that hub sent, so no draft in it counts as unsent,
// nor does a discarded one, which editing would bring back. A replaced one never goes.
func (sp *Super) doubtUnsentDrafts() error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	ids, err := kbStringColumn(sp.db.Query(`SELECT id FROM entries WHERE COALESCE(data->>'$.inbox_reminder.draft', '') <> ''
		AND COALESCE(data->>'$.inbox_reminder.send.state', '') NOT IN (?, ?, ?)`, draftSent, draftUncertain, draftReplaced))
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := sp.updateDraftLocked(id, func(rem *inboxReminder) error {
			rem.Send = draftSend{State: draftUncertain, At: sp.now()}
			return nil
		})
		if err != nil && !errors.Is(err, errDraftMissing) {
			return err
		}
	}
	return nil
}

// doubtUnsentDraftsOnPath marks unsent drafts as uncertain directly on a staged
// candidate herd.db file BEFORE it is renamed into place for an unasked takeover.
func doubtUnsentDraftsOnPath(ctx context.Context, dbPath string, now time.Time) error {
	dsn, err := sqliteFileDSN(dbPath, "_pragma=busy_timeout(2000)")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		_ = db.Close()
		_ = os.Remove(dbPath + "-wal")
		_ = os.Remove(dbPath + "-shm")
	}()
	rows, err := db.QueryContext(ctx, `SELECT id, data FROM entries WHERE COALESCE(data->>'$.inbox_reminder.draft', '') <> ''
		AND COALESCE(data->>'$.inbox_reminder.send.state', '') NOT IN (?, ?, ?)`, draftSent, draftUncertain, draftReplaced)
	if err != nil {
		return err
	}
	type rawEntry struct {
		id   string
		data string
	}
	var list []rawEntry
	for rows.Next() {
		var r rawEntry
		if err := rows.Scan(&r.id, &r.data); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(list) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range list {
		var e Entry
		if err := json.Unmarshal([]byte(r.data), &e); err != nil {
			return fmt.Errorf("decode draft entry %s: %w", r.id, err)
		}
		if e.InboxReminder == nil {
			continue
		}
		e.InboxReminder.Send = draftSend{State: draftUncertain, At: now}
		b, err := json.Marshal(&e)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET data = ? WHERE id = ?`, string(b), r.id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := walCheckpointCtx(ctx, db, "TRUNCATE"); err != nil {
		return err
	}
	return db.Close()
}

func draftStateOf(delivery string) string {
	switch delivery {
	case extproto.DeliverySent:
		return draftSent
	case extproto.DeliveryUncertain, extproto.DeliveryExpired:
		return draftUncertain
	case extproto.DeliveryFailed:
		return draftFailed
	}
	return draftSending
}

func (h *extHost) settleDraftOut(o *OutboxItem) {
	if o.ReminderEntry != "" && h.sp != nil {
		h.sp.settleDraftSend(o.ReminderEntry, o.Ref, draftSend{State: draftStateOf(o.State), Error: o.Reason, Footer: o.Footer})
	}
}

// settleQueuedDraft ends a draft's send that never got an answer in this
// process. A queued one is never sent later: the claim allows one try, and after
// a restart nobody knows whether that try got out.
func (h *extHost) settleQueuedDraft(o *OutboxItem, state, reason string) {
	o.State, o.Reason, o.DoneAt = state, reason, time.Now()
	if _, err := h.settleOutboxTransition(o, outPending); err != nil {
		log.Printf("ext: settle draft send %s: %v", o.Ref, err)
		h.settleDraftOut(o)
	}
}

func (sp *Super) sendingDraft(id string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.draftSends[id]
}

type draftTarget struct {
	ext, id, topic string
	conv           InboxConv
}

func (s *Server) draftTarget(href string) (draftTarget, bool) {
	var t draftTarget
	var ok bool
	if t.ext, t.id, t.topic, ok = splitInboxLink(href); ok && s.ext != nil {
		t.conv, _ = s.ext.store.conv(t.ext + ":" + t.id)
	}
	return t, ok
}

// draftView is what the chat shows beside a draft.
type draftView struct {
	ID    string    `json:"id"`
	Rev   int       `json:"rev,omitempty"`
	Draft string    `json:"draft"`
	Send  draftSend `json:"send,omitzero"`
	Prior string    `json:"prior,omitempty"` // how an older draft for the same request went out (priorDraftLocked)

	Sendable bool   `json:"sendable"`
	Channel  string `json:"channel,omitempty"`
	Conv     string `json:"conv,omitempty"` // conversation or GitHub item to send to
	Kind     string `json:"kind,omitempty"`
	Topic    string `json:"topic,omitempty"`
	Label    string `json:"label,omitempty"`
	Name     string `json:"name,omitempty"`
	Login    string `json:"login,omitempty"`
	Footer   string `json:"footer,omitempty"`  // what sending it as is adds below the text
	Replied  bool   `json:"replied,omitempty"` // you answered there after the draft was written
	Newer    bool   `json:"newer,omitempty"`   // someone else wrote there after it
}

func (s *Server) draftView(id string) (draftView, bool) {
	return s.draftViewWithGitHub(id, &gitHubDraftItems{})
}

func (s *Server) draftViewWithGitHub(id string, github *gitHubDraftItems) (draftView, bool) {
	sup := s.currentSuper()
	sup.doubtAbandonedDraft(id)
	sup.mu.Lock()
	e, err := sup.draftEntryLocked(id)
	prior := ""
	if err == nil {
		prior, err = sup.priorDraftLocked(e.ID, e.InboxReminder)
	}
	sup.mu.Unlock()
	if err != nil {
		if !errors.Is(err, errDraftMissing) {
			log.Printf("draft %s: %v", id, err)
		}
		return draftView{}, false
	}
	rem := e.InboxReminder
	v := draftView{ID: e.ID, Rev: rem.Rev, Draft: rem.Draft, Send: rem.Send, Prior: prior}
	t, ok := s.draftTarget(rem.Href)
	if !ok || s.ext == nil {
		return v, true
	}
	v.Channel, v.Topic = t.ext, t.topic
	if t.ext == managedGitHubID {
		s.gitHubDraftView(&v, t, e, github)
	} else if t.conv.ID != "" {
		s.convDraftView(&v, t, e)
	}
	v.Sendable = v.Sendable && rem.DirectSend && prior == ""
	return v, true
}

// draftSince is when what happened in c starts to matter to the draft in e. An
// assistant's draft is written while the conversation goes on, so from its
// start. In your chat with yourself its own words come in meanwhile.
func (e *Entry) draftSince(c InboxConv) time.Time {
	if rem := e.InboxReminder; rem.DraftID != "" && !rem.Run.StartedAt.IsZero() && c.Kind != chatSelf {
		return rem.Run.StartedAt
	}
	return e.At
}

func (s *Server) convDraftView(v *draftView, t draftTarget, e *Entry) {
	c, since, rem := t.conv, e.draftSince(t.conv), e.InboxReminder
	v.Conv, v.Kind, v.Name, v.Label = c.ID, c.Kind, orStr(c.Name, c.Chat), extLabelOrID(s.ext.manifest(c.Ext), c.Ext)
	if c.Kind == "doc" {
		v.Sendable = c.Ext == larkxID && t.topic != "" && s.ext.showLarkDoc(c)
	} else {
		sendAs, _, _ := s.ext.convSendCaps(c)
		v.Sendable = sendAs != "none" && s.ext.setting(c.Ext).Enabled
	}
	if v.Sendable {
		v.Footer = s.draftFooter(e, c.Ext)
		if c.Kind == "doc" && docDraftText(rem.Draft, v.Footer) == rem.Draft {
			v.Footer = ""
		}
	}
	shown := since
	if v.Send.State == draftFailed && v.Send.At.After(shown) {
		shown = v.Send.At // the conversation still previews the try that failed
	}
	mine := strings.HasPrefix(c.Preview, inboxSelfSender+": ") || strings.HasPrefix(c.Preview, aiSender+": ")
	// The conversation's last message says nothing about another topic's.
	here := t.topic == "" || c.LatestTopic == nil && !c.TopicGroup ||
		c.LatestTopic != nil && (t.topic == c.LatestTopic.RootID || t.topic == c.LatestTopic.ThreadID || t.topic == c.LatestTopic.MessageID)
	if here && c.LastAt.After(shown) {
		v.Replied, v.Newer = mine, !mine
	}
	replied, err := s.repliedSince(c, t.topic, since)
	if err != nil {
		log.Printf("draft %s: your replies in %s: %v", v.ID, c.ID, err)
	}
	v.Replied = v.Replied || replied || !rem.RepliedAt.IsZero()
}

// repliedSince says whether you, or Duomu for you, answered message topic of c
// after since, whatever came in later. Without a topic any answer counts.
func (s *Server) repliedSince(c InboxConv, topic string, since time.Time) (bool, error) {
	db := s.ext.store.db
	root, err := lookupMsgRootIDErr(db, c.ID, topic)
	if err != nil {
		return false, err
	}
	scopes := watchMsgSelfReplyScopes(c.Kind, topic, root, "")
	if c.TopicGroup { // its timeline holds other topics, not answers to this one
		scopes = slices.DeleteFunc(scopes, func(scope string) bool { return scope == "" && topic != "" })
	}
	sup := s.currentSuper()
	sup.mu.Lock()
	at, err := sup.selfReplyAtForScopesErrLocked(db, c.ID, scopes)
	sup.mu.Unlock()
	if err != nil || at.After(since) {
		return err == nil, err
	}
	rows, err := db.Query(`SELECT DISTINCT COALESCE(json_extract(m.data, '$.root_id'), '')
		FROM ext_msgs m LEFT JOIN ext_outbox o ON o.ref = json_extract(m.data, '$.ref')
		WHERE m.conv = ? AND m.at > ? AND json_extract(m.data, '$.mine') = 1
			AND (COALESCE(json_extract(m.data, '$.ref'), '') = '' OR o.state = ?)`, c.ID, since.UnixMilli(), extproto.DeliverySent)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var in string
		if err := rows.Scan(&in); err != nil {
			return false, err
		}
		if topic == "" || slices.Contains(scopes, in) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// One request shares a single inbox snapshot, loaded only for GitHub drafts.
type gitHubDraftItems struct {
	loaded bool
	Login  string `json:"login"`
	Items  []struct {
		ID     string    `json:"id"`
		Repo   string    `json:"repo"`
		Number int       `json:"number"`
		Actor  string    `json:"actor"`
		At     time.Time `json:"at"`
		DoneAt string    `json:"done_at"`
	} `json:"items"`
}

func (s *Server) gitHubDraftView(v *draftView, t draftTarget, e *Entry, view *gitHubDraftItems) {
	v.Label, v.Name, v.Replied = "GitHub", t.id, !e.InboxReminder.RepliedAt.IsZero()
	if !view.loaded {
		view.loaded = true
		ch := s.ext.inboxItemChannels(context.Background())[managedGitHubID]
		if ch.On && len(ch.View) != 0 {
			if err := json.Unmarshal(ch.View, view); err != nil {
				log.Printf("draft %s: read GitHub items: %v", v.ID, err)
				view.Items = nil
			}
		}
	}
	for _, it := range view.Items {
		ref := gitHubItemRef(it.Repo, it.Number)
		if it.Number == 0 || it.ID != t.id && !strings.EqualFold(ref, t.id) {
			continue
		}
		v.Conv, v.Name, v.Login = it.ID, ref, view.Login
		v.Sendable = it.DoneAt == "" && !s.ext.setting(managedGitHubID).NoWrites
		if it.At.After(e.At) {
			mine := it.Actor == view.Login
			v.Replied, v.Newer = v.Replied || mine, !mine
		}
		return
	}
}

// inboxReminderDrafts handles GET /api/inbox/reminders?ids=e1,e2.
func (s *Server) inboxReminderDrafts(w http.ResponseWriter, r *http.Request) {
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if len(ids) > draftViewsMost {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "一次读取的草稿太多"})
		return
	}
	drafts := []draftView{}
	var github gitHubDraftItems
	for _, id := range ids {
		if v, ok := s.draftViewWithGitHub(strings.TrimSpace(id), &github); ok {
			drafts = append(drafts, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"drafts": drafts})
}

// inboxReminderEdit handles POST /api/inbox/reminder: the inbox keeps an edited
// draft with its message, so the chat shows and sends the same text. An edit of
// a text that changed since gets the current one back and changes nothing.
func (s *Server) inboxReminderEdit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		Draft   string `json:"draft"`
		Discard bool   `json:"discard"`
		TextRev int    `json:"text_rev"` // of the text that was edited
	}
	if !decode(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Draft)
	if !body.Discard && (text == "" || len([]rune(text)) > draftTextMost) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "草稿为空或过长"})
		return
	}
	var now *inboxReminder // as committed, or as it stays when refused
	sup := s.currentSuper()
	sup.mu.Lock()
	err := sup.updateDraftLocked(strings.TrimSpace(body.ID), func(rem *inboxReminder) error {
		now = rem
		if taken := rem.Send.taken(); taken != nil {
			return taken
		}
		dropped := rem.Send.State == draftDiscarded
		if body.Discard && dropped || !body.Discard && !dropped && text == rem.Draft {
			return nil // saved before, and the answer got lost
		}
		if body.TextRev != rem.TextRev {
			return &draftSendError{draftCodeChanged, "草稿在别处改过，这次修改没有存上"}
		}
		if body.Discard {
			rem.Send = draftSend{State: draftDiscarded, At: sup.now()}
			return nil
		}
		rem.Draft = text
		if dropped {
			rem.Send = draftSend{}
		}
		return nil
	})
	sup.mu.Unlock()
	var refused *draftSendError
	if errors.As(err, &refused) && refused.Code == draftCodeChanged {
		writeJSON(w, http.StatusConflict, map[string]any{"error": refused.Message, "code": refused.Code,
			"draft": now.Draft, "text_rev": now.TextRev, "discarded": now.Send.State == draftDiscarded})
		return
	}
	if err != nil {
		writeDraftError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "text_rev": now.TextRev})
}

// splitDraftComment takes the hub's own fields off a GitHub comment.
func splitDraftComment(raw json.RawMessage) (params json.RawMessage, claim draftClaim, text string, err error) {
	var named struct {
		Text string `json:"text"`
		draftClaim
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &named) != nil || json.Unmarshal(raw, &fields) != nil || strings.TrimSpace(named.ReminderEntryID) == "" {
		return raw, draftClaim{}, "", nil
	}
	delete(fields, "reminder_entry_id")
	delete(fields, "draft_direct")
	delete(fields, "draft_replied_seen")
	delete(fields, "draft_text_rev")
	params, err = json.Marshal(fields)
	return params, named.draftClaim, named.Text, err
}

// checkDraftComment looks at GitHub before a draft is claimed for a comment on
// item: it must be the one the draft names. The chat's button also stops once
// when you answered there since the draft was written and the page had not said
// so. The timeline says nothing about whether this draft went out before.
func (s *Server) checkDraftComment(ctx context.Context, ext string, claim draftClaim, params json.RawMessage) error {
	id := strings.TrimSpace(claim.ReminderEntryID)
	e, err := s.liveDraft(id)
	if err != nil || e == nil {
		return err
	}
	var to struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	}
	if err := json.Unmarshal(params, &to); err != nil {
		return err
	}
	t, ok := s.draftTarget(e.InboxReminder.Href)
	if !ok || t.ext != ext {
		return errDraftTarget
	}
	v, _ := s.draftView(id)
	if taken := v.Send.taken(); taken != nil {
		return taken
	}
	same := to.ID == t.id || to.ID == v.Conv
	if same && (!claim.DraftDirect || claim.DraftRepliedSeen) {
		return nil
	}
	var detail struct {
		URL      string `json:"url"`
		Activity []struct {
			Actor string    `json:"actor"`
			At    time.Time `json:"at"`
		} `json:"activity"`
	}
	out, err := s.ext.Call(ctx, ext, extproto.MInboxItemsDetail, to)
	if err == nil {
		err = json.Unmarshal(out, &detail)
	}
	if err != nil {
		log.Printf("draft %s: read the GitHub item: %v", id, err)
	}
	if ref := gitHubURLRef(detail.URL); ref != "" {
		same = strings.EqualFold(ref, t.id) || to.ID == t.id
	}
	if !same {
		return errDraftTarget
	}
	since := e.At.Truncate(time.Second) // GitHub keeps whole seconds
	if claim.DraftDirect && !claim.DraftRepliedSeen {
		for _, a := range detail.Activity {
			if !a.At.Before(since) && strings.EqualFold(a.Actor, to.Login) {
				s.sup.noteDraftReplied(id)
				return errDraftReplied
			}
		}
	}
	return nil
}

// gitHubURLRef is owner/repo#number of an issue's or a pull request's page.
func gitHubURLRef(link string) string {
	if m := gitHubItemURL.FindStringSubmatch(link); m != nil {
		return m[1] + "#" + m[2]
	}
	return ""
}

// noteDraftReplied remembers that you had answered, so the page says so.
func (sp *Super) noteDraftReplied(id string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if err := sp.updateDraftLocked(id, func(rem *inboxReminder) error {
		rem.RepliedAt = sp.now().UTC().Round(0)
		return nil
	}); err != nil {
		log.Printf("draft %s: note your reply: %v", id, err)
	}
}

// draftCallError sorts the answer of an extension call that sent a draft
// without the outbox: nil when confirmed, a refusal as it is, and anything else
// as uncertain.
func draftCallError(id string, err error, confirmed bool, refused func(error) bool) error {
	switch {
	case err == nil && confirmed, err != nil && refused(err):
		return err
	}
	log.Printf("draft %s: no usable answer: %v", id, err)
	return extproto.Errorf(extproto.ErrUncertain, "%s", errDraftUnclear.Message)
}

// settleDraftCall settles the send ref, which carried footer, by what
// draftCallError made of its answer.
func (s *Server) settleDraftCall(id, ref, footer string, err error) {
	switch {
	case err == nil:
		s.sup.settleDraftSend(id, ref, draftSend{State: draftSent, Footer: footer})
	case extproto.IsCode(err, extproto.ErrUncertain):
		s.sup.settleDraftSend(id, ref, draftSend{State: draftUncertain})
	default:
		s.sup.settleDraftSend(id, ref, draftSend{State: draftFailed, Error: err.Error()})
	}
}

func gitHubItemRef(repo string, number int) string {
	return repo + "#" + strconv.Itoa(number)
}

// outDraft is the message draft an inbox reply sends, with its ref and footer.
type outDraft struct{ Entry, Ref, Footer string }

// draftFooter is the footer an automatic answer from the draft's source would
// carry now: the source rule's switch, or without a rule the extension's own,
// and the shared template. "" when it goes without one.
func (s *Server) draftFooter(e *Entry, ext string) string {
	rem := e.InboxReminder
	if rem.WatchRuleID != "" && s.sup.resolveWatchNoAIFooter(rem.WatchRuleID, rem.WatchNoAIFooter) {
		return ""
	}
	started := time.Time{}
	if !rem.Run.StartedAt.IsZero() { // the time spent drafting, however long the draft waited since
		started = s.sup.now().Add(-e.At.Sub(rem.Run.StartedAt))
	}
	return s.ext.renderExtFooter(ext, rem.Run, rem.By, started)
}

// directDraftFooter is draftFooter for a send of message id from the chat; the
// claim that follows refuses a message without a draft.
func (s *Server) directDraftFooter(id, ext string) string {
	e, err := s.liveDraft(id)
	if err != nil || e == nil {
		return ""
	}
	return s.draftFooter(e, ext)
}

// draftRun supplies the footer and the original Feishu request, even when
// the dedicated worker left the draft without quoting an event.
func (s *Server) draftRun(r *http.Request, ref string) (runInfo, string, string) {
	sp := s.sup
	var t, report *Trigger
	var writer *Worker
	bc, bound, _ := s.boundCaller(r)
	sp.mu.Lock()
	if ref != "" {
		var err error
		if t, err = sp.deliveryTriggerLocked(ref); err == nil && t != nil && t.LarkRequestTrigger != "" && (t.Source == "worker" || t.Source == "timer") {
			report = t
			t, err = sp.deliveryTriggerLocked(report.LarkRequestTrigger)
		}
		if err != nil {
			log.Printf("draft: read event %s: %v", ref, err)
		}
	}
	if w := sp.st.Workers[bc.WorkerName]; bound && bc.Kind == "worker" && w != nil {
		writer = cloneWorker(w)
	}
	sp.mu.Unlock()

	var ri runInfo
	fromRouter := false
	switch {
	case writer != nil:
		ri = sp.workerRunInfo(r.Context(), writer)
	case report != nil && report.Source == "worker":
		ri = report.workerReplyRun()
	case s.herdr != nil:
		ri, fromRouter = sp.routerReplyRunInfo(r.Context()), true
	}
	by := ""
	if t != nil {
		by = t.askedBy()
		if !fromRouter || t.At.After(ri.StartedAt) {
			ri.StartedAt = t.At
		}
	}
	ri.StartedAt = ri.StartedAt.UTC().Round(0) // reads back from the database unchanged
	var trigger string
	if writer != nil && writer.ConvTrigger != "" {
		if ext, _, ok := channelOf(writer.Thread); ok && isLarkExtension(ext) {
			trigger = writer.ConvTrigger
		}
	} else if t != nil && isLarkSource(t.Source) {
		trigger = t.ID
	}
	return ri, by, trigger
}
