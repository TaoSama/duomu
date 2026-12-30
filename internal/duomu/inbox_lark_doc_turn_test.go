package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const docGoneComment = "gone" // Feishu refuses replies in this thread

func docTurnFixture(t *testing.T, settings docAISettings) (*Super, *extHost, InboxConv, <-chan extproto.LarkDocRequest) {
	t.Helper()
	sent := make(chan extproto.LarkDocRequest, 8)
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Comment == docGoneComment {
			return nil, extproto.Errorf("missing", "原评论已删除")
		}
		sent <- req
		return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "sent-" + req.Ref}}, nil
	})
	if err := h.fileDocSnapshotWithSettings(c, fixtureSnapshot(), time.Time{}, "", true, &settings); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	return sp, h, c, sent
}

func fileDocTurns(t *testing.T, h *extHost, c InboxConv, comments ...extproto.LarkDocComment) {
	t.Helper()
	snapshot := fixtureSnapshot()
	snapshot.Comments = comments
	if err := h.fileDocSnapshot(c, snapshot, time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
}

func docTurnComment(id string, floors ...extproto.LarkDocReply) extproto.LarkDocComment {
	return extproto.LarkDocComment{ID: id, Quote: "批注 " + id, Replies: floors}
}

func expectDocTurn(t *testing.T, sent <-chan extproto.LarkDocRequest, task *Trigger, answer string) {
	t.Helper()
	select {
	case req := <-sent:
		if req.Comment != task.LarkRequest.Doc.Comment || req.Ref != "doc-"+task.ID ||
			!strings.HasPrefix(req.Text, answer+"\n") {
			t.Fatalf("reply for %s landed at %+v", task.ID, req)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no reply for %s", task.ID)
	}
}

func docTurnNode(t *testing.T, sp *Super, h *extHost) *fakeAliasNode {
	t.Helper()
	node := &fakeAliasNode{panes: map[string]*fakeAliasPane{}, aliases: map[string]string{"fast": "codex"}}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/dirs", (&Server{home: h.home}).listDirs)
	api.HandleFunc("GET "+nodeSessionLivePath, (&Server{home: h.home}).nodeSessionLive)
	api.HandleFunc("GET /api/panes/{id}/last", func(w http.ResponseWriter, r *http.Request) {
		trigger := r.URL.Query().Get("trigger")
		writeJSON(w, http.StatusOK, map[string]string{"trigger": trigger, "text": "答复 " + trigger})
	})
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote["fixture-node"] = &Machine{
		ID: "fixture-node", Home: h.home, Online: true, Agents: []string{"codex", "claude", "agy"},
		conn: &herdrConn{dial: node.dial},
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			return rec.Result(), nil
		})},
	}
	sp.s.herdr.mu.Unlock()
	return node
}

func routeDocTurn(sp *Super, node *fakeAliasNode, task *Trigger) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.routeExtensionLocked(task, node.liveMap(), nil, false)
}

func docTurnWorker(t *testing.T, sp *Super, h *extHost, node *fakeAliasNode, c InboxConv, task *Trigger) *Worker {
	t.Helper()
	waitFor(t, "document worker routing", func() bool { return routeDocTurn(sp, node, task) })
	current, _ := h.store.conv(c.ID)
	name := current.Worker
	if task.LarkRequest.Actor == larkOwner {
		name = current.OwnerWorker
	}
	if name == "" || len(task.Targets) != 1 || task.Targets[0] != name {
		t.Fatalf("document association = %q, targets = %v", name, task.Targets)
	}
	if len(current.Topics) != 0 {
		t.Fatalf("document created topic workers: %v", current.Topics)
	}
	return sp.st.Workers[name]
}

