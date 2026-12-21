package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestKBMapRetriesPartialRemotePortraits(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kb_objects(object_id,kind,path,title,updated_at) VALUES
		('topic-fixture',?,'topics/fixture','Topic',unixepoch()),('chat-fixture',?,'chats/fixture','Chat',unixepoch())`, kbKindTopic, kbKindChat)
	exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,sources_json,created_at,updated_at)
		VALUES('topic-fixture','point','[]','fact','Fixture point','[{"kind":"chat","id":"chat-fixture"}]',unixepoch(),unixepoch())`)
	exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES('chat-fixture','ext:larkx','fixture-chat','fixture-message',unixepoch(),unixepoch())`)

	const avatar = "https://example.com/avatar.png"
	var reads atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var lookups []kbSourceLookup
		if !decode(w, r, &lookups) {
			return
		}
		if len(lookups) != 1 || !lookups[0].Portrait {
			t.Errorf("unexpected source lookups: %+v", lookups)
			http.Error(w, "unexpected source lookups", http.StatusBadRequest)
			return
		}
		if reads.Add(1) == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		lookup := lookups[0]
		writeJSON(w, http.StatusOK, []kbSourceView{{
			Source: lookup.Source, Ref: lookup.Ref, Locator: lookup.Locator,
			Conv: &kbSourceConv{Kind: "group", Avatar: avatar},
		}})
	}))
	defer hub.Close()
	grant := "fixture"
	sp.s.kbRemoteSources = &kbRemoteSources{node: nodeConfig{Hub: hub.URL}}
	sp.s.kbRemoteSources.grant.Store(&grant)

	for i, want := range []string{"", avatar} {
		rec := call(http.MethodGet, "/api/kb/map", nil)
		var out struct {
			Partial bool         `json:"partial"`
			Topics  []kbMapTopic `json:"topics"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK ||
			out.Partial != (i == 0) || len(out.Topics) != 1 || len(out.Topics[0].Points) != 1 ||
			len(out.Topics[0].Links) != 1 || out.Topics[0].Links[0].Portrait.Avatar != want {
			t.Errorf("map request %d: status %d, body %s, decode error %v", i+1, rec.Code, rec.Body, err)
		}
	}
	if reads.Load() != 2 {
		t.Fatalf("portrait lookups = %d, want 2", reads.Load())
	}
}
