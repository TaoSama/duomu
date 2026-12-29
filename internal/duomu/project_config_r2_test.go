package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestR2P0ConflictingTopicDeliveryNoProjectLeak verifies R2 P0 #1:
// When a trigger's working directory conflicts with its topic's explicit project
// binding, Router prompt rendering must NOT re-infer the topic's project or
// inject either candidate project's instructions or small profile, while still
// allowing the topic's own instructions and isolating conflicted triggers from
// unrelated batches.
func TestR2P0ConflictingTopicDeliveryNoProjectLeak(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Instructions:       "ALPHA_SECRET_DIRECTIVE",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "beta",
		Instructions:       "BETA_SECRET_DIRECTIVE",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "alpha-topic",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- alpha_kw ALPHA_PROFILE_BODY\n")
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\n- beta_kw BETA_PROFILE_BODY\n")

	now := time.Now()
	sp.mu.Lock()
	eConflict := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Topic:  "alpha-topic",
		Cwd:    "/work/beta",
		Text:   "check alpha_kw and beta_kw",
		At:     now.Add(-2 * time.Second),
	}
	ePlain := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Text:   "ordinary unrelated chat",
		At:     now.Add(-1 * time.Second),
	}
	sp.st.Entries = append(sp.st.Entries, eConflict, ePlain)

	tConflict := &Trigger{
		ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you",
		Ref: eConflict.ID, Text: eConflict.Text, At: eConflict.At,
		Status: "queued", Targets: []string{routerName}, Receipt: &deliveryReceipt{Target: routerName},
	}
	tPlain := &Trigger{
		ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you",
		Ref: ePlain.ID, Text: ePlain.Text, At: ePlain.At,
		Status: "queued", Targets: []string{routerName}, Receipt: &deliveryReceipt{Target: routerName},
	}
	sp.st.Triggers = append(sp.st.Triggers, tConflict, tPlain)

	// Scheduler must NOT coalesce a conflicted trigger with an unrelated plain trigger.
	batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{tConflict, tPlain}, false)
	sp.mu.Unlock()
	if len(batch) != 1 || batch[0].ID != tConflict.ID {
		t.Fatalf("conflicted trigger must isolate from plain trigger, got batch=%d", len(batch))
	}

	// 1. Single conflicted trigger without topic-own instructions leaks neither project's rules nor profile.
	prompt, meta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tConflict}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	for _, forbidden := range []string{"ALPHA_SECRET_DIRECTIVE", "BETA_SECRET_DIRECTIVE", "ALPHA_PROFILE_BODY", "BETA_PROFILE_BODY", "严格隔离"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("conflicted delivery leaked %q:\n%s", forbidden, prompt)
		}
	}
	if meta != nil {
		t.Fatalf("conflicted delivery must not return recall meta, got %+v", meta)
	}

	// 2. When the topic defines its OWN instructions, keep only the topic's own instructions without inheriting project directives/archive.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "topic",
		Name:         "alpha-topic",
		Project:      "alpha",
		Instructions: "TOPIC_OWN_DIRECTIVE",
	}); err != nil {
		t.Fatal(err)
	}
	promptOwn, metaOwn := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tConflict}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(promptOwn, "TOPIC_OWN_DIRECTIVE") {
		t.Fatalf("expected topic's own instructions to remain present:\n%s", promptOwn)
	}
	for _, forbidden := range []string{"ALPHA_SECRET_DIRECTIVE", "BETA_SECRET_DIRECTIVE", "ALPHA_PROFILE_BODY", "BETA_PROFILE_BODY"} {
		if strings.Contains(promptOwn, forbidden) {
			t.Fatalf("conflicted delivery with topic own instructions leaked %q:\n%s", forbidden, promptOwn)
		}
	}
	if metaOwn != nil {
		t.Fatalf("conflicted delivery with topic own instructions must not inject project archive, got %+v", metaOwn)
	}
}