func deliverDocTurn(t *testing.T, sp *Super, worker *Worker, task *Trigger) {
	t.Helper()
	if _, _, _, ok := sp.prepareDelivery(worker.Name, worker.PaneID, []*Trigger{task}); !ok {
		t.Fatalf("could not start turn %s", task.ID)
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked(worker.Name, []*Trigger{task}, false, "")
	sp.mu.Unlock()
	if worker.ConvTrigger != task.ID || task.Status != "delivered" {
		t.Fatalf("turn %s did not retain its reply anchor: %q, %q", task.ID, worker.ConvTrigger, task.Status)
	}
}

func TestLarkDocAIWorkerSerializesCommentTurns(t *testing.T) {
	sp, h, c, sent := docTurnFixture(t, docAISettings{})
	node := docTurnNode(t, sp, h)
	now := time.Now().Add(5 * time.Second)
	a := docTurnComment("first", docFloor("a", "1001", "/ai 第一问", now))
	b := docTurnComment("second", docFloor("b", "1001", "/ai 第二问", now.Add(time.Second)))
	fileDocTurns(t, h, c, a, b)
	first, second := sp.st.Triggers[0], sp.st.Triggers[1]
	batch, _ := deliveryBatch([]*Trigger{first, second}, "dedicated")
	if len(batch) != 1 || batch[0] != first {
		t.Fatalf("comment requests were batched: %v", batch)
	}
	w := docTurnWorker(t, sp, h, node, c, first)
	deliverDocTurn(t, sp, w, first)
	w.Session = "existing-document-context"

	// Another poll lands while A is in flight. Its explicit alias should
	// apply after B, and must not launch a replacement while A owns the turn.
	a.Replies = append(a.Replies, docFloor("a2", "1001", "/ai fast 第一问的追问", now.Add(2*time.Second)))
	fileDocTurns(t, h, c, a)
	followup := sp.st.Triggers[2]
	if routeDocTurn(sp, node, second) || routeDocTurn(sp, node, followup) {
		t.Fatal("another comment was routed while the first turn was outstanding")
	}
	if _, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{second}); ok {
		t.Fatal("delivery could replace the in-flight trigger ID")
	}
	if _, starting := h.starting.Load(c.ID); starting {
		t.Fatal("alias replacement started while the first turn was outstanding")
	}
	// The first turn can finish before the scheduler observes it working.
	live := node.liveMap()
	aState := live[w.Name]
	aState.Pane = w.PaneID
	aState.CompletionSeq = 1
	live[w.Name] = aState
	sp.mu.Lock()
	finished, _, _, _ := sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{w.Name: w}, live, nil, nil, nil)
	sp.mu.Unlock()
	if len(finished) != 0 || w.Background == nil {
		t.Fatalf("fast completion must arm the background wait first: finished=%d background=%+v", len(finished), w.Background)
	}
	// No background task paints a footer: once the grace expires the next tick
	// schedules the anchored reply, matching a normal worker completion.
	sp.mu.Lock()
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	finished, _, _, _ = sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{w.Name: w}, live, nil, nil, nil)
	sp.mu.Unlock()
	if len(finished) != 1 || finished[0].w != w {
		t.Fatal("fast completion did not schedule the anchored reply after the wait")
	}
	sp.workerSettled(t.Context(), finished[0].w, false)
	expectDocTurn(t, sent, first, "答复 "+first.ID)
	if got := docTurnWorker(t, sp, h, node, c, second); got != w || got.Session != "existing-document-context" || got.Thread != c.thread() {
		t.Fatalf("different comment discarded the document session: %+v", got)
	}
	deliverDocTurn(t, sp, w, second)
	sp.workerSettled(t.Context(), w, false)
	expectDocTurn(t, sent, second, "答复 "+second.ID)

	next := docTurnWorker(t, sp, h, node, c, followup)
	if next == w || workerAlias(next) != "fast" || !w.BotAgentRetiring || next.Thread != c.thread() {
		t.Fatalf("alias replacement = %+v", next)
	}
	for _, phrase := range []string{"本轮评论串：first", "批注 first", "a2", "/ai 第一问"} {
		if !strings.Contains(followup.Text, phrase) {
			t.Fatalf("follow-up lost %q: %s", phrase, followup.Text)
		}
	}
	deliverDocTurn(t, sp, next, followup)
	sp.workerSettled(t.Context(), next, false)
	expectDocTurn(t, sent, followup, "答复 "+followup.ID)
}

