package duomu

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const timerHistorySchema = `
CREATE TABLE IF NOT EXISTS timer_runs (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    timer_id             TEXT    NOT NULL,
    trigger_id           TEXT    NOT NULL DEFAULT '',
    fired_at             INTEGER NOT NULL,
    duration_ms          INTEGER NOT NULL DEFAULT 0,
    status               TEXT    NOT NULL,
    summary              TEXT    NOT NULL DEFAULT '',
    error_line           TEXT    NOT NULL DEFAULT '',
    worker_or_thread_ref TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_timer_runs_timer_recent
    ON timer_runs(timer_id, fired_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_timer_runs_trigger
    ON timer_runs(trigger_id) WHERE trigger_id != '';
`

const (
	timerHistoryMaxRuns          = 20
	timerHistoryMaxDays          = 30
	timerHistoryRetention        = timerHistoryMaxDays * 24 * time.Hour
	timerHistoryStaleRunning     = 24 * time.Hour
	timerHistorySummaryMaxRunes  = 200
	timerHistoryErrorMaxRunes    = 240
	timerRunStatusRunning        = "running"
	timerRunStatusOK             = "ok"
	timerRunStatusFailed         = "failed"
	timerRunFallbackSummary      = "已投递并完成本轮处理"
	timerRunStaleSummary         = "执行超时或已中断，未收到完成回执"
	timerRunStaleErrorLine       = "timer run exceeded 24h without completion"
	timerRunWorkerStoppedSummary = "原会话已停止"
)

type TimerRun struct {
	ID                int64  `json:"id"`
	TimerID           string `json:"timer_id"`
	FiredAt           string `json:"fired_at"`
	DurationMS        int64  `json:"duration_ms"`
	Status            string `json:"status"`
	Summary           string `json:"summary"`
	ErrorLine         string `json:"error_line"`
	WorkerOrThreadRef string `json:"worker_or_thread_ref"`
	RefLabel          string `json:"ref_label"`
}

type TimerHistoryRetention struct {
	MaxRuns int `json:"max_runs"`
	MaxDays int `json:"max_days"`
}

type TimerHistoryCounts struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	OK      int `json:"ok"`
	Failed  int `json:"failed"`
}

type TimerHistoryResponse struct {
	TimerID   string                `json:"timer_id"`
	Retention TimerHistoryRetention `json:"retention"`
	Counts    TimerHistoryCounts    `json:"counts"`
	Runs      []TimerRun            `json:"runs"`
}

func timerRunTargetRef(t *Timer) string {
	if t == nil {
		return mainThread
	}
	if target := strings.TrimSpace(t.Target); target != "" {
		return "worker:" + target
	}
	if strings.HasPrefix(t.Thread, extThreadPrefix) {
		return t.Thread
	}
	return mainThread
}

func (sp *Super) timerRunRefLabel(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == mainThread {
		return "Duomu"
	}
	if name, ok := strings.CutPrefix(ref, "worker:"); ok {
		return displayRouterActor(name)
	}
	if conv, ok := strings.CutPrefix(ref, extThreadPrefix); ok {
		if sp != nil && sp.s != nil && sp.s.ext != nil {
			if label := strings.TrimSpace(sp.s.ext.convLabel(conv)); label != "" {
				return label
			}
		}
		return conv
	}
	return ref
}

func compactTimerSummary(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var chosen string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		line = strings.TrimLeft(line, "#>*•- \t")
		line = strings.TrimSpace(line)
		if line != "" {
			chosen = line
			break
		}
	}
	if chosen == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(chosen))
	prevSpace := false
	for _, r := range chosen {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return clipTimerRunes(strings.TrimSpace(b.String()), timerHistorySummaryMaxRunes)
}

func isDecorativeDividerLine(s string) bool {
	hasContent := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasContent = true
			break
		}
	}
	return !hasContent
}

func firstTimerErrorLine(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var fallback string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if fallback == "" {
			fallback = line
		}
		if !isDecorativeDividerLine(line) {
			return clipTimerRunes(line, timerHistoryErrorMaxRunes)
		}
	}
	return clipTimerRunes(fallback, timerHistoryErrorMaxRunes)
}

func clipTimerRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func deleteTimerRunsTx(tx *sql.Tx, timerID string) error {
	if tx == nil || timerID == "" {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM timer_runs WHERE timer_id = ?`, timerID)
	return err
}

func (sp *Super) recordTimerRunStartLocked(t *Timer, tr *Trigger, now time.Time) {
	if sp == nil || sp.db == nil || t == nil || tr == nil {
		return
	}
	if t.DecisionID != "" || t.WakeOn != nil || t.LinkedWatchID != "" {
		return
	}
	if now.IsZero() {
		now = sp.now()
	}
	ref := timerRunTargetRef(t)
	firedUnix := now.Unix()
	cutoffUnix := now.Add(-timerHistoryRetention).Unix()
	tx, err := sp.db.Begin()
	if err != nil {
		log.Printf("timer history: begin insert for %s: %v", t.ID, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`INSERT INTO timer_runs (timer_id, trigger_id, fired_at, duration_ms, status, summary, error_line, worker_or_thread_ref)
		 VALUES (?, ?, ?, 0, ?, '', '', ?)`,
		t.ID, tr.ID, firedUnix, timerRunStatusRunning, ref,
	); err != nil {
		log.Printf("timer history: insert run for %s: %v", t.ID, err)
		return
	}
	if _, err := tx.Exec(
		`DELETE FROM timer_runs
		 WHERE timer_id = ?
		   AND (
		     fired_at < ?
		     OR id NOT IN (
		       SELECT id FROM timer_runs
		       WHERE timer_id = ?
		       ORDER BY fired_at DESC, id DESC
		       LIMIT ?
		     )
		   )`,
		t.ID, cutoffUnix, t.ID, timerHistoryMaxRuns,
	); err != nil {
		log.Printf("timer history: prune runs for %s: %v", t.ID, err)
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("timer history: commit run for %s: %v", t.ID, err)
	}
}

func timerRunDurationMS(firedUnix int64, now time.Time) int64 {
	if firedUnix <= 0 {
		return 0
	}
	d := now.Sub(time.Unix(firedUnix, 0)).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

func (sp *Super) settleTimerRunRowLocked(runID, firedUnix int64, status, summary, errorLine, refOverride string, now time.Time) bool {
	if sp == nil || sp.db == nil || runID <= 0 {
		return false
	}
	if now.IsZero() {
		now = sp.now()
	}
	if status != timerRunStatusOK && status != timerRunStatusFailed {
		return false
	}
	cleanSummary := compactTimerSummary(summary)
	cleanErr := ""
	if status == timerRunStatusFailed {
		cleanErr = firstTimerErrorLine(errorLine)
		if cleanSummary == "" {
			cleanSummary = compactTimerSummary(cleanErr)
		}
	} else if cleanSummary == "" {
		cleanSummary = timerRunFallbackSummary
	}
	durMS := timerRunDurationMS(firedUnix, now)
	var (
		res sql.Result
		err error
	)
	if refOverride != "" {
		res, err = sp.db.Exec(
			`UPDATE timer_runs
			 SET status = ?, duration_ms = ?, summary = ?, error_line = ?, worker_or_thread_ref = ?
			 WHERE id = ? AND status = ?`,
			status, durMS, cleanSummary, cleanErr, refOverride, runID, timerRunStatusRunning,
		)
	} else {
		res, err = sp.db.Exec(
			`UPDATE timer_runs
			 SET status = ?, duration_ms = ?, summary = ?, error_line = ?
			 WHERE id = ? AND status = ?`,
			status, durMS, cleanSummary, cleanErr, runID, timerRunStatusRunning,
		)
	}
	if err != nil {
		log.Printf("timer history: settle run %d: %v", runID, err)
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func (sp *Super) settleTimerRunByTriggerLocked(triggerID, status, summary, errorLine, refOverride string, now time.Time) bool {
	if sp == nil || sp.db == nil || triggerID == "" {
		return false
	}
	triggerID = strings.TrimPrefix(strings.TrimSpace(triggerID), "#")
	if triggerID == "" {
		return false
	}
	var runID, firedUnix int64
	err := sp.db.QueryRow(
		`SELECT id, fired_at FROM timer_runs
		 WHERE trigger_id = ? AND status = ?
		 ORDER BY id DESC LIMIT 1`,
		triggerID, timerRunStatusRunning,
	).Scan(&runID, &firedUnix)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("timer history: lookup trigger %s: %v", triggerID, err)
		}
		return false
	}
	return sp.settleTimerRunRowLocked(runID, firedUnix, status, summary, errorLine, refOverride, now)
}

func (sp *Super) updateTimerRunRefByTriggerLocked(triggerID, ref string) {
	if sp == nil || sp.db == nil || triggerID == "" || ref == "" {
		return
	}
	if _, err := sp.db.Exec(
		`UPDATE timer_runs SET worker_or_thread_ref = ? WHERE trigger_id = ? AND status = ?`,
		ref, triggerID, timerRunStatusRunning,
	); err != nil {
		log.Printf("timer history: update ref for trigger %s: %v", triggerID, err)
	}
}

// triggerDeliveredToWorkerLocked reports whether a timer trigger has already
// left the queued state for workerName, preventing an unrelated earlier turn
// from settling a newly queued timer run before it is delivered.
func (sp *Super) triggerDeliveredToWorkerLocked(triggerID, workerName string) bool {
	if triggerID == "" {
		return true
	}
	tr, err := sp.deliveryTriggerLocked(triggerID)
	if err != nil || tr == nil {
		return true
	}
	if tr.Status != "queued" {
		return true
	}
	for _, target := range tr.Targets {
		if target == workerName {
			return false
		}
	}
	return true
}

func (sp *Super) settleTimerRunForWorkerLocked(workerName, reTriggerID, status, summary, errorLine string, now time.Time) bool {
	if sp == nil || sp.db == nil || workerName == "" {
		return false
	}
	// When the caller explicitly targeted a trigger (--re), settle only that
	// trigger and never fall through to another running timer on this worker.
	if strings.TrimSpace(reTriggerID) != "" {
		return sp.settleTimerRunByTriggerLocked(reTriggerID, status, summary, errorLine, "", now)
	}
	ref := "worker:" + workerName
	rows, err := sp.db.Query(
		`SELECT id, trigger_id, fired_at FROM timer_runs
		 WHERE worker_or_thread_ref = ? AND status = ?
		 ORDER BY fired_at DESC, id DESC`,
		ref, timerRunStatusRunning,
	)
	if err != nil {
		log.Printf("timer history: query running worker %s: %v", workerName, err)
		return false
	}
	type candidate struct {
		id        int64
		triggerID string
		firedAt   int64
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.triggerID, &c.firedAt); err != nil {
			rows.Close()
			return false
		}
		cands = append(cands, c)
	}
	rows.Close()
	for _, c := range cands {
		if !sp.triggerDeliveredToWorkerLocked(c.triggerID, workerName) {
			continue
		}
		if sp.settleTimerRunRowLocked(c.id, c.firedAt, status, summary, errorLine, "", now) {
			return true
		}
	}
	return false
}

func (sp *Super) settleTimerRunForWorker(workerName, reTriggerID, status, summary, errorLine string) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.settleTimerRunForWorkerLocked(workerName, reTriggerID, status, summary, errorLine, sp.now())
}

func (sp *Super) settleTimerRunsForRouterTurnLocked(turn *routerTurn, status, summary, errorLine, refOverride string, now time.Time) {
	if sp == nil || sp.db == nil || turn == nil || len(turn.Triggers) == 0 {
		return
	}
	for _, trigID := range turn.Triggers {
		sp.settleTimerRunByTriggerLocked(trigID, status, summary, errorLine, refOverride, now)
	}
}

func (sp *Super) timerTriggerMatchesThreadLocked(triggerID, replyThread string) bool {
	if sp == nil || sp.db == nil || triggerID == "" {
		return false
	}
	want := strings.TrimSpace(replyThread)
	if want == "" {
		want = mainThread
	}
	tr, err := sp.deliveryTriggerLocked(triggerID)
	if err == nil && tr != nil {
		if tr.Source != "timer" {
			return false
		}
		got := strings.TrimSpace(tr.Thread)
		if got == "" {
			got = mainThread
		}
		return got == want
	}
	var runRef string
	if err := sp.db.QueryRow(
		`SELECT worker_or_thread_ref FROM timer_runs
		 WHERE trigger_id = ? AND status = ?
		 ORDER BY id DESC LIMIT 1`,
		triggerID, timerRunStatusRunning,
	).Scan(&runRef); err != nil {
		return false
	}
	got := strings.TrimSpace(runRef)
	if got == "" {
		got = mainThread
	}
	return got == want
}

func (sp *Super) settleTimerRunOnReply(reTriggerID, thread, status, summary, errorLine string) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	replyThread := strings.TrimSpace(thread)
	if replyThread == "" {
		replyThread = mainThread
	}
	refOverride := ""
	if strings.HasPrefix(replyThread, extThreadPrefix) {
		refOverride = replyThread
	}
	// Explicit --re must never fall through to unrelated timers in routerTurn.
	if strings.TrimSpace(reTriggerID) != "" {
		sp.settleTimerRunByTriggerLocked(reTriggerID, status, summary, errorLine, refOverride, now)
		return
	}
	if sp.routerTurn == nil || len(sp.routerTurn.Triggers) == 0 {
		return
	}
	for _, trigID := range sp.routerTurn.Triggers {
		if !sp.timerTriggerMatchesThreadLocked(trigID, replyThread) {
			continue
		}
		sp.settleTimerRunByTriggerLocked(trigID, status, summary, errorLine, refOverride, now)
	}
}

func (sp *Super) pruneTimerRuns(now time.Time) error {
	if sp == nil || sp.db == nil {
		return nil
	}
	if now.IsZero() {
		now = sp.now()
	}
	cutoffUnix := now.Add(-timerHistoryRetention).Unix()
	staleUnix := now.Add(-timerHistoryStaleRunning).Unix()
	nowUnix := now.Unix()
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM timer_runs WHERE fired_at < ?`, cutoffUnix); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE timer_runs
		 SET status = ?,
		     duration_ms = CASE WHEN ? > fired_at THEN (? - fired_at) * 1000 ELSE duration_ms END,
		     summary = CASE WHEN summary = '' THEN ? ELSE summary END,
		     error_line = CASE WHEN error_line = '' THEN ? ELSE error_line END
		 WHERE status = ? AND fired_at < ?`,
		timerRunStatusFailed, nowUnix, nowUnix, timerRunStaleSummary, timerRunStaleErrorLine, timerRunStatusRunning, staleUnix,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (sp *Super) listTimerHistory(ctx context.Context, timerID, statusFilter string, now time.Time) (*TimerHistoryResponse, error) {
	if sp == nil || sp.db == nil {
		return &TimerHistoryResponse{
			TimerID:   timerID,
			Retention: TimerHistoryRetention{MaxRuns: timerHistoryMaxRuns, MaxDays: timerHistoryMaxDays},
			Runs:      []TimerRun{},
		}, nil
	}
	if now.IsZero() {
		now = sp.now()
	}
	cutoffUnix := now.Add(-timerHistoryRetention).Unix()
	rows, err := sp.db.QueryContext(ctx,
		`SELECT id, timer_id, fired_at, duration_ms, status, summary, error_line, worker_or_thread_ref
		 FROM timer_runs
		 WHERE timer_id = ? AND fired_at >= ?
		 ORDER BY fired_at DESC, id DESC
		 LIMIT ?`,
		timerID, cutoffUnix, timerHistoryMaxRuns,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	resp := &TimerHistoryResponse{
		TimerID:   timerID,
		Retention: TimerHistoryRetention{MaxRuns: timerHistoryMaxRuns, MaxDays: timerHistoryMaxDays},
		Runs:      make([]TimerRun, 0),
	}
	for rows.Next() {
		var (
			run       TimerRun
			firedUnix int64
		)
		if err := rows.Scan(
			&run.ID, &run.TimerID, &firedUnix, &run.DurationMS,
			&run.Status, &run.Summary, &run.ErrorLine, &run.WorkerOrThreadRef,
		); err != nil {
			return nil, err
		}
		resp.Counts.Total++
		switch run.Status {
		case timerRunStatusRunning:
			resp.Counts.Running++
		case timerRunStatusOK:
			resp.Counts.OK++
		case timerRunStatusFailed:
			resp.Counts.Failed++
		}
		if statusFilter != "" && run.Status != statusFilter {
			continue
		}
		run.FiredAt = time.Unix(firedUnix, 0).Format(time.RFC3339)
		resp.Runs = append(resp.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The extension store writes to this same connection while holding its
	// mutex. Return Rows before taking that mutex in the label lookup.
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range resp.Runs {
		resp.Runs[i].RefLabel = sp.timerRunRefLabel(resp.Runs[i].WorkerOrThreadRef)
	}
	return resp, nil
}

func (s *Server) superTimerHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing timer id"})
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	if statusFilter != "" && statusFilter != timerRunStatusRunning && statusFilter != timerRunStatusOK && statusFilter != timerRunStatusFailed {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid status %q", statusFilter)})
		return
	}
	_, watchStatus := s.watchCaller(r)
	sp := s.sup
	sp.mu.Lock()
	var found *Timer
	for _, t := range sp.st.Timers {
		if t.ID == id && t.DecisionID == "" {
			cp := *t
			found = &cp
			break
		}
	}
	sp.mu.Unlock()
	if found == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no timer " + id})
		return
	}
	if isWatchTimer(found) && watchStatus != http.StatusOK {
		writeWatchAuthError(w, watchStatus)
		return
	}
	resp, err := sp.listTimerHistory(r.Context(), id, statusFilter, sp.now())
	if err != nil {
		log.Printf("timer history %s: %v", id, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "读取定时执行历史失败"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
