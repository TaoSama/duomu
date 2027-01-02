package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	activityLogRetention  = 30 * 24 * time.Hour
	activityLogMaxRows    = 5000
	activityLogFoldWindow = time.Hour
	autoApproveText       = "自动同意权限申请"
	autoSkipText          = "自动跳过 CLI 升级"
	historicalAutoSQL     = "(data->>'text' LIKE '" + autoApproveText + "（%' OR data->>'text' LIKE '" + autoSkipText + "（%')"
)

type ActivityLog struct {
	ID          string            `json:"id"`
	At          time.Time         `json:"at"`
	FirstAt     time.Time         `json:"first_at"`
	Category    string            `json:"category"`
	Kind        string            `json:"kind"`
	Severity    string            `json:"severity"`
	Machine     string            `json:"machine"`
	Session     string            `json:"session"`
	Summary     string            `json:"summary"`
	Detail      map[string]string `json:"detail,omitempty"`
	Surfaced    string            `json:"surfaced"`
	DedupKey    string            `json:"-"`
	MergedCount int               `json:"merged_count"`
	RefID       string            `json:"ref_id,omitempty"`
}

type ActivityLogInput struct {
	At       time.Time
	Category string
	Kind     string
	Severity string
	Machine  string
	Session  string
	Summary  string
	Detail   map[string]string
	Surfaced string
	DedupKey string
	RefID    string
}

type ActivityLogQuery struct {
	Category string
	Machine  string
	Search   string
	Before   string
	Limit    int
	Days     int
}

type ActivityLogPage struct {
	Items      []ActivityLog  `json:"items"`
	Counts     map[string]int `json:"counts"`
	Machines   []string       `json:"machines"`
	NextBefore string         `json:"next_before,omitempty"`
}

const activityLogSchema = `
CREATE TABLE IF NOT EXISTS activity_logs (
	id TEXT PRIMARY KEY, at INTEGER NOT NULL, first_at INTEGER NOT NULL,
	category TEXT NOT NULL, kind TEXT NOT NULL, severity TEXT NOT NULL DEFAULT '',
	machine TEXT NOT NULL DEFAULT '', session TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL, detail_json TEXT NOT NULL DEFAULT '{}',
	surfaced TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT '',
	merged_count INTEGER NOT NULL DEFAULT 1, ref_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_activity_logs_at ON activity_logs(at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_activity_logs_cat_at ON activity_logs(category, at DESC);
CREATE INDEX IF NOT EXISTS idx_activity_logs_dedup ON activity_logs(dedup_key, at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_activity_logs_ref
	ON activity_logs(category, ref_id) WHERE ref_id != '';
`

func migrateActivityOnlyTriggers(db *sql.DB) error {
	_, err := db.Exec(`UPDATE triggers SET data=json_set(data,'$.activity_only',1)
		WHERE source='system' AND status='delivered'
		  AND ` + historicalAutoSQL + `
		  AND COALESCE(data->>'activity_only',0)!=1`)
	return err
}

func (sp *Super) recordActivityLog(in ActivityLogInput) error {
	if sp == nil || sp.db == nil {
		return fmt.Errorf("activity log store is unavailable")
	}
	if in.At.IsZero() {
		in.At = sp.now()
	}
	if in.Category != "alert" && in.Category != "saved" && in.Category != "auto" {
		return fmt.Errorf("invalid activity log category %q", in.Category)
	}
	if strings.TrimSpace(in.Kind) == "" || strings.TrimSpace(in.Summary) == "" {
		return fmt.Errorf("activity log kind and summary are required")
	}
	in.Machine = orStr(in.Machine, "hub")
	detail, err := json.Marshal(in.Detail)
	if err != nil {
		return fmt.Errorf("encode activity log detail: %w", err)
	}
	ctx := context.Background()
	if in.DedupKey != "" {
		return sp.recordDedupActivityLog(ctx, in, detail)
	}
	return sp.insertActivityLog(ctx, in, detail)
}

// mergeActivitySurfaced keeps an already-upgraded routing marker when a folded
// follow-up only carries a low-level trace wording, so a repeated raw event can
// never downgrade a record that was promoted to the main status bar.
func mergeActivitySurfaced(current, next string) string {
	if strings.Contains(current, "已升级") && strings.HasPrefix(strings.TrimSpace(next), "仅留痕") {
		return current
	}
	return next
}

