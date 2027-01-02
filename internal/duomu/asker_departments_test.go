package duomu

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func storeAskerDepartments(t *testing.T, db *sql.DB, key string, ids ...string) {
	t.Helper()
	l := askerDepartmentList{At: time.Now()}
	for _, id := range ids {
		l.Departments = append(l.Departments, askerDepartment{ID: id, Name: "示例部门 " + id})
	}
	if err := kbPutKV(db, key, l); err != nil {
		t.Fatal(err)
	}
}

func TestAskerInDepartmentNeedsAGoodList(t *testing.T) {
	good := `{"at":"2026-12-30T00:00:00Z","departments":[{"id":"1001","name":"示例部门"}]}`
	for name, tc := range map[string]struct {
		list string
		want bool
	}{
		"good":          {good, true},
		"none":          {"", false},
		"empty":         {`{"at":"2026-12-30T00:00:00Z","departments":[]}`, false},
		"broken":        {good[:len(good)-3], false},
		"another shape": {`["1001"]`, false},
		"one bad id":    {`{"at":"2026-12-30T00:00:00Z","departments":[{"id":"1001","name":"示例部门"},{"id":"01002","name":"示例部门"}]}`, false},
		"id twice":      {`{"at":"2026-12-30T00:00:00Z","departments":[{"id":"1001","name":"甲"},{"id":"1001","name":"乙"}]}`, false},
		"name twice":    {`{"at":"2026-12-30T00:00:00Z","departments":[{"id":"1001","name":"甲"},{"id":"1002","name":"甲"}]}`, false},
		"spaces":        {`{"at":"2026-12-30T00:00:00Z","departments":[{"id":"1001","name":"示例部门 "}]}`, false},
		"no date":       {`{"departments":[{"id":"1001","name":"示例部门"}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, asked := departmentHost(t, func(string) (bool, error) { return true, nil })
			if _, err := h.sp.db.Exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsKey); err != nil {
				t.Fatal(err)
			}
			if tc.list != "" {
				if _, err := h.sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?)`, askerDepartmentsKey, tc.list); err != nil {
					t.Fatal(err)
				}
			}
			if got := askerInside(h, departmentQuestion("t1", "u1")); got != tc.want {
				t.Errorf("allowed = %v", got)
			}
			if (len(asked) == 1) != tc.want {
				t.Errorf("asked %d times", len(asked))
			}
			view, err := h.s.askerDepartmentsView(t.Context())
			if err != nil || (view.Problem == "") != tc.want || (view.Count == 1 && view.At != nil) != tc.want {
				t.Errorf("view = %+v, %v", view, err)
			}
		})
	}
}

