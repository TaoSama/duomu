package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func seedAutoProject(t *testing.T, sp *Super, id, title string, meta kbEntityMeta) {
	t.Helper()
	now := sp.kb.clock().Unix()
	path := "projects/" + kbSafeID(id) + "/summary.md"
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,updated_at)
		VALUES(?,?,?,?,'','active',1,'',?)`, id, kbKindProject, path, title, now); err != nil {
		t.Fatalf("insert project %s: %v", id, err)
	}
	if err := sp.kb.store.writeText(path, "# "+title+"\n\n"+meta.OneLine+"\n"); err != nil {
		t.Fatalf("write project summary %s: %v", id, err)
	}
	meta.ObjectID = id
	if meta.ProjectStatus == "" {
		meta.ProjectStatus = "active"
	}
	if err := saveKBEntityMetaTx(sp.kb.db, meta); err != nil {
		t.Fatalf("save meta %s: %v", id, err)
	}
}

func seedKBNode(t *testing.T, sp *Super, id, kind, title string) {
	t.Helper()
	now := sp.kb.clock().Unix()
	path := kind + "s/" + kbSafeID(id) + "/summary.md"
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,updated_at)
		VALUES(?,?,?,?,'','active',1,'',?)`, id, kind, path, title, now); err != nil {
		t.Fatalf("insert %s %s: %v", kind, id, err)
	}
}

func seedKBLink(t *testing.T, sp *Super, fromID, toID, rel string) {
	t.Helper()
	now := sp.kb.clock().Unix()
	if _, err := sp.kb.db.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,'active','pipeline','',?)`, fromID, toID, rel, now); err != nil {
		t.Fatalf("insert link %s->%s: %v", fromID, toID, err)
	}
}

type kbB3FuncExecutor struct {
	fn func(ctx context.Context, req kbModelRequest) (json.RawMessage, error)
}

func (f *kbB3FuncExecutor) CompleteJSON(ctx context.Context, req kbModelRequest) (json.RawMessage, error) {
	return f.fn(ctx, req)
}

func kbB3TestSuper(t *testing.T) *Super {
	t.Helper()
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	// The tests drive each pass themselves; the background one would prune
	// their hand-made projects as soon as a run takes longer than its interval.
	sp.kb.cancel()
	sp.kb.wg.Wait()
	return sp
}

func TestKBAlignB3DedupeCandidatesAndProtection(t *testing.T) {
	sp := kbB3TestSuper(t)
	seedKBNode(t, sp, "chat-1", kbKindChat, "Core Sync")
	for _, pid := range []string{"person-1", "person-2", "person-3", "person-4"} {
		seedKBNode(t, sp, pid, kbKindPerson, pid)
	}

	// Pair 1: shares chat-1.
	seedAutoProject(t, sp, "auto-project-alpha", "Billing Engine", kbEntityMeta{OneLine: "Billing core"})
	seedAutoProject(t, sp, "auto-project-beta", "Invoice Pipeline", kbEntityMeta{OneLine: "Billing flow"})
	seedKBLink(t, sp, "auto-project-alpha", "chat-1", "derived_from")
	seedKBLink(t, sp, "auto-project-beta", "chat-1", "derived_from")

	// Pair 2: shares >=3 people and >=30% of smaller side, no shared chat.
	seedAutoProject(t, sp, "auto-project-p1", "Search Indexer", kbEntityMeta{OneLine: "Index"})
	seedAutoProject(t, sp, "auto-project-p2", "Query Ranker", kbEntityMeta{OneLine: "Rank"})
	for _, pid := range []string{"person-1", "person-2", "person-3"} {
		seedKBLink(t, sp, "auto-project-p1", pid, "member")
		seedKBLink(t, sp, "auto-project-p2", pid, "member")
	}

	// Pair 3: only generic words in common -> excluded.
	seedAutoProject(t, sp, "auto-project-g1", "订单 项目 方案 优化", kbEntityMeta{})
	seedAutoProject(t, sp, "auto-project-g2", "物流 项目 方案 优化", kbEntityMeta{})

	// Protected projects: pinned, noted, manual id, locked field, parented, shown-form.
	seedAutoProject(t, sp, "auto-project-pinned", "Pinned Work", kbEntityMeta{})
	if _, err := sp.kb.db.Exec(`UPDATE kb_objects SET pinned=1 WHERE object_id='auto-project-pinned'`); err != nil {
		t.Fatal(err)
	}
	seedKBLink(t, sp, "auto-project-pinned", "chat-1", "derived_from")

	seedAutoProject(t, sp, "auto-project-noted", "Noted Work", kbEntityMeta{})
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_note_owners(object_id) VALUES('auto-project-noted')`); err != nil {
		t.Fatal(err)
	}
	seedKBLink(t, sp, "auto-project-noted", "chat-1", "derived_from")

	seedAutoProject(t, sp, "project-manual-1", "Manual Work", kbEntityMeta{})
	seedKBLink(t, sp, "project-manual-1", "chat-1", "derived_from")

	seedAutoProject(t, sp, "auto-project-locked", "Locked Work", kbEntityMeta{LockedFields: []string{"name"}})
	seedKBLink(t, sp, "auto-project-locked", "chat-1", "derived_from")

	seedAutoProject(t, sp, "auto-project-shown", "Billing Engine（Invoice、Core）", kbEntityMeta{})
	seedKBLink(t, sp, "auto-project-shown", "chat-1", "derived_from")

	cands, err := kbDedupeCandidates(sp.kb.db)
	if err != nil {
		t.Fatalf("kbDedupeCandidates: %v", err)
	}
	pairs := map[string]float64{}
	for _, c := range cands {
		pairs[kbDedupePairKey(c.A.ID, c.B.ID)] = c.Score
	}
	if _, ok := pairs[kbDedupePairKey("auto-project-alpha", "auto-project-beta")]; !ok {
		t.Fatalf("expected chat-sharing pair in candidates, got %v", pairs)
	}
	if _, ok := pairs[kbDedupePairKey("auto-project-p1", "auto-project-p2")]; !ok {
		t.Fatalf("expected people-sharing pair in candidates, got %v", pairs)
	}
	if _, ok := pairs[kbDedupePairKey("auto-project-g1", "auto-project-g2")]; ok {
		t.Fatalf("generic-word-only pair should not be candidate: %v", pairs)
	}
	for _, blocked := range []string{"auto-project-pinned", "auto-project-noted", "project-manual-1", "auto-project-locked"} {
		for k := range pairs {
			if strings.Contains(k, blocked) {
				t.Fatalf("protected project %s leaked into candidates: %v", blocked, pairs)
			}
		}
	}
	if _, ok := pairs[kbDedupePairKey("auto-project-alpha", "auto-project-shown")]; ok {
		t.Fatalf("shown-form pair should be skipped: %v", pairs)
	}
}

