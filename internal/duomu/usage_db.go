package duomu

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

// Token usage history lives in ~/.duomu/metrics.db (shared with machine
// monitoring) so periodic writes and multi-day aggregations never contend with
// herd.db's single-writer lock.

const (
	usageDBFilename  = "metrics.db"
	usageMinuteStep  = 60
	usageHourStep    = 3600
	usageRollupAfter = 25 * time.Hour
	usageRetainDays  = 365
	usagePaceDays    = 7
)

const usageSchema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS usage_buckets (
	machine_id  TEXT    NOT NULL,
	ts          INTEGER NOT NULL,
	step        INTEGER NOT NULL,
	agent       TEXT    NOT NULL,
	model       TEXT    NOT NULL,
	dir         TEXT    NOT NULL,
	in_tok      INTEGER NOT NULL DEFAULT 0,
	out_tok     INTEGER NOT NULL DEFAULT 0,
	cache_read  INTEGER NOT NULL DEFAULT 0,
	cache_write INTEGER NOT NULL DEFAULT 0,
	req         INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (machine_id, ts, step, agent, model, dir)
);
CREATE INDEX IF NOT EXISTS usage_buckets_step_ts ON usage_buckets(step, ts);
CREATE INDEX IF NOT EXISTS usage_buckets_ts      ON usage_buckets(ts);
CREATE TABLE IF NOT EXISTS usage_dirs (
	machine_id TEXT    NOT NULL,
	dir        TEXT    NOT NULL,
	project    TEXT    NOT NULL,
	name       TEXT    NOT NULL,
	host       TEXT    NOT NULL DEFAULT '',
	place      TEXT    NOT NULL DEFAULT '',
	worktree   INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (machine_id, dir)
);
CREATE TABLE IF NOT EXISTS usage_meta (
	k TEXT PRIMARY KEY,
	v TEXT NOT NULL
);
`

type usageDB struct {
	db *sql.DB
}

func openUsageDB(path string) (*usageDB, error) {
	// See openMetricsDB: both pools open the same metrics.db, and IMMEDIATE
	// transactions make cross-pool writers wait on busy_timeout rather than
	// fail with SQLITE_BUSY on lock upgrade.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(usageSchema); err != nil {
		db.Close()
		return nil, err
	}
	return &usageDB{db: db}, nil
}

func (u *usageDB) Close() error {
	if u == nil || u.db == nil {
		return nil
	}
	return u.db.Close()
}

func (u *usageDB) GetMeta(ctx context.Context, k string) (string, bool, error) {
	var v string
	err := u.db.QueryRowContext(ctx, `SELECT v FROM usage_meta WHERE k = ?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (u *usageDB) SetMeta(ctx context.Context, k, v string) error {
	_, err := u.db.ExecContext(ctx, `
		INSERT INTO usage_meta (k, v) VALUES (?, ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, v)
	return err
}

// usageLiveHourFloor returns the aligned hour boundary separating rolled-up
// hourly history (< floor) from the live 1-minute window (>= floor). Both
// Maintain and UpsertLive/bucketsSince share this exact boundary so minute
// replays never overwrite an already-archived hour with a partial snapshot.
func usageLiveHourFloor(now time.Time) int64 {
	if now.IsZero() {
		now = time.Now()
	}
	return (now.Add(-usageRollupAfter).Unix() / usageHourStep) * usageHourStep
}

// UpsertLive writes 1-minute live buckets and directory mappings for one
// machine in a single transaction without replacing already-archived hourly rows.
func (u *usageDB) UpsertLive(ctx context.Context, machineID string, buckets []usageBucket, dirs []usageDirInfo, now time.Time) error {
	return u.upsertLive(ctx, machineID, buckets, dirs, now, false)
}

// upsertLive writes 1-minute live buckets and directory mappings. Existing
// step=3600 rows are only replaced when fullSnapshot is true (a complete live
// window replay from the collector) AND the hour is >= usageLiveHourFloor(now).
// Otherwise, hours that already have step=3600 rows are preserved untouched and
// overlapping step=60 rows are skipped to prevent both data loss and double counting.
func (u *usageDB) upsertLive(ctx context.Context, machineID string, buckets []usageBucket, dirs []usageDirInfo, now time.Time, fullSnapshot bool) error {
	if len(buckets) == 0 && len(dirs) == 0 {
		return nil
	}
	liveFloor := usageLiveHourFloor(now)
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if len(buckets) > 0 {
		firstHour := (buckets[0].TS / usageHourStep) * usageHourStep
		lastHour := firstHour
		for _, b := range buckets[1:] {
			hour := (b.TS / usageHourStep) * usageHourStep
			firstHour, lastHour = min(firstHour, hour), max(lastHour, hour)
		}
		existingHourly := map[int64]bool{}
		hRows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT ts
			FROM usage_buckets
			WHERE machine_id = ? AND step = ? AND ts BETWEEN ? AND ?`,
			machineID, usageHourStep, firstHour, lastHour)
		if err != nil {
			return err
		}
		for hRows.Next() {
			var hr int64
			if err := hRows.Scan(&hr); err != nil {
				return errors.Join(err, hRows.Close())
			}
			existingHourly[hr] = true
		}
		if err := errors.Join(hRows.Err(), hRows.Close()); err != nil {
			return err
		}

		replaceHours := map[int64]bool{}
		if fullSnapshot && len(existingHourly) > 0 {
			for _, b := range buckets {
				step := b.Step
				if step == 0 {
					step = usageMinuteStep
				}
				if b.TS > 0 && b.total() > 0 && step == usageMinuteStep {
					hr := (b.TS / usageHourStep) * usageHourStep
					if hr >= liveFloor && existingHourly[hr] {
						replaceHours[hr] = true
					}
				}
			}
		}
		if len(replaceHours) > 0 {
			delStmt, err := tx.PrepareContext(ctx, `
				DELETE FROM usage_buckets
				WHERE machine_id = ? AND step = ? AND ts = ?`)
			if err != nil {
				return err
			}
			defer delStmt.Close()
			for hr := range replaceHours {
				if _, err := delStmt.ExecContext(ctx, machineID, usageHourStep, hr); err != nil {
					return err
				}
			}
		}
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO usage_buckets
				(machine_id, ts, step, agent, model, dir, in_tok, out_tok, cache_read, cache_write, req)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(machine_id, ts, step, agent, model, dir) DO UPDATE SET
				in_tok      = MAX(usage_buckets.in_tok,      excluded.in_tok),
				out_tok     = MAX(usage_buckets.out_tok,     excluded.out_tok),
				cache_read  = MAX(usage_buckets.cache_read,  excluded.cache_read),
				cache_write = MAX(usage_buckets.cache_write, excluded.cache_write),
				req         = MAX(usage_buckets.req,         excluded.req)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, b := range buckets {
			if b.TS <= 0 || b.total() <= 0 {
				continue
			}
			step := b.Step
			if step == 0 {
				step = usageMinuteStep
			}
			if step == usageMinuteStep {
				hr := (b.TS / usageHourStep) * usageHourStep
				if existingHourly[hr] && !replaceHours[hr] {
					continue
				}
			}
			if _, err := stmt.ExecContext(ctx,
				machineID, b.TS, step, b.Agent, b.Model, b.Dir,
				b.InTok, b.OutTok, b.CacheRead, b.CacheWrite, b.Req,
			); err != nil {
				return err
			}
		}
	}

	if err := upsertUsageDirsTx(ctx, tx, machineID, dirs); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertBackfill writes historical hourly buckets for one machine, skipping any
