package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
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
	"/api/super/kb/group", "/api/super/kb/group/inspect", "/api/super/kb/group/search", "/api/super/kb/group/read",
}

// kbRoutePatterns finds every route registration in the parsed files, through
// Handle, HandleFunc and local wrappers around them, and folds string constants.
// A pattern it cannot read is reported: it might be an unregistered KB route.
func kbRoutePatterns(fs *token.FileSet, files []*ast.File) (patterns map[string]token.Position, problems []string) {
	consts := map[string]ast.Expr{}
	for _, f := range files {
		for _, decl := range f.Decls {
			if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, spec := range g.Specs {
					v := spec.(*ast.ValueSpec)
					for i, name := range v.Names {
						if i < len(v.Values) {
							consts[name.Name] = v.Values[i]
						}
					}
				}
			}
		}
	}
	var fold func(ast.Expr) (string, bool)
	fold = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(x.Value)
			return s, err == nil && x.Kind == token.STRING
		case *ast.ParenExpr:
			return fold(x.X)
		case *ast.Ident:
			if v, ok := consts[x.Name]; ok {
				return fold(v)
			}
		case *ast.BinaryExpr:
			l, okL := fold(x.X)
			r, okR := fold(x.Y)
			return l + r, okL && okR && x.Op == token.ADD
		}
		return "", false
	}
	callee := func(c *ast.CallExpr) string {
		switch x := c.Fun.(type) {
		case *ast.Ident:
			return x.Name
		case *ast.SelectorExpr:
			return x.Sel.Name
		}
		return ""
	}
	patterns = map[string]token.Position{}
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			registers := map[string]bool{"Handle": true, "HandleFunc": true}
			forwarded := map[ast.Expr]bool{}
			// A wrapper names its first parameter and passes it on unchanged.
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					return true
				}
				lit, ok := as.Rhs[0].(*ast.FuncLit)
				name, named := as.Lhs[0].(*ast.Ident)
				if !ok || !named || len(lit.Type.Params.List) == 0 || len(lit.Type.Params.List[0].Names) == 0 {
					return true
				}
				param := lit.Type.Params.List[0].Names[0].Name
				ast.Inspect(lit.Body, func(n ast.Node) bool {
					if c, ok := n.(*ast.CallExpr); ok && registers[callee(c)] && len(c.Args) > 0 {
						if arg, ok := c.Args[0].(*ast.Ident); ok && arg.Name == param {
							registers[name.Name], forwarded[c.Args[0]] = true, true
						}
					}
					return true
				})
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok || !registers[callee(c)] || len(c.Args) < 2 || forwarded[c.Args[0]] {
					return true
				}
				pos := fs.Position(c.Pos())
				if pattern, ok := fold(c.Args[0]); ok {
					patterns[pattern] = pos
				} else {
					problems = append(problems, fmt.Sprintf("%s: %s: route pattern must be a constant string", pos, fn.Name.Name))
				}
				return true
			})
		}
	}
	return patterns, problems
}

// kbRouteProblems lists routes that expose the archive without a visibility
// check: unknown ones, and any without an explicit method.
func kbRouteProblems(fs *token.FileSet, files []*ast.File) (seen map[string]bool, problems []string) {
	patterns, problems := kbRoutePatterns(fs, files)
	seen = map[string]bool{}
	for pattern, pos := range patterns {
		method, path, found := strings.Cut(pattern, " ")
		if !found {
			method, path = "", pattern
		}
		path = strings.TrimSpace(path)
		if i := strings.Index(path, "/"); i > 0 {
			path = path[i:] // A pattern may name a host.
		}
		kb := false
		for _, root := range []string{"/api/kb", "/api/super/kb"} {
			kb = kb || path == root || strings.HasPrefix(path, root+"/")
		}
		if !kb {
			continue
		}
		_, write := kbWriteChecks[path]
		if (method != "GET" || !slices.Contains(kbMatrixReads, path)) && (method != "POST" || !write) {
			problems = append(problems, fmt.Sprintf("%s: register and exercise new KB route %q", pos, pattern))
		}
		seen[method+" "+path] = true
	}
	return seen, problems
}

func kbParseSources(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fs := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return fs, files
}

func TestKBVisibilityRouteInventory(t *testing.T) {
	seen, problems := kbRouteProblems(kbParseSources(t))
	for _, p := range problems {
		t.Error(p)
	}
	if len(kbWriteChecks) != 24 {
		t.Errorf("KB has %d write routes, update the reviewed count", len(kbWriteChecks))
	}
	for _, path := range kbMatrixReads {
		if !seen["GET "+path] {
			t.Errorf("stale KB route GET %s", path)
		}
	}
	for path := range kbWriteChecks {
		if !seen["POST "+path] {
			t.Errorf("stale KB route POST %s", path)
		}
	}
}

