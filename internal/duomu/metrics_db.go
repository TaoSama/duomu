package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// metrics.db is a separate SQLite WAL database (~/.duomu/metrics.db) owned by
// the hub so 10s metric writes and multi-day history queries never contend with
// herd.db's single-writer lock.

const (
	metricsRawStep     = 10
	metricsOneMinStep  = 60
	metricsTenMinStep  = 600
	metricsGapMinSecs  = 3 * metricsRawStep // >30s without a sample is recorded as a real outage gap
	metricsPruneMargin = 10 * time.Minute

	defaultMetricsRawSeconds    int64 = 3600           // 1h raw 10s
	defaultMetricsOneMinSeconds int64 = 7 * 24 * 3600  // 7d 1m aggregate
	defaultMetricsTenMinSeconds int64 = 30 * 24 * 3600 // 30d 10m aggregate
	minMetricsBlackboxSeconds   int64 = 7 * 24 * 3600
	maxMetricsRetentionSeconds  int64 = 365 * 24 * 3600
)

// metricsRetention configures the three tiered retention horizons in seconds.
// Defaults are 1h (10s raw) / 7d (1m aggregate) / 30d (10m aggregate).
type metricsRetention struct {
	RawSeconds    int64 `json:"raw_seconds"`
	OneMinSeconds int64 `json:"one_min_seconds"`
	TenMinSeconds int64 `json:"ten_min_seconds"`
}

func defaultMetricsRetention() metricsRetention {
	return metricsRetention{
		RawSeconds:    defaultMetricsRawSeconds,
		OneMinSeconds: defaultMetricsOneMinSeconds,
		TenMinSeconds: defaultMetricsTenMinSeconds,
	}
}

func (r metricsRetention) validate() error {
	if r.RawSeconds < metricsOneMinStep {
		return fmt.Errorf("raw_seconds must be at least %d", metricsOneMinStep)
	}
	if r.OneMinSeconds < r.RawSeconds {
		return errors.New("one_min_seconds must be >= raw_seconds")
	}
	if r.TenMinSeconds < r.OneMinSeconds {
		return errors.New("ten_min_seconds must be >= one_min_seconds")
	}
	if r.TenMinSeconds > maxMetricsRetentionSeconds {
		return fmt.Errorf("ten_min_seconds must be <= %d", maxMetricsRetentionSeconds)
	}
	return nil
}

// parseMetricsDuration parses a Go duration string (e.g. "1h", "30m") or day
// shorthand (e.g. "7d", "30d") into whole seconds.
func parseMetricsDuration(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseInt(strings.TrimSuffix(s, "d"), 10, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid day duration %q", s)
		}
		return n * 86400, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return int64(d / time.Second), nil
}

