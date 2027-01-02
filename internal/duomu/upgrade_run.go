package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Upgrading the fleet takes many requests: every computer downloads, then each
// batch switches. The hub lets one run at a time send them, so two deployments
// cannot restart the same computers or mix versions.

const (
	upgradeRunPath  = "/api/update/run"
	upgradeRunKVKey = "fleet_upgrade_run"
	// upgradeRunLease is how long a run keeps the fleet after its last request.
	// It covers one computer restarting, and the hub itself.
	upgradeRunLease = nodeUpgradeGrace
)

type upgradeRun struct {
	Run   string    `json:"run"`
	Tag   string    `json:"tag"`
	Until time.Time `json:"until"`
}

type upgradeRunLock struct {
	mu     sync.Mutex
	loaded bool
	cur    upgradeRun
	active int // requests of cur under way, which keep it however long they take
}

func (l *upgradeRunLock) heldLocked(now time.Time) bool {
	return l.active > 0 || now.Before(l.cur.Until)
}

type upgradeRunBusy struct{ tag string }

func (e upgradeRunBusy) Error() string {
	return "正在升级到 " + cmp.Or(e.tag, "最新版") + "，等它结束后再试"
}

// upgradeRunDB is nil on a standby: its database is a copy of the primary's.
func (s *Server) upgradeRunDB() *sql.DB {
	if s.isStandbyHubRole() {
		return nil
	}
	return s.supDB()
}

func (s *Server) saveUpgradeRunLocked() {
	db := s.upgradeRunDB()
	if db == nil {
		return
	}
	b, err := json.Marshal(s.upgradeRun.cur)
	if err == nil {
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, upgradeRunKVKey, string(b))
	}
	if err != nil {
		log.Printf("save upgrade run: %v", err)
	}
}

// loadUpgradeRunLocked restores the run that restarted this hub.
func (s *Server) loadUpgradeRunLocked() {
	db := s.upgradeRunDB()
	if s.upgradeRun.loaded || db == nil {
		return
	}
	s.upgradeRun.loaded = true
	var raw string
	err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, upgradeRunKVKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &s.upgradeRun.cur)
	}
	if err != nil {
		log.Printf("load upgrade run: %v", err)
	}
}

// claimUpgradeRun starts or renews a run to tag. It fails while another run, or
// the same one with another target, still holds the fleet.
func (s *Server) claimUpgradeRun(run, tag string, requests int) error {
	now := s.restartNow()
	l := &s.upgradeRun
	l.mu.Lock()
	defer l.mu.Unlock()
	s.loadUpgradeRunLocked()
	if (l.cur.Run != run || l.cur.Tag != tag) && l.heldLocked(now) {
		return upgradeRunBusy{l.cur.Tag}
	}
	l.cur = upgradeRun{Run: run, Tag: tag, Until: now.Add(upgradeRunLease)}
	l.active += requests
	s.saveUpgradeRunLocked()
	return nil
}

// enterUpgradeRun admits one download or switch request. Requests that name no
// run, such as a single computer's button, share one per target version.
func (s *Server) enterUpgradeRun(w http.ResponseWriter, r *http.Request) (leave func(), ok bool) {
	q := r.URL.Query()
	tag := strings.TrimSpace(q.Get("tag"))
	if err := s.claimUpgradeRun(cmp.Or(q.Get("run"), "tag:"+tag), tag, 1); err != nil {
		writeUpgradeRunBusy(w, err)
		return nil, false
	}
	return func() {
		l := &s.upgradeRun
		l.mu.Lock()
		defer l.mu.Unlock()
		l.active--
		l.cur.Until = s.restartNow().Add(upgradeRunLease)
		s.saveUpgradeRunLocked()
	}, true
}

func writeUpgradeRunBusy(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "upgrade_running"})
}

// claimUpgradeRunAPI claims ?run= for ?tag=, or renews it between requests.
func (s *Server) claimUpgradeRunAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("run") == "" || parseVersion(q.Get("tag")) == nil {
		writeJSON(w, 400, map[string]any{"error": "要指明这次升级的编号和目标版本"})
		return
	}
	if err := s.claimUpgradeRun(q.Get("run"), q.Get("tag"), 0); err != nil {
		writeUpgradeRunBusy(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// releaseUpgradeRunAPI ends ?run=. Another run's hold is left alone.
func (s *Server) releaseUpgradeRunAPI(w http.ResponseWriter, r *http.Request) {
	l := &s.upgradeRun
	l.mu.Lock()
	defer l.mu.Unlock()
	s.loadUpgradeRunLocked()
	if run := r.URL.Query().Get("run"); run != "" && l.cur.Run == run {
		l.cur.Until = s.restartNow()
		s.saveUpgradeRunLocked()
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
