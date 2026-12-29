package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"go/scanner"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The read registry doubles as the request matrix. Registering another read
// forces it through all five states, including the real authenticated mux.
var kbMatrixReads = []string{
	"/api/kb/overview", "/api/kb/entries", "/api/kb/entries/{id}",
	"/api/kb/entries/{id}/material", "/api/kb/entries/{id}/sources",
	"/api/kb/entries/{id}/summary", "/api/kb/entries/{id}/timeline",
	"/api/kb/search", "/api/kb/map", "/api/kb/tree", "/api/kb/trash",
	"/api/super/kb/search", "/api/super/kb/list", "/api/super/kb/show/{id}",
	"/api/super/kb/history/status", "/api/super/kb/settings", "/api/super/kb/rules",
}

// Writes have their own mutation tests. No new write returning archive data
// should silently bypass this review boundary.
var kbMatrixWrites = []string{
	"/api/kb/entries/private", "/api/kb/entries/promote", "/api/kb/entries/{id}/sources/recover",
	"/api/kb/links/exclude", "/api/kb/links/reallow", "/api/kb/merge", "/api/kb/merges/unmerge",
	"/api/kb/projects/parent", "/api/kb/sources/forget", "/api/kb/trash", "/api/kb/trash/restore",
	"/api/super/kb/history/plan", "/api/super/kb/history/resume", "/api/super/kb/history/stop",
	"/api/super/kb/machine", "/api/super/kb/model", "/api/super/kb/model/retry",
	"/api/super/kb/note", "/api/super/kb/recovery", "/api/super/kb/retry",
	"/api/super/kb/rules", "/api/super/kb/settings",
}

func TestKBVisibilityRouteInventory(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte("/kb/")) {
			continue
		}
		var scan scanner.Scanner
		scan.Init(token.NewFileSet().AddFile(name, -1, len(b)), b, nil, 0)
		for {
			_, tok, lit := scan.Scan()
			if tok == token.EOF {
				break
			}
			if tok != token.STRING {
				continue
			}
			s, err := strconv.Unquote(lit)
			if err != nil {
				t.Fatal(err)
			}
			method, path, found := strings.Cut(s, " ")
			if !found || (!strings.HasPrefix(path, "/api/kb/") && !strings.HasPrefix(path, "/api/super/kb/")) {
				continue
			}
			if (method != "GET" || !slices.Contains(kbMatrixReads, path)) && (method != "POST" || !slices.Contains(kbMatrixWrites, path)) {
				t.Errorf("%s: register and exercise new KB route %q", name, s)
			}
			seen[s] = true
		}
	}
	for method, routes := range map[string][]string{"GET": kbMatrixReads, "POST": kbMatrixWrites} {
		for _, path := range routes {
			if !seen[method+" "+path] {
				t.Errorf("stale KB route %s %s", method, path)
			}
		}
	}
}

const (
	matrixRef     = "hiddenRoom75839"
	matrixName    = "研发群HiddenName291"
	matrixBody    = "matrixneedle HiddenBody825"
	matrixLog     = "matrixneedle HiddenLog387"
	matrixWhy     = "HiddenWhy872"
	matrixTopic   = "HiddenTitle593"
	matrixAlias   = "HiddenAlias027"
	matrixVisible = "StillVisible285"
)

type kbMatrix struct {
	kbRepairFixture
	hub           *httptest.Server
	raw, promoted string
}