const metricsSchema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS metrics_config (
	k TEXT PRIMARY KEY,
	v TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS machine_systems (
	machine_id     TEXT PRIMARY KEY,
	system         TEXT NOT NULL,
	disks          TEXT NOT NULL DEFAULT '[]',
	versions       TEXT NOT NULL DEFAULT '{}',
	tokens         TEXT NOT NULL DEFAULT '{}',
	updated_at     INTEGER NOT NULL,
	last_sample_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS machine_metrics (
	machine_id    TEXT NOT NULL,
	ts            INTEGER NOT NULL,
	step          INTEGER NOT NULL,
	cpu           REAL,
	load          REAL,
	mem_used      INTEGER NOT NULL DEFAULT 0,
	mem_total     INTEGER NOT NULL DEFAULT 0,
	net_rx        REAL,
	net_tx        REAL,
	disk_used     INTEGER NOT NULL DEFAULT 0,
	disk_total    INTEGER NOT NULL DEFAULT 0,
	samples       INTEGER NOT NULL DEFAULT 1,
	cpu_sum       REAL NOT NULL DEFAULT 0,
	cpu_cnt       INTEGER NOT NULL DEFAULT 0,
	cpu_max       REAL,
	load_sum      REAL NOT NULL DEFAULT 0,
	load_cnt      INTEGER NOT NULL DEFAULT 0,
	load_max      REAL,
	mem_used_sum  REAL NOT NULL DEFAULT 0,
	mem_used_max  INTEGER NOT NULL DEFAULT 0,
	rx_sum        REAL NOT NULL DEFAULT 0,
	rx_cnt        INTEGER NOT NULL DEFAULT 0,
	tx_sum        REAL NOT NULL DEFAULT 0,
	tx_cnt        INTEGER NOT NULL DEFAULT 0,
	disk_used_sum REAL NOT NULL DEFAULT 0,
	min_ts        INTEGER NOT NULL DEFAULT 0,
	max_ts        INTEGER NOT NULL DEFAULT 0,
	ts_sum        REAL NOT NULL DEFAULT 0,
	PRIMARY KEY (machine_id, ts, step)
);
CREATE INDEX IF NOT EXISTS machine_metrics_raw ON machine_metrics(ts) WHERE step = 10;
CREATE INDEX IF NOT EXISTS machine_metrics_1m  ON machine_metrics(ts) WHERE step = 60;
CREATE TABLE IF NOT EXISTS machine_blackbox (
	machine_id TEXT NOT NULL,
	ts         INTEGER NOT NULL,
	mem_used   INTEGER NOT NULL,
	mem_total  INTEGER NOT NULL,
	cpu        REAL,
	load       REAL,
	procs      TEXT NOT NULL,
	PRIMARY KEY (machine_id, ts)
);
CREATE INDEX IF NOT EXISTS machine_blackbox_ts ON machine_blackbox(ts);
CREATE TABLE IF NOT EXISTS machine_gaps (
	machine_id TEXT NOT NULL,
	start_ts   INTEGER NOT NULL,
	end_ts     INTEGER NOT NULL,
	PRIMARY KEY (machine_id, start_ts)
);
CREATE INDEX IF NOT EXISTS machine_gaps_end ON machine_gaps(end_ts);
CREATE INDEX IF NOT EXISTS machine_gaps_machine_end ON machine_gaps(machine_id, end_ts);
`

type metricsDB struct {
	db *sql.DB
}

func openMetricsDB(path string) (*metricsDB, error) {
	// IMMEDIATE transactions take the reserved lock up front, so the metrics
	// and usage pools sharing this file serialize through busy_timeout instead
	// of hitting an instant SQLITE_BUSY when a read-only transaction upgrades
	// to a writer while the other pool already holds the lock.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(metricsSchema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateMetricsDB(db); err != nil {
		db.Close()
		return nil, err
	}
	// Earlier databases gain max_ts in migrateMetricsDB.
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS machine_metrics_end
		ON machine_metrics(machine_id, ` + metricsSampleEnd + `)`); err != nil {
		db.Close()
		return nil, err
	}
	return &metricsDB{db: db}, nil
}

