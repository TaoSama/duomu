package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A single delayed read only applies to the messages the user acted on.
type inboxReadPosition struct {
	LastAt    time.Time `json:"last_at"`
	Unread    int       `json:"unread"`
	AppUnread int       `json:"app_unread"`
}

var (
	errInboxReadChanged = errors.New("会话有新的未读状态，请重试")
	errInboxAlreadyRead = errors.New("conversation is already read")
)

func (s *Server) inboxRead(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs       []string           `json:"ids"`
		IfCurrent *inboxReadPosition `json:"if_current"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.IfCurrent == nil {
		var chats []string
		n, failed := 0, 0
		for _, id := range body.IDs {
			if c, ok := s.ext.store.conv(id); ok && c.Kind == "doc" {
				if !s.ext.showLarkDoc(c) {
					continue
				}
				if err := s.markLarkDocRead(r.Context(), c, nil); err != nil {
					log.Printf("inbox: mark document read: %v", err)
					failed++
					if !errors.Is(err, errLarkDocReadSync) {
						continue
					}
				}
				n++
			} else {
				chats = append(chats, id)
			}
		}
		markedChats, failedChats := s.ext.readConvs(chats)
		n += len(markedChats)
		failed += len(failedChats)
		if n > 0 {
			s.ext.store.notifyPending()
		}
		if failed > 0 {
			writeJSON(w, http.StatusBadGateway, map[string]any{"read": n, "error": "部分会话未能完成已读同步。重新打开会话可重试。"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"read": n})
		return
	}
	if len(body.IDs) != 1 {
		writeJSON(w, 400, map[string]any{"error": "请指定一个会话"})
		return
	}
	if c, ok := s.ext.store.conv(body.IDs[0]); ok && c.Kind == "doc" {
		s.writeLarkDocRead(w, r, c, body.IfCurrent)
		return
	}
	position := body.IfCurrent
	c, ok, err := s.ext.store.changeConv(body.IDs[0], func(c *InboxConv) error {
		sameTime := c.LastAt.Equal(position.LastAt)
		if sameTime && c.Unread == 0 && c.AppUnread <= position.AppUnread {
			return errInboxAlreadyRead
		}
		if !sameTime || c.Unread != position.Unread || c.AppUnread != position.AppUnread {
			return errInboxReadChanged
		}
		c.markRead()
		return nil
	})
	switch {
	case errors.Is(err, errInboxAlreadyRead):
		writeJSON(w, 200, map[string]any{"read": 0})
	case errors.Is(err, errInboxReadChanged):
		writeJSON(w, 409, map[string]any{"error": err.Error()})
	case err != nil:
		log.Printf("ext: mark conversation read: %v", err)
		writeJSON(w, 500, map[string]any{"error": "未能标为已读"})
	case !ok:
		writeJSON(w, 404, map[string]any{"error": "没有这个会话"})
	default:
		s.ext.readBack(c.Ext, []string{c.Chat}, map[string]int{c.Chat: position.AppUnread})
		s.ext.store.notifyPending()
		writeJSON(w, 200, map[string]any{"read": 1})
	}
}

// Read state (extensions/README.md §2, capability read): the chat app's
// own unread counts come in every extReadEvery and stand over Collie's;
// what you read in Collie stays read (InboxConv.ReadBase), and is marked
// read in the app as well when the extension's read-back switch is on.

const (
	extReadBatch       = 200            // chats a call
	extReadHotWindow   = 24 * time.Hour // recently active conversations refreshed every pass
	extReadColdPerSync = 100            // max cold historical chats refreshed per pass (one adapter batch)
)

var (
	extReadEvery      = 30 * time.Second
	extReadFirst      = 5 * time.Second // after a start, once it has signed in
	extReadSyncBudget = 15 * time.Second
)

func (r *extRun) acquireReadSync(ctx context.Context) (func(), bool) {
	r.mu.Lock()
	if r.readSyncGate == nil {
		r.readSyncGate = make(chan struct{}, 1)
	}
	gate := r.readSyncGate
	r.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, true
	case <-ctx.Done():
		return nil, false
	}
}

func pruneReadSyncAt(m map[string]time.Time, present map[string]struct{}) {
	if len(m) <= len(present)*2+64 {
		return
	}
	for chat := range m {
		if _, ok := present[chat]; !ok {
			delete(m, chat)
		}
	}
}

// syncRead replays inbox item reads and asks the extension for its chats' unread counts.
// Active/unread conversations rotate across passes so tight budgets never starve the hot
// tail, and cold historical conversations get a fair reserved share or next-pass priority.
func (r *extRun) syncRead(ctx context.Context) {
	syncCtx, cancel := context.WithTimeout(ctx, extReadSyncBudget)
	defer cancel()

	r.replayInboxItemReads(syncCtx)
	if syncCtx.Err() != nil || !r.man.has(capRead) || !r.running() || !r.signedIn() {
		return
	}
	release, ok := r.acquireReadSync(syncCtx)
	if !ok {
		return
	}
	defer release()

	now := time.Now()
	deadline, hasDeadline := syncCtx.Deadline()
	convs := r.h.store.list(r.man.ID)
	var hot, cold []string
	present := make(map[string]struct{}, len(convs))
	for _, c := range convs {
		if c.Kind == "doc" {
			continue
		}
		present[c.Chat] = struct{}{}
		if c.Unread > 0 || c.AppUnread > 0 || c.AtMe || (!c.LastAt.IsZero() && now.Sub(c.LastAt) <= extReadHotWindow) {
			hot = append(hot, c.Chat)
		} else {
			cold = append(cold, c.Chat)
		}
	}
	if r.readHotAt == nil {
		r.readHotAt = make(map[string]time.Time, len(hot))
	} else {
		pruneReadSyncAt(r.readHotAt, present)
	}
	if r.readColdAt == nil {
		r.readColdAt = make(map[string]time.Time, len(cold))
	} else {
		pruneReadSyncAt(r.readColdAt, present)
	}

	runCold := func() bool {
		if len(cold) == 0 || syncCtx.Err() != nil {
			return false
		}
		// Refresh least-recently-checked cold conversations first (never-checked first,
		// preserving LastAt DESC order on ties).
		sort.SliceStable(cold, func(i, j int) bool {
			return r.readColdAt[cold[i]].Before(r.readColdAt[cold[j]])
		})
		slice := cold
		if len(slice) > extReadColdPerSync {
			slice = slice[:extReadColdPerSync]
		}
		r.readColdDue = false
		r.syncReadBatches(syncCtx, slice, r.readColdAt, now, time.Time{})
		return true
	}

	runHot := func(reserveCold bool) {
		if len(hot) == 0 || syncCtx.Err() != nil {
			return
		}
		var stopBefore time.Time
		if reserveCold && hasDeadline {
			stopBefore = deadline.Add(-extReadSyncBudget / 4)
		}
		if r.readHotCycleAt.IsZero() {
			r.readHotCycleAt = now
		}
		var unseen, seen []string
		for _, chat := range hot {
			if r.readHotAt[chat].Before(r.readHotCycleAt) {
				unseen = append(unseen, chat)
			} else {
				seen = append(seen, chat)
			}
		}
		if len(unseen) == 0 {
			r.readHotCycleAt = now
			unseen = seen
			seen = nil
		}
		sort.SliceStable(unseen, func(i, j int) bool {
			return r.readHotAt[unseen[i]].Before(r.readHotAt[unseen[j]])
		})
		completedUnseen := r.syncReadBatches(syncCtx, unseen, r.readHotAt, now, stopBefore)
		if completedUnseen && len(seen) > 0 && syncCtx.Err() == nil && (stopBefore.IsZero() || time.Now().Before(stopBefore)) {
			r.readHotCycleAt = now
			sort.SliceStable(seen, func(i, j int) bool {
				return r.readHotAt[seen[i]].Before(r.readHotAt[seen[j]])
			})
			r.syncReadBatches(syncCtx, seen, r.readHotAt, now, stopBefore)
		}
	}

	if r.readColdDue && len(cold) > 0 {
		runCold()
		runHot(false)
		return
	}
	runHot(len(cold) > 0)
	if len(cold) > 0 {
		if !runCold() {
			r.readColdDue = true
		}
	}
}

func (r *extRun) syncReadBatches(ctx context.Context, chats []string, trackAt map[string]time.Time, now time.Time, stopBefore time.Time) bool {
	ran := 0
	for part := range slices.Chunk(chats, extReadBatch) {
		if ctx.Err() != nil {
			return false
		}
		if ran > 0 && !stopBefore.IsZero() && !time.Now().Before(stopBefore) {
			return false
		}
		ran++
		var res extproto.ReadStates
		if err := r.call(ctx, extproto.MReadState, extproto.ReadChats{Contribution: r.man.Contributes.Connector.ID, Chats: part}, &res); err != nil {
			if trackAt != nil && (ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded)) {
				for _, chat := range part {
					trackAt[chat] = now
				}
			}
			log.Printf("ext %s: read state: %v", r.man.ID, err)
			return false
		}
		r.h.store.appRead(r.man.ID, res.Chats)
		if trackAt != nil {
			for _, chat := range part {
				trackAt[chat] = now
			}
		}
	}
	return true
}

func (r *extRun) syncReadChats(ctx context.Context, chats []string) {
	if !r.man.has(capRead) || !r.running() || !r.signedIn() || len(chats) == 0 {
		return
	}
	release, ok := r.acquireReadSync(ctx)
	if !ok {
		return
	}
	defer release()
	r.syncReadBatches(ctx, chats, nil, time.Now(), time.Time{})
}

// signedIn: its last status was ok; signed out, there is nothing to ask.
func (r *extRun) signedIn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status.State == extproto.StateOK
}

// appRead files the app's counts: only the chats that changed are written.
func (st *extStore) appRead(ext string, counts map[string]extproto.ChatRead) {
	var notify bool
	defer func() {
		if notify {
			st.notifyPending()
		}
	}()
	st.mu.Lock()
	defer st.mu.Unlock()
	for chat, cr := range counts {
		c := st.convs[convID(ext, chat)]
		if c == nil {
			continue
		}
		before := *c
		changed := c.observeInboxRead(cr.Boundary)
		if cr.Boundary == nil {
			changed = c.appRead(cr.Unread, cr.AtMe) || changed
		} else if cr.AtMe != nil {
			atMe := *cr.AtMe && c.Unread > 0
			changed = changed || c.AtMe != atMe
			c.AtMe = atMe
		}
		if cr.Avatar != "" && cr.Avatar != c.Avatar {
			c.Avatar, changed = cr.Avatar, true
		}
		if cr.Name != "" && cr.Name != c.Name {
			c.Name, changed = cr.Name, true
		}
		if cr.Tags != nil && !slices.Equal(cr.Tags, c.Tags) {
			c.Tags, changed = cr.Tags, true
		}
		if cr.Muted != nil && *cr.Muted != c.Muted {
			c.Muted, changed = *cr.Muted, true
		}
		if cr.Folded != nil && *cr.Folded != c.Folded {
			c.Folded, changed = *cr.Folded, true
		}
		if cr.TopicGroup != nil && *cr.TopicGroup != c.TopicGroup {
			c.TopicGroup, changed = *cr.TopicGroup, true
		}
		if changed {
			st.putConvLocked(c)
			if larkPendingMaybeDiffers(&before, c) {
				notify = true
			}
		}
	}
}

// readConvs marks conversations read in Collie, and in their apps where
// read-back is on. It returns the IDs marked locally and the IDs whose local
// mark failed (missing conversation or storage error).
func (h *extHost) readConvs(ids []string) (marked []string, failed []string) {
	byExt := map[string][]string{}
	for _, id := range ids {
		var had bool
		c, ok := h.store.update(id, func(c *InboxConv) { had = c.Unread > 0 || c.AppUnread > 0; c.markRead() })
		if !ok {
			failed = append(failed, id)
			continue
		}
		marked = append(marked, id)
		if had {
			byExt[c.Ext] = append(byExt[c.Ext], c.Chat)
		}
	}
	for ext, chats := range byExt {
		h.readBack(ext, chats, nil)
	}
	return marked, failed
}

func (h *extHost) readBackRun(ext string) *extRun {
	m, r := h.manifest(ext), h.run(ext)
	if m != nil && r != nil && m.readBack(h.setting(ext).Config) {
		return r
	}
	return nil
}

func (h *extHost) readBack(ext string, chats []string, maxUnread map[string]int) {
	if r := h.readBackRun(ext); r != nil {
		go r.markRead(chats, maxUnread)
	}
}

func (r *extRun) markReadThrough(c InboxConv, position int64) {
	if !r.running() {
		return
	}
	in := extproto.ReadThrough{
		Contribution: r.man.Contributes.Connector.ID,
		Chat:         c.Chat,
		Account:      c.ReadSource.Account,
		Position:     position,
	}
	if err := r.call(context.Background(), extproto.MReadThrough, in, nil); err != nil {
		log.Printf("ext %s: mark read through position %d: %v", r.man.ID, position, err)
	}
}

// markRead tells the app; its next report shows what took.
func (r *extRun) markRead(chats []string, maxUnread map[string]int) {
	if !r.running() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), extCallWait)
	defer cancel()
	for part := range slices.Chunk(chats, extReadBatch) {
		var res extproto.ReadMarked
		if err := r.call(ctx, extproto.MReadMark, extproto.ReadChats{Contribution: r.man.Contributes.Connector.ID, Chats: part, MaxUnread: maxUnread}, &res); err != nil {
			log.Printf("ext %s: mark read: %v", r.man.ID, err)
			return
		}
		if len(res.Failed) > 0 {
			log.Printf("ext %s: marked %d read, %d not: %v", r.man.ID, len(res.Marked), len(res.Failed), res.Failed)
		}
	}
	r.syncReadChats(ctx, chats)
}
