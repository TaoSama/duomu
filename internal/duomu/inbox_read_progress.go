package duomu

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type pendingReadThrough struct {
	Account     string    `json:"account"`
	Position    int64     `json:"position"`
	MessageIDs  []string  `json:"message_ids,omitempty"`
	At          time.Time `json:"at,omitzero"`
	Attempts    int       `json:"attempts,omitempty"`
	NextRetryAt time.Time `json:"next_retry_at,omitzero"`
}

const (
	pendingReadThroughTTL         = 24 * time.Hour
	pendingReadThroughMaxAttempts = 10
	pendingReadThroughMaxIDs      = 200
)

func (p *pendingReadThrough) clone() *pendingReadThrough {
	if p == nil {
		return nil
	}
	cp := *p
	cp.MessageIDs = slices.Clone(p.MessageIDs)
	return &cp
}

func (p *pendingReadThrough) trimCaughtUp(source *extproto.InboxReadBoundary) *pendingReadThrough {
	if p == nil || source == nil || source.Stream != "m" || source.Account != p.Account {
		return nil
	}
	pos := p.Position
	if pos >= 0 && source.Position >= pos {
		pos = -1
	}
	if pos < 0 && len(p.MessageIDs) == 0 {
		return nil
	}
	if pos == p.Position {
		return p
	}
	cp := p.clone()
	cp.Position = pos
	return cp
}

func sanitizeLarkReadIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if !larkInboxID.MatchString(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	if len(out) > pendingReadThroughMaxIDs {
		dropped := len(out) - pendingReadThroughMaxIDs
		log.Printf("inbox: pending read IDs exceeded %d, dropped %d oldest", pendingReadThroughMaxIDs, dropped)
		out = slices.Clone(out[dropped:])
	}
	return out
}

func mergePendingReadThrough(c *InboxConv, account string, position int64, seenIDs []string, now time.Time) bool {
	if account == "" || (position < 0 && len(seenIDs) == 0) {
		return false
	}
	if c.PendingReadThrough == nil || c.PendingReadThrough.Account != account {
		c.PendingReadThrough = &pendingReadThrough{
			Account:    account,
			Position:   position,
			MessageIDs: slices.Clone(seenIDs),
			At:         now,
		}
		return true
	}
	cur := c.PendingReadThrough
	nextPos := max(cur.Position, position)
	mergedIDs := cur.MessageIDs
	if len(seenIDs) > 0 {
		mergedIDs = sanitizeLarkReadIDs(append(slices.Clone(cur.MessageIDs), seenIDs...))
	}
	if nextPos == cur.Position && slices.Equal(mergedIDs, cur.MessageIDs) {
		return false
	}
	c.PendingReadThrough = &pendingReadThrough{
		Account:    account,
		Position:   nextPos,
		MessageIDs: slices.Clone(mergedIDs),
		At:         now,
	}
	return true
}

var errInboxReadUnchanged = errors.New("inbox read already recorded")
var errInboxReadProof = errors.New("这个阅读位置已失效，请重新打开会话")

const maxInboxBadge = 1<<53 - 1 // retain exact positions in browser numbers

func (c *InboxConv) observeInboxRead(next *extproto.InboxReadBoundary) bool {
	return c.observeInboxReadWithBase(next, true)
}

