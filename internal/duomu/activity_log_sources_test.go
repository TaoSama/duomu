package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedProjectionSuper builds a Super whose attention window contains one
// Collie dialog, one live silent ack, one retracted ack, one out-of-window
// dialog, and three completed tasks with different title-resolution paths.
func seedProjectionSuper(t *testing.T, now time.Time) *Super {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	dialogAt := now.Add(-2 * time.Hour)
	ackAt := now.Add(-1 * time.Hour)
	oldDialogAt := now.Add(-12 * 24 * time.Hour)
	dbEntries := []*Entry{
		{
			ID: "d1", Role: "event", Thread: mainThread, At: dialogAt, Ref: "w-dev", Machine: "node-a",
			Ask: &DialogAsk{Pane: "dev:p1", Choices: []string{"Allow once", "Deny"},
				Done: &Answer{Choice: "Allow once", By: byCollie, At: dialogAt.Add(3 * time.Second)}},
		},
		{ID: "a1", Role: "user", Thread: mainThread, Text: "got it, thanks", At: ackAt, SilentAck: true},
		// Retracted ack: present in DB, but the in-memory overlay marks it removed.
		{ID: "a2", Role: "user", Thread: mainThread, Text: "later replied", At: now.Add(-45 * time.Minute), SilentAck: true},
		{
			ID: "d-old", Role: "event", Thread: mainThread, At: oldDialogAt, Ref: "w-old",
			Ask: &DialogAsk{Pane: "old:p1", Done: &Answer{Choice: "Yes", By: byCollie, At: oldDialogAt.Add(2 * time.Second)}},
		},
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range dbEntries {
		if err := writeEntry(tx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	st := defaultState()
	// Memory overlay for a2 is a removed clone -> retraction wins.
	st.Entries = []*Entry{{ID: "a2", Role: "user", Thread: mainThread, Text: "later replied", At: now.Add(-45 * time.Minute), Removed: true}}
	st.TaskFollowups = map[string]*TaskFollowup{
		"tasks/feature-x.md":    {Path: "tasks/feature-x.md", Worker: "w-x", Outcome: taskOutcomeDone, ClosedAt: now.Add(-2 * 24 * time.Hour)},
		"tasks/missing-slug.md": {Path: "tasks/missing-slug.md", Worker: "w-y", Outcome: taskOutcomeDone, ClosedAt: now.Add(-3 * 24 * time.Hour)},
		"tasks/archived-y.md":   {Path: "tasks/archived-y.md", Worker: "w-z", Outcome: taskOutcomeDone, ClosedAt: now.Add(-4 * 24 * time.Hour)},
	}

	// Task title files: primary title, missing file (slug fallback), archive fallback.
	memTasks := filepath.Join(dir, "router", "memory", "tasks")
	if err := os.MkdirAll(filepath.Join(memTasks, "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memTasks, "feature-x.md"), []byte("# feature-x · 活动日志投影\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memTasks, "done", "archived-y.md"), []byte("# archived-y 归档标题\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return &Super{db: db, st: st, dir: dir, nowFn: func() time.Time { return now }}
}

func TestActivityProjectionAgreesWithAttentionSummary(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := seedProjectionSuper(t, now)
	ctx := t.Context()

	summary, err := sp.attentionSummaryAt(ctx, 7, now)
	if err != nil {
		t.Fatalf("attentionSummaryAt: %v", err)
	}
	if summary.CollieDialogs != 1 || summary.SilentAcks != 1 || summary.ClosedTasks != 3 {
		t.Fatalf("summary counts = dialogs:%d acks:%d tasks:%d, want 1/1/3",
			summary.CollieDialogs, summary.SilentAcks, summary.ClosedTasks)
	}

	window, err := sp.attentionEntriesAt(ctx, now.Add(-7*24*time.Hour), now)
	if err != nil {
		t.Fatalf("attentionEntriesAt: %v", err)
	}
	projected := sp.projectAttentionLogs(window)
	counts := map[string]int{}
	for _, item := range projected {
		counts[item.Kind]++
	}
	if counts["quiet_ask"] != summary.CollieDialogs {
		t.Fatalf("projected quiet_ask=%d but CollieDialogs=%d", counts["quiet_ask"], summary.CollieDialogs)
	}
	if counts["silent_ack"] != summary.SilentAcks {
		t.Fatalf("projected silent_ack=%d but SilentAcks=%d", counts["silent_ack"], summary.SilentAcks)
	}
	if counts["task_done"] != summary.ClosedTasks {
		t.Fatalf("projected task_done=%d but ClosedTasks=%d", counts["task_done"], summary.ClosedTasks)
	}

	// Retracted ack must be absent from BOTH the summary and the projection.
	for _, item := range projected {
		if item.RefID == "a2" || item.ID == "src_ack_a2" {
			t.Fatalf("retracted ack leaked into projection: %+v", item)
		}
	}

	// Dialog projection carries the answered choice, machine and provenance.
	var dialog *ActivityLog
	var ack *ActivityLog
	for i := range projected {
		switch projected[i].Kind {
		case "quiet_ask":
			dialog = &projected[i]
		case "silent_ack":
			ack = &projected[i]
		}
	}
	if dialog == nil {
		t.Fatal("missing quiet_ask projection")
	}
	if dialog.Machine != "node-a" || dialog.Session != "w-dev" || dialog.Category != "saved" {
		t.Fatalf("dialog projection fields wrong: %+v", dialog)
	}
	if dialog.Severity != "ok" || dialog.RefID != "d1" || dialog.ID != "src_dialog_d1" {
		t.Fatalf("dialog ids/severity wrong: %+v", dialog)
	}
	if !strings.Contains(dialog.Summary, "w-dev") || !strings.Contains(dialog.Summary, "Allow once") {
		t.Fatalf("dialog summary should name ref and choice: %q", dialog.Summary)
	}
	if dialog.Detail["pane"] != "dev:p1" || dialog.Detail["action"] == "" {
		t.Fatalf("dialog detail incomplete: %+v", dialog.Detail)
	}
	if ack == nil || ack.RefID != "a1" || ack.Machine != "hub" || ack.Session != mainThread {
		t.Fatalf("ack projection wrong: %+v", ack)
	}
	if !strings.Contains(ack.Summary, "got it, thanks") {
		t.Fatalf("ack summary should quote the message: %q", ack.Summary)
	}

	// Task projections resolve titles from files / archive / slug fallback.
	var taskSummaries []string
	for _, item := range projected {
		if item.Kind == "task_done" {
			taskSummaries = append(taskSummaries, item.Summary)
		}
	}
	joined := strings.Join(taskSummaries, "\n")
	if !strings.Contains(joined, "活动日志投影") {
		t.Fatalf("primary title not used: %v", taskSummaries)
	}
	if !strings.Contains(joined, "missing-slug") {
		t.Fatalf("missing file should fall back to slug: %v", taskSummaries)
	}
	if !strings.Contains(joined, "归档标题") {
		t.Fatalf("archive fallback title missing: %v", taskSummaries)
	}
}

func TestActivityTaskTitleFallbacks(t *testing.T) {
	now := time.Now()
	sp := seedProjectionSuper(t, now)

	title, resolved := sp.activityTaskTitle("tasks/feature-x.md")
	if title != "活动日志投影" || resolved != "tasks/feature-x.md" {
		t.Fatalf("primary title = %q resolved=%q", title, resolved)
	}

	title, resolved = sp.activityTaskTitle("tasks/does-not-exist.md")
	if title != "does-not-exist" {
		t.Fatalf("missing title = %q, want slug", title)
	}
	if resolved != "tasks/does-not-exist.md" {
		t.Fatalf("missing resolvedPath = %q, want original path", resolved)
	}

	title, resolved = sp.activityTaskTitle("tasks/archived-y.md")
	if title != "归档标题" {
		t.Fatalf("archive title = %q, want 归档标题", title)
	}
	if resolved != "tasks/done/archived-y.md" {
		t.Fatalf("archive resolvedPath = %q", resolved)
	}
}

func TestActivityQueryMergesAttentionProjections(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := seedProjectionSuper(t, now)
	page, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, item := range page.Items {
		kinds[item.Kind]++
	}
	// The query window is 30d, so the 12d-old dialog and all three tasks are
	// included alongside the recent dialog/ack.
	if kinds["quiet_ask"] != 2 || kinds["silent_ack"] != 1 || kinds["task_done"] != 3 {
		t.Fatalf("merged page kinds wrong: %v", kinds)
	}
}

func TestLoadHistoricalAutoActionsProjectsTriggers(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)
	triggers := []*Trigger{
		{ID: "tr-a", Source: "system", Status: "delivered", At: now.Add(-2 * time.Hour), From: "w1",
			Text: "自动同意权限申请（w1 · git push）：Yes"},
		{ID: "tr-b", Source: "system", Status: "delivered", At: now.Add(-1 * time.Hour), From: "cx",
			Text: "自动跳过 CLI 升级（codex · 0.172）：Skip until next version"},
		{ID: "tr-c", Source: "system", Status: "queued", At: now.Add(-30 * time.Minute), From: "w1",
			Text: "自动同意权限申请（w1）：Yes"},
		{ID: "tr-d", Source: "chat", Status: "delivered", At: now.Add(-30 * time.Minute), From: "human",
			Text: "自动同意权限申请（w1）：Yes"},
		{ID: "tr-e", Source: "system", Status: "delivered", At: now.Add(-30 * time.Minute), From: "w1",
			Text: "普通系统消息"},
	}
	for _, tr := range triggers {
		raw, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES (?,?,?,?,?,?,?)`,
			tr.ID, 0, tr.At.Unix(), tr.Status, tr.Source, mainThread, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	items, err := sp.loadHistoricalAutoActions(context.Background(), now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("historical auto actions = %d, want 2: %+v", len(items), items)
	}
	if items[0].Kind != "auto_approve" || items[0].RefID != "tr-a" || items[0].Machine != "hub" {
		t.Fatalf("approve projection wrong: %+v", items[0])
	}
	if items[1].Kind != "auto_skip" || items[1].RefID != "tr-b" || items[1].Category != "saved" {
		t.Fatalf("skip projection wrong: %+v", items[1])
	}
}

func TestLoadAutomaticArchivesProjectsLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)
	archivedAt := now.Add(-3 * time.Hour).UnixMilli()
	key := "node-a|codex|sess-1"
	if _, err := sp.db.Exec(`INSERT INTO session_lifecycle
		(key,id,machine,kind,session,name,title,archived,version) VALUES (?,?,?,?,?,?,?,?,?)`,
		key, "lc-1", "node-a", "codex", "sess-1", "named", "", archivedAt, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO session_auto_archive(key,stopped,verified,version,reason)
		VALUES (?,?,?,?,?)`, key, archivedAt, 1, 3, "闲置超过 24h"); err != nil {
		t.Fatal(err)
	}
	// Version mismatch must not join.
	if _, err := sp.db.Exec(`INSERT INTO session_lifecycle
		(key,id,machine,kind,session,name,title,archived,version) VALUES (?,?,?,?,?,?,?,?,?)`,
		"node-a|codex|sess-2", "lc-2", "node-a", "codex", "sess-2", "", "", archivedAt, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO session_auto_archive(key,stopped,verified,version,reason)
		VALUES (?,?,?,?,?)`, "node-a|codex|sess-2", archivedAt, 1, 9, "stale version"); err != nil {
		t.Fatal(err)
	}

	items, err := sp.loadAutomaticArchives(context.Background(), now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("archive projections = %d, want 1", len(items))
	}
	item := items[0]
	if item.Kind != "auto_archive" || item.Category != "auto" || item.Machine != "node-a" {
		t.Fatalf("archive item fields wrong: %+v", item)
	}
	if item.RefID != "lc-1:3" || item.ID != "src_archive_lc-1_3" {
		t.Fatalf("archive ids wrong: %+v", item)
	}
	if item.Session != "named" || !strings.Contains(item.Summary, "named") {
		t.Fatalf("archive should prefer name over session: %+v", item)
	}
	if item.Detail["raw"] != "闲置超过 24h" {
		t.Fatalf("archive reason not carried: %+v", item.Detail)
	}
}