// hour that already has live step=60 rows for that machine.
func (u *usageDB) UpsertBackfill(ctx context.Context, machineID string, buckets []usageBucket, dirs []usageDirInfo) error {
	if len(buckets) == 0 && len(dirs) == 0 {
		return nil
	}
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	covered := map[int64]bool{}
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT (ts / 3600) * 3600
		FROM usage_buckets
		WHERE machine_id = ? AND step = ?`, machineID, usageMinuteStep)
	if err != nil {
		return err
	}
	for rows.Next() {
		var hr int64
		if rows.Scan(&hr) == nil {
			covered[hr] = true
		}
	}
	rows.Close()

	if len(buckets) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO usage_buckets
				(machine_id, ts, step, agent, model, dir, in_tok, out_tok, cache_read, cache_write, req)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(machine_id, ts, step, agent, model, dir) DO UPDATE SET
				in_tok      = MAX(usage_buckets.in_tok,      excluded.in_tok),
				out_tok     = MAX(usage_buckets.out_tok,     excluded.out_tok),
				cache_read  = MAX(usage_buckets.cache_read,  excluded.cache_read),
				cache_write = MAX(usage_buckets.cache_write, excluded.cache_write),
				req         = MAX(usage_buckets.req,         excluded.req)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, b := range buckets {
			if b.TS <= 0 || b.total() <= 0 {
				continue
			}
			hr := (b.TS / usageHourStep) * usageHourStep
			if covered[hr] {
				continue
			}
			if _, err := stmt.ExecContext(ctx,
				machineID, hr, usageHourStep, b.Agent, b.Model, b.Dir,
				b.InTok, b.OutTok, b.CacheRead, b.CacheWrite, b.Req,
			); err != nil {
				return err
			}
		}
	}

	if err := upsertUsageDirsTx(ctx, tx, machineID, dirs); err != nil {
		return err
	}
	return tx.Commit()
}

// upsertUsageDirsTx stores resolved dir -> project mappings with tombstone
// protection: once a directory was resolved to a real project (non-temp), a
// later "temp" resolution (after worktree deletion) never overwrites it.
func upsertUsageDirsTx(ctx context.Context, tx *sql.Tx, machineID string, dirs []usageDirInfo) error {
	if len(dirs) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO usage_dirs (machine_id, dir, project, name, host, place, worktree, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(machine_id, dir) DO UPDATE SET
			project    = excluded.project,
			name       = excluded.name,
			host       = excluded.host,
			place      = excluded.place,
			worktree   = excluded.worktree,
			updated_at = excluded.updated_at
		WHERE excluded.project <> 'temp' OR usage_dirs.project = 'temp'`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	nowUnix := time.Now().Unix()
	for _, d := range dirs {
		if d.Dir == "" || d.Project == "" {
			continue
		}
		wt := 0
		if d.Worktree {
			wt = 1
		}
		upd := d.UpdatedAt
		if upd == 0 {
			upd = nowUnix
		}
		if _, err := stmt.ExecContext(ctx, machineID, d.Dir, d.Project, d.Name, d.Host, d.Place, wt, upd); err != nil {
			return err
		}
	}
	return nil
}

