package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKBHiddenSourcePointNeverRevivesOrLeaksIntoTopicMerge(t *testing.T) {
	cases := []struct {
		name string
		hide func(t *testing.T, sp *Super, topicID, srcID string, now int64)
	}{
		{
			name: "sensitive",
			hide: func(t *testing.T, sp *Super, _, srcID string, _ int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "excluded",
			hide: func(t *testing.T, sp *Super, topicID, srcID string, now int64) {
				if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
					VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE SET state=excluded.state`,
					topicID, srcID, kbDerivedLinkRelation, kbLinkExcluded, kbWriterUser, "excluded by user", now); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "expired",
			hide: func(t *testing.T, sp *Super, _, srcID string, now int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=? WHERE object_id=?`, now-60, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()

			base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			sp.kb.clock = func() time.Time { return base }
			in := sp.kb.ingest
			ctx := context.Background()

			seedKBNode(t, sp, "src-hidden-"+tc.name, kbKindChat, "秘密来源")
			seedKBNode(t, sp, "src-public-"+tc.name, kbKindChat, "公开群")
			seedKBNode(t, sp, "auto-topic-sec-"+tc.name, kbKindTopic, "审批规范")
			loadObj := func(id string) *kbObject {
				obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
				if err != nil {
					t.Fatal(err)
				}
				return obj
			}
			srcHidden := loadObj("src-hidden-" + tc.name)
			srcPublic := loadObj("src-public-" + tc.name)
			topic := loadObj("auto-topic-sec-" + tc.name)

			const (
				sharedText = "默认需要双人复核才能放行"
				secretWhy  = "仅旧来源的私密附注原因"
				secretPath = "机密子路径"
				publicWhy  = "公开群补充的新说明"
				publicPath = "公开流程"
			)

			// Seed initial point backed solely by srcHidden.
			tx, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			initPts := []kbStoredTopicPoint{{
				ID:      "p1",
				Path:    []string{secretPath},
				Kind:    "practice",
				Text:    sharedText,
				Why:     secretWhy,
				When:    "2026-12-19",
				Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: srcHidden.ID, Day: "2026-12-19"}},
			}}
			if _, err := saveKBTopicPointsTx(ctx, tx, topic, initPts, "审批说明", base.Unix()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := saveKBEntityMetaTx(tx, kbEntityMeta{
				ObjectID: topic.ID, Note: "审批说明", NextPointSeq: 2, UpdatedAt: base.Unix(),
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}

			// Hide srcHidden via sensitive / excluded / expired.
			tc.hide(t, sp, topic.ID, srcHidden.ID, base.Unix())

			visBefore, err := kbVisibleTopicPoints(sp.db, topic.ID, initPts, base.Unix())
			if err != nil {
				t.Fatal(err)
			}
			if len(visBefore) != 0 {
				t.Fatalf("precondition failed: expected 0 visible points after %s, got %d", tc.name, len(visBefore))
			}

			// Now a normal visible source submits a candidate with identical text
			// but its own public why & path.
			tx2, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := in.fileTopicCandidatesTx(ctx, tx2, srcPublic, json.RawMessage(`{"points":[{
				"topic":"审批规范",
				"path":["`+publicPath+`"],
				"kind":"practice",
				"text":"`+sharedText+`",
				"why":"`+publicWhy+`",
				"when":"2026-12-20"
			}]}`)); err != nil {
				tx2.Rollback()
				t.Fatal(err)
			}
			if err := tx2.Commit(); err != nil {
				t.Fatal(err)
			}

			// Simulate a model that attaches c1 to p1 via update (without overriding why/path)
			// if p1 appears in the merge prompt, or adds c1 as a fresh point if p1 is absent.
			var seenPrompt string
			sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				if req.Lane != kbLaneTopicMerge {
					t.Fatalf("unexpected lane %q", req.Lane)
				}
				seenPrompt = req.User
				if strings.Contains(req.User, "p1") {
					return json.RawMessage(`{"note":"审批说明","ops":[{"op":"update","id":"p1","from":["c1"]}]}`), nil
				}
				return json.RawMessage(`{"note":"审批说明","ops":[{"op":"add","from":["c1"],"path":["` + publicPath + `"],"kind":"practice","text":"` + sharedText + `","why":"` + publicWhy + `"}]}`), nil
			})

			if err := in.scheduleTopicMerges(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 10); err != nil {
				t.Fatal(err)
			}

			// 1) Hidden point's text, why, and path must NEVER appear in the merge prompt.
			for _, forbidden := range []string{secretWhy, secretPath, "p1"} {
				if strings.Contains(seenPrompt, forbidden) {
					t.Fatalf("hidden point %q leaked into topic_merge prompt:\n%s", forbidden, seenPrompt)
				}
			}

			// 2) Visible points must record ONLY the new public point, never reviving p1 or secretWhy/secretPath.
			allPts, err := loadKBTopicPoints(sp.db, topic.ID)
			if err != nil {
				t.Fatal(err)
			}
			visAfter, err := kbVisibleTopicPoints(sp.db, topic.ID, allPts, base.Unix())
			if err != nil {
				t.Fatal(err)
			}
			if len(visAfter) != 1 {
				t.Fatalf("expected 1 visible point (from public source), got %d: %+v", len(visAfter), visAfter)
			}
			got := visAfter[0]
			if got.ID == "p1" {
				t.Fatalf("hidden point p1 was revived instead of creating a new point: %+v", got)
			}
			if got.Why != publicWhy || strings.Contains(got.Why, secretWhy) {
				t.Fatalf("visible point why = %q, want %q (must not leak %q)", got.Why, publicWhy, secretWhy)
			}
			if len(got.Path) != 1 || got.Path[0] != publicPath {
				t.Fatalf("visible point path = %v, want [%q]", got.Path, publicPath)
			}

			// 3) Rendered summary on disk and FTS search_docs must contain public content and ZERO hidden content.
			summaryBytes, err := sp.kb.store.readText(kbTopicSummaryPath(topic.ID))
			if err != nil {
				t.Fatal(err)
			}
			summary := string(summaryBytes)
			if !strings.Contains(summary, publicWhy) || !strings.Contains(summary, publicPath) {
				t.Fatalf("summary missing public point content:\n%s", summary)
			}
			if strings.Contains(summary, secretWhy) || strings.Contains(summary, secretPath) {
				t.Fatalf("summary leaked hidden content:\n%s", summary)
			}

			var searchBody string
			if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+kbKindTopic+":"+topic.ID).Scan(&searchBody); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(searchBody, secretWhy) || strings.Contains(searchBody, secretPath) {
				t.Fatalf("search_docs leaked hidden content:\n%s", searchBody)
			}
			if !strings.Contains(searchBody, publicWhy) {
				t.Fatalf("search_docs missing public content:\n%s", searchBody)
			}

			// 4) Hostile model response trying to explicitly update hidden p1 must also be blocked.
			tx3, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := in.fileTopicCandidatesTx(ctx, tx3, srcPublic, json.RawMessage(`{"points":[{
				"topic":"审批规范",
				"path":["公开二"],
				"kind":"fact",
				"text":"独立新规则条目",
				"why":"公开新理由",
				"when":"2026-12-20"
			}]}`)); err != nil {
				tx3.Rollback()
				t.Fatal(err)
			}
			if err := tx3.Commit(); err != nil {
				t.Fatal(err)
			}
			sp.kb.executor = kbTestCompletion(func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
				return json.RawMessage(`{"note":"审批说明","ops":[{"op":"update","id":"p1","from":["c1"]}]}`), nil
			})
			if err := in.scheduleTopicMerges(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 10); err != nil {
				t.Fatal(err)
			}
			allPts2, err := loadKBTopicPoints(sp.db, topic.ID)
			if err != nil {
				t.Fatal(err)
			}
			visAfter2, err := kbVisibleTopicPoints(sp.db, topic.ID, allPts2, base.Unix())
			if err != nil {
				t.Fatal(err)
			}
			for _, vp := range visAfter2 {
				if vp.ID == "p1" || strings.Contains(vp.Why, secretWhy) {
					t.Fatalf("hostile update revived hidden point p1: %+v", vp)
				}
			}
		})
	}
}

