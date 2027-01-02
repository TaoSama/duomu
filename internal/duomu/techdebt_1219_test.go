package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestC18_01_EditedOutboxMessageUpdatesInboxCacheAndSearch(t *testing.T) {
	for _, convOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("convOn=%v", convOn), func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			m := fakeManifest(larkxID, "receive")
			at := time.Now().Truncate(time.Second)
			c, _, err := h.fileIncoming(m, incomingMsg{Chat: "c1", ID: "seed", At: at.Add(-time.Minute), Live: true, Text: "hi"})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := h.store.update(c.ID, func(conv *InboxConv) { conv.On = convOn }); !ok {
				t.Fatal("update conv")
			}
			c.On = convOn

			out := &OutboxItem{
				Ref:       "o1",
				Conv:      c.ID,
				Text:      "旧内容关键词",
				State:     extproto.DeliverySent,
				MessageID: "om_100",
				At:        at,
			}
			if err := h.store.putOut(out); err != nil {
				t.Fatal(err)
			}
			h.store.addMsg(InboxMsg{
				ID:   "out:o1",
				Conv: c.ID,
				At:   at,
				Mine: true,
				Text: "旧内容关键词",
				Ref:  "o1",
				View: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "旧内容关键词"}}},
			})

			// 1. Live push of edited message resolves ext_outbox -> "out:o1" and updates ext_msgs + search.
			if _, _, err := h.fileIncoming(m, incomingMsg{
				Chat:    "c1",
				ID:      "om_100",
				At:      at,
				Mine:    true,
				Text:    "新内容关键词",
				Updated: true,
			}); err != nil {
				t.Fatal(err)
			}
			stored := h.store.msgs(c.ID, time.Time{})
			var found *InboxMsg
			for i := range stored {
				if stored[i].ID == "out:o1" {
					found = &stored[i]
				}
			}
			if found == nil || found.Text != "新内容关键词" || found.View != nil {
				t.Fatalf("after live edit: stored outbox msg = %+v", found)
			}
			matchesNew, err := h.store.searchMessages(t.Context(), "新内容关键词", "")
			if err != nil || !reflect.DeepEqual(matchesNew, []string{c.ID}) {
				t.Fatalf("searchMessages(new) = %v, err = %v", matchesNew, err)
			}
			matchesOld, err := h.store.searchMessages(t.Context(), "旧内容关键词", "")
			if err != nil || len(matchesOld) != 0 {
				t.Fatalf("searchMessages(old) = %v, err = %v", matchesOld, err)
			}

			// 2. mergeInboxRecent updates outbox messages when history marks them Updated=true (even when View is nil).
			outs := map[string]*OutboxItem{"o1": out}
			recent := []extproto.Message{{
				ID:      "om_100",
				ChatID:  "c1",
				At:      at.Format(time.RFC3339),
				Text:    "历史刷新编辑后",
				Updated: true,
			}}
			merged := mergeInboxRecent(c, []InboxMsg{{
				ID:   "out:o1",
				Conv: c.ID,
				At:   at,
				Mine: true,
				Ref:  "o1",
				Text: "旧内容关键词",
				View: &extproto.MessageView{Kind: "post"},
			}}, recent, outs, "")
			if len(merged) != 1 || merged[0].Text != "历史刷新编辑后" || merged[0].View != nil {
				t.Fatalf("mergeInboxRecent(updated) = %+v", merged)
			}
			_ = sp
		})
	}
}

