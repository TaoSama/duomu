package duomu

import (
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	metricsGuardMiB            uint64 = 1024 * 1024
	metricsGuardGiB            uint64 = 1024 * metricsGuardMiB
	metricsGuardWarnFloorLarge        = 4 * metricsGuardGiB
	metricsGuardWarnFloorSmall        = 2 * metricsGuardGiB
	metricsGuardWarnSmallMax          = 32 * metricsGuardGiB
	metricsGuardCritFloor             = 2 * metricsGuardGiB
	metricsGuardPSICrit               = 15.0
	metricsGuardConfirmSamples        = 2
	metricsGuardLoadWarnPer           = 1.5
	metricsGuardLoadCritPer           = 3.0
)

// metricsWatermarks holds read-only curve reference levels aligned with the
// node resource guard's effective thresholds. Alerting and spawn circuit-breaking
// are owned by the resource guard; metricsHub never sends notifications.
type metricsWatermarks struct {
	BlackboxMemPct         float64 `json:"blackbox_mem_pct"`
	MemWarnPct             float64 `json:"mem_warn_pct"`
	MemCritPct             float64 `json:"mem_crit_pct"`
	GuardMemWarnPct        float64 `json:"guard_mem_warn_pct"`
	GuardMemCritPct        float64 `json:"guard_mem_crit_pct"`
	GuardMemCritAvailBytes uint64  `json:"guard_mem_crit_avail_bytes,omitempty"`
	GuardPSICrit           float64 `json:"guard_psi_crit"`
	GuardConfirmSamples    int     `json:"guard_confirm_samples"`
	LoadWarnPer            float64 `json:"load_warn_per_core"`
	LoadCritPer            float64 `json:"load_crit_per_core"`
}

func defaultMetricsWatermarks() metricsWatermarks {
	return metricsWatermarksFor(0, os.Getenv("COLLIE_MEM_WARN_PCT"))
}

// metricsWatermarksFor computes the exact read-only memory warning/critical
// thresholds matching the resource guard formula (calcMemThresholds) for a
// host with memTotal bytes and optional COLLIE_MEM_WARN_PCT override.
func metricsWatermarksFor(memTotal uint64, warnPctEnv string) metricsWatermarks {
	wm := metricsWatermarks{
		BlackboxMemPct:      blackboxMemPct,
		MemWarnPct:          blackboxMemPct,
		MemCritPct:          blackboxCritPct,
		GuardMemWarnPct:     blackboxMemPct,
		GuardMemCritPct:     blackboxCritPct,
		GuardPSICrit:        metricsGuardPSICrit,
		GuardConfirmSamples: metricsGuardConfirmSamples,
		LoadWarnPer:         metricsGuardLoadWarnPer,
		LoadCritPer:         metricsGuardLoadCritPer,
	}
	if memTotal == 0 {
		return wm
	}
	warnEnter, critEnter := calcMetricsGuardMemBytes(memTotal, warnPctEnv)
	warnUsed := roundTenths((1.0 - float64(warnEnter)/float64(memTotal)) * 100.0)
	critUsed := roundTenths((1.0 - float64(critEnter)/float64(memTotal)) * 100.0)
	wm.GuardMemWarnPct = warnUsed
	wm.GuardMemCritPct = critUsed
	wm.GuardMemCritAvailBytes = critEnter
	wm.MemCritPct = critUsed
	return wm
}

func calcMetricsGuardMemBytes(totalBytes uint64, warnPctEnv string) (warnEnter, critEnter uint64) {
	warnPct := 15.0
	if s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(warnPctEnv), "%")); s != "" {
		if v, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v <= 95 {
			warnPct = v
		}
	}
	pctBytes := func(pct float64) uint64 {
		if pct <= 0 {
			return 0
		}
		return uint64(float64(totalBytes) * (pct / 100.0))
	}
	warnFloor := metricsGuardWarnFloorLarge
	if totalBytes < metricsGuardWarnSmallMax {
		warnFloor = metricsGuardWarnFloorSmall
	}
	warnFloor = min(warnFloor, totalBytes/3)
	warnEnter = max(pctBytes(warnPct), warnFloor)

	critPct := 8.0
	if warnPct < 13.5 {
		critPct = warnPct * 0.6
	}
	minBand := min(400*metricsGuardMiB, max(uint64(2), warnEnter/4))
	critCap := warnEnter - minBand
	critFloor := min(metricsGuardCritFloor, critCap)
	critEnter = min(max(pctBytes(critPct), critFloor), critCap)
	if critEnter == 0 {
		critEnter = max(uint64(1), warnEnter/2)
	}
	return warnEnter, critEnter
}

