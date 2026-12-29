package duomu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestKBPersonArchiveRechecksItsSources(t *testing.T) {
	sp := kbB3TestSuper(t)
	db, in := sp.kb.db, sp.kb.ingest
	seedKBNode(t, sp, "person", kbKindPerson, "Alex")
	seedKBNode(t, sp, "dm", kbKindChat, "SECRETDMTITLE")
	seedKBNode(t, sp, "other", kbKindChat, "STILLVISIBLE")
	seedKBNode(t, sp, "project", kbKindProject, "SECRETPROJECT")
	for _, id := range []string{"dm", "other", "project"} {
		rel := kbDerivedLinkRelation
		if id == "project" {
			rel = kbLinkMember
		}
		if err := kbUpsertLink(db, "person", id, rel, kbLinkActive, kbWriterPipeline, "", 1); err != nil {
			t.Fatal(err)
		}
	}
	obj, err := (&kbObjectStore{db: db}).get("dm")
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(obj), "SECRETDMDETAIL"); err != nil {
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(db, kbEntityMeta{ObjectID: "person", Note: "SECRETNOTE", Tags: []string{"SECRETTAG"}, Importance: "P1"}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		if err := in.writePersonSummary("person"); err != nil {
			t.Fatal(err)
		}
		var body string
		if err := db.QueryRow("SELECT body FROM search_docs WHERE doc_id='kb:person:person'").Scan(&body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, "STILLVISIBLE") || strings.Contains(body, "SECRET") != want {
			t.Fatalf("want secret=%v got %s", want, body)
		}
	}
	check(true)
	for _, stmt := range []string{
		"UPDATE kb_objects SET sensitive=1 WHERE object_id IN ('dm','project')",
		"UPDATE kb_objects SET sensitive=0,expire_at=1 WHERE object_id IN ('dm','project')",
		"UPDATE kb_objects SET expire_at=0 WHERE object_id IN ('dm','project');INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES('dm','person','participates','excluded',1),('project','person','member','excluded',1)",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		hits, err := sp.kb.kbSearch(context.Background(), "SECRETDMDETAIL", "person", 10, false)
		if err != nil || len(hits) > 0 {
			t.Errorf("old FTS leaked %v, %v", hits, err)
		}
		check(false)
	}
	if _, err := db.Exec("DELETE FROM kb_links WHERE state='excluded'"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := db.Exec("UPDATE kb_objects SET expire_at=1 WHERE object_id IN ('dm','project')"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(time.Now()); err != nil {
		t.Fatal(err)
	}
	check(false)
}

// DELETE cascades remove source edges. A later successful project refresh must
// not resurrect the old topic text, pending prompts, or disk summary.
func TestKBDerivedArchiveForgetClearsIndirectCopies(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	db := sp.kb.db
	seedKBNode(t, sp, "dm", kbKindChat, "FORGOTTENCHAT")
	seedKBNode(t, sp, "visible", kbKindChat, "VISIBLECHAT")
	seedKBNode(t, sp, "topic", kbKindTopic, "Roadmap")
	seedAutoProject(t, sp, "proj", "Work", kbEntityMeta{DistillMark: "migrated:2", OneLine: "FORGOTTENSUMMARY", Goal: "FORGOTTENGOAL", Note: "manual", LockedFields: []string{"note"}})
	seedKBLink(t, sp, "proj", "visible", kbDerivedLinkRelation)
	if _, err := db.Exec(`
 INSERT INTO kb_provenance(object_id,source,ref,first_seen_at,last_seen_at) VALUES('dm','ext:forgotten','dm',1,1);
 INSERT INTO kb_project_log(project_id,source_id,entry_text,created_at) VALUES('proj','dm','FORGOTTENLOG',1),('proj','visible','VISIBLELOG',2);
 INSERT INTO kb_topic_pending(topic_id,source_kind,source_id,kind,text,created_at) VALUES('topic','project','proj','fact','FORGOTTENPENDING',1);
 INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at)
 VALUES('topic','p1','fact','FORGOTTENTEXT','[{"kind":"project","id":"proj"}]',1,1),('topic','p2','fact','VISIBLEFACT','[{"kind":"chat","id":"visible"}]',1,1);
 `); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.forgetSource("ext:forgotten"); err != nil {
		t.Fatal(err)
	}
	if safe, err := kbDerivedVisible(db, "proj"); err != nil || safe {
		t.Fatalf("forgotten file usable: %v %v", safe, err)
	}
	if sp.kb.store.exists("projects/proj/summary.md") {
		t.Fatal("stored copy survived forget")
	}
	if _, err := db.Exec("UPDATE kb_objects SET output_hash='new' WHERE object_id='proj'"); err != nil {
		t.Fatal(err)
	}
	if safe, err := kbDerivedVisible(db, "proj"); err != nil || !safe {
		t.Fatalf("clean refresh blocked: %v %v", safe, err)
	}
	m, err := loadKBEntityMeta(db, "proj")
	if err != nil || m.OneLine != "" || m.Goal != "" || m.Note != "manual" || m.DistillMark != "migrated:1" {
		t.Fatalf("stale or damaged metadata: %+v %v", m, err)
	}
	pts, err := loadKBTopicPoints(db, "topic")
	if err != nil || len(pts) != 1 || pts[0].Text != "VISIBLEFACT" {
		t.Fatalf("points: %+v %v", pts, err)
	}
	pend, err := loadKBTopicPending(db, "topic", 10)
	if err != nil || len(pend) != 0 {
		t.Fatalf("pending: %+v %v", pend, err)
	}
	logs, err := kbProjectLogRows(db, "proj")
	if err != nil || len(logs) != 1 || logs[0].EntryText != "VISIBLELOG" {
		t.Fatalf("logs: %+v %v", logs, err)
	}
}

func TestKBDerivedArchivePromptMetadata(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	db := sp.kb.db
	for id, kind := range map[string]string{"raw": kbKindChat, "project": kbKindProject, "person": kbKindPerson, "mixed": kbKindTopic, "clean": kbKindChat} {
		seedKBNode(t, sp, id, kind, id)
		tag := "SECRET" + id
		if id == "clean" {
			tag = "VISIBLE"
		}
		if err := saveKBEntityMetaTx(db, kbEntityMeta{ObjectID: id, Tags: []string{tag}, Aliases: []string{tag}}); err != nil {
			t.Fatal(err)
		}
	}
	seedKBLink(t, sp, "project", "raw", kbDerivedLinkRelation)
	seedKBLink(t, sp, "person", "raw", kbDerivedLinkRelation)
	if _, err := db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at)
 VALUES('mixed','p1','fact','VISIBLE','[{"kind":"chat","id":"raw"},{"kind":"chat","id":"clean","evidence":{"text":"VISIBLE"}}]',1,1)`); err != nil {
		t.Fatal(err)
	}
	for _, expired := range []int{0, 1, 0} {
		if _, err := db.Exec("UPDATE kb_objects SET expire_at=? WHERE object_id='raw'", expired); err != nil {
			t.Fatal(err)
		}
		tags, err := kbTopTags(db, 20)
		if err != nil {
			t.Fatal(err)
		}
		if expired == 1 && strings.Join(tags, " ") != "VISIBLE" || expired == 0 && len(tags) != 5 {
			t.Fatalf("expire=%d tags=%v", expired, tags)
		}
		projects, err := kbKnownProjects(db, sp.kb.store)
		if err != nil || len(projects) != 1-expired {
			t.Fatalf("expire=%d projects=%v err=%v", expired, projects, err)
		}
		topics, err := kbKnownTopics(db, 10)
		if err != nil || len(topics) != 1 || len(topics[0].Aliases) != 1-expired {
			t.Fatalf("expire=%d topics=%v err=%v", expired, topics, err)
		}
	}
}
