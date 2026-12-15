package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	metricsHistoryPath   = "/api/metrics/history"
	metricsSummaryPath   = "/api/metrics/summary"
	metricsRetentionPath = "/api/metrics/retention"
	metricsDBFilename    = "metrics.db"
	metricsFetchTimeout  = 4 * time.Second
	metricsFetchParallel = 8
	metricsFreshWindow   = 30 * time.Second
	metricsMaintainEvery = time.Minute
	metricsCollectOffset = time.Second // wait 1s past whole 10s ticks so nodes finish sampling first
	metricsMaxBodyBytes  = 4 << 20
	metricsDeleteTimeout = 5 * time.Second
)

type metricsLatest struct {
	Sample metricsPoint
	System sysInfo
	LastAt time.Time
	Fresh  bool
}

type metricsHub struct {
	srv *Server
	db  *metricsDB
	now func() time.Time // injectable in tests

	cancel context.CancelFunc
	done   chan struct{}

	// writeMu serializes all SQLite mutations and their corresponding in-memory
	// cache publication (lock order: always writeMu -> mu, never reverse).
	writeMu sync.Mutex

	mu        sync.RWMutex
	retention metricsRetention
	systems   map[string]metricsStoredSystem
	latest    map[string]metricsPoint
	lastT     map[string]int64
	tokens    map[string]tokenReport
	gen       map[string]uint64
	lastMain  time.Time
}

func startMetricsHub(parent context.Context, srv *Server, dataDir string) (*metricsHub, error) {
	db, err := openMetricsDB(filepath.Join(dataDir, metricsDBFilename))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	h := newMetricsHub(srv, db, cancel)
	h.hydrate(ctx)
	go h.run(ctx)
	return h, nil
}

func newMetricsHub(srv *Server, db *metricsDB, cancel context.CancelFunc) *metricsHub {
	return &metricsHub{
		srv:       srv,
		db:        db,
		now:       time.Now,
		cancel:    cancel,
		done:      make(chan struct{}),
		retention: defaultMetricsRetention(),
		systems:   map[string]metricsStoredSystem{},
		latest:    map[string]metricsPoint{},
		lastT:     map[string]int64{},
		tokens:    map[string]tokenReport{},
		gen:       map[string]uint64{},
	}
}

func (h *metricsHub) Close() error {
	if h == nil {
		return nil
	}
	if h.cancel != nil {
		h.cancel()
		<-h.done
	}
	return h.db.Close()
}

