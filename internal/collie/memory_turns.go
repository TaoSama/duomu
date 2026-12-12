package collie

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type userDeliveryState int

const (
	userDeliveryNone      userDeliveryState = iota // no trigger metadata (e.g. older SQLite entry)
	userDeliveryDelivered                          // confirmed/delivered to router (in-flight or finished Receipt)
	userDeliveryQueued                             // waiting in queue, not yet delivered
	userDeliveryUncertain                          // failed / unknown / interrupted: delivery not confirmed
)

type userDeliveryMeta struct {
	state       userDeliveryState
	batchKey    string
	deliveredAt time.Time
}

type collieReplyTarget int

const (
	collieTargetAdjacency collieReplyTarget = iota
	collieTargetUserEntry
	collieTargetNonHuman
)

type conversationTurn struct {
	Users     []*Entry
	Collie    *Entry
	firstPos  int
	lastPos   int
	refUserID string
}

func normalizeConversationThread(thread string) string {
	thread = strings.TrimSpace(thread)
	if thread == "" {
		return mainThread
	}
	return thread
}

func isConversationEntryForMemory(e *Entry) bool {
	if e == nil || e.Removed || e.Thread == wbAskThread || e.Tone == dreamSkillCard {
		return false
	}
	switch e.Role {
	case "user":
		return humanText(e.Text) != ""
	case "collie":
		return strings.TrimSpace(e.Text) != ""
	default:
		return false
	}
}

// canPairUserWithCollie enforces the shared pairing rule across both in-memory
// grouping and SQLite primary-key quote lookup: only valid non-removed Human
// entries in the same normalized thread may pair with a Collie reply.
func canPairUserWithCollie(u, c *Entry) bool {
	if !isConversationEntryForMemory(u) || u.Role != "user" || c == nil || c.Role != "collie" || c.Tone == dreamSkillCard {
		return false
	}
	return normalizeConversationThread(u.Thread) == normalizeConversationThread(c.Thread)
}

func collieReplyTargetKind(e *Entry) collieReplyTarget {
	if e == nil || e.Re == nil {
		return collieTargetAdjacency
	}
	if strings.TrimSpace(e.Re.Entry) != "" {
		return collieTargetUserEntry
	}
	if strings.TrimSpace(e.Re.Worker) != "" || strings.TrimSpace(e.Re.Who) == "定时" {
		return collieTargetNonHuman
	}
	return collieTargetAdjacency
}

// extractUserDeliveryMeta reads both in-flight Deliveries[routerName] and
// post-finishDeliveryLocked Receipt fields (PaneID, Started, State) so batch
// identity and delivery outcome survive finishDeliveryLocked deleting Deliveries.
func extractUserDeliveryMeta(t *Trigger) userDeliveryMeta {
	if t == nil {
		return userDeliveryMeta{}
	}
	var meta userDeliveryMeta
	attempt, inFlight := t.Deliveries[routerName]
	inFlight = inFlight && !attempt.At.IsZero()
	r := t.Receipt
	hasRouterReceipt := r != nil && (r.Target == "" || r.Target == routerName)

	switch {
	case inFlight:
		meta.batchKey = fmt.Sprintf("%s@%d", attempt.Pane, attempt.At.UnixNano())
		meta.deliveredAt = attempt.At
	case hasRouterReceipt && r.Started != nil && !r.Started.IsZero():
		meta.batchKey = fmt.Sprintf("%s@%d", r.PaneID, r.Started.UnixNano())
		meta.deliveredAt = *r.Started
	}

	if hasRouterReceipt {
		switch r.State {
		case "delivered", "in_session":
			meta.state = userDeliveryDelivered
			return meta
		case "unknown", "failed", "removed", routerInterrupted:
			meta.state = userDeliveryUncertain
			return meta
		}
	}
	switch t.Status {
	case "delivered":
		meta.state = userDeliveryDelivered
	case "failed", "ignored":
		meta.state = userDeliveryUncertain
	case "queued":
		if inFlight {
			meta.state = userDeliveryDelivered
		} else {
			meta.state = userDeliveryQueued
		}
	}
	return meta
}

// snapshotUserDeliveryMetaLocked copies chat trigger delivery batch and state
// keyed by entry ID (and trigger ID). Caller holds sp.mu.
func (sp *Super) snapshotUserDeliveryMetaLocked() (byEntry, byTrigger map[string]userDeliveryMeta) {
	if sp == nil || sp.st == nil || len(sp.st.Triggers) == 0 {
		return nil, nil
	}
	for _, t := range sp.st.Triggers {
		if t == nil || t.Source != "chat" {
			continue
		}
		meta := extractUserDeliveryMeta(t)
		if t.ID != "" {
			if byTrigger == nil {
				byTrigger = map[string]userDeliveryMeta{}
			}
			byTrigger[t.ID] = meta
		}
		eid := t.Ref
		if eid == "" && t.Receipt != nil {
			eid = t.Receipt.EntryID
		}
		if eid != "" {
			if byEntry == nil {
				byEntry = map[string]userDeliveryMeta{}
			}
			byEntry[eid] = meta
		}
	}
	return byEntry, byTrigger
}