func TestKBHiddenPendingCandidateNeverEntersMergePrompt(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	in := sp.kb.ingest
	ctx := context.Background()

	seedKBNode(t, sp, "src-hid-pend", kbKindChat, "敏感待合来源")
	seedKBNode(t, sp, "src-vis-pend", kbKindChat, "可见待合来源")
	seedKBNode(t, sp, "auto-topic-pend", kbKindTopic, "上线规范")
	loadObj := func(id string) *kbObject {
		obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	srcHid := loadObj("src-hid-pend")
	srcVis := loadObj("src-vis-pend")
	topic := loadObj("auto-topic-pend")

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcHid, json.RawMessage(`{"points":[{
		"topic":"上线规范","path":["私密段"],"kind":"fact","text":"仅敏感来源可见的内部结论","why":"私密附注","when":"2026-12-20"
	}]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcVis, json.RawMessage(`{"points":[{
		"topic":"上线规范","path":["公开段"],"kind":"fact","text":"发布前需完成回归检查","why":"公开要求","when":"2026-12-20"
	}]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Mark srcHid sensitive before topic_merge runs.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcHid.ID); err != nil {
		t.Fatal(err)
	}

	var seenPrompt string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		seenPrompt = req.User
		return json.RawMessage(`{"note":"上线规范","ops":[{"op":"add","from":["c1"],"path":["公开段"],"kind":"fact","text":"发布前需完成回归检查","why":"公开要求"}]}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(seenPrompt, "私密附注") || strings.Contains(seenPrompt, "仅敏感来源可见") {
		t.Fatalf("hidden pending candidate leaked into topic_merge prompt:\n%s", seenPrompt)
	}
	pts, err := loadKBTopicPoints(sp.db, topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	vis, err := kbVisibleTopicPoints(sp.db, topic.ID, pts, base.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(vis) != 1 || vis[0].Text != "发布前需完成回归检查" {
		t.Fatalf("unexpected visible points: %+v", vis)
	}
}

func TestKBMixedSourcePointHiddenAcrossMergeMapSearchSummaryAndQA(t *testing.T) {
	cases := []struct {
		name    string
		hide    func(t *testing.T, sp *Super, topicID, srcID string, now int64)
		restore func(t *testing.T, sp *Super, topicID, srcID string)
	}{
		{
			name: "sensitive",
			hide: func(t *testing.T, sp *Super, _, srcID string, _ int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcID); err != nil {
					t.Fatal(err)
				}
			},
			restore: func(t *testing.T, sp *Super, _, srcID string) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=0 WHERE object_id=?`, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "excluded",
			hide: func(t *testing.T, sp *Super, topicID, srcID string, _ int64) {
				if err := sp.kb.correct().excludeLink(topicID, srcID, kbDerivedLinkRelation, kbWriterUser, "user excluded"); err != nil {
					t.Fatal(err)
				}
			},
			restore: func(t *testing.T, sp *Super, topicID, srcID string) {
				if err := sp.kb.correct().reallowLink(topicID, srcID, kbDerivedLinkRelation); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "expired",
			hide: func(t *testing.T, sp *Super, _, srcID string, now int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=? WHERE object_id=?`, now-60, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "trashed",
			hide: func(t *testing.T, sp *Super, _, srcID string, _ int64) {
				if err := sp.kb.correct().moveToTrash(srcID); err != nil {
					t.Fatal(err)
				}
			},
			restore: func(t *testing.T, sp *Super, _, srcID string) {
				if err := sp.kb.correct().restore(srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()

			base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
			sp.kb.clock = func() time.Time { return base }
			in := sp.kb.ingest
			ctx := context.Background()

			seedKBNode(t, sp, "src-mix-vis-"+tc.name, kbKindChat, "公开研发群")
			seedKBNode(t, sp, "src-mix-hid-"+tc.name, kbKindChat, "机密评审群")
			seedKBNode(t, sp, "auto-topic-mix-"+tc.name, kbKindTopic, "混合来源发布规范")
			loadObj := func(id string) *kbObject {
				obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
				if err != nil {
					t.Fatal(err)
				}
				return obj
			}
			srcVis := loadObj("src-mix-vis-" + tc.name)
			srcHid := loadObj("src-mix-hid-" + tc.name)
			topic := loadObj("auto-topic-mix-" + tc.name)

			const (
				mixedText  = "灰度放量需开启双开关"
				secretWhy  = "机密评审补充的隐藏原因令牌ALPHA"
				secretPath = "机密子路径BETA"
				pureText   = "发版前必须跑通单测"
				pureWhy    = "公开群确认的常规要求"
				humanNote  = "人工维护的发版备忘GAMMA"
			)

			if err := sp.kb.store.writeText(kbNotePath(topic.ID), humanNote); err != nil {
				t.Fatal(err)
			}

			tx, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			initPts := []kbStoredTopicPoint{
				{
					ID:   "p1",
					Path: []string{secretPath},
					Kind: "decision",
					Text: mixedText,
					Why:  secretWhy,
					When: "2026-12-20",
					Sources: []kbMapSourceRef{
						{Kind: kbKindChat, ID: srcVis.ID, Day: "2026-12-20"},
						{Kind: kbKindChat, ID: srcHid.ID, Day: "2026-12-20"},
					},
				},
				{
					ID:      "p2",
					Path:    []string{"公开流程"},
					Kind:    "practice",
					Text:    pureText,
					Why:     pureWhy,
					When:    "2026-12-20",
					Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: srcVis.ID, Day: "2026-12-20"}},
				},
			}
			rendered, err := saveKBTopicPointsTx(ctx, tx, topic, initPts, "混合主题旧说明", base.Unix())
			if err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
				kbHash(rendered), base.Unix(), topic.ID); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := saveKBEntityMetaTx(tx, kbEntityMeta{
				ObjectID: topic.ID, Note: "混合主题旧说明", NextPointSeq: 3, UpdatedAt: base.Unix(),
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
				t.Fatal(err)
			}

			// Hide one source of the mixed-source point.
			tc.hide(t, sp, topic.ID, srcHid.ID, base.Unix())

			// 1) Map must hide the entire mixed-source point (its why/path/text), while keeping pure visible p2.
			topics, err := sp.s.kbMapTopics()
			if err != nil {
				t.Fatal(err)
			}
			var gotTopic *kbMapTopic
			for i := range topics {
				if topics[i].ID == topic.ID {
					gotTopic = &topics[i]
					break
				}
			}
			if gotTopic == nil {
				t.Fatalf("topic %s missing from map", topic.ID)
			}
			for _, pt := range gotTopic.Points {
				if pt.ID == "p1" || strings.Contains(pt.Why, secretWhy) || strings.Contains(strings.Join(pt.Path, "/"), secretPath) {
					t.Fatalf("map leaked mixed-source hidden point: %+v", pt)
				}
			}
			if len(gotTopic.Points) != 1 || gotTopic.Points[0].ID != "p2" {
				t.Fatalf("map expected only pure visible p2, got %+v", gotTopic.Points)
			}

			// 2) Search must NOT return stale search_docs before rebuild completes (fail-closed).
			hits, err := sp.kb.kbSearch(ctx, "ALPHA", "", 10, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range hits {
				if h.ID == topic.ID {
					t.Fatalf("search leaked stale hidden mixed-source content before rebuild: %+v", h)
				}
			}

			// 3) Summary (browser + agent QA) must NOT return stale summary.md before rebuild; human note stays intact.
			topicFresh := loadObj(topic.ID)
			sumBefore, err := sp.s.kbReadSummary(topicFresh)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(sumBefore, secretWhy) || strings.Contains(sumBefore, secretPath) {
				t.Fatalf("kbReadSummary leaked stale hidden mixed-source content:\n%s", sumBefore)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/kb/agent/show/"+topic.ID, nil)
			req.SetPathValue("id", topic.ID)
			rec := httptest.NewRecorder()
			sp.s.kbAgentShow(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("kbAgentShow status=%d body=%s", rec.Code, rec.Body.String())
			}
			var showResp struct {
				Summary string `json:"summary"`
				Notes   string `json:"notes"`
				Meta    struct {
					Note string `json:"note"`
				} `json:"meta"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &showResp); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(showResp.Summary, secretWhy) || strings.Contains(showResp.Summary, secretPath) {
				t.Fatalf("kbAgentShow leaked stale hidden summary:\n%s", showResp.Summary)
			}
			if strings.Contains(showResp.Meta.Note, "混合主题旧说明") {
				t.Fatalf("kbAgentShow leaked stale unlocked topic note: %q", showResp.Meta.Note)
			}
			if !strings.Contains(showResp.Notes, humanNote) {
				t.Fatalf("human note must be preserved in kbAgentShow, got %q", showResp.Notes)
			}

			// 4) topic_merge prompt must NOT include mixed-source p1, secretWhy, or secretPath.
			tx2, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := in.fileTopicCandidatesTx(ctx, tx2, srcVis, json.RawMessage(`{"points":[{
				"topic":"混合来源发布规范","path":["公开流程"],"kind":"fact","text":"新增公开可见的检查项","why":"公开原因","when":"2026-12-21"
			}]}`)); err != nil {
				tx2.Rollback()
				t.Fatal(err)
			}
			if err := tx2.Commit(); err != nil {
				t.Fatal(err)
			}
			sp.kb.clock = func() time.Time { return base.Add(kbTopicMergeSingleQuiet + time.Second) }
			var seenPrompt string
			sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				seenPrompt = req.User
				return json.RawMessage(`{"note":"仅基于公开可见来源的新说明","ops":[{"op":"add","from":["c1"],"path":["公开流程"],"kind":"fact","text":"新增公开可见的检查项","why":"公开原因"}]}`), nil
			})
			if err := in.scheduleTopicMerges(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 10); err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"p1", secretWhy, secretPath} {
				if strings.Contains(seenPrompt, forbidden) {
					t.Fatalf("mixed-source hidden content %q leaked into topic_merge prompt:\n%s", forbidden, seenPrompt)
				}
			}

			// 5) After rebuild, summary & search serve clean visible content and ZERO hidden content.
			sumAfter, err := sp.s.kbReadSummary(loadObj(topic.ID))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(sumAfter, secretWhy) || strings.Contains(sumAfter, secretPath) {
				t.Fatalf("rebuilt summary still contains hidden content:\n%s", sumAfter)
			}
			if !strings.Contains(sumAfter, pureText) || !strings.Contains(sumAfter, "新增公开可见的检查项") {
				t.Fatalf("rebuilt summary missing visible points:\n%s", sumAfter)
			}

			// 6) Restoring the hidden source restores p1 cleanly without losing raw objects.
			if tc.restore != nil {
				tc.restore(t, sp, topic.ID, srcHid.ID)
				if err := in.reconcileMaterializedFiles(); err != nil {
					t.Fatal(err)
				}
				topicsRestored, err := sp.s.kbMapTopics()
				if err != nil {
					t.Fatal(err)
				}
				foundP1 := false
				for _, tp := range topicsRestored {
					if tp.ID == topic.ID {
						for _, pt := range tp.Points {
							if pt.ID == "p1" {
								foundP1 = true
							}
						}
					}
				}
				if !foundP1 {
					t.Fatalf("restoring %s source must make preserved p1 visible again", tc.name)
				}
			}
		})
	}
}

