package collie

import (
	"bytes"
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

const (
	testLeaderSession = "01234567-89ab-4def-abcd-0123456789ab"
	testLeaderProject = "projects/-project"
	testLeaderPrompt  = "ultracode: confirm two facts"
)

type leaderProgressFixture struct {
	t    *testing.T
	dir  string
	root *os.Root
}

func newLeaderProgressFixture(t *testing.T) leaderProgressFixture {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return leaderProgressFixture{t, dir, root}
}

func (f leaderProgressFixture) write(path, text string) {
	f.t.Helper()
	file := filepath.Join(f.dir, testLeaderProject, testLeaderSession+path)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func leaderFixtureData(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "leader", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func leaderFixtureParent(tool, id string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":%q}}
{"type":"assistant","sessionId":%q,"message":{"content":[{"type":"tool_use","name":"Workflow","id":%q}]}}
`, testLeaderSession, testLeaderPrompt, testLeaderSession, tool) + leaderFixtureResult(tool, id)
}

func leaderFixtureResult(tool, id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q}]},"toolUseResult":{"runId":%q}}
`, testLeaderSession, tool, id)
}

func (f leaderProgressFixture) observe(o *leaderClaudeObserver) leaderProgress {
	return o.observe(f.root, testLeaderProject, testLeaderSession, hashToken(testLeaderPrompt))
}

func TestLeaderClaudeObserveRealJournalAndSummary(t *testing.T) {
	f := newLeaderProgressFixture(t)
	o := new(leaderClaudeObserver)
	id := "wf_fixture-1"
	f.write(".jsonl", leaderFixtureParent("tool-a", ""))
	journal := leaderFixtureData(t, "journal.jsonl")
	prefix := "/subagents/workflows/" + id + "/"
	f.write(prefix+"journal.jsonl", journal)
	f.write(prefix+"agent-agent1.meta.json", leaderFixtureData(t, "meta.json"))
	runs := f.observe(o).Runs
	if len(runs) != 1 || runs[0].Completed != 6 || runs[0].Started != 6 || runs[0].Total != nil {
		t.Fatalf("running journal: %+v", runs)
	}
	f.write(".jsonl", leaderFixtureParent("tool-a", id))
	if got := f.observe(o).Runs; !reflect.DeepEqual(got, runs) {
		t.Fatalf("binding changed running progress: %+v to %+v", runs, got)
	}
	f.write("/workflows/"+id+".json", leaderFixtureData(t, "summary.json"))
	runs = f.observe(o).Runs
	if len(runs) != 1 || runs[0].Total == nil || *runs[0].Total != 6 || runs[0].Completed != 6 || runs[0].State != "completed" {
		t.Fatalf("final summary: %+v", runs)
	}
	encoded, err := json.Marshal(runs)
	if err != nil || strings.Contains(string(encoded), "agent1") || strings.Contains(string(encoded), "phase1") {
		t.Fatalf("exposed native details: %s, %v", encoded, err)
	}
}

func TestLeaderClaudeObservePartialReplayAndRetry(t *testing.T) {
	f := newLeaderProgressFixture(t)
	o := new(leaderClaudeObserver)
	prefix := "/subagents/workflows/wf_retry/journal.jsonl"
	f.write(".jsonl", leaderFixtureParent("tool-a", "wf_retry"))
	base := `{"type":"launched"}
{"type":"started","key":"first","agentId":"a1"}
{"type":"failed","key":"first","agentId":"a1"}
{"type":"started","key":"first","agentId":"a2"}
{"type":"result","key":"first","agentId":"a2","result":"ok"}`
	f.write(prefix, base)
	check := func(start, done, failed int) {
		t.Helper()
		got := f.observe(o).Runs
		if len(got) != 1 || got[0].Started != start || got[0].Completed != done || got[0].Failed != failed || got[0].Total != nil {
			t.Fatalf("journal = %+v", got)
		}
	}
	check(1, 0, 0)
	f.write(prefix, base+"\n"+`{"type":"result","key":"first","agentId":"a2","result":"ok"}`+"\n")
	check(1, 1, 0)
	f.write(prefix, `{"type":"launched"}
{"type":"started","key":"second","agentId":"a3"}
{"type":"failed","key":"second","agentId":"a3"}
`)
	check(1, 0, 1)
}

func TestLeaderClaudeObserveJournalCountsAcrossAppendAndRotation(t *testing.T) {
	f := newLeaderProgressFixture(t)
	o := new(leaderClaudeObserver)
	const id = "wf_counts"
	const path = "/subagents/workflows/" + id + "/journal.jsonl"
	f.write(".jsonl", leaderFixtureParent("tool-a", id))
	initial := `{"type":"started","key":"first","agentId":"a1"}
{"type":"result","key":"first","agentId":"a1","result":"ok"}
{"type":"started","key":"second","agentId":"a2"}
{"type":"failed","key":"second","agentId":"a2"}
`
	f.write(path, initial)
	check := func(started, completed, failed int, partial bool) {
		t.Helper()
		want := leaderWorkflowProgress{Run: id, State: "running", Started: started, Completed: completed, Failed: failed, Partial: partial}
		got := f.observe(o).Runs
		if len(got) != 1 || got[0] != want {
			t.Fatalf("journal = %+v; want %+v", got, want)
		}
	}
	check(2, 1, 1, false)
	check(2, 1, 1, false)
	journal := o.journals[id]
	if journal.cursor.offset != int64(len(initial)) || journal.completed != 1 || journal.failed != 1 {
		t.Fatalf("unchanged journal lost cached progress: %+v", journal)
	}

	retry := `{"type":"started","key":"first","agentId":"a3","attempt":1}
{"type":"failed","key":"first","agentId":"a1"}
{"type":"started","key":"second","agentId":"a4","attempt":1}
`
	f.write(path, initial+retry)
	check(2, 0, 0, false)
	results := `{"type":"result","key":"first","agentId":"a3","attempt":1,"result":"ok"}
{"type":"failed","key":"second","agentId":"a4","attempt":1}
{"type":"failed","key":"second","agentId":"a4","attempt":1}
`
	f.write(path, initial+retry+results)
	check(2, 1, 1, false)
	if journal.cursor.offset != int64(len(initial+retry+results)) {
		t.Fatalf("journal cursor did not advance: %d", journal.cursor.offset)
	}

	file := filepath.Join(testLeaderProject, testLeaderSession+path)
	if err := f.root.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	check(2, 1, 1, true)
	f.write(path, `{"type":"started","key":"third","agentId":"a5"}
`)
	check(1, 0, 0, false)
}

func TestLeaderClaudeObserveOnlyBoundRuns(t *testing.T) {
	f := newLeaderProgressFixture(t)
	o := new(leaderClaudeObserver)
	id := "wf_fixture-1"
	parent := leaderFixtureParent("tool-a", id)
	next := fmt.Sprintf(`{"type":"assistant","sessionId":%q,"message":{"content":[{"type":"tool_use","name":"Workflow","id":"tool-b"}]}}
`, testLeaderSession)
	f.write(".jsonl", parent+next)
	for _, name := range []string{id, "wf_extra", "wf_parallel"} {
		f.write("/subagents/workflows/"+name+"/journal.jsonl", leaderFixtureData(t, "journal.jsonl"))
	}
	got := f.observe(o)
	if got.State != "binding" || len(got.Runs) != 1 || got.Runs[0].Run != id {
		t.Fatalf("ambiguous binding = %+v", got)
	}
	f.write(".jsonl", parent+next+leaderFixtureResult("tool-b", "wf_parallel"))
	got = f.observe(o)
	if got.State != "observed" || len(got.Runs) != 2 {
		t.Fatalf("structured result binding = %+v", got)
	}
	other := new(leaderClaudeObserver)
	if got := other.observe(f.root, testLeaderProject, testLeaderSession, hashToken("different turn")); len(got.Runs) != 0 {
		t.Fatalf("observed a different turn: %+v", got)
	}
}

func TestLeaderProgressReconnectKeepsConfirmedSnapshot(t *testing.T) {
	total := 6
	prev := leaderProgress{State: "observed", Observed: time.Now(), Runs: []leaderWorkflowProgress{
		{Run: "wf_remembered", State: "completed", Total: &total, Started: 6, Completed: 6},
	}}
	offline := mergeLeaderProgress(prev, leaderProgress{State: "unavailable"})
	if offline.State != "unavailable" || !reflect.DeepEqual(prev.Runs, offline.Runs) || !prev.Observed.Equal(offline.Observed) {
		t.Fatalf("lost offline progress: %+v", offline)
	}
	partial := leaderWorkflowProgress{Run: "wf_remembered", State: "running", Started: 2, Partial: true}
	got := mergeLeaderProgress(offline, leaderProgress{State: "observed", Runs: []leaderWorkflowProgress{partial}})
	if !reflect.DeepEqual(got, prev) {
		t.Fatalf("lost terminal evidence after reconnect: %+v", got)
	}
}

func TestLeaderProgressNodeReadsOnlyBoundPaneAndRecoversCache(t *testing.T) {
	fixture := newLeaderProgressFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", fixture.dir)
	id := "wf_fixture-1"
	fixture.write(".jsonl", leaderFixtureParent("tool-a", id))
	fixture.write("/subagents/workflows/"+id+"/journal.jsonl", leaderFixtureData(t, "journal.jsonl"))
	panes := newFakeHerdr(t)
	sp := newRouterTestSuper(t, panes)
	pane := panes.add("wLeader", "leader-bound", "leader-bound", "claude", "/project")
	panes.panes[pane].log = filepath.Join(fixture.dir, testLeaderProject, testLeaderSession+".jsonl")
	request := leaderObserveRequest{Version: leaderProgressProtocol, Name: "leader-bound", Session: testLeaderSession, Digest: hashToken(testLeaderPrompt)}
	read := func(node *Server, request leaderObserveRequest) leaderProgress {
		t.Helper()
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		node.NodeRoutes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, leaderProgressRoute+pane, bytes.NewReader(data)))
		var reply leaderObserveReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK || reply.Version != leaderProgressProtocol {
			t.Fatalf("node observation = %d, %s, %v", rec.Code, rec.Body.String(), err)
		}
		return reply.Progress
	}
	node := func() *Server { return &Server{home: fixture.dir, node: true, herdr: sp.s.herdr} }
	first := read(node(), request)
	second := read(node(), request)
	if len(first.Runs) != 1 || first.Runs[0].Run != id || first.Runs[0].Completed != 6 || !reflect.DeepEqual(first, second) {
		t.Fatalf("node restart changed observed progress: %+v to %+v", first, second)
	}
	request.Name = "leader-other"
	if got := read(node(), request); got.State != "unavailable" || len(got.Runs) != 0 {
		t.Fatalf("mismatched pane exposed progress: %+v", got)
	}
}