func (c *InboxConv) observeInboxReadWithBase(next *extproto.InboxReadBoundary, legacyBase bool) bool {
	if c.Ext != larkxID || next == nil || next.Stream != "m" && next.Stream != "t" ||
		next.Position < -1 || next.Position > maxInboxBadge || next.Badge < 0 ||
		next.LastBadge < next.Badge || next.LastBadge > maxInboxBadge ||
		(next.LastPosition != nil && (*next.LastPosition < -1 || *next.LastPosition > maxInboxBadge)) {
		return false
	}
	have, merged := c.ReadSource, *next
	if have != nil {
		if have.SampleSource == next.SampleSource && next.SampledMS > 0 && next.SampledMS < have.SampledMS {
			return false
		}
		if have.Account != next.Account || have.Stream != next.Stream {
			c.ReadThrough, c.ReadTopics, c.ReadBase, c.PendingReadThrough = nil, nil, 0, nil
		} else {
			merged.Position = max(have.Position, next.Position)
			merged.Badge = max(have.Badge, next.Badge)
			// Recall or changed visibility can shrink the tail without undoing a read.
			merged.LastBadge = max(merged.Badge, next.LastBadge)
			if have.SampleSource == next.SampleSource {
				merged.SampledMS = max(have.SampledMS, next.SampledMS)
			}
		}
	} else if legacyBase && c.ReadBase > 0 {
		// Convert a legacy read count once, relative to the source account's badge.
		c.ReadThrough = &extproto.InboxPosition{Stream: next.Stream, Position: -1,
			Badge: min(next.LastBadge, next.Badge+int64(c.ReadBase))}
	}
	appUnread, unread, base, atMe := c.AppUnread, c.Unread, c.ReadBase, c.AtMe
	pendingBefore := c.PendingReadThrough
	c.ReadSource = &merged
	c.PendingReadThrough = c.PendingReadThrough.trimCaughtUp(&merged)
	c.AppUnread = inboxSourceUnread(&merged, nil)
	c.applyInboxRead()
	return !sameInboxReadBoundary(have, &merged) || have.SampleSource != merged.SampleSource || c.AppUnread != appUnread ||
		c.Unread != unread || c.ReadBase != base || c.AtMe != atMe || pendingBefore != c.PendingReadThrough
}

func sameInboxReadBoundary(a, b *extproto.InboxReadBoundary) bool {
	return a != nil && b != nil && a.Account == b.Account && a.Stream == b.Stream &&
		a.Position == b.Position && a.Badge == b.Badge && a.LastBadge == b.LastBadge &&
		(a.LastPosition == nil && b.LastPosition == nil ||
			a.LastPosition != nil && b.LastPosition != nil && *a.LastPosition == *b.LastPosition)
}

func inboxSourceUnread(source *extproto.InboxReadBoundary, through *extproto.InboxPosition) int {
	position, badge := source.Position, source.Badge
	if through != nil && through.Stream == source.Stream {
		position, badge = max(position, through.Position), max(badge, through.Badge)
	}
	unread := max(0, source.LastBadge-badge)
	if source.LastPosition != nil {
		unread = min(unread, max(0, *source.LastPosition-position))
	}
	return int(unread)
}

func (c *InboxConv) applyInboxRead() {
	source := c.ReadSource
	// An acknowledged source position does not cover a push past the latest sample.
	confirmed := inboxSourceUnread(source, nil)
	remaining := inboxSourceUnread(source, c.ReadThrough)
	c.ReadBase = min(c.AppUnread, confirmed-remaining)
	c.Unread = c.AppUnread - c.ReadBase
	if c.Unread == 0 {
		c.AtMe = false
	}
}

func (c *InboxConv) advanceInboxRead(pos extproto.InboxPosition) bool {
	if before := c.ReadThrough; before != nil && before.Stream == pos.Stream && !inboxPositionAfter(pos, *before) {
		return false
	}
	pos.Proof = ""
	c.ReadThrough = &pos
	c.applyInboxRead()
	return true
}

func inboxPositionAfter(pos, before extproto.InboxPosition) bool {
	return pos.Badge > before.Badge || pos.Badge == before.Badge && pos.Position > before.Position
}

func (c *InboxConv) advanceCommentRead(pos extproto.InboxPosition) bool {
	if before, ok := c.ReadTopics[pos.Stream]; ok && !inboxPositionAfter(pos, before) {
		return false
	}
	pos.Proof = ""
	next := make(map[string]extproto.InboxPosition, len(c.ReadTopics)+1)
	maps.Copy(next, c.ReadTopics)
	next[pos.Stream] = pos
	c.ReadTopics = next
	return true
}

func (s *Server) observeInboxRead(c InboxConv, next *extproto.InboxReadBoundary) InboxConv {
	extHost := s.currentExt()
	updated, found, err := extHost.store.changeConv(c.ID, func(current *InboxConv) error {
		// A reused recent window is not a fresh reconciliation of push counts.
		if sameInboxReadBoundary(current.ReadSource, next) || !extHost.store.observeMarkReadLocked(current, next, nil) {
			return errInboxReadUnchanged
		}
		return nil
	})
	if err != nil && !errors.Is(err, errInboxReadUnchanged) {
		log.Printf("inbox: save source read boundary: %v", err)
	}
	if found {
		return updated
	}
	return c
}

