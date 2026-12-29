package duomu

import (
	"testing"
	"time"
)

func TestKBHiddenObjectCannotBecomeVisibleByWrite(t *testing.T) {
	for _, change := range []string{"sensitive=1", "expire_at=1", "status='trashed'"} {
		t.Run(change, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			seedKBNode(t, sp, "target", kbKindTopic, "Open")
			seedKBNode(t, sp, "hidden", kbKindTopic, "Restricted")
			seedKBNode(t, sp, "chat", kbKindChat, "RestrictedChat")
			if _, err := sp.db.Exec("UPDATE kb_objects SET " + change + " WHERE object_id IN ('chat','hidden')"); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.kb.correct().promoteObject("chat", kbKindTopic, ""); err == nil {
				t.Error("hidden chat promoted")
			}
			if _, err := sp.kb.mergeObjects("target", "hidden", kbKindTopic); err == nil {
				t.Error("hidden topic merged")
			}
		})
	}
}

func TestKBVisibilityTenThousand(t *testing.T) {
	if testing.Short() {
		t.Skip("large fixture")
	}
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	store := &kbObjectStore{db: sp.db}
	if _, err := sp.db.Exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<10000)
 INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at)
 SELECT 'obj'||n,CASE WHEN n>9500 THEN 'topic' ELSE 'chat' END,'path'||n,'test'||n,'active',n FROM ids;
 INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at)
 SELECT object_id,'p1','fact','test','[{"id":"obj1","kind":"chat"}]',1,1 FROM kb_objects WHERE kind='topic'`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"topic", "chat"} {
		t.Run(kind, func(t *testing.T) {
			for range 5 {
				start := time.Now()
				for range 5 {
					entries, _, _, err := store.listVisiblePage([]string{kind}, "", 0, 40)
					if err != nil || len(entries) != 40 {
						t.Fatalf("rows=%d err=%v", len(entries), err)
					}
				}
				t.Log(time.Since(start) / 5)
			}
		})
	}
}

func TestKBDedupeDoesNotResurfaceHiddenProjectInputs(t *testing.T) {
	sp := kbB3TestSuper(t)
	seedKBNode(t, sp, "shared", kbKindChat, "Public")
	seedKBNode(t, sp, "restricted", kbKindChat, "Hidden")
	for _, id := range []string{"auto-project-one", "auto-project-two"} {
		seedAutoProject(t, sp, id, id, kbEntityMeta{})
		seedKBLink(t, sp, id, "shared", kbDerivedLinkRelation)
	}
	seedKBLink(t, sp, "auto-project-one", "restricted", kbDerivedLinkRelation)
	pairs, err := kbDedupeCandidates(sp.db)
	if err != nil || len(pairs) != 1 {
		t.Fatalf("visible pair: %v %v", pairs, err)
	}
	if err := sp.kb.correct().moveToTrash("restricted"); err != nil {
		t.Fatal(err)
	}
	if got, err := kbDedupeCandidates(sp.db); err != nil || len(got) != 0 {
		t.Fatalf("hidden contribution still eligible: %v %v", got, err)
	}
	if _, _, _, err := sp.kb.judgeDuplicateProject(t.Context(), pairs[0]); err != errKBGenerationIneligible {
		t.Fatalf("stale comparison: %v", err)
	}
	if err := sp.kb.correct().restore("restricted"); err != nil {
		t.Fatal(err)
	}
	if got, err := kbDedupeCandidates(sp.db); err != nil || len(got) != 1 {
		t.Fatalf("restored pair: %v %v", got, err)
	}
}