func (sp *Super) recordDedupActivityLog(ctx context.Context, in ActivityLogInput, detail []byte) (retErr error) {
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
				retErr = errors.Join(retErr, err)
			}
		}
	}()
	var id string
	var count int
	var surfaced string
	err = tx.QueryRowContext(ctx, `SELECT id,merged_count,surfaced FROM activity_logs
		WHERE dedup_key=? AND at>=? ORDER BY at DESC,id DESC LIMIT 1`,
		in.DedupKey, in.At.Add(-activityLogFoldWindow).Unix()).Scan(&id, &count, &surfaced)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE activity_logs SET at=?,category=?,kind=?,severity=?,
			machine=?,session=?,summary=?,detail_json=?,surfaced=?,merged_count=? WHERE id=?`,
			in.At.Unix(), in.Category, in.Kind, in.Severity, in.Machine, in.Session,
			in.Summary, string(detail), mergeActivitySurfaced(surfaced, in.Surfaced), count+1, id)
		if err != nil {
			return err
		}
	} else {
		id = "al_" + uuid4()
		if err := sp.insertActivityLogTx(ctx, tx, id, in, detail); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	sp.activityLogChanged()
	return nil
}

func (sp *Super) insertActivityLog(ctx context.Context, in ActivityLogInput, detail []byte) error {
	id := "al_" + uuid4()
	if _, err := sp.db.ExecContext(ctx, activityLogInsertSQL,
		id, in.At.Unix(), in.At.Unix(), in.Category, in.Kind, in.Severity, in.Machine,
		in.Session, in.Summary, string(detail), in.Surfaced, in.DedupKey, in.RefID); err != nil {
		return err
	}
	sp.activityLogChanged()
	return nil
}

const activityLogInsertSQL = `INSERT INTO activity_logs
	(id,at,first_at,category,kind,severity,machine,session,summary,detail_json,surfaced,dedup_key,merged_count,ref_id)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,1,?)
	ON CONFLICT(category,ref_id) WHERE ref_id!='' DO UPDATE SET
	at=excluded.at,kind=excluded.kind,severity=excluded.severity,machine=excluded.machine,
	session=excluded.session,summary=excluded.summary,detail_json=excluded.detail_json,
	surfaced=CASE WHEN instr(activity_logs.surfaced,'已升级')>0 AND TRIM(excluded.surfaced) LIKE '仅留痕%'
		THEN activity_logs.surfaced ELSE excluded.surfaced END,
	dedup_key=excluded.dedup_key`

func (sp *Super) insertActivityLogTx(ctx context.Context, tx *sql.Tx, id string, in ActivityLogInput, detail []byte) error {
	return writeActivityLogTx(ctx, tx, id, in, detail)
}

func writeActivityLogTx(ctx context.Context, tx *sql.Tx, id string, in ActivityLogInput, detail []byte) error {
	_, err := tx.ExecContext(ctx, activityLogInsertSQL,
		id, in.At.Unix(), in.At.Unix(), in.Category, in.Kind, in.Severity, in.Machine,
		in.Session, in.Summary, string(detail), in.Surfaced, in.DedupKey, in.RefID)
	return err
}

func (sp *Super) activityLogChanged() {
	if sp.s != nil {
		sp.s.activityLogsVersion.Add(1)
	}
}

func (sp *Super) pruneActivityLogs(now time.Time) error {
	if sp == nil || sp.db == nil {
		return nil
	}
	_, err := sp.db.Exec(`DELETE FROM activity_logs WHERE at<? OR id IN (
		SELECT id FROM activity_logs ORDER BY at DESC,id DESC LIMIT -1 OFFSET ?)`,
		now.Add(-activityLogRetention).Unix(), activityLogMaxRows)
	return err
}

func (s *Server) superActivityLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = min(n, 200)
	}
	cat := q.Get("cat")
	if cat == "" {
		cat = "all"
	}
	if cat != "all" && cat != "alert" && cat != "saved" && cat != "auto" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid category"})
		return
	}
	days := 30
	if raw := q.Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n != 7 && n != 30 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "days must be 7 or 30"})
			return
		}
		days = n
	}
	if _, err := parseActivityLogCursor(q.Get("before")); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cursor"})
		return
	}
	page, err := s.currentSuper().queryActivityLogs(r.Context(), ActivityLogQuery{
		Category: cat, Machine: strings.TrimSpace(q.Get("machine")), Search: strings.TrimSpace(q.Get("q")),
		Before: q.Get("before"), Limit: limit, Days: days,
	})
	if err != nil {
		log.Printf("duomu: activity logs: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法读取日志记录"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
}

type activityLogCursor struct {
	at int64
	id string
}

func parseActivityLogCursor(raw string) (activityLogCursor, error) {
	if raw == "" {
		return activityLogCursor{}, nil
	}
	sec, id, _ := strings.Cut(raw, ":")
	at, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || at < 0 || id == "" || strings.Contains(id, ":") {
		return activityLogCursor{}, fmt.Errorf("invalid activity log cursor")
	}
	return activityLogCursor{at: at, id: id}, nil
}

func activityLogMatches(item ActivityLog, q ActivityLogQuery, ignoreCategory bool) bool {
	if !ignoreCategory && q.Category != "all" && item.Category != q.Category {
		return false
	}
	if q.Machine != "" && q.Machine != "all" && item.Machine != q.Machine {
		return false
	}
	if q.Search == "" {
		return true
	}
	hay := strings.ToLower(item.Kind + " " + item.Machine + " " + item.Session + " " + item.Summary + " " + item.Surfaced)
	for k, v := range item.Detail {
		hay += " " + strings.ToLower(k+" "+v)
	}
	return strings.Contains(hay, strings.ToLower(q.Search))
}

func sortActivityLogs(items []ActivityLog) {
	slices.SortFunc(items, func(a, b ActivityLog) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
}
