package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDisplayRouterActorAndAliases(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"collie", "Duomu"},
		{"Collie", "Duomu"},
		{"COLLIE", "Duomu"},
		{"router", "Duomu"},
		{"Router", "Duomu"},
		{"duomu", "Duomu"},
		{"Duomu", "Duomu"},
		{"  collie  ", "Duomu"},
		{"you", "you"},
		{"cli", "cli"},
		{"collie-fix", "collie-fix"},
		{"worker-1", "worker-1"},
	}
	for _, tc := range cases {
		if got := displayRouterActor(tc.in); got != tc.want {
			t.Errorf("displayRouterActor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if normalizeWorkerCreatedBy("duomu") != routerName {
		t.Fatalf("normalizeWorkerCreatedBy(duomu) = %q, want %q", normalizeWorkerCreatedBy("duomu"), routerName)
	}
}

func TestSuperTimersNormalizesLegacyAndNewOwners(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := withTestSuper(&Server{}, sp)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/super/timers", s.superTimers)
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)

	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, &buf))
		return w
	}

	// Seed historical timers directly in state/DB with legacy owner values.
	now := sp.now()
	legacySpecs := []struct {
		id    string
		owner string
		want  string
	}{
		{"m101", "collie", "Duomu"},
		{"m102", "Collie", "Duomu"},
		{"m103", "router", "Duomu"},
		{"m104", "duomu", "Duomu"},
		{"m105", "you", "you"},
		{"m106", "cli", "cli"},
		{"m107", "collie-bot", "collie-bot"},
	}
	sp.mu.Lock()
	for _, ls := range legacySpecs {
		tm := &Timer{
			ID:        ls.id,
			Spec:      "daily 09:00",
			Thread:    mainThread,
			Text:      "check " + ls.id,
			NextRun:   now.Add(time.Hour),
			Enabled:   true,
			Owner:     ls.owner,
			CreatedAt: now,
		}
		sp.st.Timers = append(sp.st.Timers, tm)
	}
	sp.mu.Unlock()

	// Creating new timers via API canonicalizes legacy router aliases to "Duomu".
	for _, rawOwner := range []string{"collie", "router", "duomu"} {
		rec := postJSON("/api/super/timers", map[string]any{
			"spec":  "every 24h",
			"text":  "created by " + rawOwner,
			"owner": rawOwner,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/super/timers (%s): %d %s", rawOwner, rec.Code, rec.Body.String())
		}
		var created Timer
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.Owner != "Duomu" {
			t.Fatalf("created timer for owner=%q got %q, want Duomu", rawOwner, created.Owner)
		}
	}

	// GET /api/super/timers maps all legacy stored owners to "Duomu".
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/super/timers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super/timers: %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Timers []Timer `json:"timers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	gotByID := map[string]Timer{}
	for _, tm := range list.Timers {
		gotByID[tm.ID] = tm
	}
	for _, ls := range legacySpecs {
		tm, ok := gotByID[ls.id]
		if !ok {
			t.Fatalf("missing timer %s in response", ls.id)
		}
		if tm.Owner != ls.want {
			t.Errorf("timer %s (stored owner=%q): API owner = %q, want %q", ls.id, ls.owner, tm.Owner, ls.want)
		}
	}

	// Conflict payload (409) also normalizes legacy stored owner to "Duomu".
	conflictRec := postJSON("/api/super/timers/m101", map[string]any{
		"text":     "updated",
		"if_match": map[string]any{"text": "stale"},
	})
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("conflict response = %d %s, want 409", conflictRec.Code, conflictRec.Body.String())
	}
	var conflict struct {
		Timer Timer `json:"timer"`
	}
	if err := json.Unmarshal(conflictRec.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Timer.Owner != "Duomu" {
		t.Fatalf("conflict timer owner = %q, want Duomu", conflict.Timer.Owner)
	}
}

func TestCLITimerOwnerFromEnv(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	if got := displayRouterActor(by()); got != "Duomu" {
		t.Fatalf("with HERDR_PANE_ID: displayRouterActor(by()) = %q, want Duomu", got)
	}
	t.Setenv("HERDR_PANE_ID", "")
	if got := displayRouterActor(by()); got != "cli" {
		t.Fatalf("without HERDR_PANE_ID: displayRouterActor(by()) = %q, want cli", got)
	}
}

func TestLegacyActorMappingAcrossDecisionsAPNSActivityAndWorkerShow(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	// Decisions: entryTask normalizes legacy router Ref/Worker to Duomu.
	eRouterAsk := &Entry{ID: "e1", Ref: "collie", Ask: &DialogAsk{Pane: "w1:p1"}}
	if got := entryTask(eRouterAsk); got != "Duomu" {
		t.Fatalf("entryTask(router ask) = %q, want Duomu", got)
	}
	eWorkerAsk := &Entry{ID: "e2", Ref: "fix-bug", Ask: &DialogAsk{Pane: "w2:p1"}}
	if got := entryTask(eWorkerAsk); got != "fix-bug" {
		t.Fatalf("entryTask(worker ask) = %q, want fix-bug", got)
	}

	// APNs: router error/done entries must not leak "collie" as task label.
	if got := apnsSafeTaskLabel(&Entry{ID: "e3", Ref: "collie", Tone: "error"}); got != "" {
		t.Fatalf("apnsSafeTaskLabel(collie) = %q, want empty", got)
	}
	if got := apnsSafeTaskLabel(&Entry{ID: "e4", Ref: "fix-bug", Tone: "done"}); got != "fix-bug" {
		t.Fatalf("apnsSafeTaskLabel(fix-bug) = %q, want fix-bug", got)
	}

	// Timer history ref label normalizes worker:collie -> Duomu.
	if got := sp.timerRunRefLabel("worker:collie"); got != "Duomu" {
		t.Fatalf("timerRunRefLabel(worker:collie) = %q, want Duomu", got)
	}
	if got := sp.timerRunRefLabel("worker:fix-bug"); got != "fix-bug" {
		t.Fatalf("timerRunRefLabel(worker:fix-bug) = %q, want fix-bug", got)
	}

	// Activity logs: dialog settled for router ref renders Duomu, not collie.
	now := time.Now()
	win := &attentionWindowEntries{
		from: now.Add(-time.Hour),
		to:   now.Add(time.Hour),
		byID: map[string]*Entry{
			"e10": {
				ID:  "e10",
				At:  now.Add(-5 * time.Minute),
				Ref: "collie",
				Ask: &DialogAsk{
					Pane:    "w1:p1",
					Choices: []string{"Yes", "No"},
					Done:    &Answer{Choice: "Yes", By: byCollie, At: now.Add(-4 * time.Minute)},
				},
			},
		},
	}
	logs := sp.projectAttentionLogs(win)
	if len(logs) != 1 {
		t.Fatalf("projectAttentionLogs len = %d, want 1", len(logs))
	}
	if logs[0].Session != "Duomu" || !strings.Contains(logs[0].Summary, "替 Duomu 完成终端确认") {
		t.Fatalf("projected dialog log = %+v, want Session=Duomu and Duomu summary", logs[0])
	}

	// Worker show prints "by Duomu" for CreatedBy="collie".
	shown := sp.showWorker(context.Background(), Worker{
		Name:      "fix-bug",
		Kind:      "codex",
		Thread:    mainThread,
		CreatedBy: "collie",
		CreatedAt: now,
		Task:      "fix it",
	}, time.Time{})
	if !strings.Contains(shown, "by Duomu") || strings.Contains(shown, "by collie") {
		t.Fatalf("showWorker output leaked legacy creator:\n%s", shown)
	}

	// CLI search formatting maps legacy stored entry role "collie" to "Duomu".
	hitLine := formatSearchHit(1, SearchHit{
		ID:      "e99",
		Kind:    searchKindEntry,
		Role:    "collie",
		At:      now,
		Snippet: "summary",
	})
	if !strings.Contains(hitLine, "(Duomu)") || strings.Contains(hitLine, "(collie)") {
		t.Fatalf("formatSearchHit leaked legacy role: %q", hitLine)
	}

	// Event delivery header maps internal hub/router sources to "from Duomu",
	// while preserving worker names ("router", "duomu") and external/webhook
	// senders (e.g. GitHub user "collie") verbatim.
	deliveryCases := []struct {
		name   string
		source string
		thread string
		from   string
		want   string
	}{
		{name: "system/routerName", source: "system", thread: mainThread, from: routerName, want: " · from Duomu · "},
		{name: "system/watchdog", source: "system", thread: mainThread, from: "watchdog", want: " · from watchdog · "},
		{name: "router/collie", source: "router", thread: mainThread, from: "collie", want: " · from Duomu · "},
		{name: "task-followup/collie", source: taskFollowupSource, thread: mainThread, from: routerName, want: " · from Duomu · "},
		{name: "inbox-draft-result/collie", source: inboxDraftResultSource, thread: mainThread, from: "collie", want: " · from Duomu · "},
		{name: "ext-feedback/collie", source: extFeedbackSource, thread: mainThread, from: "collie", want: " · from Duomu · "},
		{name: "auto-pick/collie", source: autoPickSource, thread: mainThread, from: "collie", want: " · from Duomu · "},
		{name: "worker/router", source: "worker", thread: mainThread, from: "router", want: " · from router · "},
		{name: "worker/duomu", source: "worker", thread: mainThread, from: "duomu", want: " · from duomu · "},
		{name: "webhook:github/collie", source: "webhook:github", thread: "github:org/repo#1", from: "collie", want: " · from collie · "},
		{name: "ext:larkx/collie", source: "ext:larkx", thread: "ext:larkx:oc_1", from: "collie", want: " · from collie · "},
		{name: "chat/you", source: "chat", thread: mainThread, from: "you", want: " · from you · "},
	}
	for _, tc := range deliveryCases {
		t.Run(tc.name, func(t *testing.T) {
			got := sp.deliveryPrompt("worker-1", "duomu", []*Trigger{{
				ID:     "t99",
				Thread: tc.thread,
				Source: tc.source,
				From:   tc.from,
				Text:   "hello",
				At:     now,
			}}, larkDelivery{}, false, 0)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("deliveryPrompt(%s, from=%q) missing %q:\n%s", tc.source, tc.from, tc.want, got)
			}
		})
	}
}