func TestC18_03_ExcludedCoupledLinkNotResurrectedByCompression(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	now := time.Now().Unix()

	// Seed a manual project, a chat, a doc, and a person in that chat.
	if _, err := sp.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,private,input_hash,updated_at) VALUES
		('proj-1','project','projects/proj-1/profile.md','核心项目','active',0,'',?),
		('chat-1','chat','chats/chat-1/messages.md','项目群','active',1,'h1',?),
		('doc-1','doc','docs/doc-1/summary.md','设计文档','active',1,'h2',?),
		('person-1','person','people/person-1/summary.md','张三','active',1,'',?)`,
		now, now, now, now); err != nil {
		t.Fatal(err)
	}
	// Link person-1 to chat-1.
	if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,updated_at)
		VALUES('person-1','chat-1',?,?,?,?)`, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, now); err != nil {
		t.Fatal(err)
	}
	// User manually excludes coupled/reverse edges WITHOUT any derived_from row existing yet:
	// - chat-1 -> proj-1 (reverse derived_from)
	// - doc-1 -> proj-1 (coupled kbLinkItem)
	if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,updated_at) VALUES
		('chat-1','proj-1',?,?,?,?),
		('doc-1','proj-1',?,?,?,?)`,
		kbDerivedLinkRelation, kbLinkExcluded, kbWriterUser, now,
		kbLinkItem, kbLinkExcluded, kbWriterUser, now); err != nil {
		t.Fatal(err)
	}

	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// Direct helper must refuse both pairs.
	if active, err := kbInsertGeneratedLink(t.Context(), tx, "proj-1", "chat-1", "ev"); err != nil || active {
		t.Fatalf("kbInsertGeneratedLink(proj-1, chat-1) = %v, %v; want false, nil", active, err)
	}
	if active, err := kbInsertGeneratedLink(t.Context(), tx, "proj-1", "doc-1", "ev"); err != nil || active {
		t.Fatalf("kbInsertGeneratedLink(proj-1, doc-1) = %v, %v; want false, nil", active, err)
	}

	// applyProjects must neither resurrect proj-1 -> chat-1 nor link chat people to proj-1.
	raw, err := json.Marshal([]kbProjectCandidate{{
		MatchedID: "proj-1",
		Name:      "核心项目",
		Evidence:  "群里提到",
	}})
	if err != nil {
		t.Fatal(err)
	}
	src := &kbObject{ID: "chat-1", Kind: kbKindChat, InputHash: "h1"}
	if err := sp.kb.ingest.applyProjects(t.Context(), tx, src, raw); err != nil {
		t.Fatal(err)
	}
	// evolveCompressedProjectsTx (project timeline) must also skip excluded pair without error or timeline pollution.
	hitsRaw, err := json.Marshal([]kbCompressedProject{{
		Name:   "核心项目",
		Kind:   "long",
		Update: "不应写入的时间线进展",
	}})
	if err != nil {
		t.Fatal(err)
	}
	touched, err := sp.kb.ingest.evolveCompressedProjectsTx(t.Context(), tx, src, "h1", hitsRaw, "high", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(touched) != 0 {
		t.Fatalf("evolveCompressedProjectsTx touched excluded project: %v", touched)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var activeLinks, logRows, personLinks int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id='proj-1' AND to_id IN ('chat-1','doc-1') AND state=?`, kbLinkActive).Scan(&activeLinks); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id='proj-1'`).Scan(&logRows); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id='person-1' AND to_id='proj-1' AND state=?`, kbLinkActive).Scan(&personLinks); err != nil {
		t.Fatal(err)
	}
	if activeLinks != 0 || logRows != 0 || personLinks != 0 {
		t.Fatalf("excluded pair leaked: activeLinks=%d logRows=%d personLinks=%d", activeLinks, logRows, personLinks)
	}
}

func TestC17_04_DedupeReadsProjectSummaryFile(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	// Write summary.md (the real generated path) while profile.md does not exist.
	projA := kbDedupeProject{ID: "auto-project-alpha", Title: "Alpha", Path: "projects/auto-project-alpha/profile.md"}
	projB := kbDedupeProject{ID: "auto-project-beta", Title: "Beta", Path: "projects/auto-project-beta/profile.md"}
	seedKBNode(t, sp, projA.ID, kbKindProject, projA.Title)
	seedKBNode(t, sp, projB.ID, kbKindProject, projB.Title)
	if err := sp.kb.store.writeText(summaryPathFor(&kbObject{ID: projA.ID, Kind: kbKindProject, Path: projA.Path}), "Alpha 真实摘要内容"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(&kbObject{ID: projB.ID, Kind: kbKindProject, Path: projB.Path}), "Beta 真实摘要内容"); err != nil {
		t.Fatal(err)
	}

	var capturedPrompt string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		capturedPrompt = req.User
		return json.RawMessage(`{"same":false,"keep":"A","reason":"different"}`), nil
	})
	if _, _, _, err := sp.kb.judgeDuplicateProject(t.Context(), kbDedupeCandidate{A: projA, B: projB}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(capturedPrompt, "Alpha 真实摘要内容") || !strings.Contains(capturedPrompt, "Beta 真实摘要内容") {
		t.Fatalf("dedupe prompt missed project summaries:\n%s", capturedPrompt)
	}
}

