package duomu

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestKBTopicEvidenceSurvivesVisibilityChanges(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "topic", kbKindTopic, "Release")
	seedKBNode(t, sp, "a", kbKindChat, "Internal")
	seedKBNode(t, sp, "b", kbKindChat, "Public")
	topic, err := (&kbObjectStore{db: sp.db}).get("topic")
	if err != nil {
		t.Fatal(err)
	}
	now := sp.kb.clock().Unix()
	save := func(pts []kbStoredTopicPoint) {
		t.Helper()
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := saveKBTopicPointsTx(context.Background(), tx, topic, pts, "", now); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	read := func() ([]kbStoredTopicPoint, []kbStoredTopicPoint) {
		t.Helper()
		pts, err := loadKBTopicPoints(sp.db, topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		visible, hidden, _, err := kbPartitionTopicPointsByVisibility(sp.db, topic.ID, pts, now)
		if err != nil {
			t.Fatal(err)
		}
		return visible, hidden
	}
	rawMap := func() string {
		t.Helper()
		v, err := sp.s.kbMapTopic(topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	batch := []kbTopicPendingRow{
		{Kind: "decision", Text: "PRIVATE text", Why: "PRIVATE why", Path: []string{"PRIVATE path"}, SourceKind: kbKindChat, SourceID: "a", When: "2025-05-05"},
		{Kind: "practice", Text: "Release checklist", Why: "Public requirement", Path: []string{"Public path"}, SourceKind: kbKindChat, SourceID: "b", When: "2025-05-01"},
	}
	pts, seq := applyKBTopicMergeOps(nil, batch, []kbTopicMergeOp{{Op: "add", From: []string{"c1", "c2"}, Text: "Merged text", Why: "PRIVATE merged reason"}}, 1)
	save(pts)
	if got := rawMap(); strings.Contains(got, "PRIVATE text") || strings.Contains(got, "evidence") {
		t.Fatalf("map exposed raw evidence: %s", got)
	}
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='a'"); err != nil {
		t.Fatal(err)
	}
	vis, hidden := read()
	if len(vis) != 1 || vis[0].Text != batch[1].Text || vis[0].Why != batch[1].Why || vis[0].Kind != batch[1].Kind || vis[0].When != batch[1].When || strings.Join(vis[0].Path, "/") != "Public path" || len(vis[0].Sources) != 1 || vis[0].Sources[0].ID != "b" {
		t.Fatalf("expected a clean public point, got %+v", vis)
	}
	if got := rawMap(); strings.Contains(got, "PRIVATE") || strings.Contains(got, "evidence") || !strings.Contains(got, "Release checklist") {
		t.Fatalf("bad map projection: %s", got)
	}
	updated, _ := applyKBTopicMergeOps(vis, nil, []kbTopicMergeOp{{Op: "drop", ID: vis[0].ID}}, seq)
	save(append(hidden, updated...))
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='a'"); err != nil {
		t.Fatal(err)
	}
	vis, _ = read()
	if len(vis) != 1 || vis[0].Text != "Merged text" || vis[0].Why != "PRIVATE merged reason" {
		t.Fatalf("lost original after restoring visibility: %+v", vis)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, _, _, err := kbForgetSourceDerivedTx(tx, []string{"a"}, now, kbForgottenProfiles{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	vis, hidden = read()
	if len(vis) != 1 || vis[0].Text != batch[1].Text || len(hidden) != 0 {
		t.Fatalf("forget lost visible evidence: %+v %+v", vis, hidden)
	}
	var sources string
	if err := sp.db.QueryRow("SELECT sources_json FROM kb_topic_points WHERE topic_id='topic'").Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sources, "PRIVATE") {
		t.Fatal("forgotten evidence retained")
	}
}

func TestKBTopicEvidenceKeepsLegacyAndNewClaimsSeparate(t *testing.T) {
	legacy := kbStoredTopicPoint{ID: "p3", Kind: "fact", Text: "Original claim", Why: "Original explanation", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "a"}}}
	only := func(ids ...string) func(kbMapSourceRef) bool {
		return func(r kbMapSourceRef) bool { return slices.Contains(ids, r.ID) }
	}
	mixed := legacy
	mixed.Sources = append(mixed.Sources, kbMapSourceRef{Kind: kbKindChat, ID: "b"})
	if got := kbProjectTopicPoint(mixed, only("a", "b")); len(got) != 1 || got[0].Text != mixed.Text || got[0].projected {
		t.Fatalf("legacy point changed: %+v", got)
	}
	if got := kbProjectTopicPoint(mixed, only("b")); len(got) != 0 {
		t.Fatalf("legacy wording attributed to unknown source: %+v", got)
	}

	batch := []kbTopicPendingRow{{Kind: "decision", Text: "New decision", Why: "New reason", SourceID: "b", SourceKind: kbKindChat}}
	pts, seq := applyKBTopicMergeOps([]kbStoredTopicPoint{legacy}, batch, []kbTopicMergeOp{{Op: "update", ID: "p3", From: []string{"c1"}, Text: "Combined claim", Why: "Combined reason"}}, 4)
	if len(pts) != 1 {
		t.Fatal(pts)
	}
	for id, want := range map[string]string{"a": "Original claim", "b": "New decision"} {
		vis := kbProjectTopicPoint(pts[0], only(id))
		if len(vis) != 1 || vis[0].Text != want || vis[0].Why == "Combined reason" || !vis[0].projected {
			t.Fatalf("projection for %s: %+v", id, vis)
		}
		more := []kbTopicPendingRow{{Kind: "fact", SourceID: "c", SourceKind: kbKindChat, Text: "Independent update"}}
		fresh, _ := applyKBTopicMergeOps(vis, more, []kbTopicMergeOp{{Op: "update", ID: vis[0].ID, From: []string{"c1"}, Text: "Changed projection"}}, seq)
		if len(fresh) != 1 || fresh[0].ID == vis[0].ID || fresh[0].Text != more[0].Text || len(fresh[0].Sources) != 1 || fresh[0].Sources[0].ID != "c" {
			t.Fatalf("missing independent update: %+v", fresh)
		}
	}
}