func roundTenths(v float64) float64 {
	return math.Round(v*10) / 10
}

type metricsHistoryResp struct {
	Machine        string            `json:"machine"`
	Online         bool              `json:"online"`
	Range          string            `json:"range"`
	Step           int64             `json:"step"`
	From           int64             `json:"from"`
	To             int64             `json:"to"`
	Anchored       bool              `json:"anchored,omitempty"`
	LastSampleAt   int64             `json:"last_sample_at,omitempty"`
	System         sysInfo           `json:"system"`
	Disks          []sysDisk         `json:"disks"`
	Versions       map[string]string `json:"versions"`
	Points         []metricsPoint    `json:"points"`
	Gaps           []metricsGap      `json:"gaps,omitempty"`
	Blackbox       []metricsBlackbox `json:"blackbox"`
	LatestBlackbox *metricsBlackbox  `json:"latest_blackbox,omitempty"`
	Watermarks     metricsWatermarks `json:"watermarks"`
	Retention      metricsRetention  `json:"retention"`
}

func (s *Server) getMetricsHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.metrics == nil {
		writeJSON(w, 503, map[string]any{"error": "监控持久化未启用"})
		return
	}
	device, ok := s.machineReportDevice(r)
	if !ok {
		machineReportError(w, 404, "找不到这台电脑", "unknown_machine")
		return
	}
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "1h"
	}
	span, step, err := metricsRangeSpec(rng)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	id := device.ID
	now := s.metrics.now()
	nowUnix := now.Unix()
	lastAt, _ := s.metrics.db.LastSampleAt(r.Context(), id)

	to := nowUnix
	anchored := false
	if r.URL.Query().Get("anchor") == "last" && lastAt > 0 && lastAt < nowUnix {
		to = lastAt
		anchored = true
	} else if rawTo := strings.TrimSpace(r.URL.Query().Get("to")); rawTo != "" {
		parsedTo, err := strconv.ParseInt(rawTo, 10, 64)
		if err != nil || parsedTo <= 0 {
			writeJSON(w, 400, map[string]any{"error": "invalid to timestamp"})
			return
		}
		if parsedTo < nowUnix {
			to = parsedTo
			anchored = true
		}
	}
	from := to - int64(span/time.Second)

	online := id == ""
	if id != "" && s.herdr != nil {
		if m, err := s.herdr.machine(id); err == nil && m.Online {
			online = true
		}
	}

	pts, err := s.metrics.db.QuerySeries(r.Context(), id, from, to, step)
	if err != nil {
		log.Printf("metrics: query history %q: %v", id, err)
		writeJSON(w, 500, map[string]any{"error": "读取监控历史失败"})
		return
	}
	gaps, err := s.metrics.db.QueryGaps(r.Context(), id, from, to, lastAt, online)
	if err != nil {
		gaps = nil
	}
	bb, err := s.metrics.db.QueryBlackbox(r.Context(), id, from, to, 20)
	if err != nil {
		log.Printf("metrics: query blackbox %q: %v", id, err)
		bb = []metricsBlackbox{}
	}
	var latestBB *metricsBlackbox
	if len(bb) == 0 {
		if recent, err := s.metrics.db.QueryBlackbox(r.Context(), id, 0, nowUnix, 1); err == nil && len(recent) > 0 {
			snap := recent[len(recent)-1]
			latestBB = &snap
		}
	}

	s.metrics.mu.RLock()
	st := s.metrics.systems[id]
	latestPt := s.metrics.latest[id]
	ret := s.metrics.retention
	s.metrics.mu.RUnlock()

	memTotal := latestPt.MemTotal
	for i := len(pts) - 1; i >= 0 && memTotal == 0; i-- {
		if !pts[i].Gap && pts[i].MemTotal > 0 {
			memTotal = pts[i].MemTotal
		}
	}
	if memTotal == 0 && len(bb) > 0 {
		memTotal = bb[len(bb)-1].MemTotal
	}
	if memTotal == 0 && latestBB != nil {
		memTotal = latestBB.MemTotal
	}

	disks := st.Disks
	if disks == nil {
		disks = []sysDisk{}
	}
	vers := st.Versions
	if vers == nil {
		vers = map[string]string{}
	}
	writeJSON(w, 200, metricsHistoryResp{
		Machine:        id,
		Online:         online,
		Range:          rng,
		Step:           step,
		From:           from,
		To:             to,
		Anchored:       anchored,
		LastSampleAt:   lastAt,
		System:         st.System,
		Disks:          disks,
		Versions:       vers,
		Points:         pts,
		Gaps:           gaps,
		Blackbox:       bb,
		LatestBlackbox: latestBB,
		Watermarks:     metricsWatermarksFor(memTotal, os.Getenv("COLLIE_MEM_WARN_PCT")),
		Retention:      ret,
	})
}