func TestKBHiddenSourceTopicNoteClearedBeforePromptAndPreservesLockedHumanNote(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	in := sp.kb.ingest
	ctx := context.Background()

	seedKBNode(t, sp, "src-note-hid", kbKindChat, "机密群")
	seedKBNode(t, sp, "src-note-vis", kbKindChat, "公开群")
	seedKBNode(t, sp, "auto-topic-note-auto", kbKindTopic, "自动说明主题")
	seedKBNode(t, sp, "auto-topic-note-lock", kbKindTopic, "人工锁定主题")
	loadObj := func(id string) *kbObject {
		obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	srcHid := loadObj("src-note-hid")
	srcVis := loadObj("src-note-vis")
	topicAuto := loadObj("auto-topic-note-auto")
	topicLock := loadObj("auto-topic-note-lock")

	const (
		secretNote = "仅隐藏来源独有的机密主题说明TOKEN_NOTE_SECRET"
		lockedNote = "人工手写并锁定的主题说明TOKEN_NOTE_HUMAN"
	)

	seedTopic := func(topic *kbObject, note string, locked []string) {
		tx, err := sp.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		pts := []kbStoredTopicPoint{{
			ID:      "p1",
			Path:    []string{"机密段"},
			Kind:    "fact",
			Text:    "隐藏事实",
			Why:     "隐藏理由",
			When:    "2026-12-20",
			Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: srcHid.ID, Day: "2026-12-20"}},
		}}
		rendered, err := saveKBTopicPointsTx(ctx, tx, topic, pts, note, base.Unix())
		if err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
			kbHash(rendered), base.Unix(), topic.ID); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := saveKBEntityMetaTx(tx, kbEntityMeta{
			ObjectID: topic.ID, Note: note, LockedFields: locked, NextPointSeq: 2, UpdatedAt: base.Unix(),
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := sp.kb.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
			t.Fatal(err)
		}
	}
	seedTopic(topicAuto, secretNote, nil)
	seedTopic(topicLock, lockedNote, []string{"note"})

	// Hide srcHid.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcHid.ID); err != nil {
		t.Fatal(err)
	}

	// File visible candidate into both topics.
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcVis, json.RawMessage(`{"points":[
		{"topic":"自动说明主题","path":["公开"],"kind":"fact","text":"公开新事实A","why":"公开A","when":"2026-12-21"},
		{"topic":"人工锁定主题","path":["公开"],"kind":"fact","text":"公开新事实B","why":"公开B","when":"2026-12-21"}
	]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	prompts := map[string]string{}
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if strings.Contains(req.User, "自动说明主题") {
			prompts["auto"] = req.User
			// Model returns empty note — old tainted note MUST be cleared, not retained!
			return json.RawMessage(`{"note":"","ops":[{"op":"add","from":["c1"],"path":["公开"],"kind":"fact","text":"公开新事实A","why":"公开A"}]}`), nil
		}
		prompts["lock"] = req.User
		return json.RawMessage(`{"note":"模型企图覆盖","ops":[{"op":"add","from":["c1"],"path":["公开"],"kind":"fact","text":"公开新事实B","why":"公开B"}]}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(prompts["auto"], secretNote) {
		t.Fatalf("hidden-source-only topic note leaked into topic_merge prompt:\n%s", prompts["auto"])
	}
	metaAuto, err := loadKBEntityMeta(sp.db, topicAuto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(metaAuto.Note, secretNote) {
		t.Fatalf("stale unlocked topic note survived after merge: %q", metaAuto.Note)
	}
	sumAuto, err := sp.kb.store.readText(kbTopicSummaryPath(topicAuto.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sumAuto), secretNote) {
		t.Fatalf("summary.md still contains hidden topic note:\n%s", string(sumAuto))
	}
	var docAuto string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+kbKindTopic+":"+topicAuto.ID).Scan(&docAuto); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(docAuto, secretNote) {
		t.Fatalf("search_docs still contains hidden topic note:\n%s", docAuto)
	}

	// Human-locked note must be preserved!
	metaLock, err := loadKBEntityMeta(sp.db, topicLock.ID)
	if err != nil {
		t.Fatal(err)
	}
	if metaLock.Note != lockedNote {
		t.Fatalf("locked human note was lost: got %q, want %q", metaLock.Note, lockedNote)
	}
}