func TestAskerDepartmentsChangeOnlyWhenTheOwnerConfirms(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.s.token = "master"
	sp.s.auths = newAuth(sp.db, "master")
	code, _ := sp.s.auths.newCode("machine")
	_, nodeToken, err := sp.s.auths.redeem(code, "machine", "另一台", "linux")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sp.s.askerDepartmentsRoutes(mux)
	call := func(method, path, body string, node bool) (*httptest.ResponseRecorder, askerDepartmentsView) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+sp.s.token)
		if node {
			req.Header.Set("Authorization", "Bearer "+nodeToken)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var view askerDepartmentsView
		if rec.Code == http.StatusOK && !node {
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return rec, view
	}
	storeAskerDepartments(t, sp.db, askerDepartmentsKey, "1001", "1002")
	rec, _ := call("POST", askerDepartmentsPath+"/proposal", `{"departments":[{"id":"1001","name":"示例部门 1001"},{"id":"1002","name":"丙"}]}`, true)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"added":1,"count":2,"removed":1}` {
		t.Fatalf("proposal from another computer: %d %s", rec.Code, rec.Body)
	}
	// An agent that passes the outer gate still isn't the owner.
	agent := httptest.NewRequest("POST", askerDepartmentsPath, strings.NewReader(`{}`))
	agent.Header.Set("Authorization", "Bearer "+nodeToken)
	rec = httptest.NewRecorder()
	if sp.s.confirmAskerDepartments(rec, agent); rec.Code != http.StatusForbidden {
		t.Errorf("an agent confirmed: %d", rec.Code)
	}
	for _, method := range []string{"GET", "POST"} {
		if rec, _ := call(method, askerDepartmentsPath, `{}`, true); rec.Code != http.StatusForbidden {
			t.Errorf("%s from another computer: %d", method, rec.Code)
		}
	}
	current, err := loadAskerDepartments(t.Context(), sp.db, askerDepartmentsKey)
	if err != nil || strings.Join(current.names(), ",") != "示例部门 1001,示例部门 1002" {
		t.Fatalf("a proposal changed the list: %+v, %v", current, err)
	}
	_, view := call("GET", askerDepartmentsPath, "", false)
	if p := view.Proposed; view.Count != 2 || p == nil || strings.Join(p.Added, " ") != "丙" || strings.Join(p.Removed, " ") != "示例部门 1002" {
		t.Fatalf("view = %+v", view)
	}
	seen := view.Proposed.Digest
	for _, body := range []string{`{}`, `{"digest":"x"}`} {
		if rec, _ := call("POST", askerDepartmentsPath, body, false); rec.Code != http.StatusConflict {
			t.Errorf("confirmed %s: %d", body, rec.Code)
		}
	}
	call("POST", askerDepartmentsPath+"/proposal", `{"departments":[{"id":"1004","name":"丁"}]}`, true)
	if rec, _ := call("POST", askerDepartmentsPath, `{"digest":"`+seen+`"}`, false); rec.Code != http.StatusConflict {
		t.Errorf("confirmed a list that changed after it was shown: %d", rec.Code)
	}
	_, view = call("GET", askerDepartmentsPath, "", false)
	if rec, view = call("POST", askerDepartmentsPath, `{"digest":"`+view.Proposed.Digest+`"}`, false); rec.Code != http.StatusOK || view.Count != 1 || view.Proposed != nil {
		t.Errorf("confirmed: %d %+v", rec.Code, view)
	}
	for _, body := range []string{`{}`, `{"departments":[{"id":"0","name":"甲"}]}`, `{"departments":[{"id":"1001","name":""}]}`} {
		if rec, _ := call("POST", askerDepartmentsPath+"/proposal", body, false); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
}

// Whatever the order, a list is either the confirmed one or still waits.
func TestAskerDepartmentsProposedDuringAConfirmation(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.s.token = "master"
	sp.s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	sp.s.askerDepartmentsRoutes(mux)
	post := func(path, body string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+sp.s.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	proposal := func(name string) string { return `{"departments":[{"id":"1001","name":"` + name + `"}]}` }
	for range 50 {
		if code := post(askerDepartmentsPath+"/proposal", proposal("甲")); code != http.StatusOK {
			t.Fatal(code)
		}
		view, err := sp.s.askerDepartmentsView(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var confirmed, proposed int
		start := make(chan struct{})
		wg.Go(func() { <-start; confirmed = post(askerDepartmentsPath, `{"digest":"`+view.Proposed.Digest+`"}`) })
		wg.Go(func() { <-start; proposed = post(askerDepartmentsPath+"/proposal", proposal("乙")) })
		close(start)
		wg.Wait()
		if proposed != http.StatusOK || confirmed != http.StatusOK && confirmed != http.StatusConflict {
			t.Fatalf("proposed %d, confirmed %d", proposed, confirmed)
		}
		waiting, err := loadAskerDepartments(t.Context(), sp.db, askerDepartmentsProposedKey)
		if err != nil || strings.Join(waiting.names(), ",") != "乙" {
			t.Fatalf("the newer proposal is gone: %+v, %v (confirmed %d)", waiting, err, confirmed)
		}
	}
}

// A proposal must not slip in between reading the list and removing it.
func TestAskerDepartmentsProposalWaitsForAConfirmation(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.mu.Lock()
	saved := make(chan error, 1)
	go func() {
		saved <- sp.s.saveAskerDepartmentsProposal(askerDepartmentList{At: time.Now(), Departments: []askerDepartment{{ID: "1001", Name: "乙"}}})
	}()
	select {
	case err := <-saved:
		sp.mu.Unlock()
		t.Fatalf("saved while a confirmation held the lists: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	sp.mu.Unlock()
	if err := <-saved; err != nil {
		t.Error(err)
	}
}

func TestParseAskerDepartments(t *testing.T) {
	l := parseAskerDepartments("1001 示例部门-一组\n\n 1002  示例 部门 \r\n")
	if err := l.check(); err != nil || len(l.Departments) != 2 || l.Departments[1] != (askerDepartment{"1002", "示例 部门"}) {
		t.Errorf("%+v, %v", l, err)
	}
	for _, bad := range []string{"", "示例部门", "1001", "1001 甲\n1001 乙", "1001 甲\n1002 甲"} {
		if parseAskerDepartments(bad).check() == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// A standby starts from a copy of the database.
func TestAskerDepartmentsTravelWithTheDatabase(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	storeAskerDepartments(t, sp.db, askerDepartmentsKey, "1001")
	m := &haManager{db: sp.db, dataDir: t.TempDir()}
	b, err := m.buildConsistentDBSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(askerDepartmentsKey)) || !bytes.Contains(b, []byte(`"1001"`)) {
		t.Error("the cold backup has no list")
	}
}

func TestAskerDepartmentsOwnerDirectEdit(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.s.token = "master"
	sp.s.auths = newAuth(sp.db, "master")
	code, _ := sp.s.auths.newCode("machine")
	_, nodeToken, err := sp.s.auths.redeem(code, "machine", "另一台", "linux")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sp.s.askerDepartmentsRoutes(mux)
	call := func(method, body, tok string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, askerDepartmentsPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}

	// Empty state returns empty slice and empty digest.
	rec, view := call("GET", "", sp.s.token)
	if rec.Code != http.StatusOK || view["problem"] != "none" {
		t.Fatalf("initial GET: %d %v", rec.Code, view)
	}
	if deps, ok := view["departments"].([]any); !ok || len(deps) != 0 {
		t.Fatalf("initial departments = %#v", view["departments"])
	}

	// Direct save from empty state trims, deduplicates and sorts.
	rec, view = call("POST", `{"digest":"","departments":[" 示例组织 / 部门乙 ","","示例组织 / 部门甲","示例组织 / 部门乙"]}`, sp.s.token)
	if rec.Code != http.StatusOK || view["count"] != float64(2) || view["problem"] != nil {
		t.Fatalf("first direct save: %d %v", rec.Code, view)
	}
	firstDigest, _ := view["digest"].(string)
	firstAt, _ := view["at"].(string)
	if firstDigest == "" || firstAt == "" {
		t.Fatalf("missing digest/at: %v", view)
	}

	// No-op save with same normalized list does not rewrite timestamp or digest.
	rec, same := call("POST", `{"digest":"`+firstDigest+`","departments":["示例组织 / 部门乙","示例组织 / 部门甲"]}`, sp.s.token)
	if rec.Code != http.StatusOK || same["digest"] != firstDigest || same["at"] != firstAt {
		t.Fatalf("no-op save rewrote list: %d %v (was %s %s)", rec.Code, same, firstDigest, firstAt)
	}

	// Stale digest returns 409 conflict.
	rec, conflict := call("POST", `{"digest":"stale","departments":["示例组织 / 部门甲"]}`, sp.s.token)
	if rec.Code != http.StatusConflict || conflict["code"] != "changed" {
		t.Fatalf("stale digest: %d %v", rec.Code, conflict)
	}

	// Existing numeric IDs are preserved when editing alongside new plain names.
	storeAskerDepartments(t, sp.db, askerDepartmentsKey, "1001", "1002")
	_, view = call("GET", "", sp.s.token)
	curDigest, _ := view["digest"].(string)
	rec, view = call("POST", `{"digest":"`+curDigest+`","departments":["示例部门 1001","示例组织 / 新部门"]}`, sp.s.token)
	if rec.Code != http.StatusOK || view["count"] != float64(2) {
		t.Fatalf("edit keeping id: %d %v", rec.Code, view)
	}
	stored, err := loadAskerDepartments(t.Context(), sp.db, askerDepartmentsKey)
	if err != nil || len(stored.Departments) != 2 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	idByName := map[string]string{}
	for _, d := range stored.Departments {
		idByName[d.Name] = d.ID
	}
	if idByName["示例部门 1001"] != "1001" || idByName["示例组织 / 新部门"] != "" {
		t.Errorf("ids = %v", idByName)
	}

	// Invalid lists return 422 with localized-friendly codes.
	curDigest, _ = view["digest"].(string)
	for _, tc := range []struct {
		body, code string
	}{
		{`{"digest":"` + curDigest + `","departments":[]}`, "empty_departments"},
		{`{"digest":"` + curDigest + `","departments":["   "]}`, "empty_departments"},
		{`{"digest":"` + curDigest + `","departments":["` + strings.Repeat("甲", askerDepartmentNameRunes+1) + `"]}`, "department_name_invalid"},
		{`{"digest":"` + curDigest + `","departments":["甲\u0007乙"]}`, "department_name_invalid"},
	} {
		rec, errBody := call("POST", tc.body, sp.s.token)
		if rec.Code != http.StatusUnprocessableEntity || errBody["code"] != tc.code {
			t.Errorf("body %s -> %d %v, want 422 %s", tc.body, rec.Code, errBody, tc.code)
		}
	}

	// Non-owner node token cannot directly edit departments.
	if rec, _ := call("POST", `{"digest":"`+curDigest+`","departments":["示例部门 1001"]}`, nodeToken); rec.Code != http.StatusForbidden {
		t.Errorf("node direct edit = %d, want 403", rec.Code)
	}
}
