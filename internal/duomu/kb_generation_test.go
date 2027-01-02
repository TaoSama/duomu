package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKBModelBindingSharesVersionWithGeneralSettings(t *testing.T) {
	sp, call := newKBTestEnv(t)
	sp.s.setExt(&extHost{smallModel: &smallModelHost{providers: []SmallModelProvider{
		{ID: "a", Models: []string{"alpha"}},
		{ID: "b", Models: []string{"beta"}},
	}}})
	put := func(path string, payload any, want int) {
		t.Helper()
		if result := call(http.MethodPost, "/api/super/kb/"+path, payload); result.Code != want {
			t.Fatalf("%s = %d, want %d: %s", path, result.Code, want, result.Body)
		}
	}
	put("model", kbModelSelection{ProviderID: "a"}, http.StatusBadRequest)
	put("model", kbModelSelection{ProviderID: "a", Model: "beta"}, http.StatusBadRequest)
	put("model", kbModelSelection{ProviderID: "a", Model: "alpha"}, http.StatusOK)
	put("settings", kbSettings{Version: 0}, http.StatusConflict)
	put("settings", kbSettings{Version: 1, AutoFade: false}, http.StatusOK)
	put("model", kbModelSelection{Version: 1, ProviderID: "b", Model: "beta"}, http.StatusConflict)
	put("model", kbModelSelection{Version: 2, ProviderID: "b", Model: "beta"}, http.StatusOK)
	saved, err := loadKBSettings(sp.db)
	if err != nil || saved.Version != 3 || saved.AutoFade || saved.Enabled || saved.ProviderID != "b" || saved.Model != "beta" {
		t.Fatalf("saved model/general settings: %+v, %v", saved, err)
	}
	put("model", kbModelSelection{Version: 3}, http.StatusOK)
	if saved := sp.kb.currentSettings(); saved.ProviderID != "" || saved.Model != "" || saved.AutoFade {
		t.Fatalf("clear changed other settings: %+v", saved)
	}
}

type kbTestCompletion func(context.Context, kbModelRequest) (json.RawMessage, error)

func (complete kbTestCompletion) CompleteJSON(ctx context.Context, req kbModelRequest) (json.RawMessage, error) {
	return complete(ctx, req)
}