func TestLarkDocAIWorkerReusesOrdinaryLaunch(t *testing.T) {
	anyone := true
	sp, h, c, sent := docTurnFixture(t, docAISettings{Anyone: &anyone})
	node := docTurnNode(t, sp, h)
	now := time.Now().Add(5 * time.Second)
	fileDocTurns(t, h, c,
		docTurnComment("owner", docFloor("one", "1001", "/ai 本人请求", now)),
		docTurnComment("member", docFloor("two", "2002", "/ai fast 受限请求", now.Add(time.Second))),
		docTurnComment("member-again", docFloor("three", "2002", "/ai 继续", now.Add(2*time.Second))))
	first, second, third := sp.st.Triggers[0], sp.st.Triggers[1], sp.st.Triggers[2]
	owner := docTurnWorker(t, sp, h, node, c, first)
	owner.Session = "owner-session"
	deliverDocTurn(t, sp, owner, first)
	sp.workerSettled(t.Context(), owner, false)
	expectDocTurn(t, sent, first, "答复 "+first.ID)

	// Everyone else's turns get an ordinary worker of their own (without
	// consuming alias from message text or entering an ext-sandbox) while
	// preserving prompt-level restricted mode.
	if second.Alias != "" {
		t.Fatalf("non-owner doc turn consumed alias: %q", second.Alias)
	}
	member := docTurnWorker(t, sp, h, node, c, second)
	if member == owner || member.Session == owner.Session || member.Restricted || member.RestrictedLaunch || member.AskPermissions {
		t.Fatalf("non-owner doc turn did not get an ordinary worker: member=%+v owner=%+v", member, owner)
	}
	if strings.Contains(member.Cwd, "ext-sandbox") {
		t.Fatalf("doc worker unexpectedly used ext-sandbox cwd: %q", member.Cwd)
	}
	d, _, _, ok := sp.prepareDelivery(member.Name, member.PaneID, []*Trigger{second})
	if !ok || d.actor != larkMember || d.mode != larkRestricted {
		t.Fatalf("non-owner doc prepareDelivery = %+v, %t", d, ok)
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked(member.Name, []*Trigger{second}, false, "")
	sp.mu.Unlock()
	sp.workerSettled(t.Context(), member, false)
	expectDocTurn(t, sent, second, "答复 "+second.ID)

	// A pre-upgrade legacy restricted worker must be rejected and replaced.
	sp.mu.Lock()
	member.Restricted = true
	member.RestrictedLaunch = true
	member.Session = "legacy-restricted-doc-session"
	sp.mu.Unlock()
	third.Targets = []string{member.Name}
	if _, _, _, ok := sp.prepareDelivery(member.Name, member.PaneID, []*Trigger{third}); ok {
		t.Fatal("legacy restricted doc worker was accepted by prepareDelivery")
	}
	again := docTurnWorker(t, sp, h, node, c, third)
	if again == member || again.Restricted || again.Session != "" || !member.BotAgentRetiring {
		t.Fatalf("legacy restricted doc worker was not replaced cleanly: again=%+v old=%+v", again, member)
	}
}

func TestLarkDocAIRouterReplyAndLegacyReceipt(t *testing.T) {
	router := handlerCollie
	sp, h, c, sent := docTurnFixture(t, docAISettings{Handler: &router})
	now := time.Now().Add(5 * time.Second)
	fileDocTurns(t, h, c,
		docTurnComment("first", docFloor("floor", "1001", "/ai 问题甲", now)),
		docTurnComment("second", docFloor("floor", "1001", "/ai 问题乙", now)),
		docTurnComment("legacy", docFloor("floor", "1001", "/ai 历史问题", now)))
	tasks := sp.st.Triggers
	legacy := tasks[2]
	legacy.Thread = c.threadOf("legacy")
	if err := sp.saveDeliveryLocked([]Trigger{*legacy}, nil); err != nil {
		t.Fatal(err)
	}
	batch, _ := deliveryBatch(tasks[:2], routerName)
	if len(batch) != 1 || batch[0] != tasks[0] {
		t.Fatal("Router did not receive a single request with a reply ID")
	}
	// Reply in reverse order using the same document thread. The trigger ID
	// selects the original comment even when both have the same floor ID.
	for _, task := range []*Trigger{tasks[1], tasks[0], legacy} {
		if task.WaitForConvWorker || task.Targets[0] != routerName {
			t.Fatalf("wrong Router target: %+v", task)
		}
		answer := "答复 " + task.ID
		rec := httptest.NewRecorder()
		body, err := parseReply([]string{"--thread", task.Thread, "--re", task.ID}, strings.NewReader(answer), false)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(payload)))
		if rec.Code != 200 {
			t.Fatalf("reply to %s: %d %s", task.ID, rec.Code, rec.Body)
		}
		expectDocTurn(t, sent, task, answer)
	}

	c.Handler, c.Worker = handlerAgent, "document-worker"
	sp.st.Workers[c.Worker] = &Worker{Name: c.Worker, Thread: c.thread(), Conv: c.ID}
	waitFor(t, "new and legacy document receipts", func() bool {
		view, err := h.docAIView(c, true)
		if err != nil {
			t.Fatal(err)
		}
		if view.Worker != c.Worker {
			t.Fatalf("view worker = %q, want %q", view.Worker, c.Worker)
		}
		for _, name := range []string{"first", "second", "legacy"} {
			if statuses := view.Threads[name]; len(statuses) != 1 || statuses[0].State != extproto.DeliverySent {
				return false
			}
		}
		return true
	})
}

