package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

func (m *metricsDB) LoadSystems(ctx context.Context) (map[string]metricsStoredSystem, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT machine_id, system, disks, versions, tokens, updated_at, last_sample_at FROM machine_systems`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]metricsStoredSystem{}
	for rows.Next() {
		var id, sysJSON, disksJSON, versJSON, tokJSON string
		var updatedAt, lastSampleAt int64
		if err := rows.Scan(&id, &sysJSON, &disksJSON, &versJSON, &tokJSON, &updatedAt, &lastSampleAt); err != nil {
			return nil, err
		}
		var st metricsStoredSystem
		st.UpdatedAt = updatedAt
		st.LastSampleAt = lastSampleAt
		_ = json.Unmarshal([]byte(sysJSON), &st.System)
		_ = json.Unmarshal([]byte(disksJSON), &st.Disks)
		_ = json.Unmarshal([]byte(versJSON), &st.Versions)
		if tokJSON != "" && tokJSON != "{}" {
			var tk tokenReport
			if err := json.Unmarshal([]byte(tokJSON), &tk); err == nil && (len(tk.Recent) > 0 || tk.Today > 0 || tk.Minute > 0) {
				st.Tokens = &tk
			}
		}
		out[id] = st
	}
	return out, rows.Err()
}

func (m *metricsDB) LoadLatestSamples(ctx context.Context) (map[string]metricsPoint, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT mm.machine_id, CASE WHEN mm.max_ts > 0 THEN mm.max_ts ELSE mm.ts END,
			mm.cpu, mm.load, mm.mem_used, mm.mem_total, mm.net_rx, mm.net_tx, mm.disk_used, mm.disk_total
		FROM machine_metrics mm
		INNER JOIN (
			SELECT machine_id, MAX(ts) AS max_ts FROM machine_metrics GROUP BY machine_id
		) latest ON mm.machine_id = latest.machine_id AND mm.ts = latest.max_ts
		ORDER BY mm.step ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]metricsPoint{}
	for rows.Next() {
		var id string
		p, err := scanMetricsPointWithID(rows, &id)
		if err != nil {
			return nil, err
		}
		if _, exists := out[id]; !exists {
			out[id] = p
		}
	}
	return out, rows.Err()
}

func (m *metricsDB) LastSampleAt(ctx context.Context, machineID string) (int64, error) {
	var sysLast sql.NullInt64
	if err := m.db.QueryRowContext(ctx, `SELECT last_sample_at FROM machine_systems WHERE machine_id = ?`, machineID).Scan(&sysLast); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if sysLast.Valid && sysLast.Int64 > 0 {
		return sysLast.Int64, nil
	}
	var ts sql.NullInt64
	if err := m.db.QueryRowContext(ctx, `SELECT MAX(CASE WHEN max_ts > 0 THEN max_ts ELSE ts END) FROM machine_metrics WHERE machine_id = ?`, machineID).Scan(&ts); err != nil {
		return 0, err
	}
	if !ts.Valid {
		return 0, nil
	}
	return ts.Int64, nil
}

func metricsRangeSpec(rng string) (span time.Duration, step int64, err error) {
	switch rng {
	case "", "1h":
		return time.Hour, 10, nil
	case "6h":
		return 6 * time.Hour, 60, nil
	case "24h":
		return 24 * time.Hour, 240, nil
	case "7d":
		return 7 * 24 * time.Hour, 1800, nil
	case "30d":
		return 30 * 24 * time.Hour, 7200, nil
	default:
		return 0, 0, fmt.Errorf("invalid range %q (want 1h, 6h, 24h, 7d, or 30d)", rng)
	}
}

// QuerySeries returns exact sample-weighted aggregated points and true peaks in
// [from, to]. Archived rows carry exact [min_ts, max_ts] bounds and gap-split
// keys, so rows extending past `to` (or before `from`) are never pulled into
// the query window and points stay strictly on their true side of every gap.
func (m *metricsDB) QuerySeries(ctx context.Context, machineID string, from, to, bucketStep int64) ([]metricsPoint, error) {
	rows, err := m.db.QueryContext(ctx, `
		WITH g AS (
			SELECT start_ts, end_ts
			FROM machine_gaps
			WHERE machine_id = ? AND end_ts > ? AND start_ts < ?
		),
		scoped AS (
			SELECT
				CASE WHEN m.min_ts > 0 THEN m.min_ts ELSE m.ts END AS row_min,
				CASE WHEN m.max_ts > 0 THEN m.max_ts ELSE m.ts END AS row_max,
				CASE WHEN m.ts_sum > 0 THEN m.ts_sum ELSE CAST(m.ts AS REAL) * MAX(1, m.samples) END AS row_ts_sum,
				m.samples, m.cpu_sum, m.cpu_cnt, m.load_sum, m.load_cnt,
				m.mem_used_sum, m.mem_total, m.rx_sum, m.rx_cnt, m.tx_sum, m.tx_cnt,
				m.disk_used_sum, m.disk_total, m.cpu_max, m.load_max, m.mem_used_max
			FROM machine_metrics m
			WHERE m.machine_id = ? AND m.ts >= ? AND m.ts <= ?
		),
		norm AS (
			SELECT
				row_min,
				row_ts_sum,
				(SELECT COUNT(*) FROM g WHERE g.end_ts <= row_min) AS seg,
				samples, cpu_sum, cpu_cnt, load_sum, load_cnt,
				mem_used_sum, mem_total, rx_sum, rx_cnt, tx_sum, tx_cnt,
				disk_used_sum, disk_total, cpu_max, load_max, mem_used_max
			FROM scoped
			WHERE row_min >= ? AND row_max <= ?
		)
		SELECT
			CAST(ROUND(SUM(row_ts_sum) * 1.0 / MAX(1, SUM(samples))) AS INTEGER) AS point_ts,
			CASE WHEN SUM(cpu_cnt) > 0 THEN SUM(cpu_sum) * 1.0 / SUM(cpu_cnt) END AS cpu,
			CASE WHEN SUM(load_cnt) > 0 THEN SUM(load_sum) * 1.0 / SUM(load_cnt) END AS load,
			CAST(ROUND(SUM(mem_used_sum) / MAX(1, SUM(samples))) AS INTEGER) AS mem_used,
			MAX(mem_total) AS mem_total,
			CASE WHEN SUM(rx_cnt) > 0 THEN SUM(rx_sum) * 1.0 / SUM(rx_cnt) END AS net_rx,
			CASE WHEN SUM(tx_cnt) > 0 THEN SUM(tx_sum) * 1.0 / SUM(tx_cnt) END AS net_tx,
			CAST(ROUND(SUM(disk_used_sum) / MAX(1, SUM(samples))) AS INTEGER) AS disk_used,
			MAX(disk_total) AS disk_total,
			MAX(cpu_max) AS cpu_max,
			MAX(load_max) AS load_max,
			MAX(mem_used_max) AS mem_max
		FROM norm
		GROUP BY seg, (row_min / ?) * ?
		ORDER BY point_ts ASC`,
		machineID, from, to,
		machineID, from-metricsTenMinStep, to,
		from, to,
		bucketStep, bucketStep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	includeMax := bucketStep > metricsRawStep
	var raw []metricsPoint
	for rows.Next() {
		p, err := scanMetricsSeriesPoint(rows, includeMax)
		if err != nil {
			return nil, err
		}
		raw = append(raw, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	recorded, err := m.QueryGaps(ctx, machineID, from, to, 0, true)
	if err != nil {
		recorded = nil
	}
	return insertMetricGaps(raw, recorded, bucketStep, to), nil
}

// QueryGaps returns recorded historical outage intervals intersecting [from, to],
// plus an explicit trailing offline interval when !online && lastSampleAt < to.
func (m *metricsDB) QueryGaps(ctx context.Context, machineID string, from, to, lastSampleAt int64, online bool) ([]metricsGap, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT start_ts, end_ts
		FROM machine_gaps
		WHERE machine_id = ? AND end_ts > ? AND start_ts < ?
		ORDER BY start_ts ASC`, machineID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []metricsGap
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		ca := max(from, a)
		cb := min(to, b)
		if cb > ca {
			out = append(out, metricsGap{From: ca, To: cb, Kind: "historical"})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !online && lastSampleAt > 0 && lastSampleAt < to {
		ca := max(from, lastSampleAt)
		if to > ca {
			out = append(out, metricsGap{From: ca, To: to, Kind: "offline"})
		}
	}
	return out, nil
}

func insertMetricGaps(pts []metricsPoint, recorded []metricsGap, step, toUnix int64) []metricsPoint {
	if len(pts) == 0 {
		return []metricsPoint{}
	}
	out := make([]metricsPoint, 0, len(pts)+len(recorded)+2)
	gapTimes := make([]int64, 0, len(recorded))
	for _, g := range recorded {
		if g.To > g.From {
			gapTimes = append(gapTimes, g.From+1)
		}
	}
	sort.Slice(gapTimes, func(i, j int) bool { return gapTimes[i] < gapTimes[j] })
	gi := 0
	for i, p := range pts {
		if i > 0 {
			prevT := pts[i-1].T
			inserted := false
			for gi < len(gapTimes) && gapTimes[gi] <= prevT {
				gi++
			}
			for gi < len(gapTimes) && gapTimes[gi] < p.T {
				if !inserted {
					out = append(out, metricsPoint{T: gapTimes[gi], Gap: true})
					inserted = true
				}
				gi++
			}
			if !inserted && p.T-prevT > 3*step {
				out = append(out, metricsPoint{T: prevT + step, Gap: true})
			}
		}
		out = append(out, p)
	}
	lastT := pts[len(pts)-1].T
	for gi < len(gapTimes) && gapTimes[gi] <= lastT {
		gi++
	}
	if gi < len(gapTimes) && gapTimes[gi] < toUnix {
		out = append(out, metricsPoint{T: gapTimes[gi], Gap: true})
	} else if toUnix-lastT > 4*step {
		out = append(out, metricsPoint{T: lastT + step, Gap: true})
	}
	return out
}

func (m *metricsDB) QueryBlackbox(ctx context.Context, machineID string, from, to int64, limit int) ([]metricsBlackbox, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT ts, mem_used, mem_total, cpu, load, procs
		FROM machine_blackbox
		WHERE machine_id = ? AND ts >= ? AND ts <= ?
		ORDER BY ts DESC
		LIMIT ?`, machineID, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rev []metricsBlackbox
	for rows.Next() {
		var b metricsBlackbox
		var memUsed, memTotal int64
		var cpu, load sql.NullFloat64
		var procsJSON string
		if err := rows.Scan(&b.T, &memUsed, &memTotal, &cpu, &load, &procsJSON); err != nil {
			return nil, err
		}
		b.MemUsed = uint64(max(0, memUsed))
		b.MemTotal = uint64(max(0, memTotal))
		if cpu.Valid {
			v := cpu.Float64
			b.CPU = &v
		}
		if load.Valid {
			v := load.Float64
			b.Load = &v
		}
		_ = json.Unmarshal([]byte(procsJSON), &b.Procs)
		if b.Procs == nil {
			b.Procs = []sysProc{}
		}
		rev = append(rev, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]metricsBlackbox, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out, nil
}

func (m *metricsDB) BlackboxCounts(ctx context.Context, since int64) (map[string]int, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT machine_id, COUNT(*)
		FROM machine_blackbox
		WHERE ts >= ?
		GROUP BY machine_id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func scanMetricsSeriesPoint(rows *sql.Rows, includeMax bool) (metricsPoint, error) {
	var p metricsPoint
	var cpu, load, rx, tx, cpuMax, loadMax sql.NullFloat64
	var memUsed, memTotal, diskUsed, diskTotal, memMax int64
	if err := rows.Scan(&p.T, &cpu, &load, &memUsed, &memTotal, &rx, &tx, &diskUsed, &diskTotal, &cpuMax, &loadMax, &memMax); err != nil {
		return p, err
	}
	if cpu.Valid {
		v := cpu.Float64
		p.CPU = &v
	}
	if load.Valid {
		v := load.Float64
		p.Load = &v
	}
	if rx.Valid {
		v := rx.Float64
		p.RX = &v
	}
	if tx.Valid {
		v := tx.Float64
		p.TX = &v
	}
	p.MemUsed = uint64(max(0, memUsed))
	p.MemTotal = uint64(max(0, memTotal))
	p.DiskUsed = uint64(max(0, diskUsed))
	p.DiskTotal = uint64(max(0, diskTotal))
	if includeMax {
		if cpuMax.Valid {
			v := cpuMax.Float64
			p.CPUMax = &v
		}
		if loadMax.Valid {
			v := loadMax.Float64
			p.LoadMax = &v
		}
		p.MemMax = uint64(max(0, memMax))
	}
	return p, nil
}

func scanMetricsPointWithID(rows *sql.Rows, id *string) (metricsPoint, error) {
	var p metricsPoint
	var cpu, load, rx, tx sql.NullFloat64
	var memUsed, memTotal, diskUsed, diskTotal int64
	if err := rows.Scan(id, &p.T, &cpu, &load, &memUsed, &memTotal, &rx, &tx, &diskUsed, &diskTotal); err != nil {
		return p, err
	}
	if cpu.Valid {
		v := cpu.Float64
		p.CPU = &v
	}
	if load.Valid {
		v := load.Float64
		p.Load = &v
	}
	if rx.Valid {
		v := rx.Float64
		p.RX = &v
	}
	if tx.Valid {
		v := tx.Float64
		p.TX = &v
	}
	p.MemUsed = uint64(max(0, memUsed))
	p.MemTotal = uint64(max(0, memTotal))
	p.DiskUsed = uint64(max(0, diskUsed))
	p.DiskTotal = uint64(max(0, diskTotal))
	return p, nil
}
