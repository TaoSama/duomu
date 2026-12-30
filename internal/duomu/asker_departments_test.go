package duomu

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
			if got := h.askerInDepartment(departmentQuestion("t1", "u1")); got != tc.want {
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
