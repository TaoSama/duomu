package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	// stateAskProbeBudget bounds total wall-clock time spent probing muted
	// blocked panes during a single Server.state() call so slow panes never
	// stall the 1s SSE stream.
	stateAskProbeBudget = 400 * time.Millisecond
	// clearAskProbeBudget bounds total wall-clock time spent verifying live
	// approval fingerprints during a user-initiated clear-pending request.
	clearAskProbeBudget = time.Second
	// askProbeConcurrency caps simultaneous pane.read calls during batch probes.
	askProbeConcurrency = 6
)

var errInboxUndoSkipped = errors.New("inbox undo skipped")

func cloneReadBoundary(b *extproto.InboxReadBoundary) *extproto.InboxReadBoundary {
	if b == nil {
		return nil
	}
	cp := *b
	if b.LastPosition != nil {
		v := *b.LastPosition
		cp.LastPosition = &v
	}
	return &cp
}

func cloneInboxPosition(p *extproto.InboxPosition) *extproto.InboxPosition {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

// readLiveApprovalSig inspects a pane's current visible approval prompt using a
// pure pane.read call (never injects navigation keys or unfolds queued prompts)
// and returns its fingerprint. Returns ("", false) on any read error or when no
// approval dialog is visible.
func (s *Server) readLiveApprovalSig(ctx context.Context, pane string) (string, bool) {
	sig, ok, err := s.readLiveApprovalSigErr(ctx, pane)
	if err != nil {
		return "", false
	}
	return sig, ok
}

func (s *Server) readLiveApprovalSigErr(ctx context.Context, pane string) (string, bool, error) {
	if s == nil || s.herdr == nil || pane == "" {
		return "", false, nil
	}
	r, err := s.herdr.Read(ctx, pane, "detection", "text", 0)
	if err != nil {
		return "", false, err
	}
	a, ok := visibleApproval(r.Text)
	if !ok {
		return "", false, nil
	}
	sig := askSig(a)
	return sig, sig != "", nil
}

// probeLiveApprovalSigs reads live approval fingerprints for panes concurrently
// under one shared totalBudget and bounded concurrency using pure pane.read.
// Panes whose probe fails, times out, or shows no visible approval are omitted
// from the returned map (zero value "").
func (s *Server) probeLiveApprovalSigs(ctx context.Context, panes []string, totalBudget time.Duration) map[string]string {
	if s == nil || s.herdr == nil || len(panes) == 0 {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, totalBudget)
	defer cancel()
	out := make(map[string]string, len(panes))
	if len(panes) == 1 {
		if sig, ok := s.readLiveApprovalSig(probeCtx, panes[0]); ok {
			out[panes[0]] = sig
		}
		return out
	}
	var mu sync.Mutex
	sem := make(chan struct{}, min(len(panes), askProbeConcurrency))
	var wg sync.WaitGroup
	for _, pane := range panes {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-probeCtx.Done():
				return
			}
			if sig, ok := s.readLiveApprovalSig(probeCtx, p); ok {
				mu.Lock()
				out[p] = sig
				mu.Unlock()
			}
		}(pane)
	}
	wg.Wait()
	return out
}

// currentAskSigLocked returns the latest open dialog signature recorded for pane.
func (sp *Super) currentAskSigLocked(pane string) string {
	if last := sp.lastAskLocked(pane); last != nil && last.Ask != nil && last.Ask.Done == nil {
		return last.Ask.Sig
	}
	return ""
}

// isAskMutedLocked reports whether pane's current approval reminder should be
// folded in the UI. Missing or mismatched signatures strictly fail open so fresh
// or unreadable permission prompts are never hidden on screen.
func (sp *Super) isAskMutedLocked(pane, sig string) bool {
	if sp == nil || pane == "" || sig == "" || len(sp.st.MutedAsks) == 0 {
		return false
	}
	m, ok := sp.st.MutedAsks[pane]
	if !ok || m.Sig == "" {
		return false
	}
	return m.Sig == sig
}

