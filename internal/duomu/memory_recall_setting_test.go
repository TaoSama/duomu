package duomu

import (
	"net/http"
	"strings"
	"testing"
)

func TestAutoMemoryRecallUpgrade(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	if sp.st.Settings.AutoMemoryRecall {
		t.Fatal("automatic recall enabled on fresh install")
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO kv(k,v) VALUES('settings', '{"quiet_chat":true}')`); err != nil {
		t.Fatal(err)
	}
	old, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !old.Settings.QuietChat || old.Settings.AutoMemoryRecall {
		t.Fatal("unexpected legacy defaults")
	}
	sp.st.Settings = old.Settings
	for _, tc := range []struct {
		settings map[string]bool
		want     bool
	}{
		{map[string]bool{"auto_memory_recall": true}, true},
		{map[string]bool{"quiet_chat": true}, true}, // Older clients omit the field.
		{map[string]bool{"auto_memory_recall": false}, false},
	} {
		res := call(http.MethodPost, "/api/super/settings", map[string]any{"settings": tc.settings})
		if res.Code != http.StatusOK {
			t.Fatalf("save: %d %s", res.Code, res.Body)
		}
		if err := sp.flushLocked(); err != nil {
			t.Fatal(err)
		}
		saved, err := loadState(db)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Settings.AutoMemoryRecall != tc.want {
			t.Fatalf("after %v want recall=%v", tc.settings, tc.want)
		}
	}
}

func TestAutoMemoryRecallDelivery(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "project", Name: "alpha", Instructions: "KEEP_RULE"}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\nSECRET_DIRECT")
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\nopalquartz SECRET_FTS")
	writeTestMemNote(t, sp, "tasks/open.md", "# Open task")
	for _, enabled := range []bool{false, true} {
		sp.st.Settings.AutoMemoryRecall = enabled
		for _, tc := range []struct {
			name, source string
			external     bool
		}{
			{"chat", "chat", false}, {"reply", "chat", false}, {"answer", "chat", false},
			{"worker", "worker", false}, {"system", "system", false}, {"timer", "timer", false},
			{"extension", extThreadPrefix + "example", true}, {"restricted", "ext:lark", true},
		} {
			e := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Cwd: "/work/alpha", Text: "opalquartz", Answer: tc.name == "answer", At: sp.now()}
			if tc.name == "reply" {
				e.Re = &Quote{Text: "quoted"}
				e.Text = "[In reply to quoted]\nopalquartz"
			}
			sp.st.Entries = append(sp.st.Entries, e)
			tr := &Trigger{ID: sp.st.nextID("t"), Source: tc.source, Thread: mainThread, Text: e.Text, Ref: e.ID, At: e.At}
			var lark larkDelivery
			if tc.name == "restricted" {
				lark.mode = larkRestricted
			}
			fresh := tc.name == "chat"
			prompt, meta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tr}, lark, fresh, 300, "", coldDeliveryTail{})
			want := enabled && !tc.external
			if (meta != nil) != want || strings.Contains(prompt, "SECRET_DIRECT") != want || strings.Contains(prompt, "SECRET_FTS") != (want && tc.source != "worker") {
				t.Fatalf("%s enabled=%v meta=%+v prompt=%s", tc.name, enabled, meta, prompt)
			}
			if strings.Contains(prompt, "KEEP_RULE") == tc.external || (fresh && !strings.Contains(prompt, "open.md")) {
				t.Fatalf("%s: unexpected standing context: %s", tc.name, prompt)
			}
			if !enabled {
				// Every keyword query synchronizes these pending notes first.
				var count int
				if err := sp.db.QueryRow("SELECT count(*) FROM search_docs WHERE kind='memory'").Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("%s ran memory sync while disabled", tc.name)
				}
			}
		}
		if hits := mustSearchScoped(t, sp, mainThread, "opalquartz", 10, searchScopeMemory, ""); len(hits.Results) != 1 {
			t.Fatalf("manual search enabled=%v: %+v", enabled, hits)
		}
	}
}
