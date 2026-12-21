package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// guardPane builds an idle agent pane (or a shell when kind is "") whose
// process group and session the tests switch to model what can happen in a
// pane between a page drawing it and the page writing to it.
func guardPane(t *testing.T, kind, session string, group int) (*Server, *fakeHerdr, *fakePane, string) {
	t.Helper()
	s, f, pane := chatServer(t, 0, kind)
	p := f.panes[pane]
	p.sim, p.session = true, session
	p.status = "idle"
	if kind == "" {
		p.status = "unknown"
	}
	p.shellPID, p.foregroundPID, p.fgGroup = 100, group, group
	p.foregroundName = kind
	if group == 100 {
		p.foregroundName = "zsh"
	}
	return s, f, p, pane
}

func postPane(t *testing.T, s *Server, pane, action, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/panes/"+pane+"/"+action, strings.NewReader(body))
	got := httptest.NewRecorder()
	s.NodeRoutes().ServeHTTP(got, req)
	return got
}

func paneChangedReason(t *testing.T, got *httptest.ResponseRecorder) (string, paneTarget) {
	t.Helper()
	if got.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", got.Code, got.Body.String())
	}
	var body struct {
		Code    string
		Reason  string
		Current paneTarget
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || body.Code != paneChangedCode {
		t.Fatalf("body %s: code %q, %v", got.Body.String(), body.Code, err)
	}
	return body.Reason, body.Current
}

// Scenario 1: the page drew a Claude conversation; the agent has since
// exited and the pane is a shell. The message must not run as a command.
func TestStaleSubmitToExitedAgentIsRefused(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-a", 200)
	p.kind, p.session, p.fgGroup, p.foregroundPID, p.foregroundName = "", "", 100, 100, "zsh"
	p.status = "unknown"

	got := postPane(t, s, pane, "submit", `{"text":"touch EXECUTED; echo hi","expect":{"kind":"claude","session":"sess-a","gen":"200"}}`)
	if reason, cur := paneChangedReason(t, got); reason != paneChangedShell || cur.Kind != "" || cur.Gen != "100" {
		t.Fatalf("reason %q current %+v, want shell with the shell's group", reason, cur)
	}
	if n := f.count("pane.send_text") + f.count("pane.send_keys") + f.count("agent.prompt"); n != 0 {
		t.Fatalf("%d writes reached the shell: %q", n, p.writes)
	}
}