// suppressAskNotifyLocked reports whether push/webhook alerts for pane should
// be suppressed. Unlike the UI's strict fail-open check, a transient read error
// (sig == "") must not re-alert an already-muted approval; notifications resume
// only when a different non-empty approval fingerprint is observed (or once the
// mute entry is cleared/pruned).
func (sp *Super) suppressAskNotifyLocked(pane, sig string) bool {
	if sp == nil || pane == "" || len(sp.st.MutedAsks) == 0 {
		return false
	}
	m, ok := sp.st.MutedAsks[pane]
	if !ok || m.Sig == "" {
		return false
	}
	return sig == "" || m.Sig == sig
}

func (sp *Super) clearMutedAskLocked(pane string) bool {
	if sp == nil || pane == "" {
		return false
	}
	pid := panePinID(pane)
	_, hadMute := sp.st.MutedAsks[pane]
	pIdx := slices.Index(sp.st.Pinned, pid)
	hadDef := sp.st.Deferred[pid]
	if !hadMute && pIdx < 0 && !hadDef {
		return false
	}
	delete(sp.st.MutedAsks, pane)
	if pIdx >= 0 {
		sp.st.Pinned = slices.Delete(sp.st.Pinned, pIdx, pIdx+1)
	}
	delete(sp.st.Deferred, pid)
	delete(sp.st.PinAuto, pid)
	sp.changed()
	return true
}

// pruneMutedAsksLocked drops muted entries for panes that left blocked state,
// moved on to a different approval prompt, or lack a valid fingerprint. Remote
// machines that did not answer in this sample (fresh[machine] == false) are
// left untouched.
func (sp *Super) pruneMutedAsksLocked(blockedSigs map[string]string, fresh map[string]bool) bool {
	if sp == nil || len(sp.st.MutedAsks) == 0 {
		return false
	}
	changed := false
	for pane, m := range sp.st.MutedAsks {
		if fresh != nil && !fresh[machineOf(pane)] {
			continue
		}
		sig, stillBlocked := blockedSigs[pane]
		drop := false
		switch {
		case !stillBlocked:
			drop = true
		case m.Sig == "":
			drop = true
		case sig != "" && sig != m.Sig:
			drop = true
		}
		if drop {
			delete(sp.st.MutedAsks, pane)
			pid := panePinID(pane)
			if pIdx := slices.Index(sp.st.Pinned, pid); pIdx >= 0 {
				sp.st.Pinned = slices.Delete(sp.st.Pinned, pIdx, pIdx+1)
			}
			delete(sp.st.Deferred, pid)
			delete(sp.st.PinAuto, pid)
			changed = true
		}
	}
	if changed {
		sp.changed()
	}
	return changed
}

type muteAskTarget struct {
	Pane string `json:"pane"`
	Sig  string `json:"sig,omitempty"`
}

type inboxRestoreItem struct {
	ID          string                      `json:"id"`
	Unread      int                         `json:"unread"`
	AppUnread   int                         `json:"app_unread"`
	AtMe        bool                        `json:"at_me,omitempty"`
	ReadBase    int                         `json:"read_base"`
	ReadSource  *extproto.InboxReadBoundary `json:"read_source,omitempty"`
	ReadThrough *extproto.InboxPosition     `json:"read_through,omitempty"`
}

type clearPendingReq struct {
	PendingIDs []string        `json:"pending_ids"`
	MuteAsks   []muteAskTarget `json:"mute_asks"`
	InboxIDs   []string        `json:"inbox_ids"`
}

type clearPendingResult struct {
	OK              bool `json:"ok"`
	Cleared         int  `json:"cleared"`
	Dismissed       int  `json:"dismissed"`
	Muted           int  `json:"muted"`
	InboxRead       int  `json:"inbox_read"`
	SkippedGone     int  `json:"skipped_gone"`
	SkippedRequired int  `json:"skipped_required"`
	// FailedCount: requested items that errored instead of being cleared or
	// marked read. SyncWarnings: local marks that succeeded while the chat
	// app's read-back could not be confirmed. Neither is ever folded into
	// skipped_gone, so failures can never be misreported as "already handled".
	FailedCount     int                `json:"failed_count"`
	SyncWarnings    []string           `json:"sync_warnings,omitempty"`
	DismissedIDs    []string           `json:"dismissed_ids,omitempty"`
	MutedPanes      []string           `json:"muted_panes,omitempty"`
	InboxRestorable []inboxRestoreItem `json:"inbox_restorable,omitempty"`
	// InboxClearedIDs names the conversations actually marked read, which is
	// the only set the UI may optimistically hide.
	InboxClearedIDs []string `json:"inbox_cleared_ids,omitempty"`
}