func lookupUserMeta(e *Entry, byEntry, byTrigger map[string]userDeliveryMeta) userDeliveryMeta {
	if e == nil {
		return userDeliveryMeta{}
	}
	if e.ID != "" {
		if m, ok := byEntry[e.ID]; ok {
			return m
		}
	}
	if e.TriggerID != "" {
		if m, ok := byTrigger[e.TriggerID]; ok {
			return m
		}
	}
	return userDeliveryMeta{}
}

// assignUserGroups assigns each Human entry to an input group:
//   - Confirmed deliveries with a batchKey group strictly by (thread, batchKey).
//   - Queued entries group contiguously per thread.
//   - Unbatched historical entries (userDeliveryNone) group contiguously per thread.
//   - Uncertain (unknown/failed) entries never merge into delivered/unbatched groups.
func assignUserGroups(entries []*Entry, threads []string, metas []userDeliveryMeta) []int {
	n := len(entries)
	userGroup := make([]int, n)
	batchToGroup := map[string]int{}
	lastUserInThread := map[string]int{}
	nextGroup := 1

	for i, e := range entries {
		th := threads[i]
		if e.Role == "collie" {
			delete(lastUserInThread, th)
			continue
		}
		m := metas[i]
		if m.state == userDeliveryDelivered && m.batchKey != "" {
			key := th + "\x00" + m.batchKey
			if gid, ok := batchToGroup[key]; ok {
				userGroup[i] = gid
			} else {
				gid = nextGroup
				nextGroup++
				batchToGroup[key] = gid
				userGroup[i] = gid
			}
			lastUserInThread[th] = i
			continue
		}
		if prev, ok := lastUserInThread[th]; ok {
			pm := metas[prev]
			sameUnbatched := m.state == userDeliveryNone && pm.state == userDeliveryNone
			sameQueued := m.state == userDeliveryQueued && pm.state == userDeliveryQueued
			if sameUnbatched || sameQueued {
				userGroup[i] = userGroup[prev]
				lastUserInThread[th] = i
				continue
			}
		}
		gid := nextGroup
		nextGroup++
		userGroup[i] = gid
		lastUserInThread[th] = i
	}
	return userGroup
}

// groupConversationTurns pairs chronological conversation entries into turns:
//  1. Explicit Collie Re.Entry pairs with that same-thread Human entry (and its
//     confirmed delivery batch, if any); cross-thread quotes stay separate.
//  2. Collie replies with non-human quotes (worker / timer) stay standalone.
//  3. Unquoted Collie replies pair with the nearest earlier eligible unclaimed
//     same-thread Human batch/burst (skipping queued, unknown/failed, or
//     later-delivered input).
//  4. Remaining unclaimed Human entries collapse by input group into standalone
//     unanswered turns so a multi-bubble burst counts as one turn.
func groupConversationTurns(entries []*Entry, byEntry, byTrigger map[string]userDeliveryMeta) []conversationTurn {
	if len(entries) == 0 {
		return nil
	}
	n := len(entries)
	metas := make([]userDeliveryMeta, n)
	threads := make([]string, n)
	userIdxByID := make(map[string]int, n)
	for i, e := range entries {
		threads[i] = normalizeConversationThread(e.Thread)
		if e.Role == "user" {
			metas[i] = lookupUserMeta(e, byEntry, byTrigger)
			if e.ID != "" {
				userIdxByID[e.ID] = i
			}
		}
	}

	userGroup := assignUserGroups(entries, threads, metas)
	claimed := make([]bool, n)

	claimGroup := func(gid int) ([]*Entry, int) {
		var users []*Entry
		first := -1
		for i, e := range entries {
			if e.Role == "user" && !claimed[i] && userGroup[i] == gid {
				claimed[i] = true
				users = append(users, e)
				if first < 0 {
					first = i
				}
			}
		}
		return users, first
	}

	collieTurns := make([]*conversationTurn, n)
	// Pass 1: Explicit Re.Entry Collie replies claim their same-thread quoted entry first.
	for i, e := range entries {
		if e.Role != "collie" || collieReplyTargetKind(e) != collieTargetUserEntry {
			continue
		}
		refID := strings.TrimSpace(e.Re.Entry)
		t := &conversationTurn{Collie: e, firstPos: i, lastPos: i, refUserID: refID}
		if ui, ok := userIdxByID[refID]; ok && !claimed[ui] && canPairUserWithCollie(entries[ui], e) {
			if metas[ui].state == userDeliveryDelivered && metas[ui].batchKey != "" {
				users, first := claimGroup(userGroup[ui])
				t.Users = users
				if first >= 0 && first < t.firstPos {
					t.firstPos = first
				}
			} else {
				claimed[ui] = true
				t.Users = []*Entry{entries[ui]}
				if ui < t.firstPos {
					t.firstPos = ui
				}
			}
		}
		collieTurns[i] = t
	}

	// Pass 2: Remaining Collie replies (non-human quotes stay standalone;
	// unquoted replies pair by delivery/adjacency in the same thread).
	for i, e := range entries {
		if e.Role != "collie" || collieTurns[i] != nil {
			continue
		}
		t := &conversationTurn{Collie: e, firstPos: i, lastPos: i}
		if collieReplyTargetKind(e) == collieTargetAdjacency {
			th := threads[i]
			for j := i - 1; j >= 0; j-- {
				if threads[j] != th {
					continue
				}
				if entries[j].Role == "collie" {
					break
				}
				if claimed[j] {
					continue
				}
				m := metas[j]
				if m.state == userDeliveryQueued || m.state == userDeliveryUncertain {
					continue
				}
				if !m.deliveredAt.IsZero() && !e.At.IsZero() && m.deliveredAt.After(e.At) {
					continue
				}
				users, first := claimGroup(userGroup[j])
				t.Users = users
				if first >= 0 && first < t.firstPos {
					t.firstPos = first
				}
				break
			}
		}
		collieTurns[i] = t
	}

	var turns []conversationTurn
	for _, t := range collieTurns {
		if t != nil {
			turns = append(turns, *t)
		}
	}

	// Pass 3: Unclaimed Human entries become standalone unanswered turns.
	groupDone := map[int]bool{}
	for i, e := range entries {
		if e.Role != "user" || claimed[i] {
			continue
		}
		gid := userGroup[i]
		if groupDone[gid] {
			continue
		}
		groupDone[gid] = true
		var users []*Entry
		first, last := -1, -1
		for j := i; j < n; j++ {
			if entries[j].Role == "user" && !claimed[j] && userGroup[j] == gid {
				claimed[j] = true
				users = append(users, entries[j])
				if first < 0 {
					first = j
				}
				last = j
			}
		}
		if len(users) > 0 {
			turns = append(turns, conversationTurn{Users: users, firstPos: first, lastPos: last})
		}
	}

	return turns
}