func TestKBAlignB3DedupeSureAndHedgeGate(t *testing.T) {
	sp := kbB3TestSuper(t)
	seedKBNode(t, sp, "chat-1", kbKindChat, "Gateway War Room")
	seedKBNode(t, sp, "chat-2", kbKindChat, "Telemetry War Room")
	seedKBNode(t, sp, "chat-3", kbKindChat, "Storage War Room")

	// Pair 1: sure=false -> must NOT merge.
	seedAutoProject(t, sp, "auto-project-a1", "Gateway V1", kbEntityMeta{OneLine: "Gateway"})
	seedAutoProject(t, sp, "auto-project-a2", "Gateway V2", kbEntityMeta{OneLine: "Gateway"})
	seedKBLink(t, sp, "auto-project-a1", "chat-1", "derived_from")
	seedKBLink(t, sp, "auto-project-a2", "chat-1", "derived_from")

	// Pair 2: sure=true but hedged reason -> must NOT merge.
	seedAutoProject(t, sp, "auto-project-b1", "Telemetry Collector", kbEntityMeta{OneLine: "Metrics"})
	seedAutoProject(t, sp, "auto-project-b2", "Metrics Agent", kbEntityMeta{OneLine: "Metrics"})
	seedKBLink(t, sp, "auto-project-b1", "chat-2", "derived_from")
	seedKBLink(t, sp, "auto-project-b2", "chat-2", "derived_from")

	// Pair 3: same=true, sure=true, unhedged, keep=B -> merges c1 into c2.
	seedAutoProject(t, sp, "auto-project-c1", "Storage Shard", kbEntityMeta{OneLine: "Storage"})
	seedAutoProject(t, sp, "auto-project-c2", "Storage Platform", kbEntityMeta{OneLine: "Storage"})
	seedKBLink(t, sp, "auto-project-c1", "chat-3", "derived_from")
	seedKBLink(t, sp, "auto-project-c2", "chat-3", "derived_from")

	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneDedupe {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		switch {
		case strings.Contains(req.User, "Gateway V1"):
			return json.RawMessage(`{"same":true,"sure":false,"keep":"A","reason":"方向接近但证据不足"}`), nil
		case strings.Contains(req.User, "Telemetry Collector"):
			return json.RawMessage(`{"same":true,"sure":true,"keep":"A","reason":"可能是同一个方向，待确认"}`), nil
		case strings.Contains(req.User, "Storage Shard"):
			return json.RawMessage(`{"same":true,"sure":true,"keep":"B","reason":"同一存储平台重构交付"}`), nil
		default:
			return json.RawMessage(`{"same":false,"sure":true,"keep":"A","reason":"不同项目"}`), nil
		}
	}}

	merged, err := sp.kb.dedupeProjects(context.Background(), kbDedupeMaxPairs)
	if err != nil {
		t.Fatalf("dedupeProjects: %v", err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1", merged)
	}
	// Verify a1/a2 and b1/b2 stayed active.
	for _, id := range []string{"auto-project-a1", "auto-project-a2", "auto-project-b1", "auto-project-b2", "auto-project-c2"} {
		var st string
		if err := sp.kb.db.QueryRow(`SELECT status FROM kb_objects WHERE object_id=?`, id).Scan(&st); err != nil || st != kbObjectActive {
			t.Fatalf("object %s status=%q err=%v, want active", id, st, err)
		}
	}
	// Verify c1 was merged into c2.
	var c1Status, c1Parent string
	if err := sp.kb.db.QueryRow(`SELECT status, parent_id FROM kb_objects WHERE object_id='auto-project-c1'`).Scan(&c1Status, &c1Parent); err != nil {
		t.Fatal(err)
	}
	if c1Status != kbObjectTrashed || c1Parent != "auto-project-c2" {
		t.Fatalf("c1 status=%q parent=%q, want trashed/auto-project-c2", c1Status, c1Parent)
	}
	// Verify hedge rejection recorded prefixed reason.
	var bReason string
	var bSame int
	if err := sp.kb.db.QueryRow(`SELECT same, reason FROM kb_dedupe_verdicts WHERE pair_key=?`,
		kbDedupePairKey("auto-project-b1", "auto-project-b2")).Scan(&bSame, &bReason); err != nil {
		t.Fatal(err)
	}
	if bSame != 0 || !strings.HasPrefix(bReason, "存疑，不合并：") {
		t.Fatalf("hedged verdict = (%d, %q), want (0, 存疑，不合并：...)", bSame, bReason)
	}
}