// superClearPending clears only the user-selected subset of pending reminders:
//   - pending_ids: marks non-leader --opt/--check items dismissed (never auto-picks)
//   - mute_asks: folds blocked pane approval reminders (NEVER sends keys/text to herdr)
//   - inbox_ids: marks unread external conversations read (NEVER sends external replies)
func (s *Server) superClearPending(w http.ResponseWriter, r *http.Request) {
	var req clearPendingReq
	if !decode(w, r, &req) {
		return
	}
	sp := s.sup

	// Deduplicate requested mute targets and resolve live blocked status / sig
	// outside sp.mu. All herdr calls here are strictly read-only.
	type resolvedMute struct {
		pane  string
		sig   string
		stale bool
	}
	var wantMutes []resolvedMute
	seenPane := map[string]bool{}
	for _, m := range req.MuteAsks {
		pane := strings.TrimSpace(m.Pane)
		if pane == "" || seenPane[pane] {
			continue
		}
		seenPane[pane] = true
		wantMutes = append(wantMutes, resolvedMute{pane: pane, sig: strings.TrimSpace(m.Sig)})
	}

	var liveBlocked map[string]bool
	if len(wantMutes) > 0 && s.herdr != nil {
		st := s.state(r.Context())
		if st.OK {
			liveBlocked = make(map[string]bool, len(st.Agents))
			for _, a := range st.Agents {
				if a.Status == "blocked" {
					liveBlocked[a.PaneID] = true
				}
			}
		}
		// Inspect the live terminal approval via bounded concurrent pure pane.read
		// calls so we strictly bind mutes to the current prompt fingerprint. When
		// live verification fails (read error, timeout, or no visible approval),
		// fail open and skip rather than trusting an unverified client signature
		// or stale Entry.Ask fingerprint.
		var probePanes []string
		for _, m := range wantMutes {
			if liveBlocked == nil || liveBlocked[m.pane] {
				probePanes = append(probePanes, m.pane)
			}
		}
		liveSigs := s.probeLiveApprovalSigs(r.Context(), probePanes, clearAskProbeBudget)
		for i := range wantMutes {
			if liveBlocked != nil && !liveBlocked[wantMutes[i].pane] {
				continue
			}
			liveSig := liveSigs[wantMutes[i].pane]
			if liveSig == "" {
				wantMutes[i].stale = true
				continue
			}
			if wantMutes[i].sig != "" && wantMutes[i].sig != liveSig {
				wantMutes[i].stale = true
				continue
			}
			wantMutes[i].sig = liveSig
		}
	}

	var res clearPendingResult
	sp.mu.Lock()
	now := sp.now()
	activePending := sp.pendingLocked(now)
	pendingByID := make(map[string]PendingItem, len(activePending))
	for _, p := range activePending {
		pendingByID[p.ID] = p
	}

	var toDismiss []string
	seenPending := map[string]bool{}
	for _, rawID := range req.PendingIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenPending[id] {
			continue
		}
		seenPending[id] = true
		p, ok := pendingByID[id]
		if !ok {
			if e, _ := sp.entryLocked(id); e != nil && e.requiresChoice() {
				res.SkippedRequired++
			} else {
				res.SkippedGone++
			}
			continue
		}
		if p.RequireChoice {
			res.SkippedRequired++
			continue
		}
		if sp.st.Dismissed[id] {
			res.SkippedGone++
			continue
		}
		toDismiss = append(toDismiss, id)
	}

	var toMute []resolvedMute
	for _, m := range wantMutes {
		if m.stale {
			res.SkippedGone++
			continue
		}
		blocked := false
		if liveBlocked != nil {
			blocked = liveBlocked[m.pane]
		} else {
			if name := sp.workerByPaneLocked(m.pane); name != "" {
				if w := sp.st.Workers[name]; w != nil && !w.Ended && w.Status == "blocked" {
					blocked = true
				}
			}
		}
		if !blocked {
			res.SkippedGone++
			continue
		}
		if m.sig == "" {
			m.sig = sp.currentAskSigLocked(m.pane)
		}
		// Fail open: never record a mute without a concrete approval signature.
		if m.sig == "" || sp.isAskMutedLocked(m.pane, m.sig) {
			res.SkippedGone++
			continue
		}
		toMute = append(toMute, m)
	}

	if len(toDismiss) > 0 || len(toMute) > 0 {
		muteMap := make(map[string]MutedAsk, len(toMute))
		for _, m := range toMute {
			muteMap[m.pane] = MutedAsk{Sig: m.sig, MutedAt: now}
		}
		if err := sp.commitClearPendingLocked(toDismiss, muteMap, now); err != nil {
			sp.mu.Unlock()
			queuedWriteError(w, err)
			return
		}
		res.Dismissed = len(toDismiss)
		res.DismissedIDs = toDismiss
		res.Muted = len(toMute)
		for _, m := range toMute {
			res.MutedPanes = append(res.MutedPanes, m.pane)
		}
		sp.notifySubscribersLocked()
	}
	sp.mu.Unlock()

	// Process inbox_ids strictly as read-only marking (never sends replies).
	// Only Feishu conversations the two hub-only switches currently expose are
	// admissible; every other external channel or switched-off category is
	// refused and counted, never silently dropped or misreported as gone.
	seenInbox := map[string]bool{}
	var chatsToRead []string
	restorableByID := map[string]inboxRestoreItem{}
	for _, rawID := range req.InboxIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenInbox[id] {
			continue
		}
		seenInbox[id] = true
		if s.ext == nil || s.ext.store == nil {
			res.FailedCount++
			continue
		}
		c, ok := s.ext.store.conv(id)
		if !ok || !s.ext.larkPendingClearable(c) {
			res.FailedCount++
			continue
		}
		if c.Kind == "doc" {
			if err := s.markLarkDocRead(r.Context(), c, nil); err != nil {
				log.Printf("clear-pending: mark document %s read: %v", id, err)
				if errors.Is(err, errLarkDocReadSync) {
					// The local mark landed; only the chat app's read-back
					// confirmation is still pending, so surface a warning
					// while counting the local clear.
					res.InboxRead++
					res.InboxClearedIDs = append(res.InboxClearedIDs, id)
					res.SyncWarnings = append(res.SyncWarnings, id)
					continue
				}
				res.FailedCount++
				continue
			}
			res.InboxRead++
			res.InboxClearedIDs = append(res.InboxClearedIDs, id)
			continue
		}
		chatsToRead = append(chatsToRead, id)
		restorableByID[id] = inboxRestoreItem{
			ID:          c.ID,
			Unread:      c.Unread,
			AppUnread:   c.AppUnread,
			AtMe:        c.AtMe,
			ReadBase:    c.ReadBase,
			ReadSource:  cloneReadBoundary(c.ReadSource),
			ReadThrough: cloneInboxPosition(c.ReadThrough),
		}
	}
	if len(chatsToRead) > 0 {
		marked, failed := s.ext.readConvs(chatsToRead)
		res.InboxRead += len(marked)
		res.FailedCount += len(failed)
		for _, id := range marked {
			res.InboxClearedIDs = append(res.InboxClearedIDs, id)
			if item, ok := restorableByID[id]; ok {
				res.InboxRestorable = append(res.InboxRestorable, item)
			}
		}
	}
	if res.InboxRead > 0 {
		s.ext.store.notifyPending()
	}

	res.OK = true
	res.Cleared = res.Dismissed + res.Muted + res.InboxRead
	if len(res.SyncWarnings) > 0 {
		sort.Strings(res.SyncWarnings)
	}
	writeJSON(w, http.StatusOK, res)
}