func TestKBVisibilityRouteInventoryRejectsHiddenRoutes(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"unregistered write": {`mux.Handle("POST /api/kb/new", h)`, 1},
		"unregistered read":  {`mux.HandleFunc("GET /api/super/kb/new", h)`, 1},
		"without method":     {`mux.Handle("/api/kb/entries", h)`, 1},
		"whole subtree":      {`mux.Handle("/api/super/kb/", h)`, 1},
		"other method":       {`mux.Handle("DELETE /api/kb/trash", h)`, 1},
		"named host":         {`mux.Handle("GET example.com/api/kb/new", h)`, 1},
		"joined constants":   {`mux.Handle("POST "+root+"/new", h)`, 1},
		"runtime value":      {`mux.Handle("GET "+p, h)`, 1},
		"range over routes":  {`for _, r := range routes { mux.Handle(r, h) }`, 1},
		"wrapper":            {`api := func(p string, h any) { mux.Handle(p, h) }; api("POST /api/kb/new", h)`, 1},
		"wrapper runtime":    {`api := func(p string, h any) { mux.Handle(p, h) }; api("POST "+p, h)`, 1},
		"registered":         {`api := func(p string, h any) { mux.Handle(p, h) }; api("POST /api/kb/trash", h)`, 0},
		"unrelated":          {`mux.Handle("/direct/", h)`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fs := token.NewFileSet()
			f, err := parser.ParseFile(fs, "probe.go", "package p\nconst root = \"/api/kb\"\nfunc probe() { "+tc.body+" }", 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, problems := kbRouteProblems(fs, []*ast.File{f}); len(problems) != tc.want {
				t.Errorf("got %v, want %d problem(s)", problems, tc.want)
			}
		})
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
	f.check(store.addProvenance("topic-"+raw+"-old", ev.Source, ev.Ref, ev.MsgID, 1))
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
					ids = []string{"open", m.raw, m.promoted, m.oldPromotion(), "edition", "profile", "proj"}
				}
				panes := []string{""}
				if strings.HasPrefix(route, "/api/super/kb/") && !strings.HasSuffix(route, "/settings") && !strings.HasSuffix(route, "/rules") && !strings.HasSuffix(route, "/group") && !strings.HasSuffix(route, "/group/inspect") {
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
	if route == kbGroupSearchPath || route == kbGroupReadPath { // nobody's question is being answered here
		m.noHiddenText(path+" "+pane, result)
		if strings.Contains(result, `"title"`) {
			m.Errorf("%s %s: %s", path, pane, result)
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

// TestKBGroupInspectAccessAndVisibility exercises GET /api/super/kb/group/inspect
// with a real withheld list across all five visibility states and every caller
// tier: outsiders, paired machines, group callers, external conversations, and
// worker/router tokens must all be refused; only the owner may read it, and even
// the owner response must obey trashed/sensitive/expired visibility boundaries.
func TestKBGroupInspectAccessAndVisibility(t *testing.T) {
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
			// Seed a non-empty withheld list so inspect runs kbGroupUnits + verdicts.
			m.exec(`INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)`, kbGroupSettingsKey, `{"version":1,"block":[{"text":"示例屏蔽词","mention":true}]}`)

			const (
				browserToken = "browser-owner-tok"
				machineToken = "machine-node-tok"
				wrongToken   = "outsider-wrong-tok"
			)
			m.s.auths = &Auth{
				master: m.s.token,
				devices: map[string]*Device{
					hashToken(browserToken): {ID: "browser-1", Kind: "browser", Name: "owner-browser"},
					hashToken(machineToken): {ID: "node-1", Kind: "machine", Name: "node-1"},
				},
			}
			m.mu.Lock()
			wExt := m.st.Workers["external"]
			wLocal := m.st.Workers["local"]
			wGroup := &Worker{Name: "group-caller", PaneID: "group-pane", Thread: "ext:larkx:oc_group_1"}
			m.st.Workers["group-caller"] = wGroup
			m.mu.Unlock()
			extToken := issueWorkerTokenForTest(t, m.Super, wExt)
			localToken := issueWorkerTokenForTest(t, m.Super, wLocal)
			groupToken := issueWorkerTokenForTest(t, m.Super, wGroup)
			routerToken := issueRouterTokenForTest(t, m.Super)

			call := func(token, pane string) (int, string) {
				t.Helper()
				req, err := http.NewRequest(http.MethodGet, m.hub.URL+"/api/super/kb/group/inspect", nil)
				m.check(err)
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				if pane != "" {
					req.Header.Set(watchPaneHeader, pane)
				}
				resp, err := m.hub.Client().Do(req)
				m.check(err)
				body, err := io.ReadAll(resp.Body)
				m.check(resp.Body.Close())
				m.check(err)
				return resp.StatusCode, string(body)
			}

			for _, tc := range []struct {
				name  string
				token string
				pane  string
				want  int
			}{
				{"outsider no token", "", "", http.StatusUnauthorized},
				{"outsider wrong token", wrongToken, "", http.StatusUnauthorized},
				{"group caller", groupToken, "group-pane", http.StatusForbidden},
				{"external conversation worker", extToken, "outside", http.StatusForbidden},
				{"local worker", localToken, "inside", http.StatusForbidden},
				{"router caller", routerToken, "router-pane", http.StatusForbidden},
				{"machine token plain", machineToken, "", http.StatusForbidden},
				{"machine token outside pane", machineToken, "outside", http.StatusForbidden},
				{"master token outside pane", m.s.token, "outside", http.StatusForbidden},
				{"master token inside pane", m.s.token, "inside", http.StatusForbidden},
			} {
				code, body := call(tc.token, tc.pane)
				if code != tc.want {
					t.Errorf("%s: got %d, want %d: %s", tc.name, code, tc.want, body)
				}
				m.noHiddenText(tc.name, body)
				if strings.Contains(body, `"items"`) {
					t.Errorf("%s: refused caller received inspect items: %s", tc.name, body)
				}
			}

			// Owner (both master token and paired browser device) may read inspect.
			for _, owner := range []struct {
				name  string
				token string
			}{
				{"owner master", m.s.token},
				{"owner browser", browserToken},
			} {
				code, body := call(owner.token, "")
				if code != http.StatusOK {
					t.Fatalf("%s: got %d %s", owner.name, code, body)
				}
				var rep kbGroupInspectReply
				m.check(json.Unmarshal([]byte(body), &rep))
				if len(rep.Items) == 0 {
					t.Errorf("%s: expected visible inspect items in state %s, got %s", owner.name, state, body)
				}
				if state != "restored" {
					m.noHiddenText(owner.name, body)
				}
			}
		})
	}
}