// TestR2P0HistoricalFileSearchReconcilesOnTopicRebindAndUnbind verifies R2 P0 #2:
// Rebinding or unbinding a topic must reconcile historical file search_docs
// derived from out-of-window entries so strict file search never retains stale
// project attribution.
func TestR2P0HistoricalFileSearchReconcilesOnTopicRebindAndUnbind(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "rebind-topic", Project: "alpha"}); err != nil {
		t.Fatal(err)
	}

	// Insert an out-of-window historical entry directly in SQLite (not in sp.st.Entries)
	// with topic-only attribution and an attached deliverable file.
	oldEntry := &Entry{
		ID:     "e10",
		Role:   "collie",
		Thread: mainThread,
		Topic:  "rebind-topic",
		Text:   "Delivered historical report",
		Files:  []replyFile{{Path: "/reports/r2-rebind-audit.md", Name: "r2-rebind-audit.md"}},
		At:     time.Now().Add(-48 * time.Hour),
	}
	raw, err := json.Marshal(oldEntry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES(?,?,?,?,?)`,
		oldEntry.ID, idNum(oldEntry.ID), oldEntry.At.Unix(), oldEntry.Thread, string(raw)); err != nil {
		t.Fatal(err)
	}
	// Run full backfill so the historical entry and its file doc are indexed under alpha.
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k IN (?, ?)`, searchBackfillMarker, searchProjectBackfillMarker); err != nil {
		t.Fatal(err)
	}
	if err := sp.runSearchBackfill(); err != nil {
		t.Fatalf("initial backfill: %v", err)
	}

	assertFileHits := func(project string, want int) {
		t.Helper()
		res, err := sp.SearchScopedWithOptions(mainThread, "r2-rebind-audit", 10, searchScopeFile, "", searchOptions{
			Project:            project,
			StrictProjectScope: true,
		})
		if err != nil {
			t.Fatalf("strict file search (%s): %v", project, err)
		}
		if len(res.Results) != want {
			t.Fatalf("strict file search (%s) hits=%d (%+v), want %d", project, len(res.Results), res.Results, want)
		}
	}

	assertFileHits("alpha", 1)
	assertFileHits("beta", 0)

	// Rebind topic from alpha -> beta.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "rebind-topic", Project: "beta"}); err != nil {
		t.Fatal(err)
	}
	assertFileHits("alpha", 0)
	assertFileHits("beta", 1)

	// Unbind topic completely: historical file must no longer match either strict project.
	if _, err := sp.DeleteProjectScopeConfig("topic:rebind-topic"); err != nil {
		t.Fatal(err)
	}
	assertFileHits("alpha", 0)
	assertFileHits("beta", 0)
}

// TestR2P0RemovedSourceBookmarkExcludesProjectAttribution verifies R2 P0 #3:
// A bookmark created from a conflicted entry must keep Project=="" even after
// the source entry is removed, while an out-of-window live entry still resolves
// its authoritative project from SQLite.
func TestR2P0RemovedSourceBookmarkExcludesProjectAttribution(t *testing.T) {
	sp, _, call := newProjectScopeTestEnv(t)

	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "alpha-topic",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "alpha-window-topic",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	sp.mu.Lock()
	eConflict := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
		Topic: "alpha-topic", Cwd: "/work/beta", Text: "conflicted beta output", At: now.Add(-2 * time.Minute),
	}
	sp.st.Entries = append(sp.st.Entries, eConflict)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Out-of-window live entry in SQLite only (absent from sp.st.Entries).
	eWindowOut := &Entry{
		ID: "e9001", Role: "collie", Thread: mainThread,
		Topic: "alpha-window-topic", Cwd: "/work/alpha", Text: "old live alpha output", At: now.Add(-72 * time.Hour),
	}
	rawOut, _ := json.Marshal(eWindowOut)
	if _, err := sp.db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES(?,?,?,?,?)`,
		eWindowOut.ID, idNum(eWindowOut.ID), eWindowOut.At.Unix(), eWindowOut.Thread, string(rawOut)); err != nil {
		t.Fatal(err)
	}

	for _, body := range []map[string]any{
		{"title": "Conflict BM", "content": "conflicted beta output", "source_entry_id": eConflict.ID, "source_topic": "alpha-topic"},
		{"title": "OutOfWindow BM", "content": "old live alpha output", "source_entry_id": eWindowOut.ID, "source_topic": "alpha-window-topic"},
	} {
		rec := call("POST", "/api/super/bookmarks", body)
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("create bookmark status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	fetchByTitle := func() map[string]Bookmark {
		rec := call("GET", "/api/super/bookmarks", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list bookmarks status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Items []Bookmark `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := map[string]Bookmark{}
		for _, it := range resp.Items {
			out[it.Title] = it
		}
		return out
	}

	before := fetchByTitle()
	if before["Conflict BM"].Project != "" {
		t.Fatalf("before removal: Conflict BM project=%q, want empty", before["Conflict BM"].Project)
	}
	if before["OutOfWindow BM"].Project != "alpha" || before["OutOfWindow BM"].SourceStatus != "ok" {
		t.Fatalf("before removal: OutOfWindow BM = %+v, want project=alpha status=ok", before["OutOfWindow BM"])
	}

	// Remove the conflicted source entry.
	sp.mu.Lock()
	eConflict.Removed = true
	rawRemoved, _ := json.Marshal(eConflict)
	_, err := sp.db.Exec(`UPDATE entries SET data=? WHERE id=?`, string(rawRemoved), eConflict.ID)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	after := fetchByTitle()
	if after["Conflict BM"].Project != "" {
		t.Fatalf("after source removal: Conflict BM falsely gained project=%q (status=%q)", after["Conflict BM"].Project, after["Conflict BM"].SourceStatus)
	}
	if after["Conflict BM"].SourceStatus != "missing" {
		t.Fatalf("after source removal: Conflict BM status=%q, want missing", after["Conflict BM"].SourceStatus)
	}
	if after["OutOfWindow BM"].Project != "alpha" {
		t.Fatalf("after source removal: OutOfWindow BM lost project=%q", after["OutOfWindow BM"].Project)
	}
}