// migrateMetricsDB upgrades earlier metrics.db schemas idempotently so existing
// hubs gain mergeable rollup stats and persisted token snapshots cleanly.
func migrateMetricsDB(db *sql.DB) error {
	ensureCols := func(table string, cols []struct{ name, def string }) (bool, error) {
		rows, err := db.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			return false, err
		}
		have := map[string]bool{}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				return false, err
			}
			have[name] = true
		}
		rows.Close()
		added := false
		for _, c := range cols {
			if have[c.name] {
				continue
			}
			if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN " + c.name + " " + c.def); err != nil {
				return false, err
			}
			added = true
		}
		return added, nil
	}

	if _, err := ensureCols("machine_systems", []struct{ name, def string }{
		{"tokens", "TEXT NOT NULL DEFAULT '{}'"},
	}); err != nil {
		return err
	}
	addedStats, err := ensureCols("machine_metrics", []struct{ name, def string }{
		{"samples", "INTEGER NOT NULL DEFAULT 1"},
		{"cpu_sum", "REAL NOT NULL DEFAULT 0"},
		{"cpu_cnt", "INTEGER NOT NULL DEFAULT 0"},
		{"cpu_max", "REAL"},
		{"load_sum", "REAL NOT NULL DEFAULT 0"},
		{"load_cnt", "INTEGER NOT NULL DEFAULT 0"},
		{"load_max", "REAL"},
		{"mem_used_sum", "REAL NOT NULL DEFAULT 0"},
		{"mem_used_max", "INTEGER NOT NULL DEFAULT 0"},
		{"rx_sum", "REAL NOT NULL DEFAULT 0"},
		{"rx_cnt", "INTEGER NOT NULL DEFAULT 0"},
		{"tx_sum", "REAL NOT NULL DEFAULT 0"},
		{"tx_cnt", "INTEGER NOT NULL DEFAULT 0"},
		{"disk_used_sum", "REAL NOT NULL DEFAULT 0"},
	})
	if err != nil {
		return err
	}
	if addedStats {
		_, err = db.Exec(`
			UPDATE machine_metrics SET
				samples = CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END,
				cpu_sum = CASE WHEN cpu IS NOT NULL THEN cpu * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				cpu_cnt = CASE WHEN cpu IS NOT NULL THEN (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				cpu_max = cpu,
				load_sum = CASE WHEN load IS NOT NULL THEN load * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				load_cnt = CASE WHEN load IS NOT NULL THEN (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				load_max = load,
				mem_used_sum = CAST(mem_used AS REAL) * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END),
				mem_used_max = mem_used,
				rx_sum = CASE WHEN net_rx IS NOT NULL THEN net_rx * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				rx_cnt = CASE WHEN net_rx IS NOT NULL THEN (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				tx_sum = CASE WHEN net_tx IS NOT NULL THEN net_tx * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				tx_cnt = CASE WHEN net_tx IS NOT NULL THEN (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END) ELSE 0 END,
				disk_used_sum = CAST(disk_used AS REAL) * (CASE WHEN step > 10 THEN MAX(1, step / 10) ELSE 1 END)`)
		if err != nil {
			return err
		}
	}
	addedTimeBounds, err := ensureCols("machine_metrics", []struct{ name, def string }{
		{"min_ts", "INTEGER NOT NULL DEFAULT 0"},
		{"max_ts", "INTEGER NOT NULL DEFAULT 0"},
		{"ts_sum", "REAL NOT NULL DEFAULT 0"},
	})
	if err != nil {
		return err
	}
	if addedTimeBounds {
		_, err = db.Exec(`
			UPDATE machine_metrics SET
				min_ts = CASE WHEN min_ts = 0 THEN ts ELSE min_ts END,
				max_ts = CASE WHEN max_ts = 0 THEN ts ELSE max_ts END,
				ts_sum = CASE WHEN ts_sum = 0 THEN CAST(ts AS REAL) * MAX(1, samples) ELSE ts_sum END
			WHERE min_ts = 0 OR max_ts = 0 OR ts_sum = 0`)
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *metricsDB) Close() error {
	if m == nil || m.db == nil {
		return nil
	}
	return m.db.Close()
}

