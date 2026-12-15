package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func addLeaderTreeRun(t *testing.T, sp *Super, id, parent string) leaderRun {
	t.Helper()
	run := leaderRun{ID: id, RootID: id, Role: "leader", Parent: parent, Name: "leader-" + id, Kind: "claude",
		Title: id, State: "running", Pane: "w" + id + ":p1", MachineName: "hub", Cwd: sp.dir,
		Created: time.Now(), Deadline: time.Now().Add(time.Hour), CapabilityHash: hashToken(id + "-secret")}
	if parent != "" {
		run.Role, run.RootID = "subworker", parent
	}
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	return run
}

func leaderTestCall(t *testing.T, sp *Super) func(leaderRun, string, any) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	return func(run leaderRun, path string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		pane, _ := split(run.Pane)
		req.Header.Set("Authorization", "Bearer "+run.ID+"."+run.ID+"-secret")
		req.Header.Set("X-Collie-Leader-Pane", pane)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
}

func TestLeaderTreeScopeAndConcurrentQuota(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	book, err := loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
	sp.leaders.settings.Enabled = true
	root := addLeaderTreeRun(t, sp, "root", "")
	outsider := addLeaderTreeRun(t, sp, "other", "")
	otherChild := addLeaderTreeRun(t, sp, "their-child", outsider.ID)
	call := leaderTestCall(t, sp)
	expect := func(actor leaderRun, action string, body any, status int) {
		t.Helper()
		res := call(actor, "/api/leader/"+action, body)
		if res.Code != status {
			t.Fatalf("%s = %d: %s", action, res.Code, res.Body)
		}
	}
	expect(root, "spawn", map[string]string{"parent": outsider.ID, "task": "different tree"}, 403)
	expect(root, "send", map[string]string{"to": otherChild.ID, "text": "hi"}, 404)
	expect(otherChild, "spawn", map[string]string{"parent": otherChild.ID, "task": "grandchild"}, 403)
	expect(otherChild, "list", nil, 403)
	spoof := root
	spoof.Pane = otherChild.Pane
	expect(spoof, "list", nil, 401)
	if w := call(root, "/api/super/send", map[string]string{"to": routerName, "text": "bad"}); w.Code != 401 {
		t.Fatalf("scoped token accepted by normal API: %d", w.Code)
	}

	var wg sync.WaitGroup
	codes := make(chan int, leaderDefaultMaxChildren+1)
	for i := range leaderDefaultMaxChildren + 1 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := map[string]string{"parent": root.ID, "task": "child task", "request_id": fmt.Sprint(i)}
			codes <- call(root, "/api/leader/spawn", body).Code
		}()
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for c := range codes {
		counts[c]++
	}
	if counts[202] != leaderDefaultMaxChildren || counts[429] != 1 {
		t.Fatalf("concurrent quota: %v", counts)
	}
	request := map[string]string{"parent": root.ID, "task": "child task", "request_id": "0"}
	w := call(root, "/api/leader/spawn", request)
	if w.Code == 200 {
		request["task"] = "different content"
		expect(root, "spawn", request, 409)
	} else if w.Code != 429 {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	for _, child := range sp.leaders.runs {
		if child.Parent == root.ID {
			child.State = "completed"
			if err := sp.saveLeaderLocked(&child, nil); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	expect(root, "spawn", map[string]string{"parent": root.ID, "task": "replacement"}, 202)
	if sp.leaderSizeLocked(root.ID) != leaderDefaultMaxChildren || sp.leaderChildCountsLocked()[root.ID] != (leaderChildCounts{Total: 7, Completed: 1}) {
		t.Fatal("completed child did not release capacity while remaining in history")
	}
}

func TestLeaderReportDecisionTargetsOriginalInstance(t *testing.T) {
	sp, db, human := newPendingTestEnv(t)
	book, err := loadLeaderBook(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
	root := addLeaderTreeRun(t, sp, "root", "")
	child := addLeaderTreeRun(t, sp, "child", root.ID)
	call := leaderTestCall(t, sp)
	report := func(run leaderRun, id, text string) {
		t.Helper()
		res := call(run, "/api/leader/report", map[string]string{"request_id": id, "text": text})
		if res.Code != 202 {
			t.Fatalf("report = %d %s", res.Code, res.Body)
		}
	}
	report(child, "one", "Found two results")
	if len(sp.st.Entries) != 0 || sp.leaders.runs[root.ID].Report != "" {
		t.Fatal("child report surfaced as root activity")
	}
	report(root, "two", "BLOCKED: confirm the next step")
	decision := sp.leaders.runs[root.ID].Decision
	if decision == "" || !sp.leaderDecisionPendingLocked(sp.st.Entries[0]) {
		t.Fatal("expected a pending decision")
	}
	sp.leaders, err = loadLeaderBook(db)
	if err != nil {
		t.Fatal(err)
	}
	answer := map[string]string{"text": leaderProceed, "re": decision, "client_id": "answer"}
	if w := human("POST", "/api/super/say", answer); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if w := human("POST", "/api/super/say", answer); w.Code != 200 {
		t.Fatalf("same client retry = %d %s", w.Code, w.Body)
	}
	answer["client_id"] = "another answer"
	if w := human("POST", "/api/super/say", answer); w.Code != 409 {
		t.Fatalf("second answer = %d %s", w.Code, w.Body)
	}
	var destinations []leaderOp
	err = loadRows(db, `SELECT data FROM leader_ops WHERE json_extract(data,'$.state')='prepared' ORDER BY rowid`, func(op *leaderOp) {
		destinations = append(destinations, *op)
	})
	if err != nil || len(destinations) != 2 || destinations[0].Target != root.ID || destinations[1].Target != root.ID ||
		destinations[0].Action != "report" || destinations[1].Action != "decision" || len(sp.st.Triggers) != 0 {
		t.Fatalf("scoped destinations = %+v, %v", destinations, err)
	}
}

func TestLeaderStopWaitsForOfflineChild(t *testing.T) {
	hub, node := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	book, err := loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
	root := addLeaderTreeRun(t, sp, "root", "")
	child := addLeaderTreeRun(t, sp, "leaf", root.ID)
	root.State = "stopping"
	hub.add("wroot", root.Name, root.Name, "claude", "/")
	node.add("wleaf", child.Name, child.Name, "claude", "/")
	child.Machine, child.Pane = "remote", join(child.Pane, "remote")
	for _, run := range []leaderRun{root, child} {
		if err := sp.saveLeaderLocked(&run, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	tick := func() {
		t.Helper()
		sp.tickLeaders(ctx)
		for until := time.Now().Add(5 * time.Second); ; {
			sp.mu.Lock()
			n := len(sp.leaders.busy)
			sp.mu.Unlock()
			if n == 0 {
				return
			}
			if time.Now().After(until) {
				t.Fatal("leader tick did not settle")
			}
			time.Sleep(time.Millisecond)
		}
	}
	tick()
	if hub.count("workspace.close") != 0 || sp.leaders.runs[child.ID].State != "stopping" {
		t.Fatal("root closed before its offline child")
	}
	sp.leaders, err = loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, conn: &herdrConn{dial: node.dial}})
	tick()
	if node.count("workspace.close") != 1 || hub.count("workspace.close") != 0 {
		t.Fatal("first reconnect tick must close the remote child only")
	}
	tick()
	if hub.count("workspace.close") != 1 || sp.leaders.runs[root.ID].State != "stopped" {
		t.Fatal("root was not stopped after the leaf confirmed")
	}
}

func TestLeaderLoopStopRequiresCancellationEvidence(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	book, err := loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
	run := addLeaderTreeRun(t, sp, "loop", "")
	run.Primitive, run.State, run.SentAt = "/loop", "stopping", time.Now()
	pane := f.add("wloop", run.Name, run.Name, "claude", "/")
	f.panes[pane].screen = "Pending wakeup\n──────────────\n❯\n──────────────\n"
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(context.Background(), run)
	saved := sp.leaders.runs[run.ID]
	if saved.State != "stopping" || !saved.CancelSent || f.count("workspace.close") != 0 {
		t.Fatalf("confirmed cancellation without evidence: %+v", saved)
	}
	f.mu.Lock()
	f.panes[pane].screen = "Pending wakeup cancelled\n──────────────\n❯\n──────────────\n"
	f.mu.Unlock()
	sp.closeLeader(context.Background(), saved)
	if sp.leaders.runs[run.ID].State != "stopped" || f.count("workspace.close") != 1 {
		t.Fatal("did not close pane after native cancellation")
	}
}

func TestLeaderStopRetainsUnsettledLaunchCoordinates(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	book, err := loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
	run := addLeaderTreeRun(t, sp, "boot", "")
	run.State, run.LaunchAt, run.Pane = "stopping", time.Now(), ""
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(context.Background(), run)
	if sp.leaders.runs[run.ID].State != "stopping" {
		t.Fatal("stop released the launch reservation before its deadline")
	}
	f.mu.Lock()
	f.add("wlate", run.Name, run.Name, "claude", "/")
	f.mu.Unlock()
	sp.closeLeader(context.Background(), run)
	if sp.leaders.runs[run.ID].State != "stopped" || f.count("workspace.close") != 1 {
		t.Fatal("late workspace was not stopped")
	}
}