func newKBMatrix(t *testing.T, all bool) kbMatrix {
	t.Helper()
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	f := kbRepairFixture{t, sp}
	sp.mu.Lock()
	sp.st.Workers["external"] = &Worker{Name: "external", PaneID: "outside", Thread: "ext:larkx:fixture"}
	sp.st.Workers["local"] = &Worker{Name: "local", PaneID: "inside", Thread: "chat:main"}
	sp.mu.Unlock()
	hub := httptest.NewServer(kbTokenMux(sp))
	t.Cleanup(hub.Close)
	ev := kbEvent{Source: "ext:larkx", Ref: matrixRef, ChatName: matrixName, MsgID: "m1", ChatKind: "dm", Text: matrixBody}
	f.check(sp.kb.ingest.enqueue(ev))
	f.check(sp.kb.ingest.drainDue(context.Background(), 10))
	raw := kbObjectIDFor(ev)
	store := &kbObjectStore{db: sp.db}
	obj, err := store.get(raw)
	f.check(err)
	f.check(sp.kb.store.writeText(summaryPathFor(obj), matrixBody))
	promoted, err := sp.kb.correct().promoteObject(raw, kbKindTopic, "晋升测试")
	f.check(err)
	// Older promotions embedded the original room identifier in both the
	// object ID and its path. No response may expose that empty shell.
	seedKBNode(t, sp, "topic-"+raw+"-old", kbKindTopic, "历史晋升")
	seedKBLink(t, sp, "topic-"+raw+"-old", raw, kbDerivedLinkRelation)
	seedKBNode(t, sp, "open", kbKindChat, "正常会话")
	seedKBNode(t, sp, "profile", kbKindPerson, "正常人物")
	seedKBNode(t, sp, "proj", kbKindProject, "正常项目")
	for _, id := range []string{"profile", "proj"} {
		seedKBLink(t, sp, id, raw, kbDerivedLinkRelation)
		seedKBLink(t, sp, id, "open", kbDerivedLinkRelation)
	}
	f.check(sp.kb.ingest.writePersonSummary("profile"))
	f.exec("INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at) VALUES('proj',?,?,'h',?,1),('proj','open','live','o',?,2)", raw, matrixName, matrixLog, matrixVisible)
	proj, err := store.get("proj")
	f.check(err)
	f.check(sp.kb.store.writeText(summaryPathFor(proj), matrixLog))
	f.check(upsertSearchDoc(sp.db, searchDoc{DocID: "kb:project:proj", Kind: searchKindKB, Title: proj.Title, Body: matrixLog, TS: 1, RouteJSON: kbRouteJSON(proj, kbEvent{})}.withHash()))
	f.check(saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: "proj", Goal: matrixLog}))
	title := "正常主题"
	if all {
		title = matrixTopic
	}
	seedKBNode(t, sp, "edition", kbKindTopic, title)
	seedKBLink(t, sp, "edition", raw, kbDerivedLinkRelation)
	pts := []kbStoredTopicPoint{{ID: "p1", Kind: "fact", Text: matrixBody, Why: matrixWhy, Path: []string{matrixLog}, Sources: []kbMapSourceRef{{ID: raw, Kind: kbKindChat}}}}
	meta := kbEntityMeta{ObjectID: "edition", Note: matrixWhy, NextPointSeq: 3}
	if all {
		meta.Aliases = []string{matrixAlias}
	} else {
		seedKBLink(t, sp, "edition", "open", kbDerivedLinkRelation)
		pts = append(pts, kbStoredTopicPoint{ID: "p2", Kind: "fact", Text: matrixVisible, Sources: []kbMapSourceRef{{ID: "open", Kind: kbKindChat}}})
	}
	topic, err := store.get("edition")
	f.check(err)
	tx, err := sp.db.Begin()
	f.check(err)
	defer tx.Rollback()
	_, err = saveKBTopicPointsTx(context.Background(), tx, topic, pts, matrixWhy, sp.kb.clock().Unix())
	f.check(err)
	f.check(saveKBEntityMetaTx(tx, meta))
	f.check(tx.Commit())
	return kbMatrix{f, hub, raw, promoted.ID}
}

func (m kbMatrix) request(method, path, pane, body string) (int, string) {
	m.Helper()
	req, err := http.NewRequest(method, m.hub.URL+path, strings.NewReader(body))
	m.check(err)
	req.Header.Set("Authorization", "Bearer test-tok")
	req.Header.Set("Content-Type", "application/json")
	if pane != "" {
		req.Header.Set(watchPaneHeader, pane)
	}
	resp, err := m.hub.Client().Do(req)
	m.check(err)
	data, err := io.ReadAll(resp.Body)
	m.check(resp.Body.Close())
	m.check(err)
	return resp.StatusCode, string(data)
}

func (m kbMatrix) trash(restore bool) {
	m.Helper()
	path := "/api/kb/trash"
	if restore {
		path += "/restore"
	}
	b, err := json.Marshal(map[string]string{"object_id": m.raw})
	m.check(err)
	status, result := m.request("POST", path, "", string(b))
	if status != http.StatusOK {
		m.Fatalf("%s: %d %s", path, status, result)
	}
}