func TestKBGenerationReconcilesArchivedMaterialsAndTracksSources(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngineByHand(t, sp)
	sp.kb.settings.LegacyExtract = true
	in := sp.kb.ingest
	ctx := context.Background()
	const evidence = "我们已经启动「灯塔迁移」，交付目标是迁移共享构建缓存。"
	for _, ev := range []kbEvent{
		{Source: "ext:larkx", Ref: "a", MsgID: "1", ChatKind: "dm", Text: evidence},
		{Source: "ext:wechat", Ref: "b", MsgID: "1", ChatKind: "dm", Text: evidence + "已完成迁移演练。"},
		{Source: "ext:larkx", Ref: "c", MsgID: "1", ChatKind: "dm", Text: "也许以后能做个项目。"},
	} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	// Simulate an upgrade with some old archives lacking queued work whose
	// quiet window has elapsed so scheduleGeneration picks them up.
	if _, err := sp.db.Exec(`DELETE FROM kb_jobs`); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(kbCompressQuietWindow + time.Minute)
	sp.kb.clock = func() time.Time { return future }
	sawFailure := false
	modelCalls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		modelCalls++
		switch req.Lane {
		case kbLaneCompress:
			if !strings.Contains(req.User, evidence) {
				if !sawFailure {
					sawFailure = true
					return nil, errors.New("fixture temporary error")
				}
				return json.RawMessage(`{"summary":"普通聊天","importance":"P3","relevance":0}`), nil
			}
			return json.RawMessage(`{"summary":"迁移共享构建缓存","importance":"P1","relevance":90}`), nil
		case kbLaneTopic:
			if !strings.Contains(req.User, "共享构建缓存") {
				return json.RawMessage(`{"points":[]}`), nil
			}
			return json.RawMessage(`{"points":[{"topic":"构建缓存","path":["迁移"],"kind":"practice","text":"迁移共享构建缓存"}]}`), nil
		case kbLaneTopicMerge:
			return json.RawMessage(`{"note":"构建缓存实践","ops":[{"op":"add","from":["c1","c2"],"path":["迁移"],"kind":"practice","text":"迁移共享构建缓存"}]}`), nil
		case kbLaneProjectRefresh:
			return json.RawMessage(`{"summary":"## 目标\n迁移共享构建缓存","one_line":"迁移缓存","goal":"迁移共享构建缓存","kind":"short","status":"active","importance":"P1","relevance":90,"tags":["cache"],"keywords":["灯塔迁移"]}`), nil
		default:
			if strings.Contains(req.System, "从一份已归档材料中识别") {
				if !strings.Contains(req.User, evidence) {
					return json.RawMessage(`{"projects":[{"name":"虚构项目","kind":"short","evidence":"已经启动虚构项目"}]}`), nil
				}
				return json.RawMessage(`{"projects":[{"name":"灯塔迁移","kind":"short","evidence":"` + evidence + `"}]}`), nil
			}
			return json.RawMessage(`{"summary":"## 目标\n迁移共享构建缓存"}`), nil
		}
	})
	run := func() {
		t.Helper()
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}
	checkCount := func(query string, want int) {
		t.Helper()
		var count int
		if err := sp.db.QueryRow(query).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: %d, want %d, error %v", query, count, want, err)
		}
	}
	run()
	run()
	run()
	checkCount("SELECT count(*) FROM kb_jobs WHERE status='pending' AND last_error<>''", 1)
	checkCount("SELECT count(*) FROM kb_objects WHERE kind IN ('project','topic') AND private=1", 2)
	checkCount("SELECT count(*) FROM kb_topic_points", 1)
	if err := in.retryGeneration(); err != nil {
		t.Fatal(err)
	}
	run()
	run()
	run()
	checkCount("SELECT count(*) FROM kb_jobs WHERE status='done'", 11)
	checkCount("SELECT count(*) FROM kb_objects WHERE kind='project' AND title='虚构项目'", 0)
	before := modelCalls
	run()
	if modelCalls != before {
		t.Fatal("a completed archive generation made more model calls")
	}
	hits, err := sp.kb.kbSearch(ctx, "共享构建缓存", "", 10, true)
	if err != nil || len(hits) != 0 {
		t.Fatalf("private derived content entered public search: %+v %v", hits, err)
	}
	var project string
	if err := sp.db.QueryRow("SELECT object_id FROM kb_objects WHERE kind='project'").Scan(&project); err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/api/kb/entries/"+project+"/sources", nil); got.Code != 200 || !strings.Contains(got.Body.String(), "ext-larkx") {
		t.Fatalf("project source response: %d %s", got.Code, got.Body)
	}
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatal(err)
	}
	// The surviving source already supplied independent evidence.
	checkCount("SELECT count(*) FROM kb_jobs WHERE job_id LIKE 'repair:%'", 0)
	checkCount("SELECT count(*) FROM kb_topic_points", 1)
	if _, err := sp.kb.forgetSource("ext:wechat"); err != nil {
		t.Fatal(err)
	}
	checkCount("SELECT count(*) FROM kb_generated", 0)
	checkCount("SELECT count(*) FROM kb_topic_points", 0)
	checkCount("SELECT count(*) FROM kb_objects WHERE kind IN ('project','topic')", 0)
	checkCount("SELECT count(*) FROM search_docs WHERE doc_id LIKE 'kb:generated:%'", 0)
}

