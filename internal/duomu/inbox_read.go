package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"sync"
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
	extHost := s.currentExt()
	var body struct {
		IDs           []string                     `json:"ids"`
		IfCurrent     *inboxReadPosition           `json:"if_current"`
		IfCurrentByID map[string]inboxReadPosition `json:"if_current_by_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.IfCurrent == nil {
		s.inboxReadAll(w, r, body.IDs, body.IfCurrentByID)
		return
	}
	if len(body.IDs) != 1 {
		writeJSON(w, 400, map[string]any{"error": "请指定一个会话"})
		return
	}
	if c, ok := extHost.store.conv(body.IDs[0]); ok && c.Kind == "doc" {
		s.writeLarkDocRead(w, r, c, body.IfCurrent)
		return
	}
	position := body.IfCurrent
	c, ok, err := extHost.store.changeConv(body.IDs[0], func(c *InboxConv) error {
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
		extHost.readBack(c.Ext, []string{c.Chat}, map[string]int{c.Chat: position.AppUnread})
		extHost.store.notifyPending()
		writeJSON(w, 200, map[string]any{"read": 1})
	}
}

// Read state (extensions/README.md §2, capability read): the chat app's
// own unread counts come in every extReadEvery and stand over Duomu's;
// what you read in Duomu stays read (InboxConv.ReadBase), and is marked
// read in the app as well when the extension's read-back switch is on.

const (
	extReadBatch          = 200            // chats a read-state poll call
	extReadHotWindow      = 24 * time.Hour // recently active conversations refreshed every pass
	extReadColdPerSync    = 100            // max cold historical chats refreshed per pass (one adapter batch)
	maxDocReadConcurrency = 4              // bounded concurrency for document read-back
)

var (
	extReadEvery                  = 30 * time.Second
	extReadFirst                  = 5 * time.Second // after a start, once it has signed in
	extReadSyncBudget             = 15 * time.Second
	extReadMarkBatch              = 30               // chats per connector.read.mark RPC
	extReadMarkBatchWait          = 25 * time.Second // independent per-batch timeout for connector.read.mark
	extReadStatePostMarkBatchWait = 10 * time.Second // independent per-batch timeout for post-mark MReadState sync
	markReadReconcileTTL          = 90 * time.Second // max age for pending local mark-read reconciliation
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

func pruneReadSyncSeen(m map[string]uint64, present map[string]struct{}) {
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
// Replay gets a bounded sub-budget within extReadSyncBudget when read-state polling is
// enabled so slow replay never starves hot/cold scans; hot and cold batches rotate by
// attempt (including non-timeout RPC errors) while remaining eligible for future retries.
func (r *extRun) syncRead(ctx context.Context) {
	syncCtx, cancel := context.WithTimeout(ctx, extReadSyncBudget)
	defer cancel()

	replayCtx := syncCtx
	var replayCancel context.CancelFunc
	if r.man.has(capRead) {
		replayBudget := extReadSyncBudget / 3
		if replayBudget <= 0 {
			replayBudget = extReadSyncBudget
		}
		replayCtx, replayCancel = context.WithTimeout(syncCtx, replayBudget)
	}
	r.replayInboxItemReads(replayCtx)
	r.replayReadThrough(replayCtx)
	if replayCancel != nil {
		replayCancel()
	}
	if syncCtx.Err() != nil || !r.man.has(capRead) || !r.running() || !r.signedIn() {
		return
	}
	release, ok := r.acquireReadSync(syncCtx)
	if !ok {
		return
	}
	defer release()

	r.readPass++
	pass := r.readPass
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
	if r.readHotSeen == nil {
		r.readHotSeen = make(map[string]uint64, len(hot))
	} else {
		pruneReadSyncSeen(r.readHotSeen, present)
	}
	if r.readColdSeen == nil {
		r.readColdSeen = make(map[string]uint64, len(cold))
	} else {
		pruneReadSyncSeen(r.readColdSeen, present)
	}

	splitCycle := func(chats []string, seenMap map[string]uint64, cycle *uint64) (unseen, seen []string) {
		if *cycle == 0 {
			*cycle = pass
		}
		for _, chat := range chats {
			if seenMap[chat] < *cycle {
				unseen = append(unseen, chat)
			} else {
				seen = append(seen, chat)
			}
		}
		if len(unseen) == 0 {
			*cycle = pass
			unseen = seen
			seen = nil
		}
		sort.SliceStable(unseen, func(i, j int) bool {
			return seenMap[unseen[i]] < seenMap[unseen[j]]
		})
		return unseen, seen
	}

	runCold := func() bool {
		if len(cold) == 0 || syncCtx.Err() != nil {
			return false
		}
		// Refresh least-recently-attempted cold conversations within the current
		// cycle without re-mixing already-attempted (possibly failing) batches
		// ahead of unvisited cold tail chats.
		unseen, _ := splitCycle(cold, r.readColdSeen, &r.readColdCycle)
		slice := unseen
		if len(slice) > extReadColdPerSync {
			slice = slice[:extReadColdPerSync]
		}
		r.readColdDue = false
		r.syncReadBatches(syncCtx, slice, r.readColdSeen, pass, time.Time{})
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
		unseen, seen := splitCycle(hot, r.readHotSeen, &r.readHotCycle)
		completedUnseen := r.syncReadBatches(syncCtx, unseen, r.readHotSeen, pass, stopBefore)
		if completedUnseen && len(seen) > 0 && syncCtx.Err() == nil && (stopBefore.IsZero() || time.Now().Before(stopBefore)) {
			r.readHotCycle = pass
			sort.SliceStable(seen, func(i, j int) bool {
				return r.readHotSeen[seen[i]] < r.readHotSeen[seen[j]]
			})
			r.syncReadBatches(syncCtx, seen, r.readHotSeen, pass, stopBefore)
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

func (r *extRun) syncReadBatches(ctx context.Context, chats []string, trackSeen map[string]uint64, pass uint64, stopBefore time.Time) bool {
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
		err := r.call(ctx, extproto.MReadState, extproto.ReadChats{Contribution: r.man.Contributes.Connector.ID, Chats: part}, &res)
		if trackSeen != nil {
			for _, chat := range part {
				trackSeen[chat] = pass
			}
		}
		if err != nil {
			log.Printf("ext %s: read state: %v", r.man.ID, err)
			return false
		}
		r.h.store.appRead(r.man.ID, res.Chats)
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
	batchWait := extReadStatePostMarkBatchWait
	if batchWait <= 0 {
		batchWait = 10 * time.Second
	}
	for part := range slices.Chunk(chats, extReadBatch) {
		if ctx.Err() != nil {
			return
		}
		batchCtx, cancel := context.WithTimeout(ctx, batchWait)
		var res extproto.ReadStates
		err := r.call(batchCtx, extproto.MReadState, extproto.ReadChats{Contribution: r.man.Contributes.Connector.ID, Chats: part}, &res)
		cancel()
		if err != nil {
			log.Printf("ext %s: read state: %v", r.man.ID, err)
			continue
		}
		r.h.store.appRead(r.man.ID, res.Chats)
	}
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
		next := before
		changed := false
		if cr.Boundary == nil {
			changed = next.appRead(cr.Unread, cr.AtMe)
		} else {
			changed = st.observeMarkReadLocked(&next, cr.Boundary, cr.AtMe)
		}
		changed = changed || next.AtMe != before.AtMe
		if cr.Avatar != "" && cr.Avatar != next.Avatar {
			next.Avatar, changed = cr.Avatar, true
		}
		if cr.Name != "" && cr.Name != next.Name {
			next.Name, changed = cr.Name, true
		}
		if cr.Tags != nil && !slices.Equal(cr.Tags, next.Tags) {
			next.Tags, changed = cr.Tags, true
		}
		if cr.Muted != nil && *cr.Muted != next.Muted {
			next.Muted, changed = *cr.Muted, true
		}
		if cr.Folded != nil && *cr.Folded != next.Folded {
			next.Folded, changed = *cr.Folded, true
		}
		if cr.TopicGroup != nil && *cr.TopicGroup != next.TopicGroup {
			next.TopicGroup, changed = *cr.TopicGroup, true
		}
		if changed {
			if err := st.putConvTxLocked(st.db, &next); err != nil {
				log.Printf("ext: save conversation: %v", err)
				continue
			}
			st.convs[next.ID] = &next
			if larkPendingMaybeDiffers(&before, &next) {
				notify = true
			}
		}
	}
}

type readBackSummary struct {
	Synced  int
	Skipped int
	Failed  map[string]string
}

type pendingDocReadTask struct {
	conv    InboxConv
	pending map[string][]string
}

func (s *Server) inboxReadAll(w http.ResponseWriter, r *http.Request, ids []string, ifCurrentByID map[string]inboxReadPosition) {
	extHost := s.currentExt()
	seen := make(map[string]struct{}, len(ids))
	var docTasks []pendingDocReadTask
	exts := map[string]struct{}{}
	byExtChats := map[string][]string{}
	byExtLocalOnly := map[string][]string{}
	byExtReconcile := map[string][]string{}
	byExtMaxUnread := map[string]map[string]int{}
	byExtTargets := map[string]map[string]extproto.ReadTarget{}
	byExtPending := map[string]map[string]pendingMarkRead{}

	n, skipped, localFailed := 0, 0, 0
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		var ifCurrent *inboxReadPosition
		if pos, ok := ifCurrentByID[id]; ok {
			p := pos
			ifCurrent = &p
		}
		if c, ok := extHost.store.conv(id); ok && c.Kind == "doc" {
			if !extHost.showLarkDoc(c) {
				continue
			}
			pending, err := s.prepareLarkDocRead(c, ifCurrent)
			if err != nil {
				if errors.Is(err, errInboxReadChanged) || errors.Is(err, errInboxAlreadyRead) {
					skipped++
					continue
				}
				log.Printf("inbox: mark document read: %v", err)
				localFailed++
				continue
			}
			n++
			if len(pending) > 0 {
				docTasks = append(docTasks, pendingDocReadTask{conv: c, pending: pending})
			}
			continue
		}
		plan, ok, err := extHost.store.markConvReadIfCurrent(id, ifCurrent)
		if !ok {
			if errors.Is(err, errInboxReadChanged) || errors.Is(err, errInboxAlreadyRead) {
				skipped++
				continue
			}
			localFailed++
			continue
		}
		n++
		if plan.had {
			c := plan.conv
			exts[c.Ext] = struct{}{}
			if plan.localOnly {
				byExtLocalOnly[c.Ext] = append(byExtLocalOnly[c.Ext], c.Chat)
			} else {
				byExtChats[c.Ext] = append(byExtChats[c.Ext], c.Chat)
			}
			if plan.hasMaxUnread {
				if byExtMaxUnread[c.Ext] == nil {
					byExtMaxUnread[c.Ext] = map[string]int{}
				}
				byExtMaxUnread[c.Ext][c.Chat] = plan.maxUnread
			}
			if plan.hasTarget {
				if byExtTargets[c.Ext] == nil {
					byExtTargets[c.Ext] = map[string]extproto.ReadTarget{}
				}
				byExtTargets[c.Ext][c.Chat] = plan.target
			}
			if !plan.pending.at.IsZero() {
				if byExtPending[c.Ext] == nil {
					byExtPending[c.Ext] = map[string]pendingMarkRead{}
				}
				byExtPending[c.Ext][c.Chat] = plan.pending
			}
			if plan.needsReconcile {
				byExtReconcile[c.Ext] = append(byExtReconcile[c.Ext], c.Chat)
			}
		}
	}
	if n > 0 {
		extHost.store.notifyPending()
	}

	// Each document call and each chat batch owns its own per-batch timeout;
	// do not impose a shared cross-batch timeout that truncates later batches.
	syncCtx := r.Context()

	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		synced     int
		localOnly  int
		syncFailed int
	)

	if len(docTasks) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ds, df := s.syncLarkDocsRead(syncCtx, docTasks)
			mu.Lock()
			synced += ds
			syncFailed += df
			mu.Unlock()
		}()
	}

	if len(exts) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ext := range exts {
				pending := byExtPending[ext]
				if run := extHost.readBackRun(ext); run != nil {
					if chats := byExtChats[ext]; len(chats) > 0 {
						res := run.markReadSync(syncCtx, chats, byExtMaxUnread[ext], byExtTargets[ext], pending)
						mu.Lock()
						synced += res.Synced
						localOnly += res.Skipped
						syncFailed += len(res.Failed)
						mu.Unlock()
					}
					if locals := byExtLocalOnly[ext]; len(locals) > 0 {
						mu.Lock()
						localOnly += len(locals)
						mu.Unlock()
						if ext == larkxID {
							run.snapshotMarkReadBoundaries(syncCtx, locals, pending)
						}
					}
					continue
				}
				if ext == larkxID && len(byExtReconcile[ext]) > 0 {
					if run := extHost.run(ext); run != nil {
						run.snapshotMarkReadBoundaries(syncCtx, byExtReconcile[ext], pending)
					} else {
						for _, chat := range byExtReconcile[ext] {
							if p, ok := pending[chat]; ok && !p.hasMaxBadge {
								extHost.store.finishPendingReconcile(convID(ext, chat), p.at)
							}
						}
					}
				}
			}
		}()
	}

	wg.Wait()

	if localFailed > 0 || syncFailed > 0 {
		msg := "部分会话未能完成已读同步。重新打开会话可重试。"
		if syncFailed > 0 {
			msg = fmt.Sprintf("已在 Duomu 标为已读，其中 %d 个未能同步。", syncFailed)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"read":        n,
			"synced":      synced,
			"local_only":  localOnly,
			"sync_failed": syncFailed,
			"error":       msg,
		})
		return
	}
	resp := map[string]int{
		"read":       n,
		"synced":     synced,
		"local_only": localOnly,
	}
	if skipped > 0 {
		resp["skipped"] = skipped
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) syncLarkDocsRead(ctx context.Context, tasks []pendingDocReadTask) (synced, failed int) {
	workers := min(maxDocReadConcurrency, len(tasks))
	if workers <= 1 {
		for _, task := range tasks {
			if err := s.syncLarkDocFeeds(ctx, task.conv, task.pending); err != nil {
				failed++
			} else {
				synced++
			}
		}
		return synced, failed
	}
	ch := make(chan pendingDocReadTask, len(tasks))
	for _, task := range tasks {
		ch <- task
	}
	close(ch)
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range ch {
				err := s.syncLarkDocFeeds(ctx, task.conv, task.pending)
				mu.Lock()
				if err != nil {
					failed++
				} else {
					synced++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return synced, failed
}

// readConvs marks conversations read in Duomu, and in their apps where
// read-back is on. It returns the IDs marked locally and the IDs whose local
// mark failed (missing conversation or storage error).
func (h *extHost) readConvs(ids []string) (marked []string, failed []string) {
	byExt := map[string][]string{}
	byExtMaxUnread := map[string]map[string]int{}
	byExtTargets := map[string]map[string]extproto.ReadTarget{}
	byExtPending := map[string]map[string]pendingMarkRead{}
	for _, id := range ids {
		plan, ok := h.store.markConvRead(id)
		if !ok {
			failed = append(failed, id)
			continue
		}
		marked = append(marked, id)
		if plan.had && !plan.localOnly {
			c := plan.conv
			byExt[c.Ext] = append(byExt[c.Ext], c.Chat)
			if plan.hasMaxUnread {
				if byExtMaxUnread[c.Ext] == nil {
					byExtMaxUnread[c.Ext] = map[string]int{}
				}
				byExtMaxUnread[c.Ext][c.Chat] = plan.maxUnread
			}
			if plan.hasTarget {
				if byExtTargets[c.Ext] == nil {
					byExtTargets[c.Ext] = map[string]extproto.ReadTarget{}
				}
				byExtTargets[c.Ext][c.Chat] = plan.target
			}
			if !plan.pending.at.IsZero() {
				if byExtPending[c.Ext] == nil {
					byExtPending[c.Ext] = map[string]pendingMarkRead{}
				}
				byExtPending[c.Ext][c.Chat] = plan.pending
			}
		} else if plan.had && plan.localOnly && !plan.pending.at.IsZero() {
			h.store.finishPendingReconcile(plan.conv.ID, plan.pending.at)
		}
	}
	for ext, chats := range byExt {
		h.readBackWithPlans(ext, chats, byExtMaxUnread[ext], byExtTargets[ext], byExtPending[ext])
	}
	return marked, failed
}

func (h *extHost) readBackEnabled(ext string) bool {
	m := h.manifest(ext)
	return m != nil && m.readBack(h.setting(ext).Config)
}

func (h *extHost) readBackRun(ext string) *extRun {
	if !h.readBackEnabled(ext) {
		return nil
	}
	return h.run(ext)
}

func (h *extHost) readBack(ext string, chats []string, maxUnread map[string]int) {
	h.readBackWithPlans(ext, chats, maxUnread, nil, nil)
}

func (h *extHost) readBackWithPlans(ext string, chats []string, maxUnread map[string]int, targets map[string]extproto.ReadTarget, pending map[string]pendingMarkRead) {
	if r := h.readBackRun(ext); r != nil {
		go r.markReadSync(context.Background(), chats, maxUnread, targets, pending)
	}
}

func pendingReadThroughBackoff(attempts int) time.Duration {
	switch attempts {
	case 1:
		return 30 * time.Second
	case 2:
		return time.Minute
	case 3:
		return 2 * time.Minute
	case 4:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

func (r *extRun) markReadThrough(c InboxConv) {
	ctx, cancel := context.WithTimeout(context.Background(), extReadMarkBatchWait)
	defer cancel()
	r.markReadThroughCtx(ctx, c)
}

func (r *extRun) acquireReadThrough(convID string) (func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readThroughInflight == nil {
		r.readThroughInflight = map[string]struct{}{}
	}
	if _, busy := r.readThroughInflight[convID]; busy {
		return nil, false
	}
	r.readThroughInflight[convID] = struct{}{}
	return func() {
		r.mu.Lock()
		delete(r.readThroughInflight, convID)
		r.mu.Unlock()
	}, true
}

func (r *extRun) markReadThroughCtx(ctx context.Context, c InboxConv) bool {
	if !r.running() || !r.h.readBackEnabled(r.man.ID) {
		return false
	}
	release, ok := r.acquireReadThrough(c.ID)
	if !ok {
		return false
	}
	defer release()

	sent := false
	for ctx.Err() == nil && r.running() && r.h.readBackEnabled(r.man.ID) {
		cur, found := r.h.store.conv(c.ID)
		if !found {
			cur = c
		}
		pending := cur.PendingReadThrough.trimCaughtUp(cur.ReadSource)
		if pending == nil {
			if cur.PendingReadThrough != nil {
				r.clearPendingReadThrough(cur.ID)
			}
			return sent
		}
		sentIDs := slices.Clone(pending.MessageIDs)
		var err error
		if pending.Position >= 0 {
			err = r.call(ctx, extproto.MReadThrough, extproto.ReadThrough{
				Contribution: r.man.Contributes.Connector.ID,
				Chat:         cur.Chat,
				Account:      pending.Account,
				Position:     pending.Position,
				MessageIDs:   sentIDs,
			}, nil)
		} else {
			err = r.call(ctx, extproto.MReadSeen, extproto.ReadSeen{
				Contribution: r.man.Contributes.Connector.ID,
				Chat:         cur.Chat,
				Account:      pending.Account,
				MessageIDs:   sentIDs,
			}, nil)
		}
		if err != nil {
			log.Printf("ext %s: mark read through chat=%s position=%d ids=%d: %v",
				r.man.ID, cur.Chat, pending.Position, len(sentIDs), err)
			r.notePendingReadThroughFailure(cur.ID, pending.Account)
			return sent
		}
		sent = true
		if !r.settlePendingReadThrough(cur.ID, pending.Account, pending.Position, sentIDs) {
			return true
		}
	}
	return sent
}

func (r *extRun) settlePendingReadThrough(convID, account string, sentPos int64, sentIDs []string) bool {
	sentSet := make(map[string]struct{}, len(sentIDs))
	for _, id := range sentIDs {
		sentSet[id] = struct{}{}
	}
	hasMore := false
	_, _, err := r.h.store.changeConv(convID, func(c *InboxConv) error {
		p := c.PendingReadThrough
		if p == nil || p.Account != account {
			return errInboxReadUnchanged
		}
		var remain []string
		for _, id := range p.MessageIDs {
			if _, ok := sentSet[id]; !ok {
				remain = append(remain, id)
			}
		}
		nextPos := p.Position
		if nextPos <= sentPos {
			nextPos = -1
		}
		if nextPos < 0 && len(remain) == 0 {
			c.PendingReadThrough = nil
			return nil
		}
		p.Position, p.MessageIDs, p.Attempts, p.NextRetryAt = nextPos, remain, 0, time.Time{}
		hasMore = true
		return nil
	})
	if err != nil && !errors.Is(err, errInboxReadUnchanged) {
		log.Printf("ext %s: settle pending read through %s: %v", r.man.ID, convID, err)
	}
	return hasMore
}

func (r *extRun) notePendingReadThroughFailure(convID, account string) {
	now := time.Now()
	_, _, err := r.h.store.changeConv(convID, func(c *InboxConv) error {
		p := c.PendingReadThrough
		if p == nil || p.Account != account {
			return errInboxReadUnchanged
		}
		p.Attempts++
		if p.Attempts >= pendingReadThroughMaxAttempts {
			c.PendingReadThrough = nil
			return nil
		}
		p.NextRetryAt = now.Add(pendingReadThroughBackoff(p.Attempts))
		return nil
	})
	if err != nil && !errors.Is(err, errInboxReadUnchanged) {
		log.Printf("ext %s: record pending read through backoff %s: %v", r.man.ID, convID, err)
	}
}

func (r *extRun) clearPendingReadThrough(convID string) {
	_, _, err := r.h.store.changeConv(convID, func(c *InboxConv) error {
		if c.PendingReadThrough == nil {
			return errInboxReadUnchanged
		}
		c.PendingReadThrough = nil
		return nil
	})
	if err != nil && !errors.Is(err, errInboxReadUnchanged) {
		log.Printf("ext %s: clear pending read through %s: %v", r.man.ID, convID, err)
	}
}

// replayReadThrough retries browse/reply read-through writes that failed or were
// interrupted by a Hub restart/failover. Respects per-chat exponential backoff
// and never sends when read_back is off.
func (r *extRun) replayReadThrough(ctx context.Context) {
	if !r.man.has(capRead) {
		return
	}
	convs := r.h.store.list(r.man.ID)
	enabled := r.h.readBackEnabled(r.man.ID)
	now := time.Now()
	var due []InboxConv
	for _, c := range convs {
		p := c.PendingReadThrough
		if p == nil {
			continue
		}
		expired := (!p.At.IsZero() && now.Sub(p.At) > pendingReadThroughTTL) || p.Attempts >= pendingReadThroughMaxAttempts
		if !enabled || expired || p.trimCaughtUp(c.ReadSource) == nil {
			r.clearPendingReadThrough(c.ID)
			continue
		}
		if !p.NextRetryAt.IsZero() && now.Before(p.NextRetryAt) {
			continue
		}
		due = append(due, c)
	}
	if !enabled || len(due) == 0 || !r.running() || !r.signedIn() {
		return
	}
	for _, c := range due {
		if ctx.Err() != nil || !r.h.readBackEnabled(r.man.ID) {
			return
		}
		r.markReadThroughCtx(ctx, c)
	}
}

// snapshotMarkReadBoundaries pulls read-only boundaries for local-only marks
// (when read-back is off) so the next periodic sync does not resurrect unread.
func (r *extRun) snapshotMarkReadBoundaries(ctx context.Context, chats []string, pending map[string]pendingMarkRead) {
	defer func() {
		for _, chat := range chats {
			if p, ok := pending[chat]; ok && !p.hasMaxBadge {
				r.h.store.finishPendingReconcile(convID(r.man.ID, chat), p.at)
			}
		}
	}()
	if !r.man.has(capRead) || !r.running() || !r.signedIn() || len(chats) == 0 {
		return
	}
	batchWait := min(5*time.Second, extReadMarkBatchWait)
	for part := range slices.Chunk(chats, extReadBatch) {
		if ctx.Err() != nil {
			return
		}
		snapCtx, cancel := context.WithTimeout(ctx, batchWait)
		var res extproto.ReadStates
		err := r.call(snapCtx, extproto.MReadState, extproto.ReadChats{Contribution: r.man.Contributes.Connector.ID, Chats: part}, &res)
		if err != nil {
			cancel()
			log.Printf("ext %s: snapshot read boundaries: %v", r.man.ID, err)
			continue
		}
		for chat, cr := range res.Chats {
			if cr.Boundary == nil {
				continue
			}
			var p *pendingMarkRead
			if v, ok := pending[chat]; ok {
				p = &v
			}
			r.h.store.reconcileMarkRead(r.man.ID, chat, cr.Boundary, cr.AtMe, p)
			if p != nil && !p.hasMaxBadge {
				resolved := r.resolveMarkReadBoundary(snapCtx, chat, cr.Boundary, *p)
				r.h.store.reconcileMarkRead(r.man.ID, chat, nil, nil, &resolved)
			}
		}
		cancel()
	}
}

// markReadSync tells the app in bounded batches where each batch has its own
// independent timeout budget, reconciling returned boundaries immediately so
// skipped or failed chats do not resurrect in Duomu. A failed batch never
// truncates later batches.
func (r *extRun) markReadSync(ctx context.Context, chats []string, maxUnread map[string]int, targets map[string]extproto.ReadTarget, pending map[string]pendingMarkRead) readBackSummary {
	summary := readBackSummary{Failed: map[string]string{}}
	if !r.running() || len(chats) == 0 {
		for _, chat := range chats {
			summary.Failed[chat] = "扩展未运行"
		}
		return summary
	}
	batchSize := extReadMarkBatch
	if batchSize <= 0 {
		batchSize = 30
	}
	var allMarked []string
	for part := range slices.Chunk(chats, batchSize) {
		if ctx.Err() != nil {
			for _, chat := range part {
				summary.Failed[chat] = "同步已取消"
			}
			continue
		}
		var partMax map[string]int
		if len(maxUnread) > 0 {
			for _, chat := range part {
				if n, ok := maxUnread[chat]; ok {
					ensureMap(&partMax)
					partMax[chat] = n
				}
			}
		}
		var partTargets map[string]extproto.ReadTarget
		if len(targets) > 0 {
			for _, chat := range part {
				if tgt, ok := targets[chat]; ok {
					ensureMap(&partTargets)
					partTargets[chat] = tgt
				}
			}
		}
		batchCtx, cancel := context.WithTimeout(ctx, extReadMarkBatchWait)
		var res extproto.ReadMarked
		err := r.call(batchCtx, extproto.MReadMark, extproto.ReadChats{
			Contribution: r.man.Contributes.Connector.ID,
			Chats:        part,
			MaxUnread:    partMax,
			Targets:      partTargets,
		}, &res)
		cancel()
		if err != nil {
			log.Printf("ext %s: mark read batch (%d chats): %v", r.man.ID, len(part), err)
			for _, chat := range part {
				summary.Failed[chat] = err.Error()
			}
			continue
		}
		for chat, b := range res.Boundaries {
			var p *pendingMarkRead
			if v, ok := pending[chat]; ok {
				vCopy := v
				p = &vCopy
			}
			r.h.store.reconcileMarkRead(r.man.ID, chat, b, nil, p)
		}
		summary.Synced += len(res.Marked)
		allMarked = append(allMarked, res.Marked...)
		summary.Skipped += len(res.Skipped)
		for chat, reason := range res.Failed {
			summary.Failed[chat] = reason
		}
		if len(res.Failed) > 0 || len(res.Skipped) > 0 {
			log.Printf("ext %s: marked %d read, %d local-only, %d failed: %v",
				r.man.ID, len(res.Marked), len(res.Skipped), len(res.Failed), res.Failed)
		}
	}
	if len(allMarked) > 0 {
		go r.syncReadChats(context.Background(), allMarked)
	}
	return summary
}