func TestKBVisibilityHTTPMatrix(t *testing.T) {
	for _, state := range []string{"partial", "all", "sensitive", "expired", "restored"} {
		t.Run(state, func(t *testing.T) {
			m := newKBMatrix(t, state == "all")
			switch state {
			case "sensitive", "expired":
				field := "sensitive"
				if state == "expired" {
					field = "expire_at"
				}
				m.exec("UPDATE kb_objects SET "+field+"=1 WHERE object_id IN (?,'edition')", m.raw)
				m.check(m.kb.store.writeText(kbNotePath("edition"), matrixWhy))
			default:
				m.trash(false)
				if state == "restored" {
					m.trash(true)
				}
			}
			m.checkInputs(state)
			for _, route := range kbMatrixReads {
				ids := []string{""}
				if strings.Contains(route, "{id}") {
					ids = []string{"open", m.raw, m.promoted, "topic-" + m.raw + "-old", "edition", "profile", "proj"}
				}
				panes := []string{""}
				if strings.HasPrefix(route, "/api/super/kb/") && !strings.HasSuffix(route, "/settings") && !strings.HasSuffix(route, "/rules") {
					panes = []string{"inside", "outside"}
				}
				for _, pane := range panes {
					for _, id := range ids {
						m.checkRead(state, route, id, pane)
					}
				}
			}
		})
	}
}

func (m kbMatrix) noHiddenText(label, result string) {
	m.Helper()
	for _, marker := range []string{matrixRef, matrixName, "HiddenBody825", "HiddenLog387", matrixWhy, matrixTopic, matrixAlias} {
		if strings.Contains(result, marker) {
			m.Errorf("leak %s: %s", label, marker)
		}
	}
}

// Background generations must obey the same boundaries as the HTTP views.
func (m kbMatrix) checkInputs(state string) {
	m.Helper()
	inputs := map[string]string{}
	project, err := (&kbObjectStore{db: m.db}).get("proj")
	m.check(err)
	for _, repair := range []bool{false, true} {
		_, prompt, _, err := m.kb.ingest.renderTopicInput(project, repair)
		m.check(err)
		inputs["distill repair="+strconv.FormatBool(repair)] = prompt
	}
	payload, err := m.kb.ingest.buildProjectRefreshInput(m.db, project.ID)
	m.check(err)
	raw, err := json.Marshal(payload.Input)
	m.check(err)
	inputs["refresh"] = string(raw)
	for label, input := range inputs {
		if !strings.Contains(input, matrixVisible) {
			m.Errorf("%s lost visible project log", label)
		}
		if state == "restored" {
			if !strings.Contains(input, "HiddenLog387") {
				m.Errorf("%s did not recover project log", label)
			}
		} else {
			m.noHiddenText(label, input)
		}
	}
}

func (m kbMatrix) checkRead(state, route, id, pane string) {
	m.Helper()
	path := strings.Replace(route, "{id}", id, 1)
	if strings.HasSuffix(route, "/search") {
		path += "?q=matrixneedle"
	}
	code, result := m.request("GET", path, pane, "")
	visibleControl := (id == "open" && pane != "outside" && !strings.HasSuffix(route, "/timeline")) || (id == "proj" && strings.HasSuffix(route, "/timeline"))
	if code != http.StatusOK && (visibleControl || id == "" || (code != http.StatusNotFound && code != http.StatusForbidden)) {
		m.Errorf("%s %s: %d %s", path, pane, code, result)
		return
	}
	if route == "/api/kb/trash" {
		want := state == "partial" || state == "all"
		if strings.Contains(result, m.raw) != want {
			m.Errorf("human recovery list: %s", result)
		}
		return
	}
	if pane != "" && code == http.StatusOK && !strings.HasSuffix(route, "/status") && !strings.Contains(result, `"external":`+strconv.FormatBool(pane == "outside")) {
		m.Errorf("wrong agent scope %s %s: %s", path, pane, result)
	}
	if state != "restored" || pane == "outside" {
		m.noHiddenText(path+" "+pane, result)
	}
	if (state == "partial" || state == "restored") && (route == "/api/kb/map" || (id == "proj" && strings.HasSuffix(path, "/timeline"))) && !strings.Contains(result, matrixVisible) {
		m.Errorf("lost visible contribution %s: %s", path, result)
	}
	if state != "restored" || pane == "outside" {
		return
	}
	var want string
	switch {
	case id == m.raw && strings.HasSuffix(path, "/material"), route == "/api/kb/map", strings.HasSuffix(route, "/search"):
		want = "HiddenBody825"
	case id == "proj" && strings.HasSuffix(path, "/timeline"):
		want = "HiddenLog387"
	case id == m.promoted && (route == "/api/super/kb/show/{id}" || route == "/api/kb/entries/{id}"):
		want = matrixRef
	}
	if want != "" && !strings.Contains(result, want) {
		m.Errorf("restore failed %s: %s", path, result)
	}
}