func (sp *Super) applyClearedAutoPickChangesLocked(changes *autoPickChanges, dropped map[string]*Entry) {
	sp.applyAutoPickChangesLocked(changes)
	if changes == nil {
		return
	}
	for _, entry := range changes.Entries {
		if _, ok := dropped[entry.ID]; ok {
			dropped[entry.ID] = entry
		}
	}
}

func (sp *Super) commitClearPendingLocked(dismissIDs []string, addMuted map[string]MutedAsk, now time.Time) error {
	autoChanges := sp.autoPickBatchCancellationChangesLocked(dismissIDs, "bulk-dismiss", now)
	nextDismissed := make(map[string]bool, len(sp.st.Dismissed)+len(dismissIDs))
	for k, on := range sp.st.Dismissed {
		if on {
			nextDismissed[k] = true
		}
	}
	for _, id := range dismissIDs {
		nextDismissed[id] = true
	}

	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks)+len(addMuted))
	for pane, m := range sp.st.MutedAsks {
		nextMuted[pane] = m
	}
	for pane, m := range addMuted {
		nextMuted[pane] = m
	}

	dismissSet := make(map[string]bool, len(dismissIDs))
	for _, id := range dismissIDs {
		dismissSet[id] = true
	}
	nextHeld, dropHeld := sp.nextHeldLocked(now, nextDismissed, sp.peekHeldEntryLocked)
	var droppedCleared map[string]*Entry
	for _, dropID := range dropHeld {
		if !dismissSet[dropID] {
			continue
		}
		if e := sp.peekHeldEntryLocked(dropID); e != nil {
			if droppedCleared == nil {
				droppedCleared = map[string]*Entry{}
			}
			droppedCleared[dropID] = e
		}
	}

	closedTopics := sp.batchDismissClosesTopicsLocked(nextDismissed, dismissIDs, now)
	if sp.db == nil {
		sp.st.Dismissed = nextDismissed
		sp.st.Held = nextHeld
		sp.st.MutedAsks = nextMuted
		sp.applyClearedAutoPickChangesLocked(autoChanges, droppedCleared)
		for _, dropID := range dropHeld {
			delete(sp.heldCache, dropID)
		}
		sp.rememberClearedHeldLocked(droppedCleared)
		for _, topic := range closedTopics {
			sp.recordTopicDoneAtLocked(topic, now)
		}
		sp.changed()
		return nil
	}

	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return err
	}
	var nextTopicDone map[string]time.Time
	if len(closedTopics) > 0 {
		nextTopicDone = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		topicChanged := false
		for _, topic := range closedTopics {
			if now.After(nextTopicDone[topic]) {
				nextTopicDone[topic] = now
				topicChanged = true
			}
		}
		if topicChanged {
			nextTopicDone = pruneTopicTimeMap(nextTopicDone, keepTopicChatAt)
			b, err := json.Marshal(nextTopicDone)
			if err != nil {
				return err
			}
			if extraKV == nil {
				extraKV = map[string]string{}
			}
			extraKV[topicDoneAtKVKey] = string(b)
		} else {
			nextTopicDone = nil
		}
	}

	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	nextState.MutedAsks = nextMuted
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes, autoChanges); err != nil {
		return err
	}
	sp.st.Dismissed = nextDismissed
	sp.st.Held = nextHeld
	sp.st.MutedAsks = nextMuted
	sp.applyClearedAutoPickChangesLocked(autoChanges, droppedCleared)
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	sp.rememberClearedHeldLocked(droppedCleared)
	sp.applyCommittedTopicChatLocked(stagedChat)
	if nextTopicDone != nil {
		sp.topicDoneAt = nextTopicDone
		sp.topicDoneDirty = false
	}
	sp.markTopicMetaSavedLocked(extraKV)
	sp.st.trim()
	sp.pruneSearchHashesLocked()
	sp.dirty, sp.deletedTimers = false, nil
	return nil
}

