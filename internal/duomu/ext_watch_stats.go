package duomu

import (
	"database/sql"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// WatchStats holds the 4 core metrics for a rule or global aggregate.
type WatchStats struct {
	Consumed      int     `json:"consumed"`
	Matched       int     `json:"matched"`
	AutoReplied   int     `json:"auto_replied"`
	ManualReplied int     `json:"manual_replied"`
	SavedPct      float64 `json:"saved_pct"`
}

func (s *WatchStats) computeSavedPct() {
	if s.Consumed <= 0 {
		s.SavedPct = 0
		return
	}
	pct := (1 - float64(s.Matched)/float64(s.Consumed)) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	s.SavedPct = math.Round(pct*10) / 10
}

// WatchHitDetail is one recent hit/skip/error ledger row for UI inspection.
type WatchHitDetail struct {
	RuleID      string `json:"rule_id"`
	MsgKey      string `json:"msg_key"`
	Verdict     string `json:"verdict"` // skip | hit | error
	ReplyKind   string `json:"reply_kind,omitempty"`
	LatencyMs   int64  `json:"latency_ms"`
	Summary     string `json:"summary,omitempty"`
	SourceLabel string `json:"source_label,omitempty"`
	MsgPreview  string `json:"msg_preview,omitempty"`
	TriggerID   string `json:"trigger_id,omitempty"`
	CreatedAt   int64  `json:"created_at"` // unix milliseconds
}

func migrateExtWatchHits(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(ext_watch_hits)`)
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
			cols[name] = true
		}
	}
	rows.Close()

	alters := []struct {
		col string
		sql string
	}{
		{"verdict", `ALTER TABLE ext_watch_hits ADD COLUMN verdict TEXT NOT NULL DEFAULT 'hit'`},
		{"reply_kind", `ALTER TABLE ext_watch_hits ADD COLUMN reply_kind TEXT NOT NULL DEFAULT ''`},
		{"latency_ms", `ALTER TABLE ext_watch_hits ADD COLUMN latency_ms INTEGER NOT NULL DEFAULT 0`},
		{"summary", `ALTER TABLE ext_watch_hits ADD COLUMN summary TEXT NOT NULL DEFAULT ''`},
		{"source_label", `ALTER TABLE ext_watch_hits ADD COLUMN source_label TEXT NOT NULL DEFAULT ''`},
		{"msg_preview", `ALTER TABLE ext_watch_hits ADD COLUMN msg_preview TEXT NOT NULL DEFAULT ''`},
		{"created_at", `ALTER TABLE ext_watch_hits ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0`},
	}
	for _, a := range alters {
		if !cols[a.col] {
			if _, err := db.Exec(a.sql); err != nil {
				return fmt.Errorf("migrate ext_watch_hits.%s: %w", a.col, err)
			}
		}
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_ext_watch_hits_rule_time ON ext_watch_hits(rule_id, created_at)`)
	return err
}

func normalizeStatsWindow(win string) string {
	switch strings.ToLower(strings.TrimSpace(win)) {
	case "today":
		return "today"
	case "all":
		return "all"
	default:
		return "7d"
	}
}

// normalizeHitsWindow defaults to "all" so the hits ledger stays backward
// compatible when no window is supplied.
func normalizeHitsWindow(win string) string {
	switch w := strings.ToLower(strings.TrimSpace(win)); w {
	case "today", "7d", "all":
		return w
	default:
		return "all"
	}
}

func statsWindowCutoffMs(win string, now time.Time) int64 {
	switch normalizeStatsWindow(win) {
	case "today":
		loc := now.Location()
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).UnixMilli()
	case "7d":
		return now.Add(-7 * 24 * time.Hour).UnixMilli()
	default:
		return 0
	}
}