// Maintain rolls up minute buckets older than usageRollupAfter (aligned to
// whole hours) into hourly buckets and prunes hourly buckets older than 365d.
func (u *usageDB) Maintain(ctx context.Context, now time.Time) error {
	rollupCut := usageLiveHourFloor(now)
	pruneCut := now.AddDate(0, 0, -usageRetainDays).Unix()

	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO usage_buckets
			(machine_id, ts, step, agent, model, dir, in_tok, out_tok, cache_read, cache_write, req)
		SELECT
			machine_id,
			(ts / 3600) * 3600 AS hr,
			3600,
			agent,
			model,
			dir,
			SUM(in_tok),
			SUM(out_tok),
			SUM(cache_read),
			SUM(cache_write),
			SUM(req)
		FROM usage_buckets
		WHERE step = 60 AND ts < ?
		GROUP BY machine_id, hr, agent, model, dir
		ON CONFLICT(machine_id, ts, step, agent, model, dir) DO UPDATE SET
			in_tok      = MAX(usage_buckets.in_tok,      excluded.in_tok),
			out_tok     = MAX(usage_buckets.out_tok,     excluded.out_tok),
			cache_read  = MAX(usage_buckets.cache_read,  excluded.cache_read),
			cache_write = MAX(usage_buckets.cache_write, excluded.cache_write),
			req         = MAX(usage_buckets.req,         excluded.req)`, rollupCut); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM usage_buckets WHERE step = 60 AND ts < ?`, rollupCut); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM usage_buckets WHERE ts < ?`, pruneCut); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- query DTOs

type usagePace struct {
	Today           int64     `json:"today"`
	UsualByNow      int64     `json:"usual_by_now"`
	UsualDay        int64     `json:"usual_day"`
	Projected       int64     `json:"projected"`
	AheadPct        int       `json:"ahead_pct"`
	HasBaseline     bool      `json:"has_baseline"`
	BaselineDays    int       `json:"baseline_days"`
	CanCompare      bool      `json:"can_compare"`
	PartialCoverage bool      `json:"partial_coverage"`
	OnlineMachines  int       `json:"online_machines"`
	TotalMachines   int       `json:"total_machines"`
	OfflineMachines []string  `json:"offline_machines,omitempty"`
	UsualHours      [24]int64 `json:"usual_hours"`
}

type usageTodayResponse struct {
	Now        int64     `json:"now"`
	NowHour    float64   `json:"now_hour"`
	TodayHours [24]int64 `json:"today_hours"`
	Pace       usagePace `json:"pace"`
	PerMinute  int64     `json:"per_minute"`
	CacheHit   float64   `json:"cache_hit"`
	Requests   int64     `json:"requests"`
	InTok      int64     `json:"in_tok"`
	OutTok     int64     `json:"out_tok"`
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
}

type usageHeatmapDay struct {
	Date     string    `json:"date"`
	Total    int64     `json:"total"`
	Recorded bool      `json:"recorded"`
	Hours    [24]int64 `json:"hours"`
}

type usageProjectItem struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Place      string `json:"place"` // dev | other | unknown
	Total      int64  `json:"total"`
	InTok      int64  `json:"in_tok"`
	OutTok     int64  `json:"out_tok"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
	Req        int64  `json:"req"`
}