// batchDismissClosesTopicsLocked returns every topic whose last open pending
// item is dismissed by this batch (with no running worker in that topic).
func (sp *Super) batchDismissClosesTopicsLocked(nextDismissed map[string]bool, dismissIDs []string, now time.Time) []string {
	if len(dismissIDs) == 0 || now.IsZero() {
		return nil
	}
	candidates := map[string]bool{}
	for _, id := range dismissIDs {
		prompt := sp.memEntryLocked(id)
		if prompt == nil {
			prompt = sp.peekHeldEntryLocked(id)
		}
		if prompt == nil || prompt.Removed || prompt.Topic == "" || !isMainThread(prompt.Thread) {
			continue
		}
		if len(cleanOptions(prompt.Options)) == 0 && !prompt.Check {
			continue
		}
		candidates[prompt.Topic] = true
	}
	if len(candidates) == 0 {
		return nil
	}
	for _, w := range sp.st.Workers {
		if w.Topic != "" && workerRunning(w) {
			delete(candidates, w.Topic)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for i, e := range sp.st.Entries {
		if !sp.waitsLocked(i, now) {
			continue
		}
		seen[e.ID] = true
		if !nextDismissed[e.ID] && !e.Removed && isMainThread(e.Thread) && e.Topic != "" {
			delete(candidates, e.Topic)
		}
	}
	if len(sp.st.Held) > 0 && len(candidates) > 0 {
		quoted := sp.quotesLocked()
		for _, id := range sp.st.Held {
			if seen[id] || nextDismissed[id] {
				continue
			}
			e := sp.peekHeldEntryLocked(id)
			if e != nil && sp.heldWaitsLocked(e, now, quoted) && !e.Removed && isMainThread(e.Thread) && e.Topic != "" {
				delete(candidates, e.Topic)
			}
		}
	}
	out := make([]string, 0, len(candidates))
	for topic := range candidates {
		out = append(out, topic)
	}
	sort.Strings(out)
	return out
}

// superUnmuteAsk restores a folded approval reminder for one blocked pane.
func (s *Server) superUnmuteAsk(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pane string `json:"pane"`
	}
	if !decode(w, r, &body) {
		return
	}
	pane := strings.TrimSpace(body.Pane)
	if pane == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "pane is required"})
		return
	}
	sp := s.sup
	sp.mu.Lock()
	if _, ok := sp.st.MutedAsks[pane]; !ok {
		sp.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unmuted": false})
		return
	}
	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks))
	for k, v := range sp.st.MutedAsks {
		if k != pane {
			nextMuted[k] = v
		}
	}
	if err := sp.commitMutedAsksLocked(nextMuted); err != nil {
		sp.mu.Unlock()
		queuedWriteError(w, err)
		return
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unmuted": true})
}

