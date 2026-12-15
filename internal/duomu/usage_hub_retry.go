package duomu

import (
	"context"
	"log"
	"strconv"
	"time"
)

// Rate-limited error logging and per-machine exponential backoff for the usage
// hub's remote node bucket fetches and 7-day backfills.

const (
	// usageErrLogCooldown bounds repeated error logs for the same per-machine
	// or per-query failure key so a persistently broken node/DB cannot flood
	// the hub log once per collection tick.
	usageErrLogCooldown = 5 * time.Minute
	// usageBackfillBackoffBase is the first per-machine backfill retry delay;
	// consecutive failures double it up to usageBackfillBackoffMax.
	usageBackfillBackoffBase = time.Minute
	usageBackfillBackoffMax  = 30 * time.Minute
)

// warnUsageErr logs a repeated failure at most once per usageErrLogCooldown
// per key. The first failure and every cooldown expiry are logged in full.
func (h *usageHub) warnUsageErr(key, format string, args ...any) {
	now := h.now()
	h.mu.Lock()
	if h.lastErrLog == nil {
		h.lastErrLog = map[string]time.Time{}
	}
	if last, ok := h.lastErrLog[key]; ok && now.Sub(last) < usageErrLogCooldown {
		h.mu.Unlock()
		return
	}
	h.lastErrLog[key] = now
	h.mu.Unlock()
	log.Printf(format, args...)
}

// usageBackfillBackoffDelay returns the per-machine exponential backoff after
// the n-th consecutive failed backfill attempt: 1m, 2m, 4m, ... capped at
// usageBackfillBackoffMax.
func usageBackfillBackoffDelay(failures int) time.Duration {
	delay := usageBackfillBackoffBase
	for i := 1; i < failures; i++ {
		delay *= 2
		if delay >= usageBackfillBackoffMax {
			return usageBackfillBackoffMax
		}
	}
	return delay
}

func (h *usageHub) recordBackfillFailure(machineID string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backfillFails == nil {
		h.backfillFails = map[string]int{}
	}
	if h.backfillNotBefore == nil {
		h.backfillNotBefore = map[string]time.Time{}
	}
	fails := h.backfillFails[machineID] + 1
	h.backfillFails[machineID] = fails
	h.backfillNotBefore[machineID] = at.Add(usageBackfillBackoffDelay(fails))
}

func (h *usageHub) recordBackfillSuccess(machineID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.backfillFails, machineID)
	delete(h.backfillNotBefore, machineID)
}

// runBackfill performs one 7-day backfill attempt and updates the per-machine
// backoff state.
func (h *usageHub) runBackfill(ctx context.Context, machineID, key string) {
	defer func() {
		h.mu.Lock()
		delete(h.backfilling, machineID)
		h.mu.Unlock()
	}()

	now := h.now()
	var resp tokenBucketsResponse
	if machineID == "" {
		if h.s == nil || h.s.sysmon == nil || h.s.sysmon.meter == nil {
			return
		}
		resp = h.s.sysmon.meter.backfill(usageBackfillDays, now)
	} else {
		var err error
		resp, err = h.fetchNodeBuckets(ctx, machineID, usageCursor{}, usageBackfillDays)
		if err != nil {
			if ctx.Err() == nil {
				h.warnUsageErr("node-fetch:"+machineID, "usage: backfill %q buckets: %v", machineID, err)
				h.recordBackfillFailure(machineID, h.now())
			}
			return
		}
	}
	if err := h.db.UpsertBackfill(ctx, machineID, resp.Buckets, resp.Dirs); err != nil {
		if ctx.Err() == nil {
			h.warnUsageErr("backfill-db:"+machineID, "usage: backfill %q write: %v", machineID, err)
			h.recordBackfillFailure(machineID, h.now())
		}
		return
	}
	if err := h.db.SetMeta(ctx, key, strconv.FormatInt(now.Unix(), 10)); err != nil {
		if ctx.Err() == nil {
			h.warnUsageErr("backfill-meta-write:"+machineID, "usage: mark backfill %q: %v", machineID, err)
			h.recordBackfillFailure(machineID, h.now())
		}
		return
	}
	h.recordBackfillSuccess(machineID)
}