type metricsSummaryMachine struct {
	ID            string            `json:"id"`
	Online        bool              `json:"online"`
	Stale         bool              `json:"stale"`
	LastSampleAt  int64             `json:"last_sample_at,omitempty"`
	System        sysInfo           `json:"system"`
	Latest        *metricsPoint     `json:"latest,omitempty"`
	Disks         []sysDisk         `json:"disks"`
	Versions      map[string]string `json:"versions"`
	Tokens        *tokenReport      `json:"tokens,omitempty"`
	Spark         []metricsPoint    `json:"spark"`
	BlackboxCount int               `json:"blackbox_count_24h"`
}

type metricsSummaryResp struct {
	At         int64                   `json:"at"`
	Watermarks metricsWatermarks       `json:"watermarks"`
	Retention  metricsRetention        `json:"retention"`
	Machines   []metricsSummaryMachine `json:"machines"`
}

func (s *Server) getMetricsSummary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.metrics == nil {
		writeJSON(w, 503, map[string]any{"error": "监控持久化未启用"})
		return
	}
	now := s.metrics.now()
	to := now.Unix()
	from1h := now.Add(-time.Hour).Unix()
	from24h := now.Add(-24 * time.Hour).Unix()

	onlineMap := map[string]bool{"": true}
	if s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			onlineMap[m.ID] = m.Local || m.Online
		}
	}
	ids := []string{""}
	if s.auths != nil {
		for _, d := range s.auths.list() {
			if d.Kind == "machine" {
				ids = append(ids, d.ID)
			}
		}
	}

	bbCounts, _ := s.metrics.db.BlackboxCounts(r.Context(), from24h)
	out := make([]metricsSummaryMachine, 0, len(ids))
	for _, id := range ids {
		s.metrics.mu.RLock()
		st := s.metrics.systems[id]
		pt, hasPt := s.metrics.latest[id]
		lastT := s.metrics.lastT[id]
		tk, hasTk := s.metrics.tokens[id]
		s.metrics.mu.RUnlock()

		sparkFrom, sparkTo := from1h, to
		bbCount := bbCounts[id]
		if !onlineMap[id] && lastT > 0 && lastT < from1h {
			sparkFrom, sparkTo = lastT-3600, lastT
		}
		if !onlineMap[id] && bbCount == 0 && lastT > 0 {
			if preBB, err := s.metrics.db.QueryBlackbox(r.Context(), id, lastT-86400, lastT, 20); err == nil {
				bbCount = len(preBB)
			}
		}
		spark, err := s.metrics.db.QuerySeries(r.Context(), id, sparkFrom, sparkTo, metricsOneMinStep)
		if err != nil {
			spark = []metricsPoint{}
		}
		disks := st.Disks
		if disks == nil {
			disks = []sysDisk{}
		}
		vers := st.Versions
		if vers == nil {
			vers = map[string]string{}
		}
		item := metricsSummaryMachine{
			ID:            id,
			Online:        onlineMap[id],
			Stale:         true,
			System:        st.System,
			Disks:         disks,
			Versions:      vers,
			Spark:         spark,
			BlackboxCount: bbCount,
		}
		if hasPt && lastT > 0 {
			cp := pt
			item.Latest = &cp
			item.LastSampleAt = lastT
			item.Stale = now.Sub(time.Unix(lastT, 0)) > metricsFreshWindow
		}
		if hasTk {
			tkCopy := tk
			if !onlineMap[id] {
				tkCopy.PerMinute = 0
			}
			item.Tokens = &tkCopy
		} else if st.Tokens != nil {
			tkCopy := *st.Tokens
			if !onlineMap[id] {
				tkCopy.PerMinute = 0
			}
			item.Tokens = &tkCopy
		}
		out = append(out, item)
	}
	writeJSON(w, 200, metricsSummaryResp{
		At:         to,
		Watermarks: defaultMetricsWatermarks(),
		Retention:  s.metrics.Retention(),
		Machines:   out,
	})
}

func (s *Server) getMetricsRetention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.metrics == nil {
		writeJSON(w, 503, map[string]any{"error": "监控持久化未启用"})
		return
	}
	writeJSON(w, 200, s.metrics.Retention())
}

func (s *Server) setMetricsRetention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.metrics == nil {
		writeJSON(w, 503, map[string]any{"error": "监控持久化未启用"})
		return
	}
	var ret metricsRetention
	if !decode(w, r, &ret) {
		return
	}
	if err := s.metrics.SetRetention(r.Context(), ret); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.metrics.Retention())
}
