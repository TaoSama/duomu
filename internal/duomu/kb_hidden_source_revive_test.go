package duomu

import (
	"context"
	"encoding/json"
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