func TestKBRestoredHiddenPendingCandidateReschedulesAndIndexes(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	in := sp.kb.ingest
	ctx := context.Background()

	seedKBNode(t, sp, "src-pend-a", kbKindChat, "先隐藏后恢复来源A")
	seedKBNode(t, sp, "src-pend-b", kbKindChat, "始终可见来源B")
	seedKBNode(t, sp, "auto-topic-restore-pend", kbKindTopic, "恢复重排主题")
	loadObj := func(id string) *kbObject {
		obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	srcA := loadObj("src-pend-a")
	srcB := loadObj("src-pend-b")
	topic := loadObj("auto-topic-restore-pend")

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcA, json.RawMessage(`{"points":[{
		"topic":"恢复重排主题","path":["分支A"],"kind":"fact","text":"恢复后应入索引的条目TOKEN_RESTORE_A","why":"来源A理由","when":"2026-12-20"
	}]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcB, json.RawMessage(`{"points":[{
		"topic":"恢复重排主题","path":["分支B"],"kind":"fact","text":"首批可见条目TOKEN_VISIBLE_B","why":"来源B理由","when":"2026-12-21"
	},{
		"topic":"恢复重排主题","path":["分支B"],"kind":"fact","text":"首批可见条目TOKEN_VISIBLE_B2","why":"来源B补充","when":"2026-12-21"
	}]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Hide A before first merge pass.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcA.ID); err != nil {
		t.Fatal(err)
	}

	calls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		calls++
		if calls == 1 {
			return json.RawMessage(`{"note":"首批说明","ops":[{"op":"add","from":["c1"],"path":["分支B"],"kind":"fact","text":"首批可见条目TOKEN_VISIBLE_B","why":"来源B理由"}]}`), nil
		}
		return json.RawMessage(`{"note":"恢复后完整说明","ops":[{"op":"add","from":["c1"],"path":["分支A"],"kind":"fact","text":"恢复后应入索引的条目TOKEN_RESTORE_A","why":"来源A理由"}]}`), nil
	})

	// Pass 1: only B merges; A stays pending and dirty becomes 0.
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("pass 1 calls=%d, want 1", calls)
	}

	// Restore A (un-sensitive).
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=0 WHERE object_id=?`, srcA.ID); err != nil {
		t.Fatal(err)
	}

	// Pass 2: A MUST be scheduled, merged, and indexed in search_docs + map!
	sp.kb.clock = func() time.Time { return base.Add(kbTopicMergeSingleQuiet + time.Second) }
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("restored pending candidate A was never rescheduled (calls=%d, want 2)", calls)
	}
	var pendLeft int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id=?`, topic.ID).Scan(&pendLeft); err != nil {
		t.Fatal(err)
	}
	if pendLeft != 0 {
		t.Fatalf("expected 0 pending candidates after restore merge, got %d", pendLeft)
	}
	hits, err := sp.kb.kbSearch(ctx, "TOKEN_RESTORE_A", "", 10, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, h := range hits {
		if h.ID == topic.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("restored point TOKEN_RESTORE_A not searchable after restore merge: hits=%+v", hits)
	}
}