func (s *Server) inboxReadProof(c InboxConv, mid string, pos extproto.InboxPosition) string {
	mac := hmac.New(sha256.New, []byte("collie-inbox-read\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %q %d %d %t", c.ID, c.ReadSource.Account, mid, pos.Stream, pos.Position, pos.Badge, pos.Badged)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) signInboxRead(c InboxConv, m *InboxMsg) {
	s.signInboxPosition(c, m, c.ReadSource)
}

func (s *Server) signInboxPosition(c InboxConv, m *InboxMsg, source *extproto.InboxReadBoundary) {
	pos := m.InboxPosition
	if pos == nil || c.ReadSource == nil || source == nil || source.Account != c.ReadSource.Account ||
		pos.Stream != source.Stream || pos.Position < 0 || pos.Position > maxInboxBadge ||
		pos.Badge < 0 || pos.Badge > source.LastBadge {
		return
	}
	copy := *pos
	copy.Proof = s.inboxReadProof(c, m.ID, copy)
	m.InboxPosition = &copy
}

// inboxReadThrough acknowledges a signed position and optionally mirrors it to Feishu.
func (s *Server) inboxReadThrough(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	var body struct {
		ID        string                 `json:"id"`
		MessageID string                 `json:"message_id"`
		Position  extproto.InboxPosition `json:"position"`
		SeenIDs   []string               `json:"seen_ids"`
	}
	if !decode(w, r, &body) {
		return
	}
	pos := body.Position
	seenIDs := sanitizeLarkReadIDs(body.SeenIDs)
	wantReadBack := extHost.readBackEnabled(larkxID)
	shouldSend := false
	c, found, err := extHost.store.changeConv(body.ID, func(c *InboxConv) error {
		if c.Ext != larkxID || c.ReadSource == nil || pos.Proof == "" || !hmac.Equal([]byte(pos.Proof), []byte(s.inboxReadProof(*c, body.MessageID, pos))) {
			return errInboxReadProof
		}
		if thread, ok := strings.CutPrefix(pos.Stream, "r:"); ok && larkInboxID.MatchString(thread) {
			if c.advanceCommentRead(pos) {
				return nil
			}
			return errInboxReadUnchanged
		}
		advanced := pos.Stream == c.ReadSource.Stream && (pos.Badge > c.ReadSource.Badge ||
			c.ReadSource.LastPosition != nil && pos.Position > c.ReadSource.Position) && c.advanceInboxRead(pos)
		writePos := pos.Position
		if writePos <= c.ReadSource.Position {
			writePos = -1
		}
		if wantReadBack && pos.Stream == "m" && c.ReadSource.Stream == "m" && c.ReadSource.Account != "" &&
			(writePos >= 0 && (advanced || c.PendingReadThrough != nil) || len(seenIDs) > 0) {
			merged := mergePendingReadThrough(c, c.ReadSource.Account, writePos, seenIDs, time.Now())
			shouldSend = c.PendingReadThrough != nil
			if merged || advanced {
				return nil
			}
		}
		if advanced {
			return nil
		}
		return errInboxReadUnchanged
	})
	switch {
	case !found:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有这个会话"})
	case errors.Is(err, errInboxReadProof):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil && !errors.Is(err, errInboxReadUnchanged):
		log.Printf("inbox: persist read position: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能保存已读位置"})
	default:
		if shouldSend {
			s.dispatchReadThrough(c)
		}
		writeJSON(w, http.StatusOK, map[string]any{"conv": s.convView(c)})
	}
}