func (sp *Super) commitMutedAsksLocked(nextMuted map[string]MutedAsk) error {
	nextPinned := make([]string, 0, len(sp.st.Pinned))
	nextDeferred := make(map[string]bool, len(sp.st.Deferred))
	for k, on := range sp.st.Deferred {
		if on {
			nextDeferred[k] = true
		}
	}
	nextPinAuto := make(map[string]bool, len(sp.st.PinAuto))
	for k, on := range sp.st.PinAuto {
		if on {
			nextPinAuto[k] = true
		}
	}
	for _, id := range sp.st.Pinned {
		if strings.HasPrefix(id, panePinPrefix) {
			pane := strings.TrimPrefix(id, panePinPrefix)
			if ma, ok := nextMuted[pane]; !ok || !ma.Deferred || ma.Sig == "" {
				delete(nextDeferred, id)
				delete(nextPinAuto, id)
				continue
			}
		}
		nextPinned = append(nextPinned, id)
	}
	if sp.db == nil {
		sp.st.MutedAsks = nextMuted
		sp.st.Pinned = nextPinned
		sp.st.Deferred = nextDeferred
		sp.st.PinAuto = nextPinAuto
		sp.changed()
		return nil
	}
	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return err
	}
	nextState := *sp.st
	nextState.MutedAsks = nextMuted
	nextState.Pinned = nextPinned
	nextState.Deferred = nextDeferred
	nextState.PinAuto = nextPinAuto
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return err
	}
	sp.st.MutedAsks = nextMuted
	sp.st.Pinned = nextPinned
	sp.st.Deferred = nextDeferred
	sp.st.PinAuto = nextPinAuto
	sp.applyCommittedTopicChatLocked(stagedChat)
	sp.markTopicMetaSavedLocked(extraKV)
	sp.dirty, sp.deletedTimers = false, nil
	return nil
}

