package duomu

import (
	"net/http"
	"os"
	"testing"
)

// The line arrived for the inner archive after it had been folded, and was
// indexed under the archive that held it then, not the one holding it now.
func TestKBUnmergeInsideAnotherMergeTakesArrivalsAlong(t *testing.T) {
	c := kbCombo{kbMatrix: newKBMatrix(t, false)}
	hidden := kbObjectIDFor(c.say("ext:larkx", "secret1", "s1", "Bob", comboSecret+"原话"))
	middle := kbObjectIDFor(c.say("ext:wechat", "middle", "m1", "Alice", comboPublic+"中间"))
	outer := kbObjectIDFor(c.say("ext:wechat", "always", "a1", "Alice", comboPublic+"常驻"))
	inner := c.merge(middle, hidden, kbKindChat)
	c.say("ext:larkx", "secret1", "s2", "Bob", comboSecret+"合并期原话")
	enclosing := c.merge(outer, middle, kbKindChat)
	hits := func(word string) (ids []string) {
		found, err := c.kb.kbSearch(t.Context(), word, "", 20, false)
		c.check(err)
		for _, h := range found {
			ids = append(ids, h.ID)
		}
		return ids
	}
	c.unmerge(inner)
	for _, id := range hits(comboSecret) {
		if id != hidden {
			t.Errorf("split-off text is still found under %s", id)
		}
	}
	c.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id=?", hidden)
	if got := hits(comboSecret); len(got) > 0 {
		t.Errorf("hidden text found under %v", got)
	}
	if len(hits(comboPublic+"中间")) == 0 {
		t.Error("the middle archive's own text is lost")
	}
	c.unmerge(enclosing)
	if got := hits(comboSecret); len(got) > 0 {
		t.Errorf("hidden text returned under %v", got)
	}
	if got := hits(comboPublic + "中间"); len(got) == 0 || got[0] != middle {
		t.Errorf("the middle archive's own text is not back: %v", got)
	}
}

// Two archives brought the same link and record along. One leaves, so both
// stay with the archive the other one is still folded into.
func TestKBUnmergeKeepsRowsAnotherFoldedArchiveNeeds(t *testing.T) {
	m := newKBMatrix(t, false)
	for _, id := range []string{"y1", "y2", "x", "z"} {
		seedKBNode(t, m.Super, id, kbKindChat, id)
	}
	seedKBNode(t, m.Super, "person", kbKindPerson, "成员")
	merge := func(primary, merged string) string {
		id, err := m.kb.mergeObjects(primary, merged, kbKindChat)
		m.check(err)
		return id
	}
	for _, id := range []string{"y1", "y2"} {
		m.check(m.kb.correct().upsertLink("person", id, "related", kbLinkActive, kbWriterUser, ""))
		m.check((&kbObjectStore{db: m.db}).addProvenance(id, "ext:larkx", "shared", "line", 1))
	}
	first := merge("x", "y1")
	merge("x", "y2")
	enclosing := merge("z", "x")
	for _, id := range []string{first, enclosing} {
		m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": id}, http.StatusOK)
	}
	for _, id := range []string{"y1", "x"} {
		assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='person' AND to_id='"+id+"' AND holder='user'", 1)
		assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_provenance WHERE object_id='"+id+"' AND ref='shared'", 1)
	}
}

// Links of a split made by an older version still carry their original date.
func TestKBForgetKeepsPeopleSeenInTheSurvivingArchive(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "gone", kbKindChat, "过期会话")
	for _, id := range []string{"seen", "unseen"} {
		seedKBNode(t, m.Super, id, kbKindPerson, id)
		seedKBLink(t, m.Super, id, "open", kbDerivedLinkRelation)
	}
	store := &kbObjectStore{db: m.db}
	m.check(store.addProvenance("open", "ext:wechat", "room", "1", 1))
	m.check(store.addProvenance("seen", "ext:wechat", "room", "sender:carol", 1))
	now := m.kb.clock().Unix()
	m.exec("INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,split,created_at,undone_at) VALUES('old','chat','open','gone','',1,?,?)", now-10, now+10)
	m.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id='gone'")
	m.check(m.kb.purgeExpiredKBObjects(m.kb.clock()))
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='seen' AND to_id='open'", 1)
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_links WHERE from_id='unseen' AND to_id='open'", 0)
}

func TestKBForgetSurvivesMissingMergeManifest(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "side", kbKindProject, "支线")
	seedKBNode(t, m.Super, "gone", kbKindChat, "过期会话")
	_, err := m.kb.mergeObjects("proj", "side", kbKindProject)
	m.check(err)
	var path string
	m.check(m.db.QueryRow("SELECT manifest_path FROM kb_merges").Scan(&path))
	m.check(os.Remove(m.kb.store.path(path)))
	m.exec("UPDATE kb_objects SET expire_at=1 WHERE object_id='gone'")
	m.check(m.kb.purgeExpiredKBObjects(m.kb.clock()))
	assertKBSourceTestCount(t, m.db, "SELECT count(*) FROM kb_objects WHERE object_id='gone'", 0)
}

// A merge undone before merged_id existed names its archive only on disk.
func TestKBPastMergeLearnsItsArchiveFromTheManifest(t *testing.T) {
	m := newKBMatrix(t, false)
	seedKBNode(t, m.Super, "other", kbKindChat, "另一会话")
	id, err := m.kb.mergeObjects("open", "other", kbKindChat)
	m.check(err)
	m.exec("INSERT INTO kb_project_log(project_id,source_id,input_hash,entry_text,created_at) VALUES('proj','open','x','合并期进展',?)", m.kb.clock().Unix())
	m.post("/api/kb/merges/unmerge", "", kbBody{"merge_id": id}, http.StatusOK)
	m.exec("UPDATE kb_merges SET merged_id=''")
	shown := func(want int) {
		t.Helper()
		var n int
		m.check(m.db.QueryRow("SELECT count(*) FROM kb_project_log l WHERE entry_text='合并期进展' AND " + kbVisibleProjectLog).Scan(&n))
		if n != want {
			t.Errorf("%d lines shown, want %d", n, want)
		}
	}
	shown(0)
	for range 2 {
		m.check(ensureKBSchema(m.db, m.kb.store))
		shown(1)
	}
	m.exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='other'")
	shown(0)
}
