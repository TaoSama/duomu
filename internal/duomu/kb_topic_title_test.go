package duomu

import (
	"testing"
)

func TestKBPromotedSourcePrivacy(t *testing.T) {
	sp, _, conv := kbSourcesEnv(t)
	raw := archiveKBEvents(t, sp, kbEvent{Source: "ext:" + larkxID, Ref: conv, MsgID: "private-locator", Sender: "Sender", ChatKind: "dm", Text: "PRIVATE_LINE"})
	c := &kbCorrect{db: sp.db}
	promoted, err := c.promoteObject(raw.ID, kbKindTopic, "PROMOTED")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		browser, err := sp.s.kbSourceViews(promoted)
		if err != nil || len(browser) != want {
			t.Errorf("browser provenance: got %v, %v; want %d", browser, err, want)
		}
		agent, err := (&kbObjectStore{db: sp.db}).provenance(promoted.ID)
		if err != nil || len(agent) != want {
			t.Errorf("agent provenance: got %v, %v; want %d", agent, err, want)
		}
	}
	check(1)
	for _, stmt := range []string{"sensitive=1", "expire_at=1", "status='trashed'"} {
		if _, err := sp.db.Exec("UPDATE kb_objects SET "+stmt+" WHERE object_id=?", raw.ID); err != nil {
			t.Fatal(err)
		}
		check(0)
		if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=0,expire_at=0,status='active' WHERE object_id=?", raw.ID); err != nil {
			t.Fatal(err)
		}
		check(1)
	}
	if err := c.excludeLink(raw.ID, promoted.ID, "related", kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestKBTopicTitleAndRankFollowVisiblePoints(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	for _, id := range []string{"source", "other"} {
		seedKBNode(t, sp, id, kbKindChat, id)
	}
	for _, id := range []string{"HIDDEN_TITLE", "visible", "mixed", "legacy"} {
		seedKBNode(t, sp, id, kbKindTopic, id)
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kb_entity_meta(object_id,aliases_json) VALUES ('HIDDEN_TITLE','["HIDDEN_ALIAS"]')`)
	exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES ('legacy','source','h','- 【事实】HIDDEN_LINE')`)
	seedKBLink(t, sp, "legacy", "source", kbDerivedLinkRelation)
	for topic, sources := range map[string][]string{"HIDDEN_TITLE": {"source"}, "mixed": {"source", "source", "other"}, "visible": {"other", "other"}} {
		for i, id := range sources {
			exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at) VALUES(?,?,'fact','text',json_array(json_object('id',?,'kind','chat')),1,1)`, topic, i, id)
		}
	}
	check := func(want int, first string) {
		t.Helper()
		topics, err := kbKnownTopics(sp.db, 10)
		if err != nil || len(topics) != want || topics[0].Name != first {
			t.Errorf("prompt: %+v, %v; want %d with %s first", topics, err, want, first)
		}
		top, err := kbKnownTopics(sp.db, 1)
		if err != nil || len(top) != 1 || top[0].Name != first {
			t.Errorf("top: %+v, %v; want %s", top, err, first)
		}
		mapped, err := sp.s.kbMapTopics()
		if err != nil || len(mapped) != want {
			t.Errorf("map: %+v, %v; want %d", mapped, err, want)
		}
	}
	check(4, "mixed")
	exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='source'")
	check(2, "visible")
	exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='source'")
	check(4, "mixed")
}

func TestKBTopicTitlesRequireEvidenceOrHumanOwnership(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "live", kbKindChat, "Public")
	seedKBNode(t, sp, "shell", kbKindTopic, "Title")
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		got, err := kbTopicTitleAllowed(sp.db, "shell")
		if err != nil || got != want {
			t.Fatalf("title visible=%v err=%v, want %v", got, err, want)
		}
	}
	check(false) // nothing says where the title came from
	exec(`INSERT INTO kb_topic_pending(topic_id,kind,text,source_id,created_at) VALUES ('shell','fact','secret','gone',1)`)
	check(false)
	exec("DELETE FROM kb_topic_pending")
	exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at) VALUES('shell','p','fact','secret','[{"id":"gone"},{"id":"live"}]',1,1)`)
	check(false)
	exec(`UPDATE kb_topic_points SET sources_json='[{"id":"gone"},{"id":"live","evidence":{"text":"Public"}}]'`)
	check(true)
	exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='live'")
	check(false)
	exec("INSERT INTO kb_note_owners(object_id) VALUES('shell')")
	check(true)
	exec("DELETE FROM kb_note_owners")
	exec(`INSERT INTO kb_entity_meta(object_id,note,locked_fields_json) VALUES('shell','human','["note"]')`)
	check(true)
	exec("DELETE FROM kb_entity_meta")
	exec("UPDATE kb_topic_points SET sources_json='[]'")
	check(false) // a point that names no source cannot be traced
}

func TestKBSharedDocumentChecksEachConversationBeforeLookup(t *testing.T) {
	sp := kbB3TestSuper(t)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "shared", kbKindDoc, "Public guide")
	for _, id := range []string{"open", "private"} {
		seedKBNode(t, sp, id, kbKindChat, id)
		seedKBLink(t, sp, "shared", id, kbDerivedLinkRelation)
		if _, err := sp.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at) VALUES
  (?,'ext:larkx',?,'m1',1,1), ('shared','ext:larkx',?,'url:doc',1,1)`, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id)
 VALUES ('shared','wiki','https://example.org/guide','ext:larkx','open')`); err != nil {
		t.Fatal(err)
	}
	promoted, err := sp.kb.correct().promoteObject("shared", kbKindTopic, "Shared")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		for _, id := range []string{"shared", promoted.ID} {
			got, err := sp.s.kbProvenanceRows(id)
			if err != nil || len(got) != want || (want == 1 && got[0].Ref != "open") {
				t.Errorf("provenance of %s = %v, %v; want %d", id, got, err, want)
			}
		}
	}
	check(2)
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='private'"); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='private'"); err != nil {
		t.Fatal(err)
	}
	check(2)
	if err := sp.kb.correct().excludeLink("private", "shared", "related", kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	check(1)
}
