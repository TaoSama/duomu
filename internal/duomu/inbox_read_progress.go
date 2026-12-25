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
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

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
			c.ReadThrough, c.ReadTopics, c.ReadBase = nil, nil, 0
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
	c.ReadSource = &merged
	c.AppUnread = inboxSourceUnread(&merged, nil)
	c.applyInboxRead()
	return !sameInboxReadBoundary(have, &merged) || have.SampleSource != merged.SampleSource || c.AppUnread != appUnread ||
		c.Unread != unread || c.ReadBase != base || c.AtMe != atMe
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
	updated, found, err := s.ext.store.changeConv(c.ID, func(current *InboxConv) error {
		// A reused recent window is not a fresh reconciliation of push counts.
		if sameInboxReadBoundary(current.ReadSource, next) || !s.ext.store.observeMarkReadLocked(current, next, nil) {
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
	var body struct {
		ID        string                 `json:"id"`
		MessageID string                 `json:"message_id"`
		Position  extproto.InboxPosition `json:"position"`
	}
	if !decode(w, r, &body) {
		return
	}
	pos := body.Position
	c, found, err := s.ext.store.changeConv(body.ID, func(c *InboxConv) error {
		if c.Ext != larkxID || c.ReadSource == nil || pos.Proof == "" || !hmac.Equal([]byte(pos.Proof), []byte(s.inboxReadProof(*c, body.MessageID, pos))) {
			return errInboxReadProof
		}
		if thread, ok := strings.CutPrefix(pos.Stream, "r:"); ok && larkInboxID.MatchString(thread) {
			if c.advanceCommentRead(pos) {
				return nil
			}
			return errInboxReadUnchanged
		}
		if pos.Stream == c.ReadSource.Stream && (pos.Badge > c.ReadSource.Badge ||
			c.ReadSource.LastPosition != nil && pos.Position > c.ReadSource.Position) && c.advanceInboxRead(pos) {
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
		if err == nil && pos.Stream == "m" && c.ReadSource.Stream == pos.Stream &&
			c.ReadSource.Account != "" && pos.Position > c.ReadSource.Position {
			if run := s.ext.readBackRun(c.Ext); run != nil {
				go run.markReadThrough(c, pos.Position)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"conv": s.convView(c)})
	}
}