// rememberClearedHeldLocked retains a bounded snapshot of held entries dropped
// during bulk clear so an immediate undo can restore them even when the entry
// only lived in heldCache.
func (sp *Super) rememberClearedHeldLocked(entries map[string]*Entry) {
	if len(entries) == 0 {
		return
	}
	if sp.clearedHeld == nil {
		sp.clearedHeld = map[string]*Entry{}
	}
	for id, e := range entries {
		if e != nil {
			sp.clearedHeld[id] = e
		}
	}
	for len(sp.clearedHeld) > maxHeld {
		var oldestID string
		var oldestAt time.Time
		for id, e := range sp.clearedHeld {
			if oldestID == "" || e.At.Before(oldestAt) {
				oldestID, oldestAt = id, e.At
			}
		}
		delete(sp.clearedHeld, oldestID)
	}
}

// superRestorePending undoes a recent clear-pending action for the supplied
// dismissed entries, muted panes, and local unread conversations.
func (s *Server) superRestorePending(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PendingIDs  []string           `json:"pending_ids"`
		UnmutePanes []string           `json:"unmute_panes"`
		Inbox       []inboxRestoreItem `json:"inbox"`
	}
	if !decode(w, r, &req) {
		return
	}
	sp := s.sup
	restored := 0
	skipped := 0

	sp.mu.Lock()
	now := sp.now()
	quoted := sp.quotesLocked()
	nextDismissed := make(map[string]bool, len(sp.st.Dismissed))
	for k, on := range sp.st.Dismissed {
		if on {
			nextDismissed[k] = true
		}
	}
	nextMuted := make(map[string]MutedAsk, len(sp.st.MutedAsks))
	for k, v := range sp.st.MutedAsks {
		nextMuted[k] = v
	}
	reopenTopics := map[string]bool{}
	var restoreHeldIDs []string
	restoreCache := map[string]*Entry{}
	stateChanged := false

	seenPending := map[string]bool{}
	for _, rawID := range req.PendingIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenPending[id] {
			continue
		}
		seenPending[id] = true
		if !nextDismissed[id] {
			skipped++
			continue
		}
		e, idx := sp.entryLocked(id)
		if e == nil {
			e = sp.clearedHeld[id]
		}
		delete(nextDismissed, id)
		switch {
		case idx >= 0 && sp.waitsWithDismissedLocked(idx, now, nextDismissed):
			stateChanged = true
			restored++
			if e.Topic != "" {
				reopenTopics[e.Topic] = true
			}
		case idx < 0 && askEntry(e) && sp.heldWaitsWithDismissedLocked(e, now, quoted, nextDismissed):
			stateChanged = true
			restored++
			restoreHeldIDs = append(restoreHeldIDs, id)
			restoreCache[id] = e
			if e.Topic != "" {
				reopenTopics[e.Topic] = true
			}
		default:
			nextDismissed[id] = true
			skipped++
		}
	}
	seenPane := map[string]bool{}
	for _, rawPane := range req.UnmutePanes {
		pane := strings.TrimSpace(rawPane)
		if pane == "" || seenPane[pane] {
			continue
		}
		seenPane[pane] = true
		if _, ok := nextMuted[pane]; ok {
			delete(nextMuted, pane)
			stateChanged = true
			restored++
		} else {
			skipped++
		}
	}

	if stateChanged {
		nextHeld, dropHeld := sp.nextHeldLocked(now, nextDismissed, sp.peekHeldEntryLocked)
		for _, id := range restoreHeldIDs {
			if !slices.Contains(nextHeld, id) {
				nextHeld = append(nextHeld, id)
			}
		}
		if n := len(nextHeld); n > maxHeld {
			dropHeld = append(dropHeld, nextHeld[:n-maxHeld]...)
			nextHeld = nextHeld[n-maxHeld:]
		}
		if err := sp.commitRestorePendingLocked(nextDismissed, nextHeld, dropHeld, restoreCache, nextMuted, reopenTopics); err != nil {
			sp.mu.Unlock()
			queuedWriteError(w, err)
			return
		}
		sp.notifySubscribersLocked()
	}
	sp.mu.Unlock()

	inboxRestored := 0
	if s.ext != nil && s.ext.store != nil {
		for _, item := range req.Inbox {
			if item.ID == "" || item.Unread <= 0 {
				continue
			}
			_, ok, err := s.ext.store.changeConv(item.ID, func(c *InboxConv) error {
				if c.Unread > 0 || c.Kind == "doc" || c.Muted {
					return errInboxUndoSkipped
				}
				if c.ReadSource != nil {
					if item.ReadSource == nil || !sameInboxReadBoundary(c.ReadSource, item.ReadSource) || c.AppUnread != item.AppUnread {
						return errInboxUndoSkipped
					}
					next := *c
					next.ReadThrough = cloneInboxPosition(item.ReadThrough)
					next.applyInboxRead()
					if next.Unread <= 0 || next.Unread != next.AppUnread-next.ReadBase {
						return errInboxUndoSkipped
					}
					next.AtMe = item.AtMe
					*c = next
					return nil
				}
				if item.ReadSource != nil {
					return errInboxUndoSkipped
				}
				if c.AppUnread != item.AppUnread || item.ReadBase < 0 || item.ReadBase >= c.AppUnread || c.AppUnread-item.ReadBase != item.Unread {
					return errInboxUndoSkipped
				}
				c.ReadBase = item.ReadBase
				c.Unread = c.AppUnread - c.ReadBase
				c.AtMe = item.AtMe
				return nil
			})
			if ok && err == nil {
				inboxRestored++
				restored++
			} else {
				skipped++
			}
		}
	}
	if inboxRestored > 0 {
		sp.mu.Lock()
		sp.notifySubscribersLocked()
		sp.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restored": restored, "skipped": skipped})
}

