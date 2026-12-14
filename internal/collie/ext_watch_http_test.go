package collie

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/TaoSama/collie/web"
)

func TestExtWatchTimeWindowAggregationAndSWPrecache(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Window Test", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "larkx", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": "sm_1", "model": "m1", "filter_prompt": "x", "llm_prompt": "y", "reply_mode": "approval"},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	for _, r := range []struct {
		key, verdict, reply string
		ts                  int64
	}{
		{"k_today_hit", "hit", "auto", now.UnixMilli()},
		{"k_today_skip", "skip", "", now.UnixMilli()},
		{"k_3d_hit", "hit", "approved", now.Add(-72 * time.Hour).UnixMilli()},
		{"k_20d_skip", "skip", "", now.Add(-20 * 24 * time.Hour).UnixMilli()},
	} {
		if _, err := sp.db.Exec(
			`INSERT INTO ext_watch_hits(rule_id, msg_key, at, verdict, reply_kind, latency_ms, summary, source_label, msg_preview, created_at)
			 VALUES(?, ?, ?, ?, ?, 100, 'ok', 'src', 'msg', ?)`,
			rule.ID, r.key, r.ts, r.verdict, r.reply, r.ts,
		); err != nil {
			t.Fatal(err)
		}
	}

	_, todayTot, err := sp.watchStatsByWindow([]string{rule.ID}, "today")
	if err != nil || todayTot.Consumed != 2 || todayTot.Matched != 1 || todayTot.AutoReplied != 1 {
		t.Fatalf("today mismatch: %+v err=%v", todayTot, err)
	}
	_, weekTot, err := sp.watchStatsByWindow([]string{rule.ID}, "7d")
	if err != nil || weekTot.Consumed != 3 || weekTot.Matched != 2 || weekTot.AutoReplied != 1 || weekTot.ManualReplied != 1 {
		t.Fatalf("7d mismatch: %+v err=%v", weekTot, err)
	}
	_, allTot, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil || allTot.Consumed != 4 || allTot.Matched != 2 || allTot.SavedPct != 50 {
		t.Fatalf("all mismatch: %+v err=%v", allTot, err)
	}

	indexBytes, err := web.FS.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	shell := shellFiles(indexBytes)
	for _, want := range []string{
		"/app-msg-triggers.css",
		"/app-msg-triggers-log.css",
		"/i18n-triggers.js",
		"/ext-small-model.js",
		"/ext-msg-triggers-chats.js",
		"/ext-msg-triggers-view.js",
		"/ext-msg-triggers.js",
	} {
		if !slices.Contains(shell, want) {
			t.Fatalf("SW shellFiles missing %q; got %v", want, shell)
		}
	}
}

func TestExtWatchHitsHonorWindowAndDefaultToAll(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Hits Window Test", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "larkx", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": "sm_1", "model": "m1", "filter_prompt": "x", "llm_prompt": "y", "reply_mode": "approval"},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	rows := []struct {
		key, verdict string
		ts           int64
	}{
		{"k_today_hit", "hit", now.UnixMilli()},
		{"k_today_skip", "skip", now.UnixMilli()},
		{"k_3d_hit", "hit", now.Add(-72 * time.Hour).UnixMilli()},
		{"k_20d_skip", "skip", now.Add(-20 * 24 * time.Hour).UnixMilli()},
	}
	for _, r := range rows {
		if _, err := sp.db.Exec(
			`INSERT INTO ext_watch_hits(rule_id, msg_key, at, verdict, reply_kind, latency_ms, summary, source_label, msg_preview, created_at)
			 VALUES(?, ?, ?, ?, '', 100, 'ok', 'src', 'msg', ?)`,
			rule.ID, r.key, r.ts, r.verdict, r.ts,
		); err != nil {
			t.Fatal(err)
		}
	}

	wantCount := func(window string, want int) {
		t.Helper()
		got, err := sp.listWatchHits(rule.ID, "all", window, 50)
		if err != nil || len(got) != want {
			t.Fatalf("window=%q hits=%d err=%v, want %d", window, len(got), err, want)
		}
	}
	wantCount("all", 4)
	wantCount("", 4)        // absent parameter keeps backward-compatible all-time behavior
	wantCount("bogus", 4)   // unknown values fall back to all, never to 7d
	wantCount("7d", 3)      // today's two plus the 3-day-old row
	wantCount("today", 2)   // both rows inserted with today's timestamp

	// Verdict and window filters compose: only today's hit survives.
	hitToday, err := sp.listWatchHits(rule.ID, "hit", "today", 50)
	if err != nil || len(hitToday) != 1 || hitToday[0].MsgKey != "k_today_hit" {
		t.Fatalf("hit+today unexpected: %+v err=%v", hitToday, err)
	}
	hitAll, err := sp.listWatchHits(rule.ID, "hit", "all", 50)
	if err != nil || len(hitAll) != 2 {
		t.Fatalf("hit+all unexpected: %+v err=%v", hitAll, err)
	}
}

func TestExtWatchLiveHubEmptyStateAndCRUD(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.token = "e2e-live-token"
	s.auths = newAuth(sp.db, s.token)

	enableSmallModelForTest(t, h)
	h.mu.Lock()
	h.cat["larkx"] = fakeManifest("larkx", "archive")
	h.cat["larkx"].Name = "飞书（以你本人身份）"
	h.mu.Unlock()

	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/super/watches?all=1&kind=rule&channel=larkx&window=7d", nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/super/watches status=%d", resp.StatusCode)
	}
	var got struct {
		Watches    []ExtWatchRule `json:"watches"`
		TotalStats WatchStats     `json:"total_stats"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.Watches) != 0 || got.TotalStats.Consumed != 0 || got.TotalStats.Matched != 0 {
		t.Fatalf("fresh hub must return zero watches and zero stats, got: %+v", got)
	}

	if script := os.Getenv("COLLIE_E2E_SCRIPT"); script != "" {
		cmd := exec.Command("node", script)
		cmd.Env = append(os.Environ(), "COLLIE_LIVE_URL="+ts.URL, "COLLIE_LIVE_TOKEN="+s.token)
		out, err := cmd.CombinedOutput()
		t.Logf("Chromium E2E output:\n%s", string(out))
		if err != nil {
			t.Fatalf("Chromium E2E failed: %v", err)
		}
	}
}