type usageModelItem struct {
	Model      string           `json:"model"`
	Total      int64            `json:"total"`
	InTok      int64            `json:"in_tok"`
	OutTok     int64            `json:"out_tok"`
	CacheRead  int64            `json:"cache_read"`
	CacheWrite int64            `json:"cache_write"`
	Req        int64            `json:"req"`
	BySlot     map[string]int64 `json:"by_slot,omitempty"`
}

type usageRangeBreakdown struct {
	Total    int64              `json:"total"`
	Projects []usageProjectItem `json:"projects"`
	Models   []usageModelItem   `json:"models"`
	Agents   map[string]int64   `json:"agents"`
	Machines map[string]int64   `json:"machines"`
}

type usageSummaryResponse struct {
	Now        int64                          `json:"now"`
	NowHour    float64                        `json:"now_hour"`
	TodayTotal int64                          `json:"today_total"`
	Total7d    int64                          `json:"total_7d"`
	Total30d   int64                          `json:"total_30d"`
	TopModels  []string                       `json:"top_models"`
	Heatmap7d  []usageHeatmapDay              `json:"heatmap_7d"`
	Ranges     map[string]usageRangeBreakdown `json:"ranges"`
}

// ---------------------------------------------------------------- queries

func localMidnight(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, t.Location())
}

// QueryToday computes today's hourly totals, 4-way token breakdown, and the
// 7-day additive pace forecast across all machines.
func (u *usageDB) QueryToday(ctx context.Context, now time.Time) (usageTodayResponse, error) {
	return u.queryToday(ctx, now, nil)
}