func (sp *Super) watchStatsByWindow(ruleIDs []string, win string) (map[string]WatchStats, WatchStats, error) {
	cutoff := statsWindowCutoffMs(win, sp.now())
	perRule := make(map[string]WatchStats, len(ruleIDs))
	allowed := make(map[string]bool, len(ruleIDs))
	for _, id := range ruleIDs {
		perRule[id] = WatchStats{}
		allowed[id] = true
	}
	var total WatchStats
	if len(ruleIDs) == 0 {
		return perRule, total, nil
	}

	rows, err := sp.db.Query(`
		SELECT rule_id,
			COALESCE(SUM(CASE WHEN verdict IN ('skip','hit') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN verdict = 'hit' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN reply_kind = 'auto' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN reply_kind = 'approved' THEN 1 ELSE 0 END), 0)
		FROM ext_watch_hits
		WHERE CASE WHEN created_at > 0 THEN created_at ELSE at * 1000 END >= ?
		GROUP BY rule_id`, cutoff)
	if err != nil {
		return nil, WatchStats{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st WatchStats
		if err := rows.Scan(&id, &st.Consumed, &st.Matched, &st.AutoReplied, &st.ManualReplied); err != nil {
			return nil, WatchStats{}, err
		}
		if !allowed[id] {
			continue
		}
		st.computeSavedPct()
		perRule[id] = st
		total.Consumed += st.Consumed
		total.Matched += st.Matched
		total.AutoReplied += st.AutoReplied
		total.ManualReplied += st.ManualReplied
	}
	if err := rows.Err(); err != nil {
		return nil, WatchStats{}, err
	}
	total.computeSavedPct()
	return perRule, total, nil
}

func (sp *Super) listWatchHits(ruleID, verdictFilter, window string, limit int) ([]WatchHitDetail, error) {
	if limit <= 0 {
		limit = watchHitsDefaultLimit
	}
	if limit > watchHitsMaxLimit {
		limit = watchHitsMaxLimit
	}
	q := `SELECT rule_id, msg_key, verdict, reply_kind, latency_ms, summary, source_label, msg_preview, trigger_id,
		CASE WHEN created_at > 0 THEN created_at ELSE at * 1000 END AS ts
		FROM ext_watch_hits WHERE rule_id = ? AND verdict != 'pending'`
	args := []any{ruleID}
	switch strings.ToLower(strings.TrimSpace(verdictFilter)) {
	case watchVerdictHit:
		q += ` AND verdict = 'hit'`
	case watchVerdictSkip:
		q += ` AND verdict = 'skip'`
	case watchVerdictError:
		q += ` AND verdict = 'error'`
	}
	if cutoff := statsWindowCutoffMs(normalizeHitsWindow(window), sp.now()); cutoff > 0 {
		q += ` AND CASE WHEN created_at > 0 THEN created_at ELSE at * 1000 END >= ?`
		args = append(args, cutoff)
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := sp.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WatchHitDetail{}
	for rows.Next() {
		var d WatchHitDetail
		if err := rows.Scan(&d.RuleID, &d.MsgKey, &d.Verdict, &d.ReplyKind, &d.LatencyMs, &d.Summary, &d.SourceLabel, &d.MsgPreview, &d.TriggerID, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// recordWatchReplySent atomically transitions a hit row's reply_kind from ""
// to 'auto' or 'approved' after external delivery succeeds. That transition is
// the single reply count used by stats, quotas and the rule's HitCount.
func (sp *Super) recordWatchReplySent(ruleID, msgKey, replyKind string) (bool, error) {
	if ruleID == "" || msgKey == "" {
		return false, nil
	}
	if replyKind != watchReplyKindAuto && replyKind != watchReplyKindApproved {
		return false, fmt.Errorf("invalid watch reply kind %q", replyKind)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := recordWatchReplySentTx(tx, ruleID, msgKey, replyKind)
	if err != nil || !changed {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	go sp.noteWatchReplied()
	return true, nil
}

// recordWatchReplySentTx marks the hit replied and bumps the rule's reply
// counter together. A hit refused earlier by the quota may still be answered
// later, once the quota allows it.
func recordWatchReplySentTx(tx *sql.Tx, ruleID, msgKey, replyKind string) (bool, error) {
	res, err := tx.Exec(`UPDATE ext_watch_hits SET reply_kind = ? WHERE rule_id = ? AND msg_key = ? AND verdict = 'hit' AND reply_kind IN ('', ?)`,
		replyKind, ruleID, msgKey, watchReplyQuotaExceeded)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	_, err = tx.Exec(`INSERT INTO ext_watch_reply_counts(rule_id, n) VALUES(?, 1)
		ON CONFLICT(rule_id) DO UPDATE SET n = n + 1`, ruleID)
	return err == nil, err
}

// reconcileWatchRepliesSent replays the ledger update for watch replies that
// reached sent but whose delivery callback never ran (the hub stopped in
// between). The update is idempotent per hit, so replaying is safe.
func reconcileWatchRepliesSent(db *sql.DB) error {
	var outs []*OutboxItem
	if err := loadRows(db, `SELECT data FROM ext_outbox
		WHERE json_extract(data, '$.watch_rule_id') IS NOT NULL AND state = ?`,
		func(o *OutboxItem) { outs = append(outs, o) }, extproto.DeliverySent); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range outs {
		if o.WatchMsgKey == "" || (o.WatchReplyKind != watchReplyKindAuto && o.WatchReplyKind != watchReplyKindApproved) {
			continue
		}
		if _, err := recordWatchReplySentTx(tx, o.WatchRuleID, o.WatchMsgKey, o.WatchReplyKind); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// recordWatchReplyFailed makes a terminal fixed-reply or reaction failure
// visible in the same hit ledger without overwriting an already-recorded
// success. prefix names the failed action.
func (sp *Super) recordWatchReplyFailed(ruleID, msgKey, prefix, reason string) {
	if ruleID == "" || msgKey == "" {
		return
	}
	summary := clip(oneLine(prefix+strings.TrimSpace(reason)), 200)
	if _, err := sp.db.Exec(`UPDATE ext_watch_hits SET verdict = ?, summary = ? WHERE rule_id = ? AND msg_key = ? AND verdict = 'hit' AND reply_kind = ''`,
		watchVerdictError, summary, ruleID, msgKey); err != nil {
		log.Printf("watch %s: record reply failure: %v", ruleID, err)
	}
}

func updateWatchHitMetadataTx(tx *sql.Tx, ruleID, msgKey string, latencyMs int64, summary string, ev IngressEvent, now time.Time) error {
	srcLabel, preview := watchHitPresentation(ev)
	_, err := tx.Exec(`UPDATE ext_watch_hits SET verdict = ?, latency_ms = ?, summary = ?, source_label = ?, msg_preview = ?, created_at = ? WHERE rule_id = ? AND msg_key = ?`,
		watchVerdictHit, latencyMs, clip(oneLine(summary), 200), srcLabel, clip(oneLine(preview), 240), now.UnixMilli(), ruleID, msgKey)
	return err
}

func (s *Server) superWatchHits(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeWatch(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing watch id"})
		return
	}
	verdict := r.URL.Query().Get("verdict")
	window := r.URL.Query().Get("window")
	limit := watchHitsDefaultLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	hits, err := s.currentSuper().listWatchHits(id, verdict, window, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}
