package duomu

import (
	"log"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// pendingMarkRead pins a single click. Accepted snapshots and live pushes are
// conversation state, independent of which request is still in flight.
type pendingMarkRead struct {
	seq         uint64
	at          time.Time
	lastAt      time.Time
	lastMessage string
	reconciling bool
	firstTail   *int64 // anchor for pushes from older connectors without positions
	hasMaxBadge bool
	maxBadge    int64
	account     string
	stream      string
}

type inboxReadPush struct {
	seq         uint64
	arrived     time.Time
	position    *extproto.InboxPosition
	legacyBadge int64
	atMe        bool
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

func (c *InboxConv) noteIncomingUnread(in incomingMsg) {
	if c.Ext != larkxID || c.Kind == "doc" {
		return
	}
	now := time.Now()
	first := 0
	for first < len(c.readPushes) && now.Sub(c.readPushes[first].arrived) >= extFresh {
		first++
	}
	if first > 0 {
		// Limit the backlog if the connector stops returning snapshots.
		c.readPushes = append([]inboxReadPush(nil), c.readPushes[first:]...)
	}
	c.readPushSeq++
	c.readPushes = append(c.readPushes, inboxReadPush{
		seq: c.readPushSeq, arrived: now, position: in.LarkMessage.InboxPosition, legacyBadge: -1, atMe: in.AtMe,
	})
}

func (c *InboxConv) restoreInboxReadPushes(atMe bool) {
	c.readPushThrough = 0
	c.AtMe, c.sourceAtMe = atMe, atMe
}

func (st *extStore) clearPendingRead(id string) {
	st.mu.Lock()
	delete(st.pendingRead, id)
	st.mu.Unlock()
}

// legacyPushBadge estimates an unpositioned push relative to the click.
// A click confirmed by history supersedes the initial estimate.
func (p pendingMarkRead) legacyPushBadge(seq uint64) (int64, bool) {
	if p.hasMaxBadge {
		return p.maxBadge + int64(seq) - int64(p.seq), true
	}
	if p.firstTail != nil {
		return *p.firstTail + int64(seq) - int64(p.seq), true
	}
	return 0, false
}

func (p inboxReadPush) inSource(source *extproto.InboxReadBoundary) bool {
	return p.position != nil && p.position.Stream == source.Stream && p.position.Position >= 0 && p.position.Position <= maxInboxBadge
}

// positionCovered compares the push's own position with the source's tail.
func (p inboxReadPush) positionCovered(source *extproto.InboxReadBoundary) (covered, known bool) {
	if !p.inSource(source) {
		return false, false
	}
	if source.LastPosition != nil {
		return p.position.Position <= max(*source.LastPosition, source.Position), true
	}
	if p.position.Badge >= 0 && p.position.Badge <= maxInboxBadge {
		return p.position.Badge <= source.LastBadge, true
	}
	return false, false
}

// countedInSource: a read of the chat has already counted the message at pos,
// which the live push brings only now.
func (c *InboxConv) countedInSource(pos *extproto.InboxPosition, account string) bool {
	// The status names the account as region:user, a read of the chat as user.
	user := account[strings.LastIndex(account, ":")+1:]
	if c.Ext != larkxID || c.ReadSource == nil || user == "" || c.ReadSource.Account != user {
		return false
	}
	covered, _ := inboxReadPush{position: pos}.positionCovered(c.ReadSource)
	return covered
}

// unreadAt: pos is past what was read in Feishu and in Duomu.
func (c *InboxConv) unreadAt(pos extproto.InboxPosition) bool {
	through := c.ReadThrough
	return pos.Position > c.ReadSource.Position &&
		(through == nil || through.Stream != pos.Stream || pos.Position > through.Position && pos.Badge > through.Badge)
}

func (p inboxReadPush) coveredBy(source *extproto.InboxReadBoundary, pending pendingMarkRead) bool {
	if covered, known := p.positionCovered(source); known {
		return covered
	}
	// An estimated badge can stay beyond the native tail indefinitely, for
	// example when a topic reply did not advance the conversation stream.
	if time.Since(p.arrived) >= markReadReconcileTTL {
		return true
	}
	if p.legacyBadge >= 0 {
		return p.legacyBadge <= source.LastBadge
	}
	badge, ok := pending.legacyPushBadge(p.seq)
	return !ok || badge <= source.LastBadge
}

func (c *InboxConv) applyReadSnapshot(pending pendingMarkRead) {
	source := c.ReadSource
	if pending.hasMaxBadge {
		c.advanceInboxRead(extproto.InboxPosition{Stream: source.Stream, Position: -1, Badge: min(source.LastBadge, pending.maxBadge)})
	}
	remaining := inboxSourceUnread(source, c.ReadThrough)
	if remaining == 0 {
		c.sourceAtMe = false
	}
	atMe := c.sourceAtMe
	var uncovered []inboxReadPush
	for _, push := range c.readPushes {
		if push.coveredBy(source, pending) {
			continue
		}
		if !push.inSource(source) && push.legacyBadge < 0 {
			if badge, ok := pending.legacyPushBadge(push.seq); ok {
				push.legacyBadge = badge
			}
		}
		uncovered = append(uncovered, push)
		if push.seq > c.readPushThrough {
			remaining++
			atMe = atMe || push.atMe
		}
	}
	c.readPushes = uncovered
	c.AppUnread = inboxSourceUnread(source, nil) + len(uncovered)
	c.Unread, c.AtMe = remaining, atMe
	c.ReadBase = c.AppUnread - c.Unread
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
			c.applyReadSnapshot(cur)
			changed = inboxReadProjectionChanged(before, c)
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
	plan, ok, _ := st.markConvReadIfCurrent(id, nil)
	return plan, ok
}

// markConvReadIfCurrent marks one conversation read when its current unread
// state still matches ifCurrent (if provided), ensuring delayed batch commits
// never swallow messages that arrived after the user clicked.
func (st *extStore) markConvReadIfCurrent(id string, ifCurrent *inboxReadPosition) (markReadPlan, bool, error) {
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
		return markReadPlan{}, false, nil
	}
	if ifCurrent != nil {
		sameTime := current.LastAt.Equal(ifCurrent.LastAt)
		if sameTime && current.Unread == 0 && current.AppUnread <= ifCurrent.AppUnread {
			return markReadPlan{conv: *current}, false, errInboxAlreadyRead
		}
		if !sameTime || current.Unread != ifCurrent.Unread || current.AppUnread != ifCurrent.AppUnread {
			return markReadPlan{conv: *current}, false, errInboxReadChanged
		}
	}
	before := *current
	c := before
	had := c.Unread > 0 || c.AppUnread > 0
	plan := markReadPlan{had: had}
	if had && c.Ext == larkxID && c.Kind != "doc" {
		plan.pending = pendingMarkRead{at: time.Now(), seq: c.readPushSeq}
		if source := c.ReadSource; source != nil {
			confirmed := inboxSourceUnread(source, nil)
			previous, hadPrevious := st.activeMarkReadLocked(c.ID)
			maxBadge, missing, maxPos, unpositioned := c.clickReadTail(previous)
			plan.hasMaxUnread = true
			plan.maxUnread = confirmed + missing
			legacyMissing := false
			if !hadPrevious && len(c.readPushes) == 0 {
				// Persisted legacy conversations can have provisional counts from before restart.
				missing = max(0, c.AppUnread-confirmed)
				maxBadge = min(maxInboxBadge, maxBadge+int64(missing))
				plan.maxUnread = c.AppUnread
				legacyMissing = missing > 0
			}
			if source.Stream == "m" {
				plan.hasTarget = true
				plan.target = extproto.ReadTarget{Account: source.Account, MaxBadge: &maxBadge}
				if !legacyMissing && unpositioned == 0 && maxPos != nil {
					pos := *maxPos
					plan.target.Position = &pos
				}
			}
			plan.needsReconcile = missing > 0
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
		return markReadPlan{conv: before}, false, err
	}
	st.convs[c.ID] = &c
	plan.conv = c
	if !plan.pending.at.IsZero() {
		ensureMap(&st.pendingRead)
		st.pendingRead[c.ID] = plan.pending
	} else {
		delete(st.pendingRead, c.ID)
	}
	notify = larkPendingMaybeDiffers(&before, &c)
	return plan, true, nil
}

// clickReadTail uses the accepted source and the live pushes it has yet to
// account for. The displayed count can lag both while history is in flight.
func (c *InboxConv) clickReadTail(previous pendingMarkRead) (badge int64, missing int, maxPos *int64, unpositioned int) {
	source := c.ReadSource
	badge = source.LastBadge
	if source.LastPosition != nil {
		p := *source.LastPosition
		maxPos = &p
	}
	for _, push := range c.readPushes {
		if (push.inSource(source) || push.legacyBadge >= 0 || !previous.at.IsZero()) && push.coveredBy(source, previous) {
			continue
		}
		missing++
		if push.inSource(source) {
			if push.position.Badge >= 0 && push.position.Badge <= maxInboxBadge {
				badge = max(badge, push.position.Badge)
			}
			if maxPos != nil && push.position.Position > *maxPos {
				p := push.position.Position
				maxPos = &p
			}
		} else {
			unpositioned++
		}
	}
	return min(maxInboxBadge, max(badge, source.LastBadge+int64(unpositioned))), missing, maxPos, unpositioned
}

func (st *extStore) activeMarkReadLocked(id string) (pendingMarkRead, bool) {
	pending, ok := st.pendingRead[id]
	if ok && time.Since(pending.at) > markReadReconcileTTL {
		delete(st.pendingRead, id)
		ok = false
	}
	return pending, ok
}

func (st *extStore) observeMarkReadLocked(c *InboxConv, boundary *extproto.InboxReadBoundary, atMe *bool) bool {
	pending, active := st.activeMarkReadLocked(c.ID)
	before := *c
	c.observeInboxReadWithBase(boundary, !active)
	if c.ReadSource == before.ReadSource {
		return false
	}
	source := c.ReadSource
	if before.ReadSource != nil && (before.ReadSource.Account != source.Account || before.ReadSource.Stream != source.Stream) {
		c.readPushes, c.sourceAtMe = nil, false
		delete(st.pendingRead, c.ID)
		pending = pendingMarkRead{}
	}
	if atMe != nil {
		c.sourceAtMe = *atMe
	}
	if inboxSourceUnread(source, nil) == 0 {
		c.sourceAtMe = false
	}
	if pending.reconciling {
		if pending.firstTail == nil {
			pending.firstTail = &source.LastBadge
			st.pendingRead[c.ID] = pending
		}
		// History must confirm the click before the source can move the display.
		c.AppUnread, c.ReadBase, c.Unread, c.AtMe = before.AppUnread, before.ReadBase, before.Unread, before.AtMe
	} else {
		st.applyMarkReadSnapshotLocked(c, pending)
	}
	return !sameInboxReadBoundary(before.ReadSource, source) || before.ReadSource.SampleSource != source.SampleSource ||
		inboxReadProjectionChanged(before, c)
}

func inboxReadProjectionChanged(before InboxConv, c *InboxConv) bool {
	return c.Unread != before.Unread || c.AppUnread != before.AppUnread || c.ReadBase != before.ReadBase ||
		c.AtMe != before.AtMe || !sameInboxPosition(c.ReadThrough, before.ReadThrough)
}

func (st *extStore) applyMarkReadSnapshotLocked(c *InboxConv, pending pendingMarkRead) {
	c.applyReadSnapshot(pending)
	if !pending.at.IsZero() && !pending.hasMaxBadge {
		delete(st.pendingRead, c.ID)
	}
	if pending.hasMaxBadge && c.readPushSeq > pending.seq && len(c.readPushes) == 0 && c.ReadSource.LastBadge >= pending.maxBadge {
		delete(st.pendingRead, c.ID)
	}
}

// reconcileMarkRead applies a sample, or confirms the click after history
// returns. Only the current click may advance its local read watermark.
func (st *extStore) reconcileMarkRead(ext, chat string, boundary *extproto.InboxReadBoundary, atMe *bool, pending *pendingMarkRead) {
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
	before := *c
	if pending != nil {
		cur, ok := st.activeMarkReadLocked(c.ID)
		if !ok || cur.at != pending.at {
			return
		}
		if boundary == nil && pending.hasMaxBadge && !cur.hasMaxBadge && c.ReadSource != nil &&
			c.ReadSource.Account == pending.account && c.ReadSource.Stream == pending.stream {
			cur.hasMaxBadge, cur.maxBadge, cur.reconciling = true, pending.maxBadge, false
			cur.account, cur.stream = pending.account, pending.stream
			st.pendingRead[c.ID] = cur
			st.applyMarkReadSnapshotLocked(c, cur)
		}
	}
	if st.observeMarkReadLocked(c, boundary, atMe) || inboxReadProjectionChanged(before, c) {
		st.putConvLocked(c)
		notify = larkPendingMaybeDiffers(&before, c)
	}
}