// TestR2P1LateReadbackConfirmationPreservesAutoRecall verifies R2 P1 #4 across:
// (a) deferred readback -> late finishDeliveryLocked confirm,
// (b) explicit reply arriving while awaiting readback (confirmReferencedReceiptLocked),
// (c) failed unknown receipt -> late confirmReceiptFromPaneLocked, and
// (d) generation-rejected superseded attempt never leaks recall.
func TestR2P1LateReadbackConfirmationPreservesAutoRecall(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "alpha-topic", Project: "alpha"}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- LATE_CONFIRM_ARCHIVE\n")

	// Each receipt scenario needs a fresh direct injection outside the
	// same-topic suppression window.
	clock := sp.now()
	sp.nowFn = func() time.Time { return clock }
	makeTrigger := func(text string) (*Entry, *Trigger) {
		clock = clock.Add(recallRepeatWindow + time.Second)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		now := sp.now()
		e := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "alpha-topic", Cwd: "/work/alpha", Text: text, At: now}
		tr := &Trigger{
			ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you",
			Ref: e.ID, Text: text, At: now, Status: "queued", Targets: []string{routerName},
			Receipt: &deliveryReceipt{Target: routerName, EntryID: e.ID},
		}
		e.TriggerID = tr.ID
		sp.st.Entries = append(sp.st.Entries, e)
		sp.st.Triggers = append(sp.st.Triggers, tr)
		return e, tr
	}

	pane := "router-pane-1"

	// (a) Deferred readback -> late confirm via finishDeliveryLocked.
	_, t1 := makeTrigger("late confirm path A")
	_, meta1 := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{t1}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if meta1 == nil || meta1.Project != "alpha" {
		t.Fatalf("expected alpha recall meta for t1, got %+v", meta1)
	}
	attemptAt1 := sp.now()
	sp.mu.Lock()
	t1.Deliveries = map[string]deliveryAttempt{
		routerName: {Pane: pane, At: attemptAt1, ReadBack: &deliveryReadBack{Until: attemptAt1.Add(15 * time.Second), Reason: "unconfirmed"}},
	}
	sp.mu.Unlock()
	sp.mu.Lock()
	staged := sp.stageRouterRecallLocked([]*Trigger{t1}, pane, attemptAt1, meta1)
	sp.mu.Unlock()
	if !staged {
		t.Fatal("stage Router recall")
	}

	// Before confirmation, reply must NOT get recall metadata.
	if got := sp.routerRecall.forReply(t1.ID, "alpha-topic", "alpha", sp.now()); got != nil {
		t.Fatalf("unconfirmed trigger leaked recall before late confirm: %+v", got)
	}

	// Late readback confirms delivery.
	now := sp.now()
	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{t1}, false, "", deliveryReceipt{Confirmed: &now, PaneID: pane})
	sp.mu.Unlock()

	reply1, _, err := sp.replyWithAutoPick(mainThread, "Confirmed reply A", t1.ID, nil, false, nil, nil, "", "", "alpha-topic", nil)
	if err != nil {
		t.Fatalf("reply A: %v", err)
	}
	if reply1.AutoRecall == nil || reply1.AutoRecall.Project != "alpha" {
		t.Fatalf("late readback confirmed reply A missing AutoRecall: %+v", reply1.AutoRecall)
	}

	// (b) Explicit reply arrives while awaiting readback -> confirmReferencedReceiptLocked promotes & hydrates reply.
	_, t2 := makeTrigger("late confirm path B via reply")
	_, meta2 := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{t2}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	attemptAt2 := sp.now().Add(time.Second)
	sp.mu.Lock()
	t2.Deliveries = map[string]deliveryAttempt{
		routerName: {Pane: pane, At: attemptAt2, ReadBack: &deliveryReadBack{Until: attemptAt2.Add(15 * time.Second), Reason: "unconfirmed"}},
	}
	sp.mu.Unlock()
	sp.mu.Lock()
	staged = sp.stageRouterRecallLocked([]*Trigger{t2}, pane, attemptAt2, meta2)
	sp.mu.Unlock()
	if !staged {
		t.Fatal("stage Router recall")
	}

	reply2, _, err := sp.replyWithAutoPick(mainThread, "Confirmed reply B", t2.ID, nil, false, nil, nil, "", "", "alpha-topic", nil)
	if err != nil {
		t.Fatalf("reply B: %v", err)
	}
	if reply2.AutoRecall == nil || reply2.AutoRecall.Project != "alpha" {
		t.Fatalf("explicit reply confirming readback missed AutoRecall: %+v", reply2.AutoRecall)
	}

	// (c) Unknown failed receipt -> later confirmed via confirmReceiptFromPaneLocked.
	_, t3 := makeTrigger("late confirm path C unknown receipt")
	_, meta3 := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{t3}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	attemptAt3 := sp.now().Add(2 * time.Second)
	sp.mu.Lock()
	t3.Deliveries = map[string]deliveryAttempt{routerName: {Pane: pane, At: attemptAt3}}
	sp.mu.Unlock()
	sp.mu.Lock()
	staged = sp.stageRouterRecallLocked([]*Trigger{t3}, pane, attemptAt3, meta3)
	sp.mu.Unlock()
	if !staged {
		t.Fatal("stage Router recall")
	}

	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{t3}, false, "timed out waiting for readback")
	sp.mu.Unlock()
	if got := sp.routerRecall.forReply(t3.ID, "alpha-topic", "alpha", sp.now()); got != nil {
		t.Fatalf("unknown failed trigger leaked recall before reconcile: %+v", got)
	}
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(t3, pane, sp.now())
	sp.mu.Unlock()
	reply3, _, err := sp.replyWithAutoPick(mainThread, "Confirmed reply C", t3.ID, nil, false, nil, nil, "", "", "alpha-topic", nil)
	if err != nil {
		t.Fatalf("reply C: %v", err)
	}
	if reply3.AutoRecall == nil || reply3.AutoRecall.Project != "alpha" {
		t.Fatalf("unknown receipt late confirm missed AutoRecall: %+v", reply3.AutoRecall)
	}

	// (d) Superseded attempt rejected by generation gate clears staged recall and never leaks.
	eSup, tOld := makeTrigger("superseded attempt")
	_, metaOld := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tOld}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	attemptOld := sp.now().Add(3 * time.Second)
	sp.mu.Lock()
	tOld.Deliveries = map[string]deliveryAttempt{routerName: {Pane: pane, At: attemptOld}}
	sp.mu.Unlock()
	sp.mu.Lock()
	staged = sp.stageRouterRecallLocked([]*Trigger{tOld}, pane, attemptOld, metaOld)
	sp.mu.Unlock()
	if !staged {
		t.Fatal("stage Router recall")
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{tOld}, false, "unconfirmed")
	// Entry moves to a newer trigger generation.
	eSup.TriggerID = "t99999"
	sp.confirmReferencedReceiptLocked(tOld.ID, routerName, pane, sp.now())
	sp.mu.Unlock()
	if got := sp.routerRecall.forReply(tOld.ID, "alpha-topic", "alpha", sp.now()); got != nil {
		t.Fatalf("superseded trigger leaked recall: %+v", got)
	}
}