func (h *metricsHub) Retention() metricsRetention {
	if h == nil {
		return defaultMetricsRetention()
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.retention
}

// SetRetention persists the retention policy and publishes it in memory under
// the same writeMu critical section so concurrent updates never invert DB vs RAM.
func (h *metricsHub) SetRetention(ctx context.Context, ret metricsRetention) error {
	if err := ret.validate(); err != nil {
		return err
	}
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	if err := h.db.SaveRetention(ctx, ret); err != nil {
		return err
	}
	h.mu.Lock()
	h.retention = ret
	h.mu.Unlock()
	return nil
}

func applyRetentionEnv(base metricsRetention) metricsRetention {
	ret := base
	for _, item := range []struct {
		env string
		dst *int64
	}{
		{"COLLIE_METRICS_RETENTION_RAW", &ret.RawSeconds},
		{"COLLIE_METRICS_RETENTION_1M", &ret.OneMinSeconds},
		{"COLLIE_METRICS_RETENTION_10M", &ret.TenMinSeconds},
	} {
		if raw := os.Getenv(item.env); raw != "" {
			if sec, err := parseMetricsDuration(raw); err == nil {
				*item.dst = sec
			} else {
				log.Printf("metrics: ignoring %s=%q: %v", item.env, raw, err)
			}
		}
	}
	if err := ret.validate(); err != nil {
		log.Printf("metrics: invalid env retention (%v), keeping %+v", err, base)
		return base
	}
	return ret
}

func (h *metricsHub) hydrate(ctx context.Context) {
	ret := defaultMetricsRetention()
	if saved, ok, err := h.db.LoadRetention(ctx); err != nil {
		log.Printf("metrics: load retention: %v", err)
	} else if ok {
		ret = saved
	}
	ret = applyRetentionEnv(ret)

	systems, err := h.db.LoadSystems(ctx)
	if err != nil {
		log.Printf("metrics: load systems: %v", err)
	}
	latest, err := h.db.LoadLatestSamples(ctx)
	if err != nil {
		log.Printf("metrics: load latest: %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retention = ret
	for id, st := range systems {
		h.systems[id] = st
		if st.LastSampleAt > h.lastT[id] {
			h.lastT[id] = st.LastSampleAt
		}
		if st.Tokens != nil {
			h.tokens[id] = *st.Tokens
		}
	}
	for id, pt := range latest {
		h.latest[id] = pt
		if pt.T > h.lastT[id] {
			h.lastT[id] = pt.T
		}
	}
}

func (h *metricsHub) run(ctx context.Context) {
	defer close(h.done)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Second):
	}
	h.collectOnce(ctx, h.now())
	for {
		now := h.now()
		next := now.Truncate(sysEvery).Add(sysEvery + metricsCollectOffset)
		if !next.After(now) {
			next = next.Add(sysEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
		tickNow := h.now()
		h.collectOnce(ctx, tickNow)
		if h.lastMain.IsZero() || tickNow.Sub(h.lastMain) >= metricsMaintainEvery {
			h.lastMain = tickNow
			if err := h.maintainOnce(ctx, tickNow); err != nil && ctx.Err() == nil {
				log.Printf("metrics: maintain: %v", err)
			}
		}
	}
}

func (h *metricsHub) maintainOnce(ctx context.Context, now time.Time) error {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	h.mu.RLock()
	ret := h.retention
	h.mu.RUnlock()
	return h.db.Maintain(ctx, now, ret)
}

func (h *metricsHub) collectOnce(ctx context.Context, now time.Time) {
	if h.srv == nil || h.srv.herdr == nil {
		return
	}
	machines := h.srv.herdr.Machines()
	type fetched struct {
		id       string
		gen      uint64
		pairHash string
		rep      sysReport
		ok       bool
	}
	results := make([]fetched, len(machines))
	sem := make(chan struct{}, metricsFetchParallel)
	var wg sync.WaitGroup
	for i, m := range machines {
		if !m.Local && !m.Online {
			continue
		}
		wg.Add(1)
		go func(idx int, machine Machine) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			startGen, since := h.cursorState(machine.ID)
			pairHash, paired := h.pairedMachineHash(machine.ID)
			if !paired {
				return
			}
			rep, ok := h.fetchReport(ctx, machine, since)
			if ok {
				results[idx] = fetched{id: machine.ID, gen: startGen, pairHash: pairHash, rep: rep, ok: true}
			}
		}(i, m)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	nowUnix := now.Unix()
	h.writeMu.Lock()
	defer h.writeMu.Unlock()

	var batches []metricsMachineBatch
	tokensByID := map[string]*tokenReport{}
	for _, r := range results {
		if !r.ok {
			continue
		}
		curGen, prevT := h.cursorState(r.id)
		if curGen != r.gen {
			continue
		}
		curHash, paired := h.pairedMachineHash(r.id)
		if !paired || curHash != r.pairHash {
			continue
		}
		var freshSamples []sysSample
		for _, s := range r.rep.Samples {
			if s.T <= prevT || s.T <= 0 || s.T > nowUnix+60 {
				continue
			}
			freshSamples = append(freshSamples, s)
		}
		sysCopy := r.rep.System
		var tokPtr *tokenReport
		if len(r.rep.Tokens.Recent) > 0 || r.rep.Tokens.Today > 0 || r.rep.Tokens.Minute > 0 {
			tk := r.rep.Tokens
			tokPtr = &tk
			tokensByID[r.id] = &tk
		}
		batches = append(batches, metricsMachineBatch{
			MachineID: r.id,
			System:    &sysCopy,
			Disks:     r.rep.Disks,
			Versions:  r.rep.Versions,
			Tokens:    tokPtr,
			UpdatedAt: nowUnix,
			Samples:   freshSamples,
		})
	}
	if len(batches) == 0 {
		return
	}
	if err := h.db.WriteBatch(ctx, batches); err != nil {
		if ctx.Err() == nil {
			log.Printf("metrics: write batch: %v", err)
		}
		return
	}

	// Publish to in-memory cache while still holding writeMu so DeleteMachine
	// cannot interleave between DB commit and RAM update.
	h.mu.Lock()
	for _, b := range batches {
		maxT := h.lastT[b.MachineID]
		for _, s := range b.Samples {
			if s.T > maxT {
				maxT = s.T
				h.latest[b.MachineID] = metricsPoint{
					T:         s.T,
					CPU:       s.CPU,
					Load:      s.Load,
					MemUsed:   s.MemUsed,
					MemTotal:  s.MemTotal,
					RX:        s.RX,
					TX:        s.TX,
					DiskUsed:  s.DiskUsed,
					DiskTotal: s.DiskTotal,
				}
			}
		}
		h.lastT[b.MachineID] = maxT
		tk := tokensByID[b.MachineID]
		if tk == nil {
			if prev, ok := h.tokens[b.MachineID]; ok {
				cp := prev
				tk = &cp
			}
		} else {
			h.tokens[b.MachineID] = *tk
		}
		if b.System != nil {
			h.systems[b.MachineID] = metricsStoredSystem{
				System:       *b.System,
				Disks:        b.Disks,
				Versions:     b.Versions,
				Tokens:       tk,
				UpdatedAt:    b.UpdatedAt,
				LastSampleAt: maxT,
			}
		}
	}
	h.mu.Unlock()
}

func (h *metricsHub) pairedMachineHash(id string) (string, bool) {
	if id == "" || h.srv == nil || h.srv.auths == nil {
		return "", true
	}
	for _, d := range h.srv.auths.list() {
		if d.ID == id && d.Kind == "machine" {
			return d.Hash, true
		}
	}
	return "", false
}

func (h *metricsHub) cursorState(id string) (uint64, int64) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.gen[id], h.lastT[id]
}

func (h *metricsHub) fetchReport(ctx context.Context, m Machine, since int64) (sysReport, bool) {
	if m.Local {
		if h.srv.sysmon == nil {
			return sysReport{}, false
		}
		return h.srv.sysmon.report(since), true
	}
	client, err := h.srv.herdr.Client(m.ID)
	if err != nil {
		return sysReport{}, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, metricsFetchTimeout)
	defer cancel()
	url := fmt.Sprintf("http://node/api/sysmon?since=%d", since)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return sysReport{}, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return sysReport{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return sysReport{}, false
	}
	var rep sysReport
	if err := json.NewDecoder(io.LimitReader(resp.Body, metricsMaxBodyBytes)).Decode(&rep); err != nil {
		return sysReport{}, false
	}
	return rep, true
}

// DeleteMachine wipes all persisted rows for id using an independent bounded
// context (so caller cancellation cannot leave stale data), then bumps the
// pairing generation and clears in-memory caches atomically under writeMu.
func (h *metricsHub) DeleteMachine(ctx context.Context, id string) error {
	_, err := h.DeleteMachineWith(ctx, id, "", nil, nil)
	return err
}

// DeleteMachineWith coordinates metrics.db deletion with herd.db auth removal
// under writeMu: it stages metrics.db DELETEs in an uncommitted transaction,
// persists auth removal via onPersist, and only commits metrics.db once auth
// persistence succeeds. If either store fails, the other rolls back so both DBs
// and in-memory caches remain intact and safely retryable.
func (h *metricsHub) DeleteMachineWith(
	ctx context.Context,
	id, expectedHash string,
	onPersist func() (*Device, error),
	onRollback func(*Device) error,
) (*Device, error) {
	if h == nil || id == "" {
		if onPersist != nil {
			return onPersist()
		}
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), metricsDeleteTimeout)
	defer cancel()

	h.writeMu.Lock()
	defer h.writeMu.Unlock()

	if expectedHash != "" {
		curHash, ok := h.pairedMachineHash(id)
		if !ok || curHash != expectedHash {
			return nil, nil
		}
	}

	metricsTx, err := h.db.beginDeleteMachine(delCtx, id)
	if err != nil {
		log.Printf("metrics: delete machine %s: %v", id, err)
		return nil, err
	}
	defer func() {
		if rbErr := metricsTx.Rollback(); rbErr != nil {
			log.Printf("metrics: rollback delete machine %s: %v", id, rbErr)
		}
	}()

	var removed *Device
	if onPersist != nil {
		removed, err = onPersist()
		if err != nil {
			log.Printf("metrics: persist unpair %s: %v", id, err)
			return nil, err
		}
		if removed == nil {
			return nil, nil
		}
	}

	if err := metricsTx.Commit(); err != nil {
		log.Printf("metrics: commit delete machine %s: %v", id, err)
		rbErr := metricsTx.Rollback()
		if rbErr != nil {
			log.Printf("metrics: rollback delete machine %s: %v", id, rbErr)
		}
		restored := false
		if rbErr == nil && removed != nil && onRollback != nil {
			if rerr := onRollback(removed); rerr != nil {
				log.Printf("metrics: rollback unpair %s: %v", id, rerr)
			} else {
				restored = true
			}
		}
		if !restored {
			h.mu.Lock()
			h.gen[id]++
			h.mu.Unlock()
		}
		return nil, err
	}

	h.mu.Lock()
	h.gen[id]++
	delete(h.systems, id)
	delete(h.latest, id)
	delete(h.lastT, id)
	delete(h.tokens, id)
	h.mu.Unlock()
	return removed, nil
}

// Latest returns the most recently persisted sample for machineID and whether
// it is fresh (<= 30s old). Intended for callers like Router or resource guard
// so they never need to re-poll nodes.
func (h *metricsHub) Latest(machineID string) (metricsLatest, bool) {
	if h == nil {
		return metricsLatest{}, false
	}
	h.mu.RLock()
	pt, ok := h.latest[machineID]
	st := h.systems[machineID]
	lastT := h.lastT[machineID]
	h.mu.RUnlock()
	if !ok || lastT == 0 {
		return metricsLatest{}, false
	}
	lastAt := time.Unix(lastT, 0)
	return metricsLatest{
		Sample: pt,
		System: st.System,
		LastAt: lastAt,
		Fresh:  h.now().Sub(lastAt) <= metricsFreshWindow,
	}, true
}
