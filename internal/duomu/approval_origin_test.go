package duomu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDialogOriginFrozenAndProjected(t *testing.T) {
	sp, _, w, webhook := decisionTestSuper(t)
	w.Task = "fallback task"
	sp.mu.Lock()
	source := sp.addEntryLocked("user", mainThread, "Fix the pagination regression", "", "")
	sp.addEntryLocked("event", mainThread, "spawned "+w.Name, w.Name, "spawn")
	sp.mu.Unlock()

	sp.workerSettled(context.Background(), w, true)
	entry := sp.st.Entries[len(sp.st.Entries)-1]
	if entry.Ask.Origin == nil || entry.Ask.Origin.Entry != source.ID || entry.Ask.Origin.Text != "Fix the pagination regression" {
		t.Fatalf("recorded origin = %+v", entry.Ask.Origin)
	}
	for _, query := range []string{"id=" + entry.ID, "pane=" + w.PaneID} {
		d := decisionOf(t, sp, query)
		if d.Origin == nil || d.Origin.Entry != source.ID || d.Origin.Text != "Fix the pagination regression" {
			t.Fatalf("decision %s origin = %+v", query, d.Origin)
		}
	}

	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "A different later request", "", "")
	sp.addEntryLocked("event", mainThread, "reused worker", w.Name, "spawn")
	sp.mu.Unlock()
	if d := decisionOf(t, sp, "id="+entry.ID); d.Origin.Entry != source.ID || d.Origin.Text != "Fix the pagination regression" {
		t.Fatalf("old origin was rewritten: %+v", d.Origin)
	}
	flushTestNotifications(sp)
	if text := strings.Join(webhook(), "\n"); strings.Contains(text, "Fix the pagination regression") {
		t.Fatalf("origin leaked into notification: %s", text)
	}
}

func TestDialogOriginTaskFallbackAndOldRecord(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	w.Task = "Retry the migration and verify the rollback"
	approval := parseApproval(testDialog)
	sp.mu.Lock()
	entry := sp.addAskLocked(w, &approval, 0)
	sp.mu.Unlock()
	d := decisionOf(t, sp, "id="+entry.ID)
	if d.Origin == nil || d.Origin.Worker != w.Name || d.Origin.Text != w.Task {
		t.Fatalf("task fallback = %+v", d.Origin)
	}

	sp.mu.Lock()
	old := &Entry{ID: "e-old-origin", Role: "event", Thread: mainThread, Ref: w.Name, Tone: "blocked", Ask: &DialogAsk{Pane: w.PaneID, Sig: "old"}}
	sp.st.Entries = append(sp.st.Entries, old)
	sp.mu.Unlock()
	if d := decisionOf(t, sp, "id="+old.ID); d.Origin != nil {
		t.Fatalf("old record gained an origin: %+v", d.Origin)
	}
}

func TestDialogOriginSurvivesSameSignatureAndWorkerReuse(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	approval := parseApproval(testDialog)
	addSource := func(text string) *Entry {
		t.Helper()
		source := sp.addEntryLocked("user", mainThread, text, "", "")
		sp.addEntryLocked("event", mainThread, "spawned", w.Name, "spawn")
		return source
	}
	sp.mu.Lock()
	firstSource := addSource("first request")
	first := sp.addAskLocked(w, &approval, 0)
	addSource("second request")
	reopened := sp.addAskLocked(w, &approval, 0)
	if reopened != first || first.Ask.Origin.Entry != firstSource.ID {
		t.Fatalf("same dialog origin changed: %+v", reopened.Ask.Origin)
	}
	changed := approval
	changed.Question = "A different command?\n\n  git status"
	second := sp.addAskLocked(w, &changed, 0)
	sp.mu.Unlock()
	if second == first || second.Ask.Origin.Text != "second request" {
		t.Fatalf("new generation origin = %+v", second.Ask.Origin)
	}
	if d := decisionOf(t, sp, "id="+first.ID); d.Origin.Text != "first request" {
		t.Fatalf("old decision origin = %+v", d.Origin)
	}
}

func TestPresentApprovalAttachesOnlyMatchingOrigin(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	w.Task = "frozen task"
	approval := parseApproval(testDialog)
	sp.mu.Lock()
	sp.addAskLocked(w, &approval, 0)
	sp.mu.Unlock()
	if got := sp.s.presentApproval(approval, w.PaneID); got.Origin == nil || got.Origin.Text != w.Task {
		t.Fatalf("matching approval origin = %+v", got.Origin)
	}
	changed := approval
	changed.Question = "Another dialog?\n\n  git diff"
	if got := sp.s.presentApproval(changed, w.PaneID); got.Origin != nil {
		t.Fatalf("different signature inherited origin: %+v", got.Origin)
	}
}

func TestRemotePaneAskAttachesFrozenOrigin(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	w.Task = "remote frozen task"
	approval := parseApproval(testDialog)
	node := &Server{herdr: sp.s.herdr, node: true}
	hub, machine := remoteNode(t, f, node.NodeRoutes(), true)
	sp.s.herdr = hub
	w.PaneID = join(w.PaneID, machine.ID)
	sp.mu.Lock()
	sp.addAskLocked(w, &approval, 0)
	sp.mu.Unlock()
	mux := http.NewServeMux()
	mux.Handle(paneAskRoute, sp.s.routed(sp.s.paneAsk))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/panes/"+w.PaneID+"/ask", nil))
	var got struct {
		Approval Approval `json:"approval"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("remote ask = %d %s", rec.Code, rec.Body.String())
	}
	if got.Approval.Origin == nil || got.Approval.Origin.Text != w.Task {
		t.Fatalf("remote ask origin = %+v", got.Approval.Origin)
	}
}

func TestRemoteLiveAttachesFrozenOrigin(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	w.Task = "remote live task"
	w.PaneID = join(w.PaneID, "mac")
	approval := parseApproval(testDialog)
	sp.mu.Lock()
	sp.addAskLocked(w, &approval, 0)
	sp.mu.Unlock()
	payload, err := json.Marshal(map[string]any{"status": "blocked", "approval": approval, "approval_sig": askSig(approval)})
	if err != nil {
		t.Fatal(err)
	}
	frame := "event: live\ndata: " + string(payload) + "\n\n"
	stream := sp.s.filterNodeChatScrollback(context.Background(), io.NopCloser(strings.NewReader(frame)), w.PaneID)
	out, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"origin"`) || !strings.Contains(string(out), `"text":"remote live task"`) {
		t.Fatalf("remote live lost origin: %s", out)
	}
}