func TestKBAlignB3MergeUnmergeReversibleAndSplitLock(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := sp.kb.clock().Unix()
	seedKBNode(t, sp, "chat-shared", kbKindChat, "Shared Room")
	seedKBNode(t, sp, "chat-only-b", kbKindChat, "B Only Room")

	seedAutoProject(t, sp, "auto-project-keep", "Checkout Service", kbEntityMeta{
		Aliases: []string{"Checkout"},
		OneLine: "Checkout flow",
	})
	seedAutoProject(t, sp, "auto-project-drop", "Cart Checkout", kbEntityMeta{
		Aliases: []string{"CartPay"},
		OneLine: "Cart checkout flow",
	})
	// Both projects link to chat-shared (tests UNIQUE collision handling) and share provenance.
	seedKBLink(t, sp, "auto-project-keep", "chat-shared", "derived_from")
	seedKBLink(t, sp, "auto-project-drop", "chat-shared", "derived_from")
	seedKBLink(t, sp, "auto-project-drop", "chat-only-b", "derived_from")
	for _, id := range []string{"auto-project-keep", "auto-project-drop"} {
		if _, err := sp.kb.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
			VALUES(?,'ext:larkx','chat-shared','',?,?)`, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	// Seed timeline rows for both projects.
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES('auto-project-keep','chat-shared','Shared Room','h1','Keep milestone',?)`, now-100); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES('auto-project-drop','chat-only-b','B Only Room','h2','Drop milestone',?)`, now-50); err != nil {
		t.Fatal(err)
	}

	mergeID, err := sp.kb.mergeObjects("auto-project-keep", "auto-project-drop", kbKindProject)
	if err != nil {
		t.Fatalf("mergeObjects: %v", err)
	}

	// Verify aliases, dirty flag, merged status, moved log + merge log line.
	keepMeta, err := loadKBEntityMeta(sp.kb.db, "auto-project-keep")
	if err != nil {
		t.Fatal(err)
	}
	if !keepMeta.Dirty {
		t.Fatal("expected primary project marked dirty after merge")
	}
	joinedAliases := strings.Join(keepMeta.Aliases, ",")
	if !strings.Contains(joinedAliases, "Cart Checkout") || !strings.Contains(joinedAliases, "CartPay") {
		t.Fatalf("expected merged title & alias absorbed, got %v", keepMeta.Aliases)
	}
	dropMeta, err := loadKBEntityMeta(sp.kb.db, "auto-project-drop")
	if err != nil {
		t.Fatal(err)
	}
	if dropMeta.ProjectStatus != "merged" {
		t.Fatalf("drop project_status = %q, want merged", dropMeta.ProjectStatus)
	}
	keepLogs, err := kbProjectLogRows(sp.kb.db, "auto-project-keep")
	if err != nil {
		t.Fatal(err)
	}
	if len(keepLogs) != 3 {
		t.Fatalf("keep log rows = %d, want 3 (keep + moved drop + merge note)", len(keepLogs))
	}
	logMD, err := sp.kb.store.readText(kbProjectLogPath("auto-project-keep"))
	if err != nil || !strings.Contains(string(logMD), "合并了项目「Cart Checkout」") {
		t.Fatalf("expected merge entry in log.md, err=%v content=%q", err, string(logMD))
	}

	// Unmerge and verify exact reversal.
	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatalf("unmerge: %v", err)
	}
	var dropStatus, dropParent string
	if err := sp.kb.db.QueryRow(`SELECT status, parent_id FROM kb_objects WHERE object_id='auto-project-drop'`).Scan(&dropStatus, &dropParent); err != nil {
		t.Fatal(err)
	}
	if dropStatus != kbObjectActive || dropParent != "" {
		t.Fatalf("restored drop status=%q parent=%q, want active/empty", dropStatus, dropParent)
	}
	keepMeta, _ = loadKBEntityMeta(sp.kb.db, "auto-project-keep")
	if strings.Contains(strings.Join(keepMeta.Aliases, ","), "Cart Checkout") || strings.Contains(strings.Join(keepMeta.Aliases, ","), "CartPay") {
		t.Fatalf("expected added aliases removed on unmerge, got %v", keepMeta.Aliases)
	}
	dropMeta, _ = loadKBEntityMeta(sp.kb.db, "auto-project-drop")
	if dropMeta.ProjectStatus != "active" {
		t.Fatalf("restored drop project_status=%q, want active", dropMeta.ProjectStatus)
	}
	// Both keep and drop must own their link to chat-shared after unmerge!
	for _, pid := range []string{"auto-project-keep", "auto-project-drop"} {
		var c int
		if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_links WHERE from_id=? AND to_id='chat-shared' AND relation=?`,
			pid, "derived_from").Scan(&c); err != nil || c != 1 {
			t.Fatalf("expected link %s -> chat-shared after unmerge, count=%d err=%v", pid, c, err)
		}
	}
	// Logs restored: 1 each.
	keepLogs, _ = kbProjectLogRows(sp.kb.db, "auto-project-keep")
	dropLogs, _ := kbProjectLogRows(sp.kb.db, "auto-project-drop")
	if len(keepLogs) != 1 || len(dropLogs) != 1 {
		t.Fatalf("restored log counts keep=%d drop=%d, want 1/1", len(keepLogs), len(dropLogs))
	}

	// Split verdict must prevent dedupe from EVER asking about this pair again.
	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"same":true,"sure":true,"keep":"A","reason":"same"}`), nil
	}}
	merged, err := sp.kb.dedupeProjects(context.Background(), kbDedupeMaxPairs)
	if err != nil {
		t.Fatalf("dedupe after unmerge: %v", err)
	}
	if calls != 0 || merged != 0 {
		t.Fatalf("split pair must never be asked again: calls=%d merged=%d", calls, merged)
	}
}

func TestKBAlignB3CadenceCooldownAndMaxPairs(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }

	// Seed 6 independent candidate pairs (each pair shares its own chat).
	for i := 1; i <= 6; i++ {
		chatID := "chat-pair-" + string(rune('0'+i))
		seedKBNode(t, sp, chatID, kbKindChat, "Room "+string(rune('0'+i)))
		aID := "auto-project-pa" + string(rune('0'+i))
		bID := "auto-project-pb" + string(rune('0'+i))
		seedAutoProject(t, sp, aID, "Work A"+string(rune('0'+i)), kbEntityMeta{})
		seedAutoProject(t, sp, bID, "Work B"+string(rune('0'+i)), kbEntityMeta{})
		seedKBLink(t, sp, aID, chatID, "derived_from")
		seedKBLink(t, sp, bID, chatID, "derived_from")
	}

	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"same":false,"sure":true,"keep":"A","reason":"不同需求"}`), nil
	}}

	// Default AutoDedupe=false must NOT invoke the model automatically.
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("dedupeProjectsIfDue default off: %v", err)
	}
	if calls != 0 {
		t.Fatalf("default AutoDedupe=false calls = %d, want 0", calls)
	}
	// Enable AutoDedupe explicitly to verify cadence, batch cap and 14d cooldown.
	sp.kb.mu.Lock()
	sp.kb.settings.AutoDedupe = true
	sp.kb.mu.Unlock()

	// First run: at most kbDedupeMaxPairs (4).
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("first dedupeProjectsIfDue: %v", err)
	}
	if calls != kbDedupeMaxPairs {
		t.Fatalf("first run calls = %d, want %d", calls, kbDedupeMaxPairs)
	}

	// 10 minutes later: interval not elapsed -> 0 calls.
	now = now.Add(10 * time.Minute)
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("second dedupeProjectsIfDue: %v", err)
	}
	if calls != kbDedupeMaxPairs {
		t.Fatalf("within 30m interval calls = %d, want %d", calls, kbDedupeMaxPairs)
	}

	// 31 minutes after first run: asks the remaining 2 pairs.
	now = now.Add(21 * time.Minute)
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("third dedupeProjectsIfDue: %v", err)
	}
	if calls != 6 {
		t.Fatalf("after 30m interval calls = %d, want 6", calls)
	}

	// 13 days later: all 6 verdicts are still within 14-day cooldown -> 0 new calls.
	now = now.Add(13 * 24 * time.Hour)
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("13d dedupeProjectsIfDue: %v", err)
	}
	if calls != 6 {
		t.Fatalf("at 13d cooldown calls = %d, want 6", calls)
	}

	// Past 14 days: cooldown expires -> asks up to 4 again.
	now = now.Add(2 * 24 * time.Hour)
	if _, err := sp.kb.dedupeProjectsIfDue(context.Background(), now); err != nil {
		t.Fatalf("15d dedupeProjectsIfDue: %v", err)
	}
	if calls != 10 {
		t.Fatalf("after 14d cooldown calls = %d, want 10", calls)
	}
}

// seedKBTopicOrigin gives topics a conversation to come from. Without any
// source a generated title is untraceable and stays hidden.
func seedKBTopicOrigin(t *testing.T, sp *Super, topicIDs ...string) {
	t.Helper()
	seedKBNode(t, sp, "origin", kbKindChat, "Origin")
	for _, id := range topicIDs {
		seedKBLink(t, sp, id, "origin", kbDerivedLinkRelation)
	}
}