func TestKBDisableCancelsInFlightGeneration(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	raw := kbJobObject(t, sp)
	entered, canceled := make(chan struct{}), make(chan struct{})
	sp.kb.executor = kbTestCompletion(func(ctx context.Context, _ kbModelRequest) (json.RawMessage, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return json.RawMessage(`{"summary":"不应写入","importance":"P1","relevance":80}`), nil
	})
	done := make(chan error, 1)
	go func() { done <- sp.kb.ingest.runDueJobs(context.Background(), 1) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("generation did not start")
	}
	if res := call("POST", "/api/super/kb/settings", kbSettings{Enabled: false}); res.Code != 200 {
		t.Fatalf("disable: %d %s", res.Code, res.Body)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("model call was not canceled")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(summaryPathFor(raw)) {
		t.Fatal("canceled result was written")
	}
}

func TestKBGenerationLinksManualProjectWithoutRewritingIt(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	source := kbJobObject(t, sp)
	store := &kbObjectStore{db: sp.db}
	manual := &kbObject{ID: "manual-project", Kind: kbKindProject, Path: "projects/manual-project/profile.md",
		Title: "Lighthouse-Migration", Private: true, Pinned: true}
	if err := store.upsert(manual); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(manual.Path, "manual profile"); err != nil {
		t.Fatal(err)
	}
	const evidence = "Lighthouse Migration is underway and will ship the shared cache."
	if _, err := sp.db.Exec(`UPDATE search_docs SET body=? WHERE doc_id=?`, evidence, "kb:chat:"+source.ID); err != nil {
		t.Fatal(err)
	}
	compress := json.RawMessage(`{"summary":"Shared cache migration","one_line":"Ship the shared cache","importance":"P1","relevance":80,
		"tags":["cache"],"projects":[{"name":"Lighthouse Migration","kind":"short","aliases":[],"update":"` + evidence + `","my_role":""}],"people":[],"points":[]}`)
	if err := sp.kb.ingest.applyLaneResult(kbJob{Lane: kbLaneCompress, InputHash: source.InputHash}, source, compress); err != nil {
		t.Fatal(err)
	}
	fake := &kbFakeExecutor{}
	sp.kb.executor = fake
	ctx := context.Background()
	raw, err := sp.kb.ingest.generateProjects(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: source.InputHash}, source, raw); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("known project with verbatim progress caused a second discovery: %d calls", len(fake.calls))
	}
	links, err := (&kbCorrect{db: sp.db}).links(manual.ID, kbLinkActive)
	if err != nil || len(links) != 1 || links[0]["to"] != source.ID {
		t.Fatalf("manual project links: %+v %v", links, err)
	}
	got, err := store.get(manual.ID)
	if err != nil || got.Title != manual.Title || !got.Pinned {
		t.Fatalf("manual project changed: %+v %v", got, err)
	}
	if contents, err := sp.kb.store.readText(manual.Path); err != nil || string(contents) != "manual profile" {
		t.Fatalf("manual profile changed: %q %v", contents, err)
	}
}