// selectAndOrderTurns keeps the latest maxTurns turns by activity position and
// orders them oldest-first, placing any standalone unanswered Human turn whose
// position fell strictly inside a kept reply turn immediately after that reply.
func selectAndOrderTurns(turns []conversationTurn, maxTurns int) []conversationTurn {
	if len(turns) == 0 || maxTurns <= 0 {
		return nil
	}
	sort.SliceStable(turns, func(i, j int) bool {
		if turns[i].lastPos != turns[j].lastPos {
			return turns[i].lastPos < turns[j].lastPos
		}
		return turns[i].firstPos < turns[j].firstPos
	})
	if len(turns) > maxTurns {
		turns = turns[len(turns)-maxTurns:]
	}
	type orderedTurn struct {
		turn     conversationTurn
		orderPos int
		pending  int
	}
	ord := make([]orderedTurn, len(turns))
	for i, t := range turns {
		o := orderedTurn{turn: t, orderPos: t.lastPos}
		if t.Collie == nil {
			for _, other := range turns {
				if other.Collie != nil && other.firstPos < t.firstPos && t.lastPos < other.lastPos {
					if other.lastPos > o.orderPos {
						o.orderPos = other.lastPos
						o.pending = 1
					}
				}
			}
		}
		ord[i] = o
	}
	sort.SliceStable(ord, func(i, j int) bool {
		if ord[i].orderPos != ord[j].orderPos {
			return ord[i].orderPos < ord[j].orderPos
		}
		if ord[i].pending != ord[j].pending {
			return ord[i].pending < ord[j].pending
		}
		return ord[i].turn.firstPos < ord[j].turn.firstPos
	})
	out := make([]conversationTurn, len(ord))
	for i, o := range ord {
		out[i] = o.turn
	}
	return out
}

// selectTurnDisplayEntries returns up to recentMessageMaxAttachedUsers Human
// entries (preserving an explicitly quoted Re.Entry when present) plus the
// optional Collie reply, in chronological order.
func selectTurnDisplayEntries(t conversationTurn) []*Entry {
	users := t.Users
	if len(users) > recentMessageMaxAttachedUsers {
		refIdx := -1
		if t.refUserID != "" {
			for i, u := range users {
				if u.ID == t.refUserID {
					refIdx = i
					break
				}
			}
		}
		if refIdx >= 0 && refIdx < len(users)-recentMessageMaxAttachedUsers {
			kept := make([]*Entry, 0, recentMessageMaxAttachedUsers)
			kept = append(kept, users[refIdx])
			tailStart := len(users) - (recentMessageMaxAttachedUsers - 1)
			kept = append(kept, users[tailStart:]...)
			users = kept
		} else {
			users = users[len(users)-recentMessageMaxAttachedUsers:]
		}
	}
	out := make([]*Entry, 0, len(users)+1)
	out = append(out, users...)
	if t.Collie != nil {
		out = append(out, t.Collie)
	}
	return out
}