func (m *metricsDB) LoadRetention(ctx context.Context) (metricsRetention, bool, error) {
	var raw string
	err := m.db.QueryRowContext(ctx, `SELECT v FROM metrics_config WHERE k = 'retention'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultMetricsRetention(), false, nil
	}
	if err != nil {
		return defaultMetricsRetention(), false, err
	}
	var ret metricsRetention
	if err := json.Unmarshal([]byte(raw), &ret); err != nil {
		return defaultMetricsRetention(), false, err
	}
	if err := ret.validate(); err != nil {
		return defaultMetricsRetention(), false, err
	}
	return ret, true, nil
}

func (m *metricsDB) SaveRetention(ctx context.Context, ret metricsRetention) error {
	if err := ret.validate(); err != nil {
		return err
	}
	b, err := json.Marshal(ret)
	if err != nil {
		return err
	}
	_, err = m.db.ExecContext(ctx, `
		INSERT INTO metrics_config (k, v) VALUES ('retention', ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, string(b))
	return err
}

type metricsMachineBatch struct {
	MachineID string
	System    *sysInfo
	Disks     []sysDisk
	Versions  map[string]string
	Tokens    *tokenReport
	UpdatedAt int64
	Samples   []sysSample
}

type metricsStoredSystem struct {
	System       sysInfo
	Disks        []sysDisk
	Versions     map[string]string
	Tokens       *tokenReport
	UpdatedAt    int64
	LastSampleAt int64
}

type metricsGap struct {
	From int64  `json:"from"`
	To   int64  `json:"to"`
	Kind string `json:"kind"`
}

type metricsPoint struct {
	T         int64    `json:"t"`
	Gap       bool     `json:"gap,omitempty"`
	CPU       *float64 `json:"cpu,omitempty"`
	CPUMax    *float64 `json:"cpu_max,omitempty"`
	Load      *float64 `json:"load,omitempty"`
	LoadMax   *float64 `json:"load_max,omitempty"`
	MemUsed   uint64   `json:"mem_used,omitempty"`
	MemMax    uint64   `json:"mem_max,omitempty"`
	MemTotal  uint64   `json:"mem_total,omitempty"`
	RX        *float64 `json:"rx,omitempty"`
	TX        *float64 `json:"tx,omitempty"`
	DiskUsed  uint64   `json:"disk_used,omitempty"`
	DiskTotal uint64   `json:"disk_total,omitempty"`
}

type metricsBlackbox struct {
	T        int64     `json:"t"`
	MemUsed  uint64    `json:"mem_used"`
	MemTotal uint64    `json:"mem_total"`
	CPU      *float64  `json:"cpu,omitempty"`
	Load     *float64  `json:"load,omitempty"`
	Procs    []sysProc `json:"procs"`
}

// WriteBatch persists a collection round's systems, raw 10s samples, real outage
// gaps, and >=85% blackbox Top-5 snapshots in a single SQLite transaction.
func (m *metricsDB) WriteBatch(ctx context.Context, batches []metricsMachineBatch) error {
	if len(batches) == 0 {
		return nil
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	sysStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO machine_systems (machine_id, system, disks, versions, tokens, updated_at, last_sample_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(machine_id) DO UPDATE SET
			system = excluded.system,
			disks = excluded.disks,
			versions = excluded.versions,
			tokens = CASE WHEN excluded.tokens != '{}' THEN excluded.tokens ELSE machine_systems.tokens END,
			updated_at = excluded.updated_at,
			last_sample_at = MAX(machine_systems.last_sample_at, excluded.last_sample_at)`)
	if err != nil {
		return err
	}
	defer sysStmt.Close()

	sampleStmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO machine_metrics (
			machine_id, ts, step, cpu, load, mem_used, mem_total, net_rx, net_tx, disk_used, disk_total,
			samples, cpu_sum, cpu_cnt, cpu_max, load_sum, load_cnt, load_max,
			mem_used_sum, mem_used_max, rx_sum, rx_cnt, tx_sum, tx_cnt, disk_used_sum,
			min_ts, max_ts, ts_sum
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer sampleStmt.Close()

	bbStmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO machine_blackbox (machine_id, ts, mem_used, mem_total, cpu, load, procs)
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer bbStmt.Close()

	for _, b := range batches {
		samples := make([]sysSample, 0, len(b.Samples))
		for _, s := range b.Samples {
			if s.T > 0 {
				samples = append(samples, s)
			}
		}
		sort.Slice(samples, func(i, j int) bool { return samples[i].T < samples[j].T })
		var maxTS int64
		if len(samples) > 0 {
			maxTS = samples[len(samples)-1].T
			if err := recordBatchGaps(ctx, tx, b.MachineID, samples); err != nil {
				return err
			}
		}
		if b.System != nil {
			sysJSON, _ := json.Marshal(b.System)
			disks := b.Disks
			if disks == nil {
				disks = []sysDisk{}
			}
			disksJSON, _ := json.Marshal(disks)
			vers := b.Versions
			if vers == nil {
				vers = map[string]string{}
			}
			versJSON, _ := json.Marshal(vers)
			tokJSON := "{}"
			if b.Tokens != nil && (len(b.Tokens.Recent) > 0 || b.Tokens.Today > 0 || b.Tokens.Minute > 0) {
				if raw, err := json.Marshal(b.Tokens); err == nil {
					tokJSON = string(raw)
				}
			}
			if _, err := sysStmt.ExecContext(ctx, b.MachineID, string(sysJSON), string(disksJSON), string(versJSON), tokJSON, b.UpdatedAt, maxTS); err != nil {
				return err
			}
		}
		for _, s := range samples {
			cpuSum, cpuCnt := floatStat(s.CPU)
			loadSum, loadCnt := floatStat(s.Load)
			rxSum, rxCnt := floatStat(s.RX)
			txSum, txCnt := floatStat(s.TX)
			if _, err := sampleStmt.ExecContext(ctx,
				b.MachineID, s.T, metricsRawStep,
				nullableFloat(s.CPU), nullableFloat(s.Load),
				int64(s.MemUsed), int64(s.MemTotal),
				nullableFloat(s.RX), nullableFloat(s.TX),
				int64(s.DiskUsed), int64(s.DiskTotal),
				cpuSum, cpuCnt, nullableFloat(s.CPU),
				loadSum, loadCnt, nullableFloat(s.Load),
				float64(s.MemUsed), int64(s.MemUsed),
				rxSum, rxCnt, txSum, txCnt, float64(s.DiskUsed),
				s.T, s.T, float64(s.T),
			); err != nil {
				return err
			}
			if len(s.TopMem) > 0 {
				procsJSON, _ := json.Marshal(s.TopMem)
				if _, err := bbStmt.ExecContext(ctx,
					b.MachineID, s.T, int64(s.MemUsed), int64(s.MemTotal),
					nullableFloat(s.CPU), nullableFloat(s.Load), string(procsJSON),
				); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

// metricsDeleteTx manages a machine deletion transaction directly on a pinned
// *sql.Conn so a COMMIT failure (e.g. a deferred SQLite constraint error)
// always executes an explicit ROLLBACK on the exact same connection before
// returning it to the pool.
type metricsDeleteTx struct {
	conn   *sql.Conn
	ctx    context.Context
	active bool
}

func (m *metricsDB) beginDeleteMachine(ctx context.Context, machineID string) (*metricsDeleteTx, error) {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		_ = conn.Close()
		return nil, err
	}
	tx := &metricsDeleteTx{conn: conn, ctx: ctx, active: true}
	for _, q := range []string{
		`DELETE FROM machine_systems WHERE machine_id = ?`,
		`DELETE FROM machine_metrics WHERE machine_id = ?`,
		`DELETE FROM machine_blackbox WHERE machine_id = ?`,
		`DELETE FROM machine_gaps WHERE machine_id = ?`,
	} {
		if _, err := conn.ExecContext(ctx, q, machineID); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

func (t *metricsDeleteTx) Commit() error {
	if t == nil || t.conn == nil || !t.active {
		return nil
	}
	if _, err := t.conn.ExecContext(t.ctx, `COMMIT`); err != nil {
		return err
	}
	t.active = false
	closeErr := t.conn.Close()
	t.conn = nil
	return closeErr
}

func (t *metricsDeleteTx) Rollback() error {
	if t == nil || t.conn == nil {
		return nil
	}
	var rbErr error
	if t.active {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), metricsDeleteTimeout)
		_, err := t.conn.ExecContext(rbCtx, `ROLLBACK`)
		cancel()
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "no transaction is active") {
			rbErr = err
		}
		t.active = false
	}
	closeErr := t.conn.Close()
	t.conn = nil
	if rbErr != nil {
		return rbErr
	}
	return closeErr
}

func (m *metricsDB) DeleteMachine(ctx context.Context, machineID string) error {
	tx, err := m.beginDeleteMachine(ctx, machineID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return err
	}
	return nil
}

func floatStat(p *float64) (float64, int) {
	if p == nil {
		return 0, 0
	}
	return *p, 1
}

func nullableFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
