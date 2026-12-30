package duomu

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Quicker reads that worked are not logged: an open conversation is read every few seconds.
const inboxReadSlow = time.Second

// logInboxRead says where a slow or failed read spent its time: in the
// extension, between it and the hub (relay), or in the hub after the answer.
// It never names the conversation or quotes a message.
func logInboxRead(ext string, older bool, total time.Duration, r inboxRecentResult, outcome string) {
	if outcome == "ok" && total < inboxReadSlow {
		return
	}
	page := "recent"
	if older {
		page = "older"
	}
	extension, relay := "unknown", "unknown" // an extension that failed reports no time of its own
	if r.extension > 0 {
		extension, relay = strconv.FormatInt(r.extension.Milliseconds(), 10), strconv.FormatInt((r.connector-r.extension).Milliseconds(), 10)
	}
	log.Printf("inbox read: ext=%s page=%s outcome=%s total_ms=%d connector_ms=%d extension_ms=%s relay_ms=%s hub_ms=%d",
		ext, page, outcome, total.Milliseconds(), r.connector.Milliseconds(), extension, relay, (total - r.connector).Milliseconds())
}

func inboxReadOutcome(ctx context.Context, err error) string {
	var connectorErr *extproto.Error
	switch {
	case err == nil:
		return "ok"
	case errors.Is(ctx.Err(), context.Canceled):
		return "browser_left"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &connectorErr) && connectorErr.Code != "":
		return connectorErr.Code
	}
	return "error"
}