func TestKBScheduleTopicMergesNotStarvedByHiddenOnlyPendingTopics(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	in := sp.kb.ingest

	seedKBNode(t, sp, "src-starve-hid", kbKindChat, "隐藏来源")
	seedKBNode(t, sp, "src-starve-vis", kbKindChat, "正常来源")
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id='src-starve-hid'`); err != nil {
		t.Fatal(err)
	}

	// Seed 25 oldest dirty topics that ONLY have hidden pending candidates.
	for i := 1; i <= 25; i++ {
		tid := "auto-topic-starve-hid-" + string(rune('a'+i-1))
		seedKBNode(t, sp, tid, kbKindTopic, "隐藏主题"+tid)
		if _, err := sp.db.Exec(`UPDATE kb_objects SET updated_at=? WHERE object_id=?`, int64(i), tid); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,dirty,updated_at) VALUES(?,1,?)
			ON CONFLICT(object_id) DO UPDATE SET dirty=1`, tid, int64(i)); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
			VALUES(?,'[]','fact','隐藏候选','隐藏理由','2026-12-20','chat','src-starve-hid','2026-12-20',?)`, tid, int64(i)); err != nil {
			t.Fatal(err)
		}
	}

	// Seed topic #26 (newer updated_at) with a visible pending candidate.
	seedKBNode(t, sp, "auto-topic-starve-vis", kbKindTopic, "正常待合并主题")
	if _, err := sp.db.Exec(`UPDATE kb_objects SET updated_at=99999 WHERE object_id='auto-topic-starve-vis'`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,dirty,updated_at) VALUES('auto-topic-starve-vis',1,99999)
		ON CONFLICT(object_id) DO UPDATE SET dirty=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES
		('auto-topic-starve-vis','[]','fact','正常可见候选','正常理由','2026-12-21','chat','src-starve-vis','2026-12-21',99999),
		('auto-topic-starve-vis','[]','fact','正常可见候选2','正常理由2','2026-12-21','chat','src-starve-vis','2026-12-21',99999)`); err != nil {
		t.Fatal(err)
	}

	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	var visJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id='auto-topic-starve-vis' AND status='pending'`,
		kbLaneTopicMerge).Scan(&visJobs); err != nil {
		t.Fatal(err)
	}
	if visJobs != 1 {
		t.Fatalf("visible topic was starved behind 25 hidden-only topics: pending jobs=%d, want 1", visJobs)
	}
}

func TestKBReconcileMaterializedFilesRebuildsStaleDerivedTopics(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	in := sp.kb.ingest
	ctx := context.Background()

	seedKBNode(t, sp, "src-rec-vis", kbKindChat, "可见群")
	seedKBNode(t, sp, "src-rec-hid", kbKindChat, "敏感群")
	seedKBNode(t, sp, "auto-topic-reconcile", kbKindTopic, "重建对账主题")
	topic, err := scanKBObject(sp.db.QueryRow(`SELECT ` + kbObjectColumns + ` FROM kb_objects WHERE object_id='auto-topic-reconcile'`))
	if err != nil {
		t.Fatal(err)
	}

	const (
		secretTok = "对账前残留的隐藏事实TOKEN_RECON_SECRET"
		visTok    = "对账后保留的公开事实TOKEN_RECON_VISIBLE"
	)

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	pts := []kbStoredTopicPoint{
		{ID: "p1", Path: []string{"隐藏段"}, Kind: "fact", Text: secretTok, When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-rec-hid", Day: "2026-12-20"}}},
		{ID: "p2", Path: []string{"公开段"}, Kind: "fact", Text: visTok, When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-rec-vis", Day: "2026-12-20"}}},
	}
	rendered, err := saveKBTopicPointsTx(ctx, tx, topic, pts, "包含隐藏来源的旧说明TOKEN_RECON_NOTE", base.Unix())
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`, kbHash(rendered), base.Unix(), topic.ID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(tx, kbEntityMeta{ObjectID: topic.ID, Note: "包含隐藏来源的旧说明TOKEN_RECON_NOTE", NextPointSeq: 3, UpdatedAt: base.Unix()}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
		t.Fatal(err)
	}

	// Hide src-rec-hid and run reconcileMaterializedFiles.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id='src-rec-hid'`); err != nil {
		t.Fatal(err)
	}
	if err := in.reconcileMaterializedFiles(); err != nil {
		t.Fatal(err)
	}

	sumBytes, err := sp.kb.store.readText(kbTopicSummaryPath(topic.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sumBytes), secretTok) || strings.Contains(string(sumBytes), "TOKEN_RECON_NOTE") {
		t.Fatalf("reconcileMaterializedFiles left stale hidden content in summary.md:\n%s", string(sumBytes))
	}
	if !strings.Contains(string(sumBytes), visTok) {
		t.Fatalf("reconcileMaterializedFiles dropped visible point from summary.md:\n%s", string(sumBytes))
	}
	secretHits, err := sp.kb.kbSearch(ctx, "TOKEN_RECON_SECRET", "", 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(secretHits) != 0 {
		t.Fatalf("search still returned stale hidden content after reconcile: %+v", secretHits)
	}
	visHits, err := sp.kb.kbSearch(ctx, "TOKEN_RECON_VISIBLE", "", 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(visHits) == 0 {
		t.Fatalf("visible content not searchable after reconcile")
	}
}

func TestKBManualTopicMergeDoesNotRepointStaleHiddenSearchDocs(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	ctx := context.Background()

	seedKBNode(t, sp, "src-tm-vis", kbKindChat, "可见群")
	seedKBNode(t, sp, "src-tm-hid", kbKindChat, "隐藏群")
	seedKBNode(t, sp, "auto-topic-tm-primary", kbKindTopic, "主主题")
	seedKBNode(t, sp, "auto-topic-tm-merged", kbKindTopic, "被合并主题")
	loadObj := func(id string) *kbObject {
		obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	primary := loadObj("auto-topic-tm-primary")
	merged := loadObj("auto-topic-tm-merged")

	const (
		secretMerged = "被合并主题里的隐藏内容TOKEN_MERGE_SECRET"
		visMerged    = "被合并主题里的公开内容TOKEN_MERGE_VIS"
		visPrimary   = "主主题里的公开内容TOKEN_PRIMARY_VIS"
	)

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	pRendered, err := saveKBTopicPointsTx(ctx, tx, primary, []kbStoredTopicPoint{
		{ID: "p1", Path: []string{"主段"}, Kind: "fact", Text: visPrimary, When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-tm-vis", Day: "2026-12-20"}}},
	}, "主说明", base.Unix())
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	mRendered, err := saveKBTopicPointsTx(ctx, tx, merged, []kbStoredTopicPoint{
		{ID: "p1", Path: []string{"隐藏段"}, Kind: "fact", Text: secretMerged, When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-tm-hid", Day: "2026-12-20"}}},
		{ID: "p2", Path: []string{"公开段"}, Kind: "fact", Text: visMerged, When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-tm-vis", Day: "2026-12-20"}}},
	}, "被合并隐藏说明", base.Unix())
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=? WHERE object_id=?`, kbHash(pRendered), primary.ID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=? WHERE object_id=?`, kbHash(mRendered), merged.ID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Hide src-tm-hid right before manual topic merge.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id='src-tm-hid'`); err != nil {
		t.Fatal(err)
	}

	if _, err := sp.kb.mergeObjects(primary.ID, merged.ID, kbKindTopic); err != nil {
		t.Fatalf("mergeObjects topic: %v", err)
	}

	// Stale merged search_docs must NOT be re-pointed to primary with hidden text!
	secretHits, err := sp.kb.kbSearch(ctx, "TOKEN_MERGE_SECRET", "", 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(secretHits) != 0 {
		t.Fatalf("manual topic merge leaked hidden content via search_docs: %+v", secretHits)
	}
	var mergedDocCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE doc_id=?`, "kb:"+kbKindTopic+":"+merged.ID).Scan(&mergedDocCount); err != nil {
		t.Fatal(err)
	}
	if mergedDocCount != 0 {
		t.Fatalf("merged topic search_doc was re-pointed instead of deleted/rebuilt")
	}
	visHits, err := sp.kb.kbSearch(ctx, "TOKEN_MERGE_VIS", "", 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(visHits) == 0 || visHits[0].ID != primary.ID {
		t.Fatalf("visible merged point should be searchable under primary, got %+v", visHits)
	}
}

func TestKBForgetSourceDropsMixedSourcePointAndClearsTaintedNote(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	base := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	ctx := context.Background()

	seedKBNode(t, sp, "src-fg-vis", kbKindChat, "保留群")
	if _, err := sp.db.Exec(`UPDATE kb_objects SET input_hash='g' WHERE object_id='src-fg-vis';
        INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts) VALUES('ext:keep','keep-1','src-fg-vis','keep','l','b',1);
        INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
        VALUES('kept-compress','compress','src-fg-vis','kept','done','g',1,1),
        ('kept-topic','topic','src-fg-vis','topic','done','g',1,1)`); err != nil {
		t.Fatal(err)
	}
	seedKBNode(t, sp, "src-fg-del", kbKindChat, "待忘记来源群")
	seedKBNode(t, sp, "auto-topic-fg-mix", kbKindTopic, "忘记混合点主题")
	if _, err := sp.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at) VALUES
		('src-fg-vis','ext:keep','keep-1','m1',1,1),
		('src-fg-del','ext:drop','drop-1','m1',1,1)`); err != nil {
		t.Fatal(err)
	}
	if txInit, err := sp.db.BeginTx(ctx, nil); err != nil {
		t.Fatal(err)
	} else {
		if err := saveKBEntityMetaTx(txInit, kbEntityMeta{ObjectID: "src-fg-vis", DistillMark: "done-hash", DistillAt: base.Unix(), UpdatedAt: base.Unix()}); err != nil {
			txInit.Rollback()
			t.Fatal(err)
		}
		if err := txInit.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	topic, err := scanKBObject(sp.db.QueryRow(`SELECT ` + kbObjectColumns + ` FROM kb_objects WHERE object_id='auto-topic-fg-mix'`))
	if err != nil {
		t.Fatal(err)
	}

	const (
		mixedForgotten = "混合点携带的待忘记来源原因TOKEN_FORGET_MIX"
		pureKept       = "纯保留来源的事实TOKEN_FORGET_KEEP"
		taintedNote    = "带忘记来源独有信息的主题说明TOKEN_FORGET_NOTE"
	)

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	pts := []kbStoredTopicPoint{
		{
			ID: "p1", Path: []string{"混合段"}, Kind: "decision", Text: "混合结论", Why: mixedForgotten, When: "2026-12-20",
			Sources: []kbMapSourceRef{
				{Kind: kbKindChat, ID: "src-fg-vis", Day: "2026-12-20"},
				{Kind: kbKindChat, ID: "src-fg-del", Day: "2026-12-20"},
			},
		},
		{
			ID: "p2", Path: []string{"纯可见段"}, Kind: "fact", Text: pureKept, When: "2026-12-20",
			Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "src-fg-vis", Day: "2026-12-20"}},
		},
	}
	rendered, err := saveKBTopicPointsTx(ctx, tx, topic, pts, taintedNote, base.Unix())
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=? WHERE object_id=?`, kbHash(rendered), topic.ID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(tx, kbEntityMeta{ObjectID: topic.ID, Note: taintedNote, NextPointSeq: 3, UpdatedAt: base.Unix()}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(kbTopicSummaryPath(topic.ID), rendered); err != nil {
		t.Fatal(err)
	}

	if _, err := sp.kb.forgetSource("ext:drop"); err != nil {
		t.Fatalf("forgetSource: %v", err)
	}

	// Mixed-source point p1 must be DROPPED completely (not kept with src-fg-del stripped).
	afterPts, err := loadKBTopicPoints(sp.db, topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterPts) != 1 || afterPts[0].ID != "p2" {
		t.Fatalf("forgetSource kept mixed-source point p1 instead of dropping it: %+v", afterPts)
	}
	metaAfter, err := loadKBEntityMeta(sp.db, topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(metaAfter.Note, "TOKEN_FORGET_NOTE") {
		t.Fatalf("forgetSource left tainted topic note: %q", metaAfter.Note)
	}
	sumAfter, err := sp.kb.store.readText(kbTopicSummaryPath(topic.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sumAfter), "TOKEN_FORGET_MIX") || strings.Contains(string(sumAfter), "TOKEN_FORGET_NOTE") {
		t.Fatalf("summary.md still contains forgotten content:\n%s", string(sumAfter))
	}
	if !strings.Contains(string(sumAfter), pureKept) {
		t.Fatalf("summary.md missing pure surviving point:\n%s", string(sumAfter))
	}
	// Keep prior progress while enqueuing one clean extraction for the survivor.
	srcVisMeta, err := loadKBEntityMeta(sp.db, "src-fg-vis")
	if err != nil {
		t.Fatal(err)
	}
	if srcVisMeta.DistillMark != "done-hash" {
		t.Fatalf("lost distillation progress: %q", srcVisMeta.DistillMark)
	}
	var jobs int
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE object_id='src-fg-vis' AND lane='topic' AND status='pending'").Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("survivor repairs=%d, err=%v", jobs, err)
	}
}

func TestKBHiddenPointNeverRevivesViaCrossTopicDirectAttach(t *testing.T) {
	cases := []struct {
		name string
		hide func(t *testing.T, sp *Super, topicID, srcID string, now int64)
	}{
		{
			name: "sensitive",
			hide: func(t *testing.T, sp *Super, _, srcID string, _ int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id=?`, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "excluded",
			hide: func(t *testing.T, sp *Super, topicID, srcID string, now int64) {
				if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
					VALUES(?,?,?,?,?,?,?) ON CONFLICT(from_id,to_id,relation) DO UPDATE SET state='excluded',holder='user',updated_at=excluded.updated_at`,
					topicID, srcID, kbDerivedLinkRelation, kbLinkExcluded, kbWriterUser, "", now); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "expired",
			hide: func(t *testing.T, sp *Super, _, srcID string, now int64) {
				if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=? WHERE object_id=?`, now-1, srcID); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()

			base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			sp.kb.clock = func() time.Time { return base }
			in := sp.kb.ingest
			ctx := context.Background()

			seedKBNode(t, sp, "src-hid-xt", kbKindChat, "旧隐藏来源")
			seedKBNode(t, sp, "src-pub-xt", kbKindChat, "新公开来源")
			seedKBNode(t, sp, "auto-topic-hid-xt", kbKindTopic, "旧主题")
			loadObj := func(id string) *kbObject {
				obj, err := scanKBObject(sp.db.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, id))
				if err != nil {
					t.Fatal(err)
				}
				return obj
			}
			srcHid := loadObj("src-hid-xt")
			srcPub := loadObj("src-pub-xt")
			oldTopic := loadObj("auto-topic-hid-xt")

			const sharedText = "默认需要复核"
			const secretWhy = "仅旧来源的私密附注原因"
			tx, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			initPts := []kbStoredTopicPoint{{
				ID: "p1", Path: []string{"私密子目录"}, Kind: "practice", Text: sharedText, Why: secretWhy, When: "2026-12-19",
				Sources:   []kbMapSourceRef{{Kind: kbKindChat, ID: srcHid.ID, Day: "2026-12-19"}},
				CreatedAt: base.Add(-24 * time.Hour).Unix(),
			}}
			if _, err := saveKBTopicPointsTx(ctx, tx, oldTopic, initPts, "旧主题说明", base.Unix()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}

			tc.hide(t, sp, oldTopic.ID, srcHid.ID, base.Unix())

			// New visible source submits identical text with empty why under a DIFFERENT topic!
			tx2, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := in.fileTopicPointListTx(ctx, tx2, srcPub, []kbTopicPoint{{
				Topic: "公开新主题",
				KBPoint: KBPoint{
					Path: []string{"公开子目录"}, Kind: "practice", Text: sharedText, Why: "", When: "2026-12-20",
				},
			}}, "2026-12-20", false, false); err != nil {
				tx2.Rollback()
				t.Fatal(err)
			}
			if err := tx2.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := in.scheduleTopicMerges(); err != nil {
				t.Fatal(err)
			}

			// Old topic must still have 0 visible points and must NOT contain srcPub!
			oldPts, err := loadKBTopicPoints(sp.db, oldTopic.ID)
			if err != nil {
				t.Fatal(err)
			}
			oldVis, err := kbVisibleTopicPoints(sp.db, oldTopic.ID, oldPts, base.Unix())
			if err != nil {
				t.Fatal(err)
			}
			if len(oldVis) != 0 {
				t.Fatalf("cross-topic direct-attach revived hidden point in old topic: %+v", oldVis)
			}
			// New topic must hold the public point without secretWhy!
			var newTopicID string
			if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='topic' AND title='公开新主题'`).Scan(&newTopicID); err != nil {
				t.Fatalf("expected new public topic to be created: %v", err)
			}
			newPts, err := loadKBTopicPoints(sp.db, newTopicID)
			if err != nil || len(newPts) != 1 || newPts[0].Why != "" || strings.Contains(newPts[0].Why, secretWhy) {
				t.Fatalf("unexpected new topic points: %+v (err=%v)", newPts, err)
			}
		})
	}
}