func (n *fakeAliasNode) agentList() map[string]any {
	agents := make([]map[string]any, 0, len(n.panes))
	for id, p := range n.panes {
		if p.kind == "" {
			continue
		}
		v := map[string]any{"pane_id": id, "workspace_id": p.ws, "cwd": p.cwd, "agent": p.kind, "agent_status": p.status, "interactive_ready": true}
		if p.name != "" {
			v["name"] = p.name
		}
		agents = append(agents, v)
	}
	return map[string]any{"agents": agents}
}

func (n *fakeAliasNode) lastTyped() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.typed) == 0 {
		return ""
	}
	return n.typed[len(n.typed)-1]
}

func TestLarkDocMemberQueueDoesNotHoldTheOwner(t *testing.T) {
	anyone := true
	sp, h, c, sent := docTurnFixture(t, docAISettings{Anyone: &anyone})
	node := docTurnNode(t, sp, h)
	now := time.Now().Add(5 * time.Second)
	fileDocTurns(t, h, c,
		docTurnComment("mine", docFloor("one", "1001", "/ai 本人请求", now)),
		docTurnComment("theirs", docFloor("two", "2002", "/ai 慢请求", now.Add(time.Second))))
	first, slow := sp.st.Triggers[0], sp.st.Triggers[1]
	owner := docTurnWorker(t, sp, h, node, c, first)
	deliverDocTurn(t, sp, owner, first)
	sp.workerSettled(t.Context(), owner, false)
	expectDocTurn(t, sent, first, "答复 "+first.ID)
	member := docTurnWorker(t, sp, h, node, c, slow)
	deliverDocTurn(t, sp, member, slow)

	fileDocTurns(t, h, c,
		docTurnComment("theirs", docFloor("three", "2002", "/ai 又一个", now.Add(2*time.Second))),
		docTurnComment("mine", docFloor("four", "1001", "/ai 本人又问", now.Add(3*time.Second))))
	waiting, mine := sp.st.Triggers[2], sp.st.Triggers[3]
	sp.unanswered = map[string]time.Time{}
	sp.tick(t.Context())
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(mine.Targets) != 1 || mine.Targets[0] != owner.Name {
		t.Errorf("the owner waits behind a member: %v", mine.Targets)
	}
	if len(waiting.Targets) != 0 {
		t.Errorf("the member's next request skipped their own turn: %v", waiting.Targets)
	}
}
