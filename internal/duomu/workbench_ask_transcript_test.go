package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const wbAskTestRef = wbAskReplyPrefix + "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

func TestWorkbenchAskTranscriptPages(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	root := filepath.Join(sp.s.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	dir := filepath.Join(root, "projects", "router")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "private-router.jsonl")
	var log strings.Builder
	writeUser := func(text string) {
		fmt.Fprintf(&log, `{"type":"user","message":{"content":%q}}`+"\n", text)
	}
	writeAssistant := func(id int, text string) {
		fmt.Fprintf(&log, `{"type":"assistant","message":{"id":"m%d","content":[{"type":"text","text":%q}]}}`+"\n", id, text)
	}
	writeUser("early normal prompt")
	writeAssistant(0, "early normal answer")
	log.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[{"content":"Public plan","status":"completed"}]},"id":"public-plan"}]}}` + "\n")
	privatePrompt := sp.wbAskDeliveryPrompt(&Trigger{ID: "t24", Source: wbAskSource, At: time.Now()}, "private question and summary", wbAskTestRef, false)
	writeUser(privatePrompt)
	log.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[{"content":"private plan content","status":"in_progress"}]},"id":"private-plan"}]}}` + "\n")
	log.WriteString(`{"type":"user","isCompactSummary":true,"message":{"content":"private compaction summary"}}` + "\n")
	// More than one read window and message page, split well after the marker.
	for i := range 170 {
		writeAssistant(i+1, "private answer "+strings.Repeat("x", 26<<10))
	}
	// A message that quotes a genuine-looking envelope mid-text stays visible.
	quoted := "Show me how to recognize this quoted example:\n" + strings.NewReplacer(wbAskTestRef, wbAskReplyPrefix+"EXAMPLEREFERENCEEXAMPLEREF", "private question and summary", "example question").Replace(privatePrompt)
	writeUser(quoted)
	writeAssistant(171, "quoted example answer")
	log.WriteString(`{"type":"user","isCompactSummary":true,"message":{"content":[{"type":"text","text":"private later summary"}]}}` + "\n")
	for i := range 90 {
		writeUser(fmt.Sprintf("later normal prompt %d", i))
		writeAssistant(172+i, fmt.Sprintf("later normal answer %d", i))
	}
	if err := os.WriteFile(path, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	const url = "/api/transcript?kind=claude&session=private-router"
	read := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		sp.s.getTranscript(w, httptest.NewRequest(http.MethodGet, url+query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("read %s: %d: %s", query, w.Code, w.Body.String())
		}
		for _, text := range []string{wbAskTestRef, "private question and summary", "private answer", "private compaction summary", "private later summary", "private plan content"} {
			if strings.Contains(w.Body.String(), text) {
				t.Fatalf("read %s exposed %q", query, text)
			}
		}
		return w
	}
	last := read("")
	var page transcriptPage
	if err := json.Unmarshal(last.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != maxMessages || page.Earlier == 0 || page.Messages[len(page.Messages)-1].Text != "later normal answer 89" {
		t.Fatalf("unexpected latest page: %+v", page)
	}
	if !reflect.DeepEqual(page.Plan, []planStep{{Text: "Public plan", Status: "completed"}}) {
		t.Fatalf("latest public plan was not retained: %+v", page.Plan)
	}
	d := bufio.NewScanner(read("&stream=1").Body)
	var streamed transcriptPage
	for d.Scan() {
		frame := d.Bytes()
		if !strings.Contains(string(frame), `"messages":`) {
			continue
		}
		if err := json.Unmarshal(frame, &streamed); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(streamed, page) {
		t.Fatal("streamed page differs from JSON page")
	}
	all := page.Messages
	for page.Earlier > 0 {
		old := page.Earlier
		w := read(fmt.Sprintf("&before=%d&generation=%s", old, page.Generation))
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Earlier >= old {
			t.Fatalf("cursor did not advance: %d → %d", old, page.Earlier)
		}
		all = append(page.Messages, all...)
	}
	if len(all) != 185 {
		t.Fatalf("pagination dropped ordinary messages: got %d", len(all))
	}
	if all[0].Text != "early normal prompt" || all[3].Text != quoted {
		t.Fatalf("first normal prompt = %q, quoted example = %q", all[0].Text, all[3].Text)
	}
}

func TestWorkbenchAskTranscriptPatchesKeepPublicContinuity(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	tr := newTranscript("", "claude")
	addUser := func(text string) {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","message":{"content":%q}}`, text)
		if !tr.line([]byte(line)) {
			t.Fatal("user line failed to parse")
		}
	}
	addUser("normal prompt")
	var sync msgSync
	sync.patch(tr)
	ask := sp.wbAskDeliveryPrompt(&Trigger{ID: "t17", Source: wbAskSource, At: time.Now()}, "private body", wbAskTestRef, true)
	addUser(ask)
	tr.line([]byte(`{"type":"user","isCompactSummary":true,"message":{"content":"private compaction summary"}}`))
	addUser("This session is being continued from a previous conversation that ran out of context. Private continuation.")
	tr.line([]byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"private answer"}]}}`))
	if !tr.wbTurn || len(tr.view()) != 5 || sync.patch(tr) != nil {
		t.Fatal("private turn should remain available for delivery read-back without emitting an SSE patch")
	}
	addUser("normal prompt after private")
	if p := sync.patch(tr); p == nil || p.Base != 0 || p.From != 1 || len(p.Msgs) != 1 || p.Msgs[0].Text != "normal prompt after private" {
		t.Fatalf("normal patch after private turn: %+v", p)
	}
	if tr.wbTurn {
		t.Fatal("normal turn should restore terminal-derived live details")
	}
}

func TestWorkbenchAskCodexCompactionKeepsTurnPrivate(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	ask := sp.wbAskDeliveryPrompt(&Trigger{ID: "t39", Source: wbAskSource, At: time.Now()}, "private question", wbAskTestRef, false)
	tr := newTranscript("", "codex")
	user := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":%q}]}}`
	for _, line := range []string{
		fmt.Sprintf(user, ask),
		`{"type":"compacted","payload":{"message":"private checkpoint","replacement_history":[{"type":"message","role":"user","content":[{"text":"private replacement"}]}]}}`,
		`{"type":"event_msg","payload":{"type":"context_compacted"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"private synthetic"}]},"metadata":{"compaction_output":true}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"private continuation"}]}}`,
		fmt.Sprintf(user, "public question"),
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"private later compaction"}]},"metadata":{"compaction_output":true}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"public answer"}]}}`,
	} {
		tr.line([]byte(line))
	}
	page, _ := tr.publicPage()
	if len(page.Messages) != 2 || page.Messages[0].Text != "public question" || page.Messages[1].Text != "public answer" {
		t.Fatalf("Codex public transcript = %+v", page.Messages)
	}
}

func TestWorkbenchAskLongTranscriptBoundsTailRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one-long-turn.jsonl")
	var lines strings.Builder
	lines.WriteString(`{"type":"user","message":{"content":"initial prompt"}}` + "\n")
	for i := range 160 {
		fmt.Fprintf(&lines, `{"type":"assistant","message":{"id":"m%d","content":[{"type":"text","text":%q}]}}`+"\n", i, strings.Repeat("x", 28<<10))
	}
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ordinary := range []bool{true, false} {
		tr := newTranscript(path, "claude")
		tr.ordinary = ordinary
		if err := tr.load(t.Context(), nil, true); err != nil {
			t.Fatal(err)
		}
		if tr.began == 0 {
			t.Fatalf("tail reader consumed the full log (ordinary=%v)", ordinary)
		}
		page, _ := tr.publicPage()
		if ordinary && len(page.Messages) < maxMessages/2 || !ordinary && len(page.Messages) != 0 || page.Earlier == 0 {
			t.Fatalf("unexpected leading fragment (ordinary=%v, visible=%d, earlier=%d)", ordinary, len(page.Messages), page.Earlier)
		}
	}
}

func TestWorkbenchAskStructuredChatSkipsTerminalDetails(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	f.panes[pane].status = "working"
	f.panes[pane].screen = "unique terminal details"
	f.panes[pane].detection = "unique terminal progress"
	s.setSuper(&Super{privateAskPane: pane})
	read := func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/chat", nil).WithContext(ctx)
		req.SetPathValue("id", pane)
		w := httptest.NewRecorder()
		s.streamChat(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "event: live") {
			t.Fatalf("stream did not open: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := read(); strings.Contains(body, "unique terminal") {
		t.Fatalf("structured chat leaked private terminal details: %s", body)
	}
	s.currentSuper().privateAskPane = ""
	if body := read(); !strings.Contains(body, "unique terminal details") || !strings.Contains(body, "unique terminal progress") {
		t.Fatalf("structured chat lost ordinary terminal details: %s", body)
	}
}

func TestWorkbenchAskNodeRouterKeepsTerminalFallback(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	s, f, pane := chatServer(t, 0, "claude")
	s.node = true
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	a := f.panes[pane]
	a.cwd = nodeRouterDir()
	a.status = "working"
	a.screen = "unique node terminal details"
	a.detection = "unique node terminal progress"
	api := s.NodeRoutes()
	get := func(route string, duration time.Duration) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), duration)
		defer cancel()
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/panes/"+pane+"/"+route, nil).WithContext(ctx))
		return w
	}
	for _, kind := range []string{"claude", ""} {
		a.kind = kind
		chat := get("chat", 150*time.Millisecond)
		if body := chat.Body.String(); chat.Code != http.StatusOK || !strings.Contains(body, "event: live") ||
			!strings.Contains(body, "unique node terminal details") || strings.Contains(body, "unique node terminal progress") {
			t.Fatalf("Router %q structured chat = %d %s", kind, chat.Code, body)
		}
		last := get("last", time.Second)
		if last.Code != http.StatusNotFound || strings.Contains(last.Body.String(), "unique node terminal") {
			t.Fatalf("Router %q latest reply = %d %s", kind, last.Code, last.Body)
		}
	}
	a.kind = "claude"
	a.status = "blocked"
	a.screen = testDialog
	a.log = filepath.Join(claudeRoot(s.home), "projects", "router", "known-turn.jsonl")
	if err := os.MkdirAll(filepath.Dir(a.log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.log, []byte(`{"type":"user","message":{"content":"public Router prompt"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body := get("chat", 150*time.Millisecond).Body.String(); !strings.Contains(body, `"approval":`) || !strings.Contains(body, "public Router prompt") {
		t.Fatalf("public Router turn lost its approval card: %s", body)
	}
	if last := get("last", time.Second); last.Code != http.StatusOK || !strings.Contains(last.Body.String(), "unique node terminal progress") {
		t.Fatalf("public Router turn lost its latest-message fallback = %d %s", last.Code, last.Body)
	}
	a.cwd = nodeRouterDir() + "-other"
	a.status = "working"
	a.screen = "unique node terminal details"
	a.log = ""
	if body := get("chat", 150*time.Millisecond).Body.String(); !strings.Contains(body, "unique node terminal details") || !strings.Contains(body, "unique node terminal progress") {
		t.Fatalf("ordinary Node pane lost its terminal fallback: %s", body)
	}
	if last := get("last", time.Second); last.Code != http.StatusOK || !strings.Contains(last.Body.String(), "unique node terminal progress") {
		t.Fatalf("ordinary Node pane latest reply = %d %s", last.Code, last.Body)
	}
}

func TestWorkbenchAskPaneAskDoesNotReadPrivateTerminal(t *testing.T) {
	const id = "router:p1"
	s := withTestSuper(&Server{}, &Super{privateAskPane: id})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/panes/"+id+"/ask", nil)
	req.SetPathValue("id", id)
	s.paneAsk(w, req)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"asking":false}` {
		t.Fatalf("private Router dialog = %d %s", w.Code, w.Body)
	}
}

func TestWorkbenchAskHubHidesOnlyPrivateNodeDialog(t *testing.T) {
	const pane = "router:p1"
	node := http.NewServeMux()
	node.HandleFunc(paneAskRoute, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"asking": true, "pane": r.PathValue("id")})
	})
	h, machine := remoteNode(t, nil, node, false)
	id := pane + "@" + machine.ID
	s := withTestSuper(&Server{herdr: h}, &Super{privateAskPane: id})
	hub := http.NewServeMux()
	hub.Handle(paneAskRoute, s.routed(s.paneAsk))
	get := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		hub.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/panes/"+id+"/ask", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("Router dialog read = %d %s", w.Code, w.Body)
		}
		return strings.TrimSpace(w.Body.String())
	}
	if got := get(); got != `{"asking":false}` {
		t.Fatalf("private Router dialog = %s", got)
	}
	s.currentSuper().privateAskPane = ""
	if got := get(); got != `{"asking":true,"pane":"router:p1"}` {
		t.Fatalf("ordinary Router dialog = %s", got)
	}
}