func (sp *Super) commitRestorePendingLocked(nextDismissed map[string]bool, nextHeld, dropHeld []string, restoreCache map[string]*Entry, nextMuted map[string]MutedAsk, reopenTopics map[string]bool) error {
	if sp.db == nil {
		sp.st.Dismissed = nextDismissed
		sp.st.Held = nextHeld
		sp.st.MutedAsks = nextMuted
		for _, dropID := range dropHeld {
			if _, keep := restoreCache[dropID]; !keep {
				delete(sp.heldCache, dropID)
			}
		}
		if len(restoreCache) > 0 {
			for id, e := range restoreCache {
				sp.cacheHeldEntryLocked(id, e)
				delete(sp.clearedHeld, id)
			}
		}
		for topic := range reopenTopics {
			sp.clearTopicDoneAtLocked(topic)
		}
		sp.changed()
		return nil
	}
	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return err
	}
	var nextTopicDone map[string]time.Time
	if len(reopenTopics) > 0 && len(sp.topicDoneAt) > 0 {
		nextTopicDone = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		changed := false
		for topic := range reopenTopics {
			if _, ok := nextTopicDone[topic]; ok {
				delete(nextTopicDone, topic)
				changed = true
			}
		}
		if changed {
			b, err := json.Marshal(nextTopicDone)
			if err != nil {
				return err
			}
			if extraKV == nil {
				extraKV = map[string]string{}
			}
			extraKV[topicDoneAtKVKey] = string(b)
		} else {
			nextTopicDone = nil
		}
	}
	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	nextState.MutedAsks = nextMuted
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return err
	}
	sp.st.Dismissed = nextDismissed
	sp.st.Held = nextHeld
	sp.st.MutedAsks = nextMuted
	for _, dropID := range dropHeld {
		if _, keep := restoreCache[dropID]; !keep {
			delete(sp.heldCache, dropID)
		}
	}
	if len(restoreCache) > 0 {
		for id, e := range restoreCache {
			sp.cacheHeldEntryLocked(id, e)
			delete(sp.clearedHeld, id)
		}
	}
	sp.applyCommittedTopicChatLocked(stagedChat)
	if nextTopicDone != nil {
		sp.topicDoneAt = nextTopicDone
		sp.topicDoneDirty = false
	}
	sp.markTopicMetaSavedLocked(extraKV)
	sp.dirty, sp.deletedTimers = false, nil
	return nil
}