// queryToday computes today's hourly totals, 4-way token breakdown, and the
// baseline pace forecast. When todayOnlineIDs is non-nil (partial coverage),
// today's metrics only include those online machine IDs so today's figures,
// chart, and header drawer share one consistent coverage scope.
func (u *usageDB) queryToday(ctx context.Context, now time.Time, todayOnlineIDs map[string]bool) (usageTodayResponse, error) {
	loc := now.Location()
	todayStart := localMidnight(now)
	pastStart := todayStart.AddDate(0, 0, -usagePaceDays)
	todayEnd := todayStart.AddDate(0, 0, 1)

	resp := usageTodayResponse{
		Now:     now.Unix(),
		NowHour: float64(now.Hour()) + float64(now.Minute()*60+now.Second())/3600.0,
	}

	rows, err := u.db.QueryContext(ctx, `
		SELECT machine_id, ts, step, SUM(in_tok), SUM(out_tok), SUM(cache_read), SUM(cache_write), SUM(req)
		FROM usage_buckets
		WHERE ts >= ? AND ts < ?
		GROUP BY machine_id, ts, step`, pastStart.Unix(), todayEnd.Unix())
	if err != nil {
		return resp, err
	}
	defer rows.Close()

	nowSecOfDay := float64(now.Hour()*3600 + now.Minute()*60 + now.Second())
	var pastUsualHours [24]float64
	var beforeSum, afterSum float64
	var minPastTS int64

	for rows.Next() {
		var mID string
		var ts, step, inT, outT, cr, cw, req int64
		if err := rows.Scan(&mID, &ts, &step, &inT, &outT, &cr, &cw, &req); err != nil {
			return resp, err
		}
		tot := inT + outT + cr + cw
		if tot <= 0 {
			continue
		}
		bt := time.Unix(ts, 0).In(loc)
		hr := bt.Hour()
		if !bt.Before(todayStart) {
			if todayOnlineIDs != nil && !todayOnlineIDs[mID] {
				continue
			}
			resp.TodayHours[hr] += tot
			resp.InTok += inT
			resp.OutTok += outT
			resp.CacheRead += cr
			resp.CacheWrite += cw
			resp.Requests += req
			continue
		}
		if minPastTS == 0 || ts < minPastTS {
			minPastTS = ts
		}
		pastUsualHours[hr] += float64(tot)
		// Split each historical bucket cleanly around nowSecOfDay.
		startSec := float64(bt.Hour()*3600 + bt.Minute()*60 + bt.Second())
		endSec := startSec + float64(step)
		switch {
		case endSec <= nowSecOfDay:
			beforeSum += float64(tot)
		case startSec >= nowSecOfDay:
			afterSum += float64(tot)
		default:
			frac := (nowSecOfDay - startSec) / float64(step)
			beforeSum += float64(tot) * frac
			afterSum += float64(tot) * (1 - frac)
		}
	}
	if err := rows.Err(); err != nil {
		return resp, err
	}

	// Count complete past days with available history (1..7). If data exists
	// even earlier than pastStart, all 7 past days count toward the baseline.
	baselineDays := 0
	var earliestTS sql.NullInt64
	if err := u.db.QueryRowContext(ctx, `SELECT MIN(ts) FROM usage_buckets WHERE ts < ?`, todayStart.Unix()).Scan(&earliestTS); err == nil && earliestTS.Valid && earliestTS.Int64 > 0 {
		earliestDay := localMidnight(time.Unix(earliestTS.Int64, 0).In(loc))
		if earliestDay.Before(pastStart) {
			earliestDay = pastStart
		}
		if earliestDay.Before(todayStart) {
			d := int(math.Round(todayStart.Sub(earliestDay).Hours() / 24.0))
			if d < 1 {
				d = 1
			}
			if d > usagePaceDays {
				d = usagePaceDays
			}
			baselineDays = d
		}
	} else if minPastTS > 0 {
		earliestDay := localMidnight(time.Unix(minPastTS, 0).In(loc))
		if earliestDay.Before(pastStart) {
			earliestDay = pastStart
		}
		d := int(math.Round(todayStart.Sub(earliestDay).Hours() / 24.0))
		if d < 1 {
			d = 1
		}
		if d > usagePaceDays {
			d = usagePaceDays
		}
		baselineDays = d
	}

	todayTotal := resp.InTok + resp.OutTok + resp.CacheRead + resp.CacheWrite
	var usualByNow, usualDay, projected float64
	if baselineDays > 0 {
		div := float64(baselineDays)
		usualByNow = beforeSum / div
		usualDay = (beforeSum + afterSum) / div
		projected = float64(todayTotal) + afterSum/div
	}

	hasBaseline := baselineDays > 0 && usualDay > 0
	pace := usagePace{
		Today:          todayTotal,
		UsualByNow:     int64(math.Round(usualByNow)),
		UsualDay:       int64(math.Round(usualDay)),
		Projected:      int64(math.Round(projected)),
		HasBaseline:    hasBaseline,
		BaselineDays:   baselineDays,
		CanCompare:     hasBaseline,
		OnlineMachines: 1,
		TotalMachines:  1,
	}
	if hasBaseline && usualByNow > 0 {
		pace.AheadPct = int(math.Round((float64(todayTotal)/usualByNow - 1.0) * 100.0))
	}
	if baselineDays > 0 {
		div := float64(baselineDays)
		for h := 0; h < 24; h++ {
			pace.UsualHours[h] = int64(math.Round(pastUsualHours[h] / div))
		}
	}
	resp.Pace = pace

	if cacheIn := resp.InTok + resp.CacheRead + resp.CacheWrite; cacheIn > 0 {
		resp.CacheHit = math.Round(float64(resp.CacheRead)*1000.0/float64(cacheIn)) / 10.0
	}
	return resp, nil
}