func TestKBGenerationDoesNotSendArchiveOutsideCurrentRules(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	raw := kbJobObject(t, sp)
	rules := sp.kb.currentRules()
	rules.Overrides = []kbOverride{{Source: "ext:larkx", Ref: "job-conv", Mode: "skip"}}
	if _, err := sp.kb.saveRules(rules); err != nil {
		t.Fatal(err)
	}
	fake := &kbFakeExecutor{}
	sp.kb.executor = fake
	if err := sp.kb.ingest.runDueJobs(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 0 {
		t.Fatal("material excluded by the current collection rule reached the model")
	}
	if !sp.kb.store.exists(raw.Path) {
		t.Fatal("the archived original was removed")
	}
}

func TestKBNotedGeneratedNodeSurvivesLastSourceRemoval(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "note API"
		if legacy {
			name = "existing note at upgrade"
		}
		t.Run(name, func(t *testing.T) {
			sp, call := newKBTestEnv(t)
			startKBEngine(t, sp)
			source := kbJobObject(t, sp)
			tx, err := sp.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			id, err := sp.kb.ingest.storeGeneratedWithID(context.Background(), tx, source, kbKindTopic, "", "Retained topic",
				"# Retained topic\n\n- 【事实】Synthetic generated words\n", "", []KBPoint{{Kind: "fact", Text: "Synthetic generated words"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			const note = "Keep this manual reminder."
			if legacy {
				if err := sp.kb.store.writeText(kbNotePath(id), note); err != nil {
					t.Fatal(err)
				}
				if _, err := sp.db.Exec(`UPDATE kv SET v='4' WHERE k=?`, kbSchemaKey); err != nil {
					t.Fatal(err)
				}
				sp.kb.stop()
				sp.kb.start()
				if !sp.kb.isOn() {
					t.Fatal("upgrade did not restart the engine")
				}
			} else if response := call("POST", "/api/super/kb/note", map[string]string{
				"object_id": id, "text": note, "writer": kbWriterUser,
			}); response.Code != http.StatusOK {
				t.Fatalf("append note: %d %s", response.Code, response.Body)
			}
			if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
				t.Fatal(err)
			}
			const route = "/api/kb/entries/"
			var detail struct {
				Entry kbObject            `json:"entry"`
				Notes string              `json:"notes"`
				Links []map[string]string `json:"links"`
			}
			got := call("GET", route+id, nil)
			if err := json.Unmarshal(got.Body.Bytes(), &detail); err != nil || got.Code != 200 ||
				detail.Entry.ID != id || !detail.Entry.Private || !strings.Contains(detail.Notes, note) || len(detail.Links) != 0 {
				t.Fatalf("retained detail: %d %s (%v)", got.Code, got.Body, err)
			}
			var count int
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_generated WHERE node_id=?`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("forgotten contributions: count %d, err %v", count, err)
			}
			if got := call("GET", route+id+"/summary", nil); got.Code != 200 || strings.Contains(got.Body.String(), "Synthetic generated words") {
				t.Fatalf("forgotten summary: %d %s", got.Code, got.Body)
			}
			for _, q := range []string{"Synthetic generated words", note} {
				found, err := sp.kb.kbSearch(context.Background(), q, "", 10, true)
				if err != nil || len(found) != 0 {
					t.Fatalf("public search leak: %+v, %v", found, err)
				}
			}
		})
	}
}

func TestKBRulesRearmSkippedGenerationForSameArchive(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel() // no background pass between the steps below
	sp.kb.wg.Wait()
	sp.kb.settings.LegacyExtract = true
	source := kbJobObject(t, sp)
	ctx, in := context.Background(), sp.kb.ingest
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET status=? WHERE object_id=? AND lane=?`,
		kbJobDone, source.ID, kbLaneCompress); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(source), "Example archived summary"); err != nil {
		t.Fatal(err)
	}
	rules := sp.kb.currentRules()
	saveRules := func(next kbRules) {
		t.Helper()
		response := call("POST", "/api/super/kb/rules", map[string]any{
			"version": next.Version, "kb_rules": next,
		})
		if response.Code != 200 {
			t.Fatalf("save rules: %d %s", response.Code, response.Body)
		}
	}
	rules.Overrides = []kbOverride{{Source: "ext:larkx", Ref: "job-conv", Mode: "skip"}}
	saveRules(rules)

	fake := &kbFakeExecutor{replies: []json.RawMessage{
		json.RawMessage(`{"projects":[]}`), json.RawMessage(`{"points":[]}`),
	}}
	sp.kb.executor = fake
	run := func() {
		t.Helper()
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 10); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	var skipped int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status=? AND object_id=?`,
		kbJobSkipped, source.ID).Scan(&skipped); err != nil || skipped != 2 || len(fake.calls) != 0 {
		t.Fatalf("restricted work: skips=%d, calls=%d, err=%v", skipped, len(fake.calls), err)
	}

	rules = sp.kb.currentRules()
	rules.Overrides = nil
	saveRules(rules)
	// Simulate an older decision completing after the rules save.
	var running string
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`UPDATE kb_jobs SET status=? WHERE object_id=? AND lane=? RETURNING job_id`,
		kbJobRunning, source.ID, kbLaneTopic).Scan(&running); err != nil {
		t.Fatal(err)
	}
	in.skipJob(running, rules.Version)
	run()
	run()
	var done int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status=? AND object_id=? AND input_hash=?`,
		kbJobDone, source.ID, source.InputHash).Scan(&done); err != nil || done != 3 || len(fake.calls) != 2 {
		t.Fatalf("reopened work: done=%d, calls=%d, err=%v", done, len(fake.calls), err)
	}
}