// inboxReadSeen mirrors explicitly viewed peer message IDs to Feishu without
// advancing local unread or Feishu's maxPosition. Separate from read-through
// so an older Hub returns 404 instead of misinterpreting bottom messages as read-all.
func (s *Server) inboxReadSeen(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	var body struct {
		ID        string                 `json:"id"`
		MessageID string                 `json:"message_id"`
		Position  extproto.InboxPosition `json:"position"`
		SeenIDs   []string               `json:"seen_ids"`
	}
	if !decode(w, r, &body) {
		return
	}
	seenIDs := sanitizeLarkReadIDs(body.SeenIDs)
	if len(seenIDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	pos := body.Position
	wantReadBack := extHost.readBackEnabled(larkxID)
	shouldSend := false
	c, found, err := extHost.store.changeConv(body.ID, func(c *InboxConv) error {
		if c.Ext != larkxID || c.ReadSource == nil || pos.Stream != "m" || c.ReadSource.Stream != "m" ||
			pos.Proof == "" || !hmac.Equal([]byte(pos.Proof), []byte(s.inboxReadProof(*c, body.MessageID, pos))) {
			return errInboxReadProof
		}
		if wantReadBack && c.ReadSource.Account != "" {
			changed := mergePendingReadThrough(c, c.ReadSource.Account, -1, seenIDs, time.Now())
			shouldSend = c.PendingReadThrough != nil
			if changed {
				return nil
			}
		}
		return errInboxReadUnchanged
	})
	switch {
	case !found:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有这个会话"})
	case errors.Is(err, errInboxReadProof):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil && !errors.Is(err, errInboxReadUnchanged):
		log.Printf("inbox: persist seen read ids: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能保存已读记录"})
	default:
		if shouldSend {
			s.dispatchReadThrough(c)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Server) dispatchReadThrough(c InboxConv) {
	extHost := s.currentExt()
	if !extHost.readBackEnabled(c.Ext) {
		extHost.store.clearPendingReadThroughExt(c.Ext)
		return
	}
	if c.PendingReadThrough == nil {
		return
	}
	if run := extHost.readBackRun(c.Ext); run != nil {
		go run.markReadThrough(c)
	}
}

// applyInboxReplyRead records read progress strictly for messages visible on
// screen and/or directly replied to, never marking unseen messages as read.
func (s *Server) applyInboxReplyRead(c InboxConv, replyTo, replyMode, readMsgID string, readPos *extproto.InboxPosition, readSeenIDs []string) {
	extHost := s.currentExt()
	if c.Ext != larkxID || c.ReadSource == nil || c.ReadSource.Stream != "m" || c.ReadSource.Account == "" {
		return
	}
	var ids []string
	if len(readSeenIDs) > 0 {
		ids = append(ids, readSeenIDs...)
	}
	if replyMode != "comment" && larkInboxID.MatchString(strings.TrimSpace(replyTo)) {
		ids = append(ids, replyTo)
	}
	seenIDs := sanitizeLarkReadIDs(ids)
	wantReadBack := extHost.readBackEnabled(c.Ext)
	shouldSend := false
	updated, found, err := extHost.store.changeConv(c.ID, func(cur *InboxConv) error {
		if cur.Ext != larkxID || cur.ReadSource == nil || cur.ReadSource.Stream != "m" || cur.ReadSource.Account == "" {
			return errInboxReadUnchanged
		}
		changed := false
		writePos := int64(-1)
		if readPos != nil && readPos.Stream == "m" && readPos.Proof != "" &&
			hmac.Equal([]byte(readPos.Proof), []byte(s.inboxReadProof(*cur, readMsgID, *readPos))) {
			if readPos.Badge > cur.ReadSource.Badge ||
				(cur.ReadSource.LastPosition != nil && readPos.Position > cur.ReadSource.Position) {
				if cur.advanceInboxRead(*readPos) {
					changed = true
				}
			}
			if readPos.Position > cur.ReadSource.Position {
				writePos = readPos.Position
			}
		}
		if wantReadBack && (writePos >= 0 || len(seenIDs) > 0) {
			if mergePendingReadThrough(cur, cur.ReadSource.Account, writePos, seenIDs, time.Now()) {
				changed = true
			}
			if cur.PendingReadThrough != nil {
				shouldSend = true
			}
		}
		if !changed {
			return errInboxReadUnchanged
		}
		return nil
	})
	if err != nil && !errors.Is(err, errInboxReadUnchanged) {
		log.Printf("inbox: persist reply read progress: %v", err)
		return
	}
	if found && shouldSend {
		s.dispatchReadThrough(updated)
	}
}
