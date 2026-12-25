package duomu

import (
	"context"
	"log"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A first read-state sample has no click-time tail to compare against. Use
// source history to confirm the badge of a message already present at the click.
func (r *extRun) resolveMarkReadBoundary(ctx context.Context, chat string, boundary *extproto.InboxReadBoundary, pending pendingMarkRead) pendingMarkRead {
	if boundary == nil {
		return pending
	}
	if inboxSourceUnread(boundary, nil) == 0 {
		pending.hasMaxBadge = true
		pending.maxBadge = boundary.LastBadge
		pending.account = boundary.Account
		pending.stream = boundary.Stream
		return pending
	}
	if !r.man.has(capInboxRecent) || ctx.Err() != nil {
		return pending
	}
	var recent extproto.InboxRecentResult
	if err := r.call(ctx, extproto.MInboxRecent, extproto.InboxRecentRequest{ChatID: chat}, &recent); err != nil {
		log.Printf("ext %s: resolve click-time read boundary: %v", r.man.ID, err)
		return pending
	}
	if recent.History == nil || recent.History.Read == nil || recent.History.Read.Account != boundary.Account || recent.History.Read.Stream != boundary.Stream {
		return pending
	}
	// Feishu history timestamps have second precision. A message in the same
	// second as the latest local message needs an exact ID match.
	lastSecond := pending.lastAt.Truncate(time.Second)
	for _, msg := range recent.Messages {
		pos := msg.InboxPosition
		at := parseAt(msg.At)
		if msg.ChatID != chat || pos == nil || pos.Stream != boundary.Stream || pos.Badge < 0 || pos.Badge > maxInboxBadge ||
			at.IsZero() || (msg.ID != pending.lastMessage && !at.Before(lastSecond)) {
			continue
		}
		pending.maxBadge = max(pending.maxBadge, pos.Badge)
		pending.hasMaxBadge = true
	}
	if pending.hasMaxBadge {
		pending.account = boundary.Account
		pending.stream = boundary.Stream
	}
	return pending
}
