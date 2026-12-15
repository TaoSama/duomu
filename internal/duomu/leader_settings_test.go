package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLeaderConcurrencySettingAndVersion(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const path = "/api/super/leader-mode"
	for _, stored := range []string{"{}", `{"experimental_leader_max_children":0}`} {
		if _, err := db.Exec(`INSERT INTO kv VALUES ('experimental_leader_mode',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, stored); err != nil {
			t.Fatal(err)
		}
		reviewLeaderSetup(t, sp)
		if sp.leaders.settings.MaxChildren != 6 {
			t.Fatalf("config %s offered %+v", stored, sp.leaders.settings)
		}
	}
	for _, value := range []any{0, -1, 21, 2.5, "2", nil} {
		res := call("POST", path, map[string]any{"experimental_leader_max_children": value})
		if res.Code != http.StatusUnprocessableEntity || !strings.Contains(res.Body.String(), "单任务并发上限须为 1 至 20 的整数") {
			t.Fatalf("accepted %v: %d %s", value, res.Code, res.Body)
		}
	}
	for i, limit := range []int{1, 20} {
		res := call("POST", path, leaderSettings{Enabled: true, MaxChildren: limit, Version: int64(i)})
		if res.Code != http.StatusOK {
			t.Fatalf("save %d: %d %s", limit, res.Code, res.Body)
		}
	}
	stale := call("POST", path, leaderSettings{MaxChildren: 2, Version: 1})
	var conflict struct {
		LeaderMode leaderSettings `json:"leader_mode"`
	}
	want := leaderSettings{Enabled: true, MaxChildren: 20, Version: 2}
	if stale.Code != http.StatusConflict || json.Unmarshal(stale.Body.Bytes(), &conflict) != nil || conflict.LeaderMode != want {
		t.Fatalf("stale save: %d %s", stale.Code, stale.Body)
	}
	res := call("POST", path, map[string]any{"experimental_leader_mode": false, "version": 2})
	if res.Code != http.StatusOK {
		t.Fatalf("legacy toggle: %d %s", res.Code, res.Body)
	}
	reviewLeaderSetup(t, sp)
	want.Enabled, want.Version = false, 3
	if got := sp.leaders.settings; got != want {
		t.Fatalf("saved settings = %+v, want %+v", got, want)
	}
}

func TestLeaderConcurrencyUsesPersistedRunLimit(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = "test-token"
	sp.st.Settings.WorkerKind, sp.st.Settings.WorkerAlias = "claude", ""
	reviewLeaderSetup(t, sp)
	legacy := addLeaderTreeRun(t, sp, "legacy", "")
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	human := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/super/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+sp.s.token)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	for version, limit := range []int{2, 10, 1} {
		human("leader-mode", fmt.Sprintf(`{"experimental_leader_mode":true,"experimental_leader_max_children":%d,"version":%d}`, limit, version))
		if limit != 1 {
			human("say", fmt.Sprintf(`{"text":"/goal 检查任务 %d"}`, limit))
		}
	}
	reviewLeaderSetup(t, sp)
	call := leaderTestCall(t, sp)
	if len(sp.leaders.runs) != 3 {
		t.Fatalf("expected three roots, got %d with entries %+v", len(sp.leaders.runs), sp.st.Entries)
	}
	roots := make([]leaderRun, 0, len(sp.leaders.runs))
	for _, root := range sp.leaders.runs {
		roots = append(roots, root)
	}
	for _, root := range roots {
		var limit int
		if root.ID == legacy.ID {
			if root.MaxChildren != 0 {
				t.Fatalf("legacy snapshot was rewritten: %+v", root)
			}
			limit = 6
		} else if _, err := fmt.Sscanf(root.Title, "检查任务 %d", &limit); err != nil || root.MaxChildren != limit || (limit != 2 && limit != 10) {
			t.Fatalf("root limit did not match configured value: %+v", root)
		}
		root.State, root.Pane, root.CapabilityHash = "running", "wroot:p1", hashToken(root.ID+"-secret")
		if err := sp.saveLeaderLocked(&root, nil); err != nil {
			t.Fatal(err)
		}
		for i := range limit + 1 {
			res := call(root, "/api/leader/spawn", map[string]string{"parent": root.ID, "task": "child task", "request_id": fmt.Sprint(i)})
			if i < limit && res.Code != http.StatusAccepted {
				t.Fatalf("limit %d, child %d: %d %s", limit, i+1, res.Code, res.Body)
			}
			if i == limit && (res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), fmt.Sprintf("此任务已达到 %d 个在途会话", limit))) {
				t.Fatalf("limit %d, child %d: %d %s", limit, i+1, res.Code, res.Body)
			}
		}
	}
}