func TestLeaderWorkflowStringResultReleasesPendingTool(t *testing.T) {
	fixture := newLeaderProgressFixture(t)
	first := leaderFixtureParent("tool-a", "") + fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"tool-a"}]},"toolUseResult":"cancelled"}
{"type":"assistant","sessionId":%q,"message":{"content":[{"type":"tool_use","name":"Workflow","id":"tool-b"}]}}
`, testLeaderSession, testLeaderSession)
	fixture.write(".jsonl", first)
	fixture.write("/subagents/workflows/wf_fixture-1/journal.jsonl", leaderFixtureData(t, "journal.jsonl"))
	got := fixture.observe(new(leaderClaudeObserver))
	if got.State != "observed" || len(got.Runs) != 1 || got.Runs[0].Completed != 6 {
		t.Fatalf("string result blocked the next workflow: %+v", got)
	}
}

func TestLeaderWorkflowSummaryStreamsLargeIgnoredValues(t *testing.T) {
	fixture := newLeaderProgressFixture(t)
	const id = "wf_fixture-1"
	summary := leaderFixtureData(t, "summary.json")
	payload := strings.Repeat("large\nresult ", 320000)
	fixture.write("/workflows/"+id+".json", `{"result":`+fmt.Sprintf("%q", payload)+`,"logs":[{"script":`+fmt.Sprintf("%q", payload)+`}],`+strings.TrimLeft(summary, " \n{"))
	got, ok := leaderWorkflowSummary(fixture.root, filepath.Join(testLeaderProject, testLeaderSession), id)
	if !ok || got.State != "completed" || got.Total == nil || *got.Total != 6 {
		t.Fatalf("large terminal workflow: %+v, %t", got, ok)
	}
}

func TestLeaderClaudeConfigAndCwdSymlinks(t *testing.T) {
	fake := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fake)
	physical := t.TempDir()
	logical := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(physical, logical); err != nil {
		t.Fatal(err)
	}
	sp.s.home = logical
	t.Setenv("CLAUDE_CONFIG_DIR", "~/claude")
	config := filepath.Join(physical, "claude")
	logicalCwd := filepath.Join(logical, "checkout")
	physicalCwd := filepath.Join(physical, "checkout")
	slug := func(path string) string {
		return strings.NewReplacer("/", "-", "_", "-", ".", "-").Replace(path)
	}
	req := leaderObserveRequest{Session: testLeaderSession}
	for _, tc := range []struct{ name, cwd, transcriptCwd, transcriptPrefix string }{
		{"physical-to-logical", physicalCwd, logicalCwd, ""},
		{"logical-to-physical", logicalCwd, physicalCwd, ""},
		{"real-transcript-path", "", logicalCwd, physical},
		{"symlink-transcript-path", "", logicalCwd, logical},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := filepath.Join("projects", slug(tc.transcriptCwd))
			file := filepath.Join(config, project, testLeaderSession+".jsonl")
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, nil, 0600); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Remove(file); err != nil {
					t.Error(err)
				}
			}()
			a := Agent{Cwd: &tc.cwd}
			if tc.transcriptPrefix != "" {
				a.Session = &agentSession{Kind: "path", Value: filepath.Join(tc.transcriptPrefix, "claude", project, testLeaderSession+".jsonl")}
			}
			if dir, found := sp.s.locateLeaderClaude(t.Context(), "w1:p1", a, req); dir != config || found != project {
				t.Fatalf("config = %q, project = %q; want %q, %q", dir, found, config, project)
			}
		})
	}
}

func TestLeaderGonePaneStopsProgressPolling(t *testing.T) {
	fake := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fake)
	reviewLeaderSetup(t, sp)
	run := addLeaderTreeRun(t, sp, "gone", "")
	run.Primitive, run.NativeSession, run.SentAt = "/ultracode", testLeaderSession, time.Now()
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.observeLeader(t.Context(), run)
	if got := sp.leaders.runs[run.ID].Progress.State; got != "gone" {
		t.Fatalf("missing pane state = %q", got)
	}
	sp.tickLeaderProgressLocked(t.Context())
	if len(sp.leaders.observing) != 0 {
		t.Fatal("rescheduled observer on a removed pane")
	}
}