// Scenario 1': herdr still labels the pane Claude, but the agent crashed and
// its shell is in the foreground. Neither a page nor a Router delivery may
// type into it.
func TestStaleAgentLabelOverAShellIsRefused(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "", 100) // group 100 is the shell's

	got := postPane(t, s, pane, "submit", `{"text":"rm -rf build","expect":{"kind":"claude"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedShell {
		t.Fatalf("reason %q, want shell", reason)
	}
	err := s.herdr.Prompt(t.Context(), pane, "[collie] 1 new event")
	if !isPaneChanged(err) {
		t.Fatalf("Router prompt error = %v, want pane_changed", err)
	}
	if n := f.count("agent.prompt") + f.count("pane.send_text"); n != 0 || len(p.said) != 0 {
		t.Fatalf("delivered into the shell: %d writes, said %q", n, p.said)
	}
}

// Scenario 2: the pane switched from conversation A to B (/clear, /resume),
// with or without a session id to tell them apart.
func TestStaleSubmitToSwitchedSessionIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, expect, reason string
		session              string
		group                int
	}{
		{name: "resumed another session", expect: `{"kind":"codex","session":"sess-a","gen":"200"}`, session: "sess-b", group: 200, reason: paneChangedSession},
		{name: "relaunched without a session", expect: `{"kind":"codex","gen":"200"}`, group: 201, reason: paneChangedProcess},
		{name: "relaunched before reporting a session", expect: `{"kind":"codex","session":"sess-a","gen":"200"}`, group: 201, reason: paneChangedProcess},
		{name: "another agent", expect: `{"kind":"claude","session":"sess-a"}`, session: "sess-a", group: 200, reason: paneChangedKind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, p, pane := guardPane(t, "codex", tc.session, tc.group)
			got := postPane(t, s, pane, "submit", `{"text":"this reply is for A","expect":`+tc.expect+`}`)
			if reason, _ := paneChangedReason(t, got); reason != tc.reason {
				t.Fatalf("reason %q, want %q", reason, tc.reason)
			}
			if f.count("agent.prompt") != 0 || len(p.said) != 0 {
				t.Fatalf("B got A's message: %q", p.said)
			}
		})
	}
}

// Scenario 3: closing from a stale page must not close the session that
// replaced the one the page showed.
func TestStaleCloseIsRefused(t *testing.T) {
	s, f, _, pane := guardPane(t, "codex", "sess-b", 201)
	got := postPane(t, s, pane, "close", `{"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
	if reason, cur := paneChangedReason(t, got); reason != paneChangedProcess || cur.Session != "sess-b" {
		t.Fatalf("reason %q current %+v", reason, cur)
	}
	if f.panes[pane] == nil || f.count("pane.close") != 0 {
		t.Fatal("the new session's pane was closed")
	}
}

func TestCloseOfAnExitedAgentStillCloses(t *testing.T) {
	s, f, p, pane := guardPane(t, "codex", "sess-a", 200)
	p.kind, p.session, p.fgGroup = "", "", 100
	p.foregroundPID, p.foregroundName = 100, "zsh"
	got := postPane(t, s, pane, "close", `{"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
	if got.Code != http.StatusOK || f.panes[pane] != nil {
		t.Fatalf("status %d (%s); pane left: %v", got.Code, got.Body.String(), f.panes[pane] != nil)
	}
}

func TestStaleWorkspaceCloseIsRefused(t *testing.T) {
	s, f, _, pane := guardPane(t, "claude", "sess-b", 200)
	req := httptest.NewRequest(http.MethodPost, "/api/workspaces/w1/close", strings.NewReader(`{"pane":"`+pane+`@mac","expect":{"kind":"claude","session":"sess-a"}}`))
	got := httptest.NewRecorder()
	s.NodeRoutes().ServeHTTP(got, req)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedSession {
		t.Fatalf("reason %q", reason)
	}
	if f.ws["w1"] == "" {
		t.Fatal("workspace closed")
	}
}

// The same writes with a matching target, or with none (an older page), go
// through as before.
func TestMatchingOrMissingTargetWrites(t *testing.T) {
	for _, tc := range []struct{ name, kind, session, body, action string }{
		{"agent submit", "claude", "sess-a", `{"text":"hello","expect":{"kind":"claude","session":"sess-a","gen":"200"}}`, "submit"},
		{"agent submit, older page", "claude", "sess-a", `{"text":"hello"}`, "submit"},
		{"agent submit, gen unknown to the page", "claude", "sess-a", `{"text":"hello","expect":{"kind":"claude","session":"sess-a"}}`, "submit"},
		{"shell submit", "", "", `{"text":"ls","expect":{"kind":""}}`, "submit"},
		{"terminal keys", "claude", "sess-b", `{"keys":["esc"],"expect":{"kind":"claude","gen":"200"}}`, "keys"},
		{"terminal text", "", "", `{"text":"ls","expect":{"kind":"","gen":"200"}}`, "text"},
		{"close", "claude", "sess-a", `{"expect":{"kind":"claude","session":"sess-a","gen":"200"}}`, "close"},
		{"close, older page", "claude", "sess-a", `{}`, "close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, p, pane := guardPane(t, tc.kind, tc.session, 200)
			got := postPane(t, s, pane, tc.action, tc.body)
			if got.Code != http.StatusOK {
				t.Fatalf("status %d: %s", got.Code, got.Body.String())
			}
			switch tc.action {
			case "submit":
				if tc.kind != "" && (len(p.said) != 1 || p.said[0] != "hello") {
					t.Fatalf("said %q", p.said)
				}
				if tc.kind == "" && (len(p.writes) != 1 || p.writes[0] != "ls") {
					t.Fatalf("writes %q", p.writes)
				}
			case "close":
				if f.panes[pane] != nil {
					t.Fatal("pane not closed")
				}
			}
		})
	}
}

// Terminal keys name the program on screen, not the conversation: a /clear
// the human typed there must not block the next key.
func TestTerminalKeysIgnoreSessionButNotProcess(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-b", 200)
	if got := postPane(t, s, pane, "keys", `{"keys":["enter"],"expect":{"kind":"claude","gen":"200"}}`); got.Code != http.StatusOK {
		t.Fatalf("status %d: %s", got.Code, got.Body.String())
	}
	p.fgGroup, p.foregroundPID = 300, 300
	got := postPane(t, s, pane, "keys", `{"keys":["enter"],"expect":{"kind":"claude","gen":"200"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedProcess {
		t.Fatalf("reason %q", reason)
	}
	if n := f.count("pane.send_keys"); n != 1 {
		t.Fatalf("send_keys = %d, want only the first", n)
	}
}

// A shell submit checks again before its Enter: text typed while the pane
// changed hands stays unsubmitted.
func TestShellSubmitChecksBeforeEnter(t *testing.T) {
	s, f, p, pane := guardPane(t, "", "", 100)
	f.panes[pane].foregroundName = "zsh"
	var once sync.Once
	f.afterSendText = func() {
		once.Do(func() { p.kind, p.fgGroup, p.foregroundPID, p.foregroundName = "claude", 300, 300, "claude" })
	}
	got := postPane(t, s, pane, "submit", `{"text":"make deploy","expect":{"kind":"","gen":"100"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedKind {
		t.Fatalf("reason %q", reason)
	}
	if n := f.count("pane.send_keys"); n != 0 {
		t.Fatalf("Enter pressed %d times after the pane changed", n)
	}
}

// Prompt's read-back presses Enter again when the agent lost the first one.
// If the pane switched sessions meanwhile, that Enter is refused.
func TestPromptReadBackEnterIsChecked(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-a", 200)
	p.onPrompt = func(text string) {
		p.box += text // typed, Enter lost
		p.session = "sess-b"
	}
	got := postPane(t, s, pane, "submit", `{"text":"for A only","expect":{"kind":"claude","session":"sess-a","gen":"200"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedSession {
		t.Fatalf("reason %q", reason)
	}
	if len(p.said) != 0 || f.count("pane.send_keys") != 0 {
		t.Fatalf("B took A's message: said %q, keys %q", p.said, p.sentKeys)
	}
}

// A request's check and its write happen under the pane's write lock: a
// second writer switching the pane can't land between them.
func TestPaneWriteLockKeepsCheckAndWriteTogether(t *testing.T) {
	h := &Herdr{}
	var mu sync.Mutex
	identity := "A"
	checking := make(chan struct{})
	ctx := context.WithValue(t.Context(), paneGuardKey{}, &paneGuard{pane: "w1:p1", check: func(context.Context) error {
		mu.Lock()
		ok := identity == "A"
		mu.Unlock()
		close(checking)
		time.Sleep(30 * time.Millisecond) // a slow herdr read
		if !ok {
			return &paneChangedError{Reason: paneChangedSession}
		}
		return nil
	}})
	var wroteInto string
	done := make(chan error, 1)
	go func() {
		done <- h.writePane(ctx, "w1:p1", func() error {
			mu.Lock()
			wroteInto = identity
			mu.Unlock()
			return nil
		})
	}()
	<-checking
	if err := h.writePane(t.Context(), "w1:p1", func() error { // someone types /clear
		mu.Lock()
		identity = "B"
		mu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if wroteInto != "A" {
		t.Fatalf("checked write landed in %s", wroteInto)
	}
}

// Many pages and a switcher racing on one pane: no checked write ever lands
// in a session other than the one it named.
func TestConcurrentCheckedWritesNeverCrossSessions(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-a", 200)
	var violations []string
	f.beforeWrite = func(method string) {
		if p.session != "sess-a" && (method == "agent.prompt" || method == "pane.send_text") {
			violations = append(violations, method+" into "+p.session)
		}
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			ctx := s.withPaneTarget(t.Context(), pane, &paneTarget{Kind: "claude", Session: "sess-a"})
			err := s.herdr.SendText(ctx, pane, "x")
			if err != nil && !isPaneChanged(err) {
				t.Error(err)
			}
			if i == 4 {
				// A switcher that goes through Collie too.
				s.herdr.writePane(t.Context(), pane, func() error {
					f.mu.Lock()
					p.session = "sess-b"
					f.mu.Unlock()
					return nil
				})
			}
		})
	}
	wg.Wait()
	if len(violations) != 0 {
		t.Fatalf("checked writes crossed sessions: %v", violations)
	}
}

func TestPaneWriteLockRespectsContextCancelAndWakesQueuedReaders(t *testing.T) {
	h := &Herdr{}
	const pane = "w1:p1"

	// 1. Hold shared lock with R1, queue exclusive writer W1 with short timeout,
	// and queue shared reader R2 behind W1. When W1's context expires, W1 must
	// return context.DeadlineExceeded promptly without running check/write, AND
	// R2 must immediately acquire the shared lock while R1 is still held.
	r1Held := make(chan struct{})
	releaseR1 := make(chan struct{})
	r1Done := make(chan error, 1)
	go func() {
		r1Done <- h.writePane(t.Context(), pane, func() error {
			close(r1Held)
			<-releaseR1
			return nil
		})
	}()
	<-r1Held

	w1Ran := false
	w1Ctx, w1Cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer w1Cancel()
	w1Ctx = context.WithValue(w1Ctx, paneGuardKey{}, &paneGuard{
		pane: pane,
		check: func(context.Context) error {
			w1Ran = true
			return nil
		},
	})
	w1Done := make(chan error, 1)
	w1Start := time.Now()
	go func() {
		w1Done <- h.writePane(w1Ctx, pane, func() error {
			w1Ran = true
			return nil
		})
	}()

	time.Sleep(15 * time.Millisecond)
	r2Done := make(chan error, 1)
	go func() {
		r2Done <- h.writePane(t.Context(), pane, func() error { return nil })
	}()

	var w1Err error
	select {
	case w1Err = <-w1Done:
	case <-time.After(300 * time.Millisecond):
		close(releaseR1)
		<-w1Done
		<-r2Done
		<-r1Done
		t.Fatal("cancelled writer blocked on pane lock past 50ms deadline")
	}
	w1Elapsed := time.Since(w1Start)
	if !errors.Is(w1Err, context.DeadlineExceeded) {
		t.Fatalf("cancelled writer err = %v, want DeadlineExceeded", w1Err)
	}
	if w1Ran {
		t.Fatalf("cancelled writer executed check/write after deadline")
	}
	if w1Elapsed >= 250*time.Millisecond {
		t.Fatalf("cancelled writer waited %v instead of cancelling at ~50ms", w1Elapsed)
	}

	// R2 must unblock even though R1 has not released yet!
	select {
	case err := <-r2Done:
		if err != nil {
			t.Fatalf("queued reader R2 failed: %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		close(releaseR1)
		t.Fatal("queued reader R2 remained stuck after queued writer W1 cancelled")
	}

	close(releaseR1)
	if err := <-r1Done; err != nil {
		t.Fatalf("R1 failed: %v", err)
	}
}

// A shell's foreground group changes with every command it runs: typing
// into cat, pressing Ctrl+C and typing at the prompt again are all writes to
// the same shell, even from a page that still names the group it saw first.
func TestShellCommandsDoNotChangeAShellTarget(t *testing.T) {
	s, f, p, pane := guardPane(t, "", "", 100)
	p.fgGroup, p.foregroundPID, p.foregroundName = 300, 300, "cat"
	for _, body := range []string{
		`{"text":"hello world\r","expect":{"kind":""}}`,
		`{"text":"hello world\r","expect":{"kind":"","gen":"100"}}`, // a page from before the fix
	} {
		if got := postPane(t, s, pane, "text", body); got.Code != http.StatusOK {
			t.Fatalf("typing into cat: %d %s", got.Code, got.Body.String())
		}
	}
	p.fgGroup, p.foregroundPID, p.foregroundName = 100, 100, "zsh"
	if got := postPane(t, s, pane, "keys", `{"keys":["ctrl+c"],"expect":{"kind":"","gen":"300"}}`); got.Code != http.StatusOK {
		t.Fatalf("back at the prompt: %d %s", got.Code, got.Body.String())
	}
	// An agent appearing in it is still a different program.
	p.kind, p.fgGroup, p.foregroundPID, p.foregroundName = "claude", 400, 400, "claude"
	got := postPane(t, s, pane, "text", `{"text":"ls\r","expect":{"kind":""}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedKind {
		t.Fatalf("reason %q", reason)
	}
	if n := f.count("pane.send_text") + f.count("pane.send_keys"); n != 3 {
		t.Fatalf("%d writes, want the three to the shell", n)
	}
}

// Keys typed on an agent's screen name only the agent: an editor it opens
// takes the foreground without the agent being gone.
func TestTerminalKeysToAnAgentIgnoreItsChildren(t *testing.T) {
	s, _, p, pane := guardPane(t, "claude", "sess-a", 200)
	p.fgGroup, p.foregroundPID, p.foregroundName = 250, 250, "vim"
	if got := postPane(t, s, pane, "keys", `{"keys":["esc"],"expect":{"kind":"claude"}}`); got.Code != http.StatusOK {
		t.Fatalf("%d %s", got.Code, got.Body.String())
	}
}

// The agent exited and a program now runs at the shell: closing would end
// that program, not an idle shell.
func TestCloseRefusesAProgramLeftAfterTheAgent(t *testing.T) {
	s, f, p, pane := guardPane(t, "codex", "sess-a", 200)
	p.kind, p.session, p.status = "", "", "unknown"
	p.fgGroup, p.foregroundPID, p.foregroundName = 300, 300, "vim"
	got := postPane(t, s, pane, "close", `{"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedKind {
		t.Fatalf("reason %q", reason)
	}
	if f.panes[pane] == nil {
		t.Fatal("closed the program the person started")
	}
}

// A Router delivery names no target, but every write it makes, the Enter
// pressed again after the read-back included, refuses a bare shell: an
// agent that crashed meanwhile leaves its label behind.
func TestUncheckedPromptRefusesAShellAtEveryWrite(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-a", 200)
	p.onPrompt = func(text string) {
		p.box += text // typed, Enter lost
		p.fgGroup, p.foregroundPID, p.foregroundName = 100, 100, "zsh"
	}
	err := s.herdr.Prompt(context.Background(), pane, "deploy it")
	if !isPaneChanged(err) {
		t.Fatalf("err %v, want pane changed", err)
	}
	if n := f.count("pane.send_keys") + f.count("pane.send_text"); n != 0 {
		t.Fatalf("%d writes to the shell: keys %q", n, p.sentKeys)
	}
}

func TestModelSwitchChecksTarget(t *testing.T) {
	s, f, _, pane := guardPane(t, "codex", "sess-b", 200)
	got := postPane(t, s, pane, "model", `{"kind":"codex","model":"gpt-5","effort":"high","from":["gpt-4","low"],"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedSession {
		t.Fatalf("reason %q", reason)
	}
	if n := f.count("agent.prompt") + f.count("pane.send_text") + f.count("pane.send_keys"); n != 0 {
		t.Fatalf("%d writes reached session B", n)
	}
}

func TestWorkspaceCloseOfAMissingPaneSaysGone(t *testing.T) {
	s, f, _, _ := guardPane(t, "claude", "sess-a", 200)
	req := httptest.NewRequest(http.MethodPost, "/api/workspaces/w1/close", strings.NewReader(`{"pane":"w1:p9","expect":{"kind":"claude"}}`))
	got := httptest.NewRecorder()
	s.NodeRoutes().ServeHTTP(got, req)
	if reason, _ := paneChangedReason(t, got); reason != paneChangedGone {
		t.Fatalf("reason %q", reason)
	}
	if f.ws["w1"] == "" {
		t.Fatal("workspace closed")
	}
}

func TestChangedFromComparesGenOnlyForAgents(t *testing.T) {
	for _, tc := range []struct {
		name string
		want paneTarget
		live paneLook
		out  string
	}{
		{"shell ran a command", paneTarget{Gen: "100"}, paneLook{paneTarget: paneTarget{Gen: "300"}}, ""},
		{"agent relaunched", paneTarget{Kind: "codex", Gen: "200"}, paneLook{paneTarget: paneTarget{Kind: "codex", Gen: "300"}}, paneChangedProcess},
		{"agent left a bare shell", paneTarget{Kind: "codex"}, paneLook{paneTarget: paneTarget{Gen: "100"}, bareShell: true}, paneChangedShell},
		{"agent left a program", paneTarget{Kind: "codex"}, paneLook{paneTarget: paneTarget{Gen: "300"}}, paneChangedKind},
		{"agent left, herdr can't say", paneTarget{Kind: "codex"}, paneLook{}, paneChangedShell},
		{"session unknown to a hub", paneTarget{Kind: "codex", Session: "a"}, paneLook{paneTarget: paneTarget{Kind: "codex"}, sessionUnknown: true}, ""},
		{"session reported to a hub", paneTarget{Kind: "codex", Session: "a"}, paneLook{paneTarget: paneTarget{Kind: "codex", Session: "b"}}, paneChangedSession},
	} {
		if got := tc.want.changedFrom(tc.live); got != tc.out {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.out)
		}
	}
}

// A failed process read is not an exited agent: closing must not end the
// program that may be running there.
func TestCloseRefusesWhenTheProcessReadFails(t *testing.T) {
	s, f, p, pane := guardPane(t, "codex", "sess-a", 200)
	p.kind, p.session, p.status = "", "", "unknown"
	p.fgGroup, p.foregroundPID, p.foregroundName = 300, 300, "vim"
	f.processInfoError = &HerdrError{Code: "timeout", Message: "node reconnecting"}
	got := postPane(t, s, pane, "close", `{"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
	if got.Code == http.StatusOK || f.panes[pane] == nil || f.count("pane.close") != 0 {
		t.Fatalf("status %d (%s): closed the program after a failed read", got.Code, got.Body.String())
	}
}

// A herdr without pane.process_info can't say: an exited agent closes as before.
func TestCloseOfAnExitedAgentWithoutProcessInfoStillCloses(t *testing.T) {
	for _, code := range []string{"unknown_method", "invalid_request"} {
		t.Run(code, func(t *testing.T) {
			s, f, p, pane := guardPane(t, "codex", "sess-a", 200)
			p.kind, p.session = "", ""
			f.processInfoError = &HerdrError{Code: code}
			got := postPane(t, s, pane, "close", `{"expect":{"kind":"codex","session":"sess-a","gen":"200"}}`)
			if got.Code != http.StatusOK || f.panes[pane] != nil {
				t.Fatalf("status %d (%s)", got.Code, got.Body.String())
			}
		})
	}
}

func TestUncheckedPromptRefusesWhenTheProcessReadFails(t *testing.T) {
	s, f, _, pane := guardPane(t, "claude", "sess-a", 200)
	f.processInfoError = &HerdrError{Code: "timeout"}
	if err := s.herdr.Prompt(context.Background(), pane, "deploy it"); err == nil {
		t.Fatal("prompt sent without knowing what runs in the pane")
	}
	if n := f.count("agent.prompt") + f.count("pane.send_keys") + f.count("pane.send_text"); n != 0 {
		t.Fatalf("%d writes after a failed process read", n)
	}
}

// The conversation view keeps its last target when a process read fails
// instead of sending one without the process group.
func TestChatTargetReportsAFailedProcessRead(t *testing.T) {
	s, f, _, pane := guardPane(t, "claude", "sess-a", 200)
	if got, err := s.chatTarget(context.Background(), pane, "claude", agentDetail{}); err != nil || got.Gen != "200" {
		t.Fatalf("target %+v, err %v", got, err)
	}
	f.processInfoError = &HerdrError{Code: "timeout"}
	if _, err := s.chatTarget(context.Background(), pane, "claude", agentDetail{}); err == nil {
		t.Fatal("a failed process read gave a target without its process group")
	}
}

// A chat stream whose first process read fails names no target, rather than
// a bare shell's: that would let a message for the agent run in a shell, or
// refuse one while the agent is there. The target follows once a read works.
func TestChatStreamNamesNoTargetBeforeAProcessRead(t *testing.T) {
	s, f, _, pane := guardPane(t, "claude", "sess-a", 200)
	f.mu.Lock()
	f.processInfoError = &HerdrError{Code: "timeout"}
	f.mu.Unlock()
	time.AfterFunc(1200*time.Millisecond, func() {
		f.mu.Lock()
		f.processInfoError = nil
		f.mu.Unlock()
	})
	var metas []map[string]json.RawMessage
	for _, ev := range paneChatEvents(t, s, pane, 4*time.Second) {
		if data, ok := strings.CutPrefix(ev, "meta "); ok {
			var m map[string]json.RawMessage
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatal(err)
			}
			metas = append(metas, m)
		}
	}
	if len(metas) < 2 {
		t.Fatalf("metas %v: want one before the read works and one after", metas)
	}
	if _, ok := metas[0]["target"]; ok {
		t.Fatalf("first meta names target %s before any process read worked", metas[0]["target"])
	}
	var last paneTarget
	if err := json.Unmarshal(metas[len(metas)-1]["target"], &last); err != nil || last.Kind != "claude" || last.Gen != "200" {
		t.Fatalf("last target %s (%v), want claude gen 200", metas[len(metas)-1]["target"], err)
	}
}

// Refreshing titles keeps a pane's last Gen when its process read fails,
// rather than clearing the guard writes and closes rely on.
func TestLocalSessionsKeepGenWhenTheProcessReadFails(t *testing.T) {
	s, f, _, pane := guardPane(t, "claude", "sess-a", 200)
	prev := s.localSessions(t.Context(), projectPaths{}, nil)
	if prev[pane].Gen != "200" {
		t.Fatalf("gen %q, want 200", prev[pane].Gen)
	}
	f.mu.Lock()
	f.processInfoError = &HerdrError{Code: "timeout"}
	f.mu.Unlock()
	if got := s.localSessions(t.Context(), projectPaths{}, prev)[pane].Gen; got != "200" {
		t.Fatalf("gen %q after a failed read, want the last one 200", got)
	}
}

// When a pane switches from shell to agent and the process read fails,
// streamChat must clear the stale shell target and omit target until a fresh
// read succeeds, rather than pairing kind:"claude" with target:{kind:""}.
func TestChatStreamClearsTargetOnKindSwitchWhenProcessReadFails(t *testing.T) {
	s, f, p, pane := guardPane(t, "", "", 100)
	p.fgGroup, p.foregroundPID, p.foregroundName = 100, 100, "zsh"

	// After the initial shell target is sent, switch to claude while processInfo fails,
	// then let processInfo recover on a subsequent tick.
	time.AfterFunc(400*time.Millisecond, func() {
		f.mu.Lock()
		p.kind, p.session, p.status = "claude", "sess-a", "idle"
		p.fgGroup, p.foregroundPID, p.foregroundName = 200, 200, "claude"
		f.processInfoError = &HerdrError{Code: "timeout"}
		f.mu.Unlock()
	})
	time.AfterFunc(1500*time.Millisecond, func() {
		f.mu.Lock()
		f.processInfoError = nil
		f.mu.Unlock()
	})

	type metaMsg struct {
		Kind   string      `json:"kind"`
		Target *paneTarget `json:"target"`
	}
	var metas []metaMsg
	for _, ev := range paneChatEvents(t, s, pane, 3500*time.Millisecond) {
		if data, ok := strings.CutPrefix(ev, "meta "); ok {
			var m metaMsg
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatal(err)
			}
			metas = append(metas, m)
		}
	}
	sawClaudeWithoutTarget := false
	sawClaudeWithTarget := false
	for _, m := range metas {
		if m.Kind == "claude" && m.Target != nil && m.Target.Kind != "claude" {
			t.Fatalf("emitted mismatched target on kind switch: %+v (target=%+v)", m, *m.Target)
		}
		if m.Kind == "claude" && m.Target == nil {
			sawClaudeWithoutTarget = true
		}
		if m.Kind == "claude" && m.Target != nil && m.Target.Kind == "claude" && m.Target.Gen == "200" {
			sawClaudeWithTarget = true
		}
	}
	if !sawClaudeWithoutTarget {
		t.Fatalf("expected intermediate claude meta without stale target, got %+v", metas)
	}
	if !sawClaudeWithTarget {
		t.Fatalf("expected recovered claude meta with gen 200, got %+v", metas)
	}
}

// When an agent switches sessions (new transcript) and the process read fails,
// streamChat clears the old session target, omits target, and retries on the
// next 700ms tick instead of keeping the old session for chatTargetEvery (2s).
func TestChatStreamClearsTargetOnSessionSwitchWhenProcessReadFails(t *testing.T) {
	s, f, p, pane := guardPane(t, "claude", "sess-a", 200)
	s.home = t.TempDir()
	cwd := filepath.Join(s.home, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	slug := strings.NewReplacer("/", "-", "_", "-").Replace(cwd)
	logDir := filepath.Join(s.home, ".claude", "projects", slug)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"sess-a", "sess-b"} {
		line := `{"type":"user","message":{"content":"hi ` + sid + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(logDir, sid+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.cwd = cwd

	time.AfterFunc(400*time.Millisecond, func() {
		f.mu.Lock()
		p.session = "sess-b"
		f.processInfoError = &HerdrError{Code: "timeout"}
		f.mu.Unlock()
	})
	time.AfterFunc(1300*time.Millisecond, func() {
		f.mu.Lock()
		f.processInfoError = nil
		f.mu.Unlock()
	})

	type metaMsg struct {
		Kind   string      `json:"kind"`
		Target *paneTarget `json:"target"`
	}
	resetCount := 0
	sawOmittedAfterSwitch := false
	sawSessB := false
	for _, ev := range paneChatEvents(t, s, pane, 3500*time.Millisecond) {
		if ev == "reset" {
			resetCount++
			continue
		}
		if data, ok := strings.CutPrefix(ev, "meta "); ok {
			var m metaMsg
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatal(err)
			}
			// First reset is initial nil -> sess-a; second reset is sess-a -> sess-b.
			if resetCount >= 2 {
				if m.Target != nil && m.Target.Session == "sess-a" {
					t.Fatalf("sent stale sess-a target after session switch reset: %+v", *m.Target)
				}
				if m.Target == nil {
					sawOmittedAfterSwitch = true
				}
				if m.Target != nil && m.Target.Session == "sess-b" {
					sawSessB = true
				}
			}
		}
	}
	if resetCount < 2 || !sawOmittedAfterSwitch || !sawSessB {
		t.Fatalf("session switch recovery incomplete: resets=%d omitted=%v sessB=%v", resetCount, sawOmittedAfterSwitch, sawSessB)
	}
}
