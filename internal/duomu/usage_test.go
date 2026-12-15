package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeUsageModel(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"anthropic/claude-opus-4-20250514", "claude-opus-4"},
		{"anthropic/claude-opus-4-20250514[1m]", "claude-opus-4[1m]"},
		{"us.anthropic.claude-sonnet-4-20250514-v1:0", "claude-sonnet-4"},
		{"google/gemini-2.5-pro@20250601", "gemini-2.5-pro"},
		{"vendor/glm-5.1", "glm-5.1"},
		{"gpt-5-codex", "gpt-5-codex"},
		{"", "unknown"},
	}
	for _, tc := range cases {
		if got := normalizeUsageModel(tc.in); got != tc.want {
			t.Errorf("normalizeUsageModel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeGitRemote(t *testing.T) {
	urls := []string{
		"https://github.com/Acme/Demo.git",
		"https://user:secret@www.github.com/acme/demo/",
		"ssh://git@ssh.github.com:443/Acme/Demo.git",
		"git@github.com:Acme/Demo.git",
	}
	for _, u := range urls {
		host, keyPath, disp, ok := normalizeGitRemote(u)
		if !ok {
			t.Fatalf("normalizeGitRemote(%q) failed", u)
		}
		if host != "github.com" || keyPath != "acme/demo" {
			t.Errorf("normalizeGitRemote(%q) = (%q, %q, %q), want host=github.com keyPath=acme/demo", u, host, keyPath, disp)
		}
		if strings.ToLower(disp) != "acme/demo" {
			t.Errorf("normalizeGitRemote(%q) disp = %q", u, disp)
		}
	}
}

func TestResolveUsageDir(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Plain home directory -> "home"
	if got := resolveUsageDir(home, home); got.Project != "home" || got.Place != "other" {
		t.Fatalf("plain home = %+v", got)
	}

	// Home with a dotfiles .git repo must NOT swallow non-git subdirs under home.
	if err := os.MkdirAll(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".git", "config"),
		[]byte("[remote \"origin\"]\n\turl = git@github.com:acme/dotfiles.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveUsageDir(home, home); got.Project != "git:github.com/acme/dotfiles" || got.Place != "dev" {
		t.Fatalf("dotfiles home = %+v", got)
	}
	notes := filepath.Join(home, "notes")
	if err := os.MkdirAll(notes, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveUsageDir(notes, home); got.Project != "folder:notes" || got.Place != "other" {
		t.Fatalf("subdir under dotfiles home = %+v, want folder:notes", got)
	}

	// Main git repo + linked worktree collapse to the same project key.
	repo := filepath.Join(home, "work", "alpha")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "worktrees", "wt1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"),
		[]byte("[remote \"upstream\"]\n\turl = https://github.com/Acme/Alpha.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "worktrees", "wt1", "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(home, "work", "alpha-wt1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"),
		[]byte("gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt1")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rMain := resolveUsageDir(repo, home)
	rWT := resolveUsageDir(wt, home)
	if rMain.Project != "git:github.com/acme/alpha" || rMain.Place != "dev" || rMain.Worktree {
		t.Fatalf("main repo = %+v", rMain)
	}
	if rWT.Project != rMain.Project || rWT.Place != "dev" || !rWT.Worktree {
		t.Fatalf("worktree = %+v, want same project as %+v", rWT, rMain)
	}

	// Temp directory vs git repo created inside temp directory.
	tmpPlain := filepath.Join(os.TempDir(), "collie-usage-plain-test")
	if got := resolveUsageDir(tmpPlain, home); got.Project != "temp" || got.Place != "other" {
		t.Fatalf("plain temp = %+v", got)
	}
	tmpRepo := filepath.Join(t.TempDir(), "wt-in-tmp")
	if err := os.MkdirAll(filepath.Join(tmpRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpRepo, ".git", "config"),
		[]byte("[remote \"origin\"]\n\turl = https://github.com/acme/tmp-repo.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveUsageDir(tmpRepo, home); got.Project != "git:github.com/acme/tmp-repo" || got.Place != "dev" {
		t.Fatalf("git inside temp = %+v", got)
	}
}

func TestTokenMeterUpgradesAndBackfill(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")

	repoDir := filepath.Join(home, "src", "demo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "config"),
		[]byte("[remote \"origin\"]\n\turl = git@github.com:acme/demo.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 15, 30, 30, 0, time.Local)
	ts := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339Nano) }

	// 1. Claude parent + subagent (subagent inherits parent's cwd).
	claudeParent := filepath.Join(home, ".claude/projects/-demo/sess1.jsonl")
	appendFile(t, claudeParent,
		`{"type":"user","cwd":"`+repoDir+`","message":{"content":"hi"}}`+"\n"+
			`{"type":"assistant","timestamp":"`+ts(-2*time.Minute)+`","message":{"id":"m1","model":"anthropic/claude-opus-4-20250514","usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":800,"output_tokens":50}}}`+"\n"+
			`{"type":"assistant","timestamp":"`+ts(-2*time.Minute)+`","message":{"id":"m1","model":"anthropic/claude-opus-4-20250514","usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":800,"output_tokens":90}}}`+"\n")
	claudeSub := filepath.Join(home, ".claude/projects/-demo/sess1/subagents/sub1.jsonl")
	appendFile(t, claudeSub,
		`{"type":"assistant","timestamp":"`+ts(-1*time.Minute)+`","message":{"id":"m2","model":"claude-opus-4","usage":{"input_tokens":20,"cache_creation_input_tokens":0,"cache_read_input_tokens":300,"output_tokens":30}}}`+"\n")

	// 2. Codex multi-day session (created 3 days ago, active today and 3 days ago).
	threeDaysAgo := now.AddDate(0, 0, -3)
	codexFile := filepath.Join(home, ".codex/sessions", threeDaysAgo.Format("2006/01/02"), "rollout-multi.jsonl")
	appendFile(t, codexFile,
		`{"timestamp":"`+threeDaysAgo.UTC().Format(time.RFC3339Nano)+`","type":"session_meta","payload":{"cwd":"`+repoDir+`"}}`+"\n"+
			`{"timestamp":"`+threeDaysAgo.UTC().Format(time.RFC3339Nano)+`","type":"turn_context","payload":{"model":"gpt-5-codex"}}`+"\n"+
			`{"timestamp":"`+threeDaysAgo.UTC().Format(time.RFC3339Nano)+`","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":500},"last_token_usage":{"input_tokens":450,"cached_input_tokens":300,"cache_write_input_tokens":50,"output_tokens":50,"total_tokens":500}}}}`+"\n"+
			`{"timestamp":"`+ts(-30*time.Second)+`","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":900},"last_token_usage":{"input_tokens":350,"cached_input_tokens":250,"output_tokens":50,"total_tokens":400}}}}`+"\n")

	// 3. Antigravity transcript_full.jsonl fallback with PLANNER_RESPONSE + CHECKPOINT + conversation_summaries.db.
	agyRoot := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	agyDB, err := sql.Open("sqlite", filepath.Join(agyRoot, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agyDB.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, workspace_uris TEXT, last_modified_time TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := agyDB.Exec(`INSERT INTO conversation_summaries VALUES ('conv-full', ?, ?)`,
		`["file://`+repoDir+`"]`, now.UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	agyDB.Close()

	agyFull := filepath.Join(agyRoot, "brain", "conv-full", agyTranscriptFullRelPath)
	appendFile(t, agyFull,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"`+ts(-1*time.Minute)+`","model":"gemini-3-pro","input_tokens":120,"cache_read_tokens":600,"cache_write_tokens":80,"output_tokens":100}`+"\n"+
			`{"step_index":2,"type":"CHECKPOINT","created_at":"`+ts(-1*time.Minute)+`","input_tokens":40,"cache_read_tokens":200,"output_tokens":20}`+"\n")

	m := newTokenMeter(home)
	m.scan(now)

	resp := m.bucketsSince(0, now)
	if len(resp.Buckets) == 0 {
		t.Fatal("expected non-empty buckets")
	}
	var sumTotal, sumIn, sumOut, sumCR, sumCW, sumReq int64
	for _, b := range resp.Buckets {
		if b.Dir != repoDir {
			t.Errorf("bucket %+v has dir=%q, want %q", b, b.Dir, repoDir)
		}
		sumTotal += b.total()
		sumIn += b.InTok
		sumOut += b.OutTok
		sumCR += b.CacheRead
		sumCW += b.CacheWrite
		sumReq += b.Req
	}
	// Expected live (<26h):
	// Claude m1: in=100 out=90 cr=800 cw=50 (1040, req=1)
	// Claude m2: in=20 out=30 cr=300 cw=0 (350, req=1)
	// Codex today: in=100 (350-250) out=50 cr=250 cw=0 (400, req=1)
	// Agy planner: in=120 out=100 cr=600 cw=80 (900, req=1)
	// Agy checkpoint: in=40 out=20 cr=200 cw=0 (260, req=1)
	if want := int64(1040 + 350 + 400 + 900 + 260); sumTotal != want {
		t.Fatalf("live total = %d, want %d (in=%d out=%d cr=%d cw=%d req=%d)", sumTotal, want, sumIn, sumOut, sumCR, sumCW, sumReq)
	}
	if sumReq != 5 {
		t.Fatalf("live req = %d, want 5", sumReq)
	}
	if len(resp.Dirs) != 1 || resp.Dirs[0].Project != "git:github.com/acme/demo" {
		t.Fatalf("dirs = %+v", resp.Dirs)
	}
	// Incremental bucketsSince(resp.Seq) returns empty when nothing changed.
	inc := m.bucketsSince(resp.Seq, now)
	if len(inc.Buckets) != 0 {
		t.Fatalf("expected 0 changed buckets after cursor, got %d", len(inc.Buckets))
	}

	// Backfill over 7 days includes the 3-days-ago Codex turn (+500 tokens).
	bf := m.backfill(7, now)
	var bfTotal int64
	for _, b := range bf.Buckets {
		if b.Step != 3600 {
			t.Fatalf("backfill bucket step = %d, want 3600", b.Step)
		}
		bfTotal += b.total()
	}
	if want := int64(1040 + 350 + 400 + 500 + 900 + 260); bfTotal != want {
		t.Fatalf("backfill total = %d, want %d", bfTotal, want)
	}
}

func TestUsageDBPersistenceAndForecast(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "metrics.db")

	// Simulate machine-monitor-mvp tables already existing in metrics.db.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE IF NOT EXISTS metrics_config (k TEXT PRIMARY KEY, v TEXT NOT NULL); INSERT INTO metrics_config VALUES ('retention', '{}');`); err != nil {
		t.Fatal(err)
	}
	rawDB.Close()

	udb, err := openUsageDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	todayMidnight := localMidnight(now)

	// Seed 7 past days (Dec 1..Dec 7): each day has 700 tokens at 09:00 (before noon)
	// and 300 tokens at 18:00 (after noon) => usual_by_now = 700, usual_day = 1000, rem = 300.
	var hist []usageBucket
	for d := 1; d <= 7; d++ {
		day := todayMidnight.AddDate(0, 0, -d)
		hist = append(hist,
			usageBucket{TS: day.Add(9 * time.Hour).Unix(), Step: 3600, Agent: "codex", Model: "gpt-5-codex", Dir: "/work/alpha", InTok: 100, OutTok: 50, CacheRead: 500, CacheWrite: 50, Req: 5},
			usageBucket{TS: day.Add(18 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/home/u/notes", InTok: 50, OutTok: 50, CacheRead: 200, CacheWrite: 0, Req: 2},
		)
	}
	dirs := []usageDirInfo{
		{Dir: "/work/alpha", Project: "git:github.com/acme/alpha", Name: "acme/alpha", Place: "dev"},
		{Dir: "/home/u/notes", Project: "folder:notes", Name: "notes", Place: "other"},
	}
	if err := udb.UpsertBackfill(ctx, "", hist, dirs); err != nil {
		t.Fatal(err)
	}

	// Tombstone protection: a later "temp" for /work/alpha must NOT overwrite git:github.com/acme/alpha.
	if err := udb.UpsertLive(ctx, "", nil, []usageDirInfo{{Dir: "/work/alpha", Project: "temp", Name: "临时目录", Place: "other"}}, now); err != nil {
		t.Fatal(err)
	}

	// Today's live buckets (10:00 on hub = 1000, 10:01 on remote node = 400 => total today = 1400).
	liveHub := []usageBucket{
		{TS: todayMidnight.Add(10 * time.Hour).Unix(), Step: 60, Agent: "codex", Model: "gpt-5-codex", Dir: "/work/alpha", InTok: 100, OutTok: 100, CacheRead: 750, CacheWrite: 50, Req: 10},
	}
	liveNode := []usageBucket{
		{TS: todayMidnight.Add(10*time.Hour + time.Minute).Unix(), Step: 60, Agent: "antigravity", Model: "gemini-3-pro", Dir: "/remote/alpha-wt", InTok: 40, OutTok: 40, CacheRead: 320, CacheWrite: 0, Req: 4},
	}
	if err := udb.UpsertLive(ctx, "", liveHub, dirs[:1], now); err != nil {
		t.Fatal(err)
	}
	if err := udb.UpsertLive(ctx, "node-b", liveNode, []usageDirInfo{
		{Dir: "/remote/alpha-wt", Project: "git:github.com/acme/alpha", Name: "acme/alpha", Place: "dev", Worktree: true},
	}, now); err != nil {
		t.Fatal(err)
	}

	// Running backfill again over today's hour MUST NOT double-count (step=60 already owns it).
	if err := udb.UpsertBackfill(ctx, "", []usageBucket{
		{TS: todayMidnight.Add(10 * time.Hour).Unix(), Step: 3600, Agent: "codex", Model: "gpt-5-codex", Dir: "/work/alpha", InTok: 9999, Req: 99},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Verify QueryToday additive forecast:
	// today = 1400, usual_by_now = 700, usual_day = 1000, projected = 1400 + 300 = 1700, ahead = +100%.
	todayResp, err := udb.QueryToday(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if todayResp.Pace.Today != 1400 || todayResp.Pace.UsualByNow != 700 || todayResp.Pace.UsualDay != 1000 || todayResp.Pace.Projected != 1700 || todayResp.Pace.AheadPct != 100 {
		t.Fatalf("unexpected pace: %+v", todayResp.Pace)
	}
	if !todayResp.Pace.HasBaseline || todayResp.Requests != 14 {
		t.Fatalf("unexpected today resp: %+v", todayResp)
	}

	// Verify QuerySummary merges hub + remote worktree into one "acme/alpha" dev project.
	sumResp, err := udb.QuerySummary(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if sumResp.TodayTotal != 1400 || sumResp.Total7d != 1400+6*1000 || sumResp.Total30d != 1400+7*1000 {
		t.Fatalf("summary totals = today:%d 7d:%d 30d:%d", sumResp.TodayTotal, sumResp.Total7d, sumResp.Total30d)
	}
	if len(sumResp.Heatmap7d) != 7 || sumResp.Heatmap7d[6].Hours[10] != 1400 {
		t.Fatalf("heatmap today hour 10 = %+v", sumResp.Heatmap7d)
	}
	r1 := sumResp.Ranges["1d"]
	if len(r1.Projects) != 1 || r1.Projects[0].Key != "git:github.com/acme/alpha" || r1.Projects[0].Total != 1400 {
		t.Fatalf("1d projects (expected tombstone + cross-machine merge) = %+v", r1.Projects)
	}

	// Verify Maintain rolls up old step=60 into step=3600 and preserves totals.
	oldMinTS := todayMidnight.AddDate(0, 0, -2).Add(14 * time.Hour).Unix()
	if _, err := udb.db.ExecContext(ctx, `
		INSERT INTO usage_buckets (machine_id, ts, step, agent, model, dir, in_tok, out_tok, cache_read, cache_write, req)
		VALUES ('', ?, 60, 'claude', 'claude-opus-4', '/home/u/notes', 10, 20, 30, 0, 1),
		       ('', ?, 60, 'claude', 'claude-opus-4', '/home/u/notes', 5, 5, 10, 0, 1)`,
		oldMinTS, oldMinTS+60); err != nil {
		t.Fatal(err)
	}
	if err := udb.Maintain(ctx, now); err != nil {
		t.Fatal(err)
	}
	var rem60, rolledIn int64
	_ = udb.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_buckets WHERE step = 60 AND ts < ?`, todayMidnight.Add(-time.Hour).Unix()).Scan(&rem60)
	_ = udb.db.QueryRowContext(ctx, `SELECT in_tok FROM usage_buckets WHERE step = 3600 AND ts = ?`, oldMinTS).Scan(&rolledIn)
	if rem60 != 0 || rolledIn != 15 {
		t.Fatalf("rollup check failed: rem60=%d rolledIn=%d", rem60, rolledIn)
	}
}

func TestUsageEndpointsAndHeaderPace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Date(2026, 12, 8, 16, 0, 0, 0, time.Local)
	todayStart := localMidnight(now)

	udb, err := openUsageDB(filepath.Join(dir, usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()
	for d := 1; d <= 7; d++ {
		day := todayStart.AddDate(0, 0, -d)
		if err := udb.UpsertBackfill(ctx, "", []usageBucket{
			{TS: day.Add(10 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 500, Req: 1},
			{TS: day.Add(20 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 500, Req: 1},
		}, []usageDirInfo{{Dir: "/work/a", Project: "folder:a", Name: "a", Place: "other"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := udb.UpsertLive(ctx, "", []usageBucket{
		{TS: todayStart.Add(11 * time.Hour).Unix(), Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 800, CacheRead: 200, Req: 3},
	}, nil, now); err != nil {
		t.Fatal(err)
	}

	srv := &Server{
		token: "test-tok",
		usage: &usageHub{db: udb, now: func() time.Time { return now }, lastCursor: map[string]usageCursor{}, backfilling: map[string]bool{}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+usageTodayPath, srv.getUsageToday)
	mux.HandleFunc("GET "+usageSummaryPath, srv.getUsageSummary)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", usageTodayPath, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d: %s", usageTodayPath, rec.Code, rec.Body.String())
	}
	var todayOut usageTodayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &todayOut); err != nil {
		t.Fatal(err)
	}
	if todayOut.Pace.Today != 1000 || todayOut.Pace.Projected != 1500 || todayOut.Pace.AheadPct != 100 {
		t.Fatalf("today endpoint pace = %+v", todayOut.Pace)
	}

	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest("GET", usageSummaryPath, nil))
	if rec2.Code != 200 {
		t.Fatalf("GET %s = %d: %s", usageSummaryPath, rec2.Code, rec2.Body.String())
	}
	var sumOut usageSummaryResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &sumOut); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if sumOut.TodayTotal != 1000 || len(sumOut.Heatmap7d) != 7 {
		t.Fatalf("unexpected summary payload: %+v", sumOut)
	}

	// Verify buildSubUsageHeaderStatusWithPace enriches the "今日" row.
	snap := subUsageSnapshot{
		CollectedAt: now,
		Machines: []subUsageMachineNode{{
			ID: "", Name: "hub", Local: true, Online: true,
			Today: tokenDayStats{Tokens: 1000, Requests: 3, CacheRead: 200, CacheInput: 1000},
		}},
	}
	cfg := subUsageConfig{ShowTokens: true, DedupeAccounts: true}
	hs := buildSubUsageHeaderStatusWithPace(snap, cfg, "", now, &todayOut.Pace)
	var found bool
	for _, sec := range hs.Sections {
		if sec.Title != "今日用量" {
			continue
		}
		row := sec.Rows[0]
		if !strings.Contains(row.Detail, "预计全天 ≈ 1.50k") {
			t.Fatalf("expected projected detail in 今日 row, got %q", row.Detail)
		}
		for _, b := range row.Badges {
			if b.Text == "较平时 ↑100%" && b.Tone == "warn" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected pace badge on 今日 row, got sections: %+v", hs.Sections)
	}
}

func TestUsageBaselineWindowRecordedDaysAndPartialCoverage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	todayStart := localMidnight(now)

	// 1. First day only (no past data): HasBaseline=false, BaselineDays=0, only today recorded.
	db1, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	if err := db1.UpsertLive(ctx, "", []usageBucket{
		{TS: todayStart.Add(10 * time.Hour).Unix(), Step: 60, Agent: "codex", Model: "gpt-5-codex", Dir: "/work/a", InTok: 500, Req: 2},
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	t1, err := db1.QueryToday(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if t1.Pace.HasBaseline || t1.Pace.CanCompare || t1.Pace.BaselineDays != 0 {
		t.Fatalf("first-day pace = %+v, want HasBaseline=false BaselineDays=0", t1.Pace)
	}
	s1, err := db1.QuerySummary(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if s1.Heatmap7d[i].Recorded {
			t.Fatalf("day %d should be unrecorded on first day: %+v", i, s1.Heatmap7d[i])
		}
	}
	if !s1.Heatmap7d[6].Recorded {
		t.Fatalf("today should be recorded: %+v", s1.Heatmap7d[6])
	}

	// 2. Partial history (2 complete past days): divides by 2, not 7.
	db2, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	for d := 1; d <= 2; d++ {
		day := todayStart.AddDate(0, 0, -d)
		if err := db2.UpsertBackfill(ctx, "", []usageBucket{
			{TS: day.Add(9 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 400, Req: 1},
			{TS: day.Add(18 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 600, Req: 1},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db2.UpsertLive(ctx, "", []usageBucket{
		{TS: todayStart.Add(10 * time.Hour).Unix(), Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 600, Req: 1},
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	t2, err := db2.QueryToday(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if !t2.Pace.HasBaseline || !t2.Pace.CanCompare || t2.Pace.BaselineDays != 2 {
		t.Fatalf("2-day pace = %+v, want BaselineDays=2 HasBaseline=true", t2.Pace)
	}
	if t2.Pace.UsualByNow != 400 || t2.Pace.UsualDay != 1000 || t2.Pace.Projected != 1200 || t2.Pace.AheadPct != 50 {
		t.Fatalf("2-day pace numbers = %+v, want usualByNow=400 usualDay=1000 projected=1200 aheadPct=50", t2.Pace)
	}
	s2, err := db2.QuerySummary(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	// 7-day heatmap indices 0..3 are before earliest data (unrecorded), 4..6 are recorded.
	for i := 0; i < 4; i++ {
		if s2.Heatmap7d[i].Recorded {
			t.Fatalf("heatmap[%d] should be unrecorded: %+v", i, s2.Heatmap7d[i])
		}
	}
	for i := 4; i < 7; i++ {
		if !s2.Heatmap7d[i].Recorded {
			t.Fatalf("heatmap[%d] should be recorded: %+v", i, s2.Heatmap7d[i])
		}
	}

	// 3. Drawer link + partial coverage & first-day badges.
	snap := subUsageSnapshot{
		CollectedAt: now,
		Machines: []subUsageMachineNode{{
			ID: "", Name: "hub", Local: true, Online: true,
			Today: tokenDayStats{Tokens: 600, Requests: 1},
		}},
	}
	cfg := subUsageConfig{ShowTokens: true, DedupeAccounts: true}
	partialPace := t2.Pace
	partialPace.PartialCoverage = true
	partialPace.CanCompare = false
	partialPace.OnlineMachines = 1
	partialPace.TotalMachines = 2
	partialPace.OfflineMachines = []string{"node-off"}

	hsPartial := buildSubUsageHeaderStatusWithPace(snap, cfg, "", now, &partialPace)
	var gotLink, gotPartialBadge bool
	for _, sec := range hsPartial.Sections {
		if sec.Title != "今日用量" {
			continue
		}
		if sec.Link != nil && sec.Link.Href == "#/devices/stats" && sec.Link.Label == "查看明细" {
			gotLink = true
		}
		for _, b := range sec.Rows[0].Badges {
			if b.Text == "部分覆盖 1/2" && b.Tone == "warn" {
				gotPartialBadge = true
			}
		}
		if strings.Contains(sec.Rows[0].Detail, "预计全天") {
			t.Fatalf("partial coverage drawer row must hide forecast, got %q", sec.Rows[0].Detail)
		}
	}
	if !gotLink || !gotPartialBadge {
		t.Fatalf("expected link=%v and partialBadge=%v in sections: %+v", gotLink, gotPartialBadge, hsPartial.Sections)
	}

	hsFirstDay := buildSubUsageHeaderStatusWithPace(snap, cfg, "", now, &t1.Pace)
	var gotNoBase bool
	for _, sec := range hsFirstDay.Sections {
		if sec.Title == "今日用量" {
			for _, b := range sec.Rows[0].Badges {
				if b.Text == "历史不足" {
					gotNoBase = true
				}
			}
		}
	}
	if !gotNoBase {
		t.Fatalf("expected 历史不足 badge on first-day drawer, got %+v", hsFirstDay.Sections)
	}
}

func TestUsageReplayDoesNotClobberArchivedHour(t *testing.T) {
	ctx := context.Background()
	udb, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()

	// Day 1 14:02 (100 tok) + Day 1 14:45 (700 tok) => 800 total in hour 14:00.
	// At Day 2 16:30, Maintain rolls up hours < Day 1 15:00 (25h boundary).
	day1 := time.Date(2026, 12, 7, 14, 0, 0, 0, time.Local)
	now := time.Date(2026, 12, 8, 16, 30, 0, 0, time.Local)
	m1402 := day1.Add(2 * time.Minute).Unix()
	m1445 := day1.Add(45 * time.Minute).Unix()

	if err := udb.UpsertLive(ctx, "", []usageBucket{
		{TS: m1402, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 100, Req: 1},
		{TS: m1445, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 700, Req: 1},
	}, nil, day1.Add(50*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := udb.Maintain(ctx, now); err != nil {
		t.Fatal(err)
	}

	// Replaying only the 14:45 minute (still inside 26h collector retention) must
	// neither delete the archived 14:00 hour (800) nor double-count 14:45.
	partialReplay := []usageBucket{
		{TS: m1445, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 700, Req: 1},
	}
	if err := udb.UpsertLive(ctx, "", partialReplay, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := udb.upsertLive(ctx, "", partialReplay, nil, now, true); err != nil {
		t.Fatal(err)
	}

	sum, err := udb.QuerySummary(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Total7d != 800 {
		t.Fatalf("7d total after archived-hour replay = %d, want 800", sum.Total7d)
	}

	// Collector bucketsSinceCursor must also respect usageLiveHourFloor(now).
	meter := newTokenMeter(t.TempDir())
	meter.mu.Lock()
	bkOld := usageBucketKey{TS: m1445, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a"}
	meter.buckets[bkOld] = usageBucket{TS: m1445, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 700, Req: 1}
	meter.bucketMod[bkOld] = 1
	bkLive := usageBucketKey{TS: now.Add(-10 * time.Minute).Unix() / 60 * 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a"}
	meter.buckets[bkLive] = usageBucket{TS: bkLive.TS, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 250, Req: 1}
	meter.bucketMod[bkLive] = 2
	meter.bucketSeq = 2
	meter.mu.Unlock()

	resp := meter.bucketsSinceCursor(0, 0, "", now)
	if len(resp.Buckets) != 1 || resp.Buckets[0].TS != bkLive.TS {
		t.Fatalf("bucketsSinceCursor leaked archived-zone bucket: %+v", resp.Buckets)
	}
}

func TestUsageRemoteNodeRestartCrossCursorRecovery(t *testing.T) {
	ctx := context.Background()
	udb, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()

	now := time.Now().Truncate(time.Minute)
	todayStart := localMidnight(now)
	baseMin := now.Add(-10 * time.Minute).Unix() / 60 * 60
	if baseMin < todayStart.Unix() {
		baseMin = todayStart.Unix()
	}

	// Active remote node meter (swapped to simulate a full process restart).
	curMeter := newTokenMeter(t.TempDir())
	addMin := func(m *tokenMeter, ts int64, tok int64) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.bucketSeq++
		bk := usageBucketKey{TS: ts, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a"}
		m.buckets[bk] = usageBucket{TS: ts, Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: tok, Req: 1}
		m.bucketMod[bk] = m.bucketSeq
	}
	addMin(curMeter, baseMin, 50)

	nodeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			nodeSrv := &Server{sysmon: &sysMonitor{meter: curMeter}}
			rec := httptest.NewRecorder()
			nodeSrv.getTokenBuckets(rec, req)
			return rec.Result(), nil
		}),
	}
	herdr := &Herdr{
		local: &Machine{ID: "", Name: "hub", Local: true, Online: true},
		remote: map[string]*Machine{
			"node-b": {ID: "node-b", Name: "node-b", Online: true, client: nodeClient},
		},
	}
	hub := &usageHub{
		s:           &Server{herdr: herdr},
		db:          udb,
		now:         func() time.Time { return now },
		lastCursor:  map[string]usageCursor{},
		backfilling: map[string]bool{},
	}

	// First sync records old process instance with seq=1 (50 tokens).
	hub.syncRemote(ctx, "node-b", now)
	if got := hub.cursor("node-b"); got.seq != 1 || got.instanceID == "" {
		t.Fatalf("cursor after initial sync = %+v, want seq=1 and non-empty instanceID", got)
	}

	// Node restarts into a brand new process and accumulates 2 minutes (100 + 200,
	// reaching seq=2 > old seq=1) before hub's next poll.
	curMeter = newTokenMeter(t.TempDir())
	addMin(curMeter, baseMin+60, 100)
	addMin(curMeter, baseMin+120, 200)

	hub.syncRemote(ctx, "node-b", now)

	today, err := udb.QueryToday(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	// Must include 50 (pre-restart) + 100 (new seq=1) + 200 (new seq=2) = 350.
	if today.Pace.Today != 350 {
		t.Fatalf("today total after node restart across cursor = %d, want 350 (50 + 100 + 200)", today.Pace.Today)
	}
}

func TestUsagePartialCoverageExcludesOfflineFromTodayConsistently(t *testing.T) {
	ctx := context.Background()
	udb, err := openUsageDB(filepath.Join(t.TempDir(), usageDBFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()

	now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.Local)
	todayStart := localMidnight(now)

	// Historical baseline (2 past days across both machines).
	for d := 1; d <= 2; d++ {
		day := todayStart.AddDate(0, 0, -d)
		if err := udb.UpsertBackfill(ctx, "", []usageBucket{
			{TS: day.Add(10 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 500, Req: 1},
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := udb.UpsertBackfill(ctx, "node-b", []usageBucket{
			{TS: day.Add(10 * time.Hour).Unix(), Step: 3600, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 500, Req: 1},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Today: local hub = 100, node-b (previously synced before going offline) = 600.
	if err := udb.UpsertLive(ctx, "", []usageBucket{
		{TS: todayStart.Add(11 * time.Hour).Unix(), Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 100, Req: 1},
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := udb.UpsertLive(ctx, "node-b", []usageBucket{
		{TS: todayStart.Add(11 * time.Hour).Unix(), Step: 60, Agent: "claude", Model: "claude-opus-4", Dir: "/work/a", InTok: 600, Req: 2},
	}, nil, now); err != nil {
		t.Fatal(err)
	}

	nodeB := &Machine{ID: "node-b", Name: "node-b", Online: false}
	herdr := &Herdr{
		local:  &Machine{ID: "", Name: "hub", Local: true, Online: true},
		remote: map[string]*Machine{"node-b": nodeB},
	}
	srv := &Server{herdr: herdr}
	srv.usage = &usageHub{s: srv, db: udb, now: func() time.Time { return now }, lastCursor: map[string]usageCursor{}, backfilling: map[string]bool{}}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+usageTodayPath, srv.getUsageToday)
	mux.HandleFunc("GET "+usageSummaryPath, srv.getUsageSummary)

	// 1. With node-b offline: today API, hourly chart, and summary 1d/heatmap must
	//    consistently report online-only today = 100 (matching the header drawer).
	recToday := httptest.NewRecorder()
	mux.ServeHTTP(recToday, httptest.NewRequest("GET", usageTodayPath, nil))
	var todayOff usageTodayResponse
	if err := json.Unmarshal(recToday.Body.Bytes(), &todayOff); err != nil {
		t.Fatal(err)
	}
	if !todayOff.Pace.PartialCoverage || todayOff.Pace.CanCompare {
		t.Fatalf("expected partial_coverage=true can_compare=false, got %+v", todayOff.Pace)
	}
	if todayOff.Pace.Today != 100 || todayOff.TodayHours[11] != 100 || todayOff.Requests != 1 {
		t.Fatalf("offline partial coverage today mismatch: pace.today=%d hr11=%d req=%d (want 100/100/1)", todayOff.Pace.Today, todayOff.TodayHours[11], todayOff.Requests)
	}

	recSum := httptest.NewRecorder()
	mux.ServeHTTP(recSum, httptest.NewRequest("GET", usageSummaryPath, nil))
	var sumOff usageSummaryResponse
	if err := json.Unmarshal(recSum.Body.Bytes(), &sumOff); err != nil {
		t.Fatal(err)
	}
	if sumOff.TodayTotal != 100 || sumOff.Ranges["1d"].Total != 100 || sumOff.Heatmap7d[6].Total != 100 {
		t.Fatalf("offline summary today mismatch: today=%d 1d=%d hm=%d (want 100)", sumOff.TodayTotal, sumOff.Ranges["1d"].Total, sumOff.Heatmap7d[6].Total)
	}

	// 2. When node-b comes back online: full coverage restores and merges 100 + 600 = 700.
	nodeB.Online = true
	recTodayOn := httptest.NewRecorder()
	mux.ServeHTTP(recTodayOn, httptest.NewRequest("GET", usageTodayPath, nil))
	var todayOn usageTodayResponse
	if err := json.Unmarshal(recTodayOn.Body.Bytes(), &todayOn); err != nil {
		t.Fatal(err)
	}
	if todayOn.Pace.PartialCoverage || !todayOn.Pace.CanCompare || todayOn.Pace.Today != 700 {
		t.Fatalf("online full coverage mismatch: %+v", todayOn.Pace)
	}
	recSumOn := httptest.NewRecorder()
	mux.ServeHTTP(recSumOn, httptest.NewRequest("GET", usageSummaryPath, nil))
	var sumOn usageSummaryResponse
	if err := json.Unmarshal(recSumOn.Body.Bytes(), &sumOn); err != nil {
		t.Fatal(err)
	}
	if sumOn.TodayTotal != 700 || sumOn.Ranges["1d"].Total != 700 {
		t.Fatalf("online summary today mismatch: today=%d 1d=%d (want 700)", sumOn.TodayTotal, sumOn.Ranges["1d"].Total)
	}
}