func TestC17_05_TopicDistillAndMergeStatusRetryAndBackoff(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	fixtureKBProvider(sp)
	if res := call(http.MethodPost, "/api/super/kb/model", kbModelSelection{
		ProviderID: "fixture", Model: "summary",
	}); res.Code != http.StatusOK {
		t.Fatalf("model binding: %d %s", res.Code, res.Body)
	}

	const projID, topicID = "auto-project-c1705", "auto-topic-c1705"
	seedAutoProject(t, sp, projID, "Project C1705", kbEntityMeta{Dirty: true})
	seedKBNode(t, sp, topicID, kbKindTopic, "Topic C1705")

	// Enqueue one project->topic distill job and one topic_merge job (both on objects with o.input_hash='').
	if err := sp.kb.ingest.enqueueJob(kbLaneTopic, projID, "snap-proj-1"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneTopicMerge, topicID, "snap-topic-1"); err != nil {
		t.Fatal(err)
	}
	var projJobID, topicJobID string
	if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE object_id=? AND lane=?`, projID, kbLaneTopic).Scan(&projJobID); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE object_id=? AND lane=?`, topicID, kbLaneTopicMerge).Scan(&topicJobID); err != nil {
		t.Fatal(err)
	}

	// backoffJob must preserve response diagnostic excerpts for derived lanes.
	cause := kbModelResponseError{
		error:   errKBInvalidJSON,
		details: smallModelResponseDetails{Status: "incomplete", Snippet: `{"broken":`},
	}
	sp.kb.ingest.backoffJob(kbJob{ID: projJobID, Lane: kbLaneTopic, ObjectID: projID, InputHash: "snap-proj-1", Attempt: kbJobMaxAttempts - 1}, cause)
	sp.kb.ingest.backoffJob(kbJob{ID: topicJobID, Lane: kbLaneTopicMerge, ObjectID: topicID, InputHash: "snap-topic-1", Attempt: kbJobMaxAttempts - 1}, cause)

	var rawErr string
	if err := sp.db.QueryRow(`SELECT last_error FROM kb_jobs WHERE job_id=?`, topicJobID).Scan(&rawErr); err != nil {
		t.Fatal(err)
	}
	if diag := decodeKBJobDiagnostic(rawErr); diag.Response == nil || diag.Response.Snippet != `{"broken":` {
		t.Fatalf("backoffJob stripped diagnostic response on topic_merge: %+v", diag)
	}

	// generationStatus must count both failed derived jobs and report State="error".
	st, err := sp.kb.generationStatus(t.Context(), sp.kb.currentSettings(), kbStatusOn)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "error" || st.Failed != 2 {
		t.Fatalf("generationStatus = %+v, want State=error Failed=2", st)
	}

	// retryGeneration must reset both jobs to pending with attempt=0 and cleared last_error.
	if err := sp.kb.ingest.retryGeneration(); err != nil {
		t.Fatal(err)
	}
	for _, jid := range []string{projJobID, topicJobID} {
		var status, lastErr string
		var attempt int
		if err := sp.db.QueryRow(`SELECT status, attempt, last_error FROM kb_jobs WHERE job_id=?`, jid).Scan(&status, &attempt, &lastErr); err != nil {
			t.Fatal(err)
		}
		if status != kbJobPending || attempt != 0 || lastErr != "" {
			t.Fatalf("job %s after retry = status:%q attempt:%d last_error:%q", jid, status, attempt, lastErr)
		}
	}
}

func TestC17_09_And_C17_10_MergedProjectSourceAndSingleTopicPast200(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Now().Unix()

	// Seed a project source and 205 active topics so the oldest topic falls beyond kbFolderMaxEntries (200).
	if _, err := sp.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at) VALUES(?,?,?,?,?,?)`,
		"proj-src", kbKindProject, "projects/proj-src/profile.md", "蒸馏来源项目", kbObjectActive, now); err != nil {
		t.Fatal(err)
	}
	for i := range kbFolderMaxEntries + 5 {
		id := fmt.Sprintf("topic-%03d", i)
		if _, err := sp.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at) VALUES(?,?,?,?,?,?)`,
			id, kbKindTopic, "topics/"+id+".md", "主题 "+id, kbObjectActive, now-int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	oldestID := fmt.Sprintf("topic-%03d", kbFolderMaxEntries+4)
	sourcesJSON, _ := json.Marshal([]kbMapSourceRef{{Kind: kbKindProject, ID: "proj-src", Day: "2026-12-19"}})
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		oldestID, "pt-1", `["发布"]`, "decision", "从项目蒸馏的决策", "可回溯项目", "2026-12-19", string(sourcesJSON), now, now); err != nil {
		t.Fatal(err)
	}

	// C17-10: kbMapTopic finds the 205th topic directly without hitting the 200-topic cap.
	got, err := sp.s.kbMapTopic(oldestID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != oldestID || len(got.Points) != 1 {
		t.Fatalf("kbMapTopic(%s) = %+v", oldestID, got)
	}
	// C17-09: project source is preserved in both point.Sources and topic.Links.
	if !reflect.DeepEqual(got.Points[0].Sources, []kbMapSourceRef{{Kind: kbKindProject, ID: "proj-src", Day: "2026-12-19"}}) {
		t.Fatalf("point sources = %+v", got.Points[0].Sources)
	}
	if !reflect.DeepEqual(got.Links, []kbMapLink{{Kind: kbKindProject, ID: "proj-src", Name: "蒸馏来源项目"}}) {
		t.Fatalf("topic links = %+v", got.Links)
	}

	// Entry detail HTTP endpoint returns the topic too.
	res := call(http.MethodGet, "/api/kb/entries/"+oldestID, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET entry %s: %d %s", oldestID, res.Code, res.Body)
	}
	var detail struct {
		Topic *kbMapTopic `json:"topic"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil || detail.Topic == nil || len(detail.Topic.Links) != 1 || detail.Topic.Links[0].ID != "proj-src" {
		t.Fatalf("entry detail topic = %+v, err = %v", detail.Topic, err)
	}
}