// TestR2P1BackfillScanErrorDoesNotCommitMarkerAndRecovers verifies R2 P1 #5:
// When historical project attribution scanning encounters a DB error, backfill
// must fail without writing search_project_v1, and a subsequent retry after
// recovery must produce complete authoritative attribution.
func TestR2P1BackfillScanErrorDoesNotCommitMarkerAndRecovers(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	now := time.Now().Add(-72 * time.Hour)
	for _, e := range []*Entry{
		{ID: "e201", Role: "user", Thread: mainThread, Topic: "solo-hist", Cwd: "/work/alpha", Text: "solo alpha seed", At: now},
		{ID: "e202", Role: "collie", Thread: mainThread, Topic: "solo-hist", Text: "solo alpha followup r2scan", At: now.Add(time.Minute)},
		{ID: "e203", Role: "user", Thread: mainThread, Topic: "shared-hist", Cwd: "/work/alpha", Text: "shared alpha seed", At: now},
		{ID: "e204", Role: "collie", Thread: mainThread, Topic: "shared-hist", Text: "shared no-cwd r2scan", At: now.Add(time.Minute)},
	} {
		raw, _ := json.Marshal(e)
		if _, err := sp.db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES(?,?,?,?,?)`,
			e.ID, idNum(e.ID), e.At.Unix(), e.Thread, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	wBeta := &Worker{Name: "wk-shared-beta-hist", Kind: "claude", Thread: mainThread, Topic: "shared-hist", Cwd: "/work/beta", Status: "done", CreatedAt: now}
	wRaw, _ := json.Marshal(wBeta)
	if _, err := sp.db.Exec(`INSERT INTO workers(name, created_at, data) VALUES(?, ?, ?)`, wBeta.Name, now.Unix(), string(wRaw)); err != nil {
		t.Fatal(err)
	}

	// Simulate legacy DB where v1 marker existed, project marker does not.
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k = ?`, searchProjectBackfillMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kv(k, v) VALUES(?, 'done') ON CONFLICT(k) DO UPDATE SET v='done'`, searchBackfillMarker); err != nil {
		t.Fatal(err)
	}

	// Inject a recoverable query failure during the workers scan.
	if _, err := sp.db.Exec(`ALTER TABLE workers RENAME TO workers_tmp_hidden`); err != nil {
		t.Fatal(err)
	}
	if err := sp.runSearchBackfill(); err == nil {
		t.Fatalf("expected runSearchBackfill to fail when workers table scan fails")
	}
	if searchBackfillMarkersComplete(sp.db) {
		t.Fatalf("search_project_v1 completion marker must NOT be written after scan failure")
	}

	// Recover the table and retry backfill: must succeed and see BOTH alpha entry and beta worker for shared-hist.
	if _, err := sp.db.Exec(`ALTER TABLE workers_tmp_hidden RENAME TO workers`); err != nil {
		t.Fatal(err)
	}
	if err := sp.runSearchBackfill(); err != nil {
		t.Fatalf("retry runSearchBackfill after recovery: %v", err)
	}
	if !searchBackfillMarkersComplete(sp.db) {
		t.Fatalf("expected completion markers to be committed after full recovery")
	}

	var soloProj, sharedProj string
	if err := sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id='entry:e202'`).Scan(&soloProj); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id='entry:e204'`).Scan(&sharedProj); err != nil {
		t.Fatal(err)
	}
	if soloProj != "alpha" {
		t.Fatalf("solo-hist entry project=%q, want alpha", soloProj)
	}
	if sharedProj != "" {
		t.Fatalf("shared-hist no-cwd entry project=%q, want empty (multi-project topic)", sharedProj)
	}
}
