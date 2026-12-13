package collie

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

const (
	watchQuotaDefaultWindow = 24 * time.Hour
	// Replies are counted from the outbox, which keeps finished sends this long.
	watchQuotaMaxWindow = outboxKeep
	// A deferred reply still unsent after this long is given up: it no longer
	// answers the message in time, and it must not hold the quota forever.
	watchDeferredGiveUp = 24 * time.Hour
)

// WatchQuotaPolicy caps the replies one rule may send in a rolling window.
// Max 0 means unlimited. Only replies that actually go out count: a merged
// batch answered once counts once, and a match left unanswered counts zero.
type WatchQuotaPolicy struct {
	Max    int    `json:"max,omitempty"`
	Window string `json:"window,omitempty"`
}

func parseWatchQuotaWindow(raw string) (time.Duration, error) {
	return parseWholeSeconds(raw, watchQuotaDefaultWindow, time.Second, watchQuotaMaxWindow, "额度窗口必须是 1 秒到 7 天之间的整数秒")
}

func normalizeWatchQuota(q *WatchQuotaPolicy) error {
	if q.Max < 0 {
		return fmt.Errorf("回复额度不能为负数")
	}
	if q.Max == 0 {
		*q = WatchQuotaPolicy{}
		return nil
	}
	window, err := parseWatchQuotaWindow(q.Window)
	if err != nil {
		return err
	}
	q.Window = formatWholeSeconds(window)
	return nil
}

func formatWatchQuotaWindow(d time.Duration) string {
	s := int64(d / time.Second)
	switch {
	case s%86400 == 0:
		return fmt.Sprintf("%d 天", s/86400)
	case s%3600 == 0:
		return fmt.Sprintf("%d 小时", s/3600)
	case s%60 == 0:
		return fmt.Sprintf("%d 分钟", s/60)
	default:
		return fmt.Sprintf("%d 秒", s)
	}
}

// watchQuotaExceededTx counts the rule's replies from the outbox: sends still
// queued or deferred always count, sent and uncertain ones count by the time
// they finished, failed and expired ones never count. Callers run it in the
// transaction that adds the next send, under sp.mu, so the count and the new
// row cannot race. It returns the ledger note when the next reply would
// exceed the limit.
func watchQuotaExceededTx(tx *sql.Tx, rule *ExtWatchRule, now time.Time) (string, error) {
	if rule.WakePolicy == nil || rule.WakePolicy.Quota.Max <= 0 {
		return "", nil
	}
	q := rule.WakePolicy.Quota
	window, err := parseWatchQuotaWindow(q.Window)
	if err != nil {
		return "", err
	}
	var replies int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ext_outbox
		WHERE json_extract(data, '$.watch_rule_id') = ? AND (state IN (?, ?)
			OR (state IN (?, ?) AND unixepoch(data->>'done_at') >= ?))`,
		rule.ID, outPending, extproto.DeliveryDeferred, extproto.DeliverySent, extproto.DeliveryUncertain,
		now.Add(-window).Unix()).Scan(&replies); err != nil {
		return "", err
	}
	if replies < q.Max {
		return "", nil
	}
	return fmt.Sprintf("已达回复额度（%s内最多 %d 次），未执行", formatWatchQuotaWindow(window), q.Max), nil
}

// markWatchQuotaExceededTx records quota-skipped hits so the ledger shows the
// limit instead of a reply that never comes. An empty note keeps the hit's
// summary, for a send refused now that may still go out once the quota allows.
func markWatchQuotaExceededTx(tx *sql.Tx, ruleID, note string, msgKeys ...string) error {
	args := []any{watchReplyQuotaExceeded, clip(oneLine(note), 200), ruleID}
	for _, key := range msgKeys {
		args = append(args, key)
	}
	_, err := tx.Exec(`UPDATE ext_watch_hits SET reply_kind = ?, summary = COALESCE(NULLIF(?, ''), summary)
		WHERE rule_id = ? AND reply_kind = '' AND msg_key IN (?`+strings.Repeat(",?", len(msgKeys)-1)+`)`, args...)
	return err
}

// watchReplyCounts reads the durable per-rule reply counters that back a
// message-reply rule's HitCount.
func watchReplyCounts(q rowQuerier) (map[string]int, error) {
	rows, err := q.Query(`SELECT rule_id, n FROM ext_watch_reply_counts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}

// applyWatchReplyCountsLocked mirrors the durable reply counters into the
// rules' HitCount. The counter row is written with the reply ledger, so a
// crash can lose neither; this only refreshes memory.
func (sp *Super) applyWatchReplyCountsLocked() {
	counts, err := watchReplyCounts(sp.db)
	if err != nil {
		log.Printf("watch: read reply counts: %v", err)
		return
	}
	for i, r := range sp.watches {
		if isV7SemanticRule(r) && r.HitCount != counts[r.ID] {
			cp := r.clone()
			cp.HitCount = counts[r.ID]
			sp.watches[i] = cp
		}
	}
}

// noteWatchReplied refreshes HitCount after a recorded reply. It runs on its
// own goroutine because delivery callbacks may hold extension locks that
// sp.mu holders also take.
func (sp *Super) noteWatchReplied() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.applyWatchReplyCountsLocked()
	sp.changed()
}