// QuerySummary returns Today / 7d / 30d totals, 7x24 hourly heatmap, and
// 1d / 3d / 7d breakdowns by normalized project, model, agent, and machine.
func (u *usageDB) QuerySummary(ctx context.Context, now time.Time) (usageSummaryResponse, error) {
	return u.querySummary(ctx, now, nil)
}

func (u *usageDB) querySummary(ctx context.Context, now time.Time, todayOnlineIDs map[string]bool) (usageSummaryResponse, error) {
	loc := now.Location()
	todayStart := localMidnight(now)
	start7d := todayStart.AddDate(0, 0, -6)   // 7 days inclusive of today
	start3d := todayStart.AddDate(0, 0, -2)   // 3 days inclusive of today
	start30d := todayStart.AddDate(0, 0, -29) // 30 days inclusive of today
	todayEnd := todayStart.AddDate(0, 0, 1)

	resp := usageSummaryResponse{
		Now:     now.Unix(),
		NowHour: float64(now.Hour()) + float64(now.Minute()*60+now.Second())/3600.0,
		Ranges:  map[string]usageRangeBreakdown{},
	}

	// 1. Historical 29-day total (before today); today's covered total is added
	// after scanning today's rows so partial-coverage scope stays consistent.
	var past30 sql.NullInt64
	if err := u.db.QueryRowContext(ctx, `
		SELECT SUM(in_tok + out_tok + cache_read + cache_write)
		FROM usage_buckets
		WHERE ts >= ? AND ts < ?`, start30d.Unix(), todayStart.Unix()).Scan(&past30); err != nil {
		return resp, err
	}
	if past30.Valid {
		resp.Total30d = past30.Int64
	}

	// 2. Load dir -> project mappings.
	type dirKey struct{ machine, dir string }
	dirMap := map[dirKey]usageDirInfo{}
	dRows, err := u.db.QueryContext(ctx, `SELECT machine_id, dir, project, name, place FROM usage_dirs`)
	if err != nil {
		return resp, err
	}
	for dRows.Next() {
		var mID string
		var info usageDirInfo
		if dRows.Scan(&mID, &info.Dir, &info.Project, &info.Name, &info.Place) == nil {
			dirMap[dirKey{mID, info.Dir}] = info
		}
	}
	dRows.Close()

	// 3. Prepare 7-day heatmap slots and mark which days have recorded history.
	var earliestAny sql.NullInt64
	_ = u.db.QueryRowContext(ctx, `SELECT MIN(ts) FROM usage_buckets`).Scan(&earliestAny)
	var earliestDayStart time.Time
	if earliestAny.Valid && earliestAny.Int64 > 0 {
		earliestDayStart = localMidnight(time.Unix(earliestAny.Int64, 0).In(loc))
	}
	heatmap := make([]usageHeatmapDay, 7)
	dateIndex := make(map[string]int, 7)
	for i := 0; i < 7; i++ {
		dayT := start7d.AddDate(0, 0, i)
		d := dayT.Format("2006-01-02")
		rec := i == 6 || (!earliestDayStart.IsZero() && !dayT.Before(earliestDayStart))
		heatmap[i] = usageHeatmapDay{Date: d, Recorded: rec}
		dateIndex[d] = i
	}

	type rangeAcc struct {
		total    int64
		projects map[string]*usageProjectItem
		models   map[string]*usageModelItem
		agents   map[string]int64
		machines map[string]int64
	}
	newAcc := func() *rangeAcc {
		return &rangeAcc{
			projects: map[string]*usageProjectItem{},
			models:   map[string]*usageModelItem{},
			agents:   map[string]int64{},
			machines: map[string]int64{},
		}
	}
	acc1d, acc3d, acc7d := newAcc(), newAcc(), newAcc()

	addTo := func(acc *rangeAcc, mID, agent, model string, pInfo usageDirInfo, slotKey string, inT, outT, cr, cw, req int64) {
		tot := inT + outT + cr + cw
		acc.total += tot
		if agent != "" {
			acc.agents[agent] += tot
		}
		acc.machines[mID] += tot

		p := acc.projects[pInfo.Project]
		if p == nil {
			p = &usageProjectItem{Key: pInfo.Project, Name: pInfo.Name, Place: pInfo.Place}
			acc.projects[pInfo.Project] = p
		}
		p.Total += tot
		p.InTok += inT
		p.OutTok += outT
		p.CacheRead += cr
		p.CacheWrite += cw
		p.Req += req

		if model == "" {
			model = "unknown"
		}
		m := acc.models[model]
		if m == nil {
			m = &usageModelItem{Model: model, BySlot: map[string]int64{}}
			acc.models[model] = m
		}
		m.Total += tot
		m.InTok += inT
		m.OutTok += outT
		m.CacheRead += cr
		m.CacheWrite += cw
		m.Req += req
		if slotKey != "" {
			m.BySlot[slotKey] += tot
		}
	}

	// 4. Scan last 7 days (inclusive of today).
	rows, err := u.db.QueryContext(ctx, `
		SELECT machine_id, ts, agent, model, dir, in_tok, out_tok, cache_read, cache_write, req
		FROM usage_buckets
		WHERE ts >= ? AND ts < ?`, start7d.Unix(), todayEnd.Unix())
	if err != nil {
		return resp, err
	}
	defer rows.Close()

	for rows.Next() {
		var mID, agent, model, dir string
		var ts, inT, outT, cr, cw, req int64
		if err := rows.Scan(&mID, &ts, &agent, &model, &dir, &inT, &outT, &cr, &cw, &req); err != nil {
			return resp, err
		}
		tot := inT + outT + cr + cw
		if tot <= 0 {
			continue
		}
		bt := time.Unix(ts, 0).In(loc)
		if !bt.Before(todayStart) && todayOnlineIDs != nil && !todayOnlineIDs[mID] {
			continue
		}
		ds := bt.Format("2006-01-02")
		hr := bt.Hour()
		if idx, ok := dateIndex[ds]; ok {
			heatmap[idx].Hours[hr] += tot
			heatmap[idx].Total += tot
		}
		resp.Total7d += tot
		if !bt.Before(todayStart) {
			resp.TodayTotal += tot
			resp.Total30d += tot
		}

		pInfo, ok := dirMap[dirKey{mID, dir}]
		if !ok {
			pInfo = usageDirInfo{Project: "unknown", Name: "未知", Place: "unknown"}
		}

		addTo(acc7d, mID, agent, model, pInfo, ds, inT, outT, cr, cw, req)
		if !bt.Before(start3d) {
			addTo(acc3d, mID, agent, model, pInfo, ds, inT, outT, cr, cw, req)
		}
		if !bt.Before(todayStart) {
			addTo(acc1d, mID, agent, model, pInfo, strconv.Itoa(hr), inT, outT, cr, cw, req)
		}
	}
	if err := rows.Err(); err != nil {
		return resp, err
	}

	finalize := func(acc *rangeAcc) usageRangeBreakdown {
		projs := make([]usageProjectItem, 0, len(acc.projects))
		for _, p := range acc.projects {
			projs = append(projs, *p)
		}
		sort.Slice(projs, func(i, j int) bool {
			if projs[i].Total != projs[j].Total {
				return projs[i].Total > projs[j].Total
			}
			return projs[i].Key < projs[j].Key
		})
		models := make([]usageModelItem, 0, len(acc.models))
		for _, m := range acc.models {
			models = append(models, *m)
		}
		sort.Slice(models, func(i, j int) bool {
			if models[i].Total != models[j].Total {
				return models[i].Total > models[j].Total
			}
			return models[i].Model < models[j].Model
		})
		return usageRangeBreakdown{
			Total:    acc.total,
			Projects: projs,
			Models:   models,
			Agents:   acc.agents,
			Machines: acc.machines,
		}
	}

	r1 := finalize(acc1d)
	r3 := finalize(acc3d)
	r7 := finalize(acc7d)
	resp.Ranges["1d"] = r1
	resp.Ranges["3d"] = r3
	resp.Ranges["7d"] = r7
	resp.Heatmap7d = heatmap

	for i := 0; i < len(r7.Models) && i < 5; i++ {
		resp.TopModels = append(resp.TopModels, r7.Models[i].Model)
	}
	if resp.TopModels == nil {
		resp.TopModels = []string{}
	}
	return resp, nil
}
