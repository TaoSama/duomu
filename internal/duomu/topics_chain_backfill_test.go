package duomu

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// Explicit topic replies must stop backfilling at removed or non-talk
// ancestors instead of crossing them to tag earlier untagged SQLite history.
func TestTopicsReplyBackfillStopsAtRemovedOrNonTalkAncestor(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	readDBEntry := func(id string) Entry {
		t.Helper()
		var raw string
		if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatalf("read SQLite entry %s: %v", id, err)
		}
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	postReply := func(reID, topic, text string) string {
		t.Helper()
		rec := call("POST", "/api/super/reply", map[string]any{
			"re":    reID,
			"topic": topic,
			"text":  text,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("reply re=%s topic=%s: status %d %s", reID, topic, rec.Code, rec.Body)
		}
		var ack struct {
			Entry string `json:"entry"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
			t.Fatal(err)
		}
		if ack.Entry == "" {
			t.Fatalf("reply re=%s missing entry id: %s", reID, rec.Body)
		}
		return ack.Entry
	}

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		// Chain 1: e1[""] <- e2[user, Removed=true, ""] <- e3[user, ""]
		{ID: "e1", Role: "collie", Thread: mainThread, Text: "earlier-history"},
		{ID: "e2", Role: "user", Thread: mainThread, Text: "removed-middle", Removed: true, Re: &Quote{Entry: "e1", Who: "Collie"}},
		{ID: "e3", Role: "user", Thread: mainThread, Text: "later-reply", Re: &Quote{Entry: "e2", Who: "你"}},
		// Chain 2: e11[""] <- e12[event, ""] <- e13[user, ""]
		{ID: "e11", Role: "collie", Thread: mainThread, Text: "earlier-before-event"},
		{ID: "e12", Role: "event", Thread: mainThread, Text: "status-event", Re: &Quote{Entry: "e11", Who: "Collie"}},
		{ID: "e13", Role: "user", Thread: mainThread, Text: "after-event", Re: &Quote{Entry: "e12", Who: "Collie"}},
	}
	sp.st.Seq = 20
	sp.dirty = true
	sp.mu.Unlock()
	pushFillers(sp, keepEntries+10, 0) // roll e1..e13 out of memory into SQLite

	sp.mu.Lock()
	for _, id := range []string{"e1", "e2", "e3", "e11", "e12", "e13"} {
		if _, idx := sp.entryLocked(id); idx >= 0 {
			sp.mu.Unlock()
			t.Fatalf("expected %s trimmed out of memory, still at idx %d", id, idx)
		}
	}
	sp.mu.Unlock()

	alphaID := postReply("e3", "Alpha", "显式回复跨撤回边界")
	if db1 := readDBEntry("e1"); db1.Topic != "" {
		t.Fatalf("SQLite e1 was backfilled across removed e2: %+v", db1)
	}
	if db2 := readDBEntry("e2"); !db2.Removed || db2.Topic != "" {
		t.Fatalf("SQLite removed e2 mutated: %+v", db2)
	}
	if db3 := readDBEntry("e3"); db3.Topic != "Alpha" {
		t.Fatalf("SQLite e3 = %+v, want topic=Alpha", db3)
	}
	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, []string{"e3", alphaID}) {
		t.Fatalf("Alpha GET = %v, want [e3 %s]", got, alphaID)
	}

	betaID := postReply("e13", "Beta", "显式回复跨事件边界")
	if db11 := readDBEntry("e11"); db11.Topic != "" {
		t.Fatalf("SQLite e11 was backfilled across non-talk event e12: %+v", db11)
	}
	if db12 := readDBEntry("e12"); db12.Topic != "" {
		t.Fatalf("SQLite event e12 mutated: %+v", db12)
	}
	if db13 := readDBEntry("e13"); db13.Topic != "Beta" {
		t.Fatalf("SQLite e13 = %+v, want topic=Beta", db13)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{"e13", betaID}) {
		t.Fatalf("Beta GET = %v, want [e13 %s]", got, betaID)
	}
}
