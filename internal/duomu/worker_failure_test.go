package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestClassifyLaunch(t *testing.T) {
	timeout := &HerdrError{Code: "timeout", Message: "timed out waiting for agent startup"}
	var reply map[string]any
	malformedJSON := json.Unmarshal([]byte(`{"path": invalid}`), &reply)
	tests := []struct {
		name, tail, category string
		err                  error
	}{
		{"Claude 2.1.302 invalid flag", "error: unknown option '--collie-invalid-flag'", "configuration", timeout},
		{"Codex 0.172.0 invalid flag", "error: unexpected argument '--collie-invalid-flag' found\n\nUsage: codex [OPTIONS] [PROMPT]", "configuration", timeout},
		{"Antigravity 1.5.19 invalid flag", "flags provided but not defined: -collie-invalid-flag\nUsage of agy:", "configuration", timeout},
		{"Claude missing resume", "❯ claude --resume 0d1\nNo conversation found with session ID: 0d1\n❯", "configuration", timeout},
		{"Codex invalid provider", "Error: Model provider `missing` not found", "configuration", timeout},
		{"Codex removed provider", "Error: account/oauth/read failed: This chat uses model provider missing, which is no longer configured.", "configuration", timeout},
		{"Claude invalid API key", "Invalid API key · Please run /login", "login", timeout},
		{"Claude login", "  ⎿  Not logged in · Please run /login", "login", timeout},
		{"Antigravity login", "You are not logged into Antigravity.", "login", timeout},
		{"Codex token refresh", "Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again.", "login", timeout},
		{"missing command", "zsh: command not found: claude", "unavailable", timeout},
		{"localized missing command", "未找到命令：example-cli", "unavailable", timeout},
		{"prefixed localized missing command", "zsh: 未找到命令： example-cli", "unavailable", timeout},
		{"missing package", "throw new Error(\nError: Missing optional dependency @openai/codex-darwin-arm64. Reinstall Codex\n    at findCodexExecutable", "unavailable", timeout},
		{"explicit disconnect", "", "retry", &HerdrError{Code: "machine_offline", Message: "offline"}},
		{"timeout with explicit config error", "error: unknown option '--oops'", "configuration", context.DeadlineExceeded},
		{"bad node JSON", "", "unknown", malformedJSON},
		{"node authentication failed", "", "unknown", errors.New("401 Unauthorized")},
		{"unrecognized timeout", "Error: could not start", "unknown", timeout},
		{"unrecognized message", "❯ check if the command is not logged in", "unknown", timeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyLaunch(tt.err, "pane-1", tt.tail)
			if got.Category != tt.category || got.Next == "" || !strings.Contains(got.Error(), tt.tail) || !errors.Is(got, tt.err) {
				t.Fatalf("failure = %+v, want category %q and the original error and terminal output", got, tt.category)
			}
		})
	}
}

func TestClassifyLaunchDisconnect(t *testing.T) {
	for _, cause := range []error{
		io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, syscall.EPIPE,
		yamux.ErrSessionShutdown, yamux.ErrStreamClosed, yamux.ErrConnectionReset, yamux.ErrConnectionWriteTimeout, yamux.ErrTimeout,
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			err := fmt.Errorf("herdr workspace.create: %w", cause)
			got := classifyLaunch(err, "", "")
			if got.Category != "retry" || !errors.Is(got, cause) {
				t.Fatalf("failure = %v, want retry and cause %v", got, cause)
			}
		})
	}
}

func TestClassifyLaunchUnknownAdvice(t *testing.T) {
	for _, tc := range []struct{ pane, next string }{
		{"", "请让 Router 检查启动错误详情，确认原因后再处理。"},
		{"pane-1", "请让 Router 检查原会话和终端输出，确认原因后再处理。"},
	} {
		failure := classifyLaunch(errors.New("could not start"), tc.pane, "")
		if failure.Category != "unknown" || failure.Next != tc.next {
			t.Errorf("pane %q: advice = %+v, want %q", tc.pane, failure.launchFailure, tc.next)
		}
	}
}

func TestTickFindsFailedLaunchAfterHerdrDropsName(t *testing.T) {
	f, sp, p := simAgent(t)
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "blocked", PaneID: "wA:p1",
		WorkspaceID: "wA", Kind: "agy", CreatedAt: time.Now().Add(-time.Minute)}
	sp.st.Workers[w.Name] = w
	p.name, p.kind, p.sim = "", "", false
	// A pane with no agent bound reports "unknown" on real herdr (the fake's
	// idle default describes a live agent pane).
	p.status = "unknown"
	p.screen = "flags provided but not defined: -wrong\n" + strings.Repeat("usage line\n", 45)
	brief := sp.Ingest("system", mainThread, routerName, "initial worker brief", "", w.Name, w.Name)
	dispatch := sp.Ingest("system", mainThread, routerName, "tracked brief", "", w.Name, w.Name)
	dispatch.Receipt = &deliveryReceipt{Target: w.Name}
	followup := sp.Ingest("router", mainThread, routerName, "tracked follow-up", "", w.Name, "")
	followup.Receipt = &deliveryReceipt{Target: w.Name}

	f.paneGetError = &HerdrError{Code: "timeout"}
	sp.tick(context.Background())
	if w.Ended || brief.Status != "queued" || len(brief.Targets) != 1 || brief.Targets[0] != w.Name {
		t.Fatalf("uncertain pane lookup changed the worker or rerouted its brief: %+v, %+v", w, brief)
	}
	f.paneGetError = nil
	sp.st.Settings.Paused = true

	sp.tick(context.Background())
	if w.Ended || sp.noAgent[w.Name].IsZero() {
		t.Fatalf("the shell should first be observed: %+v", w)
	}
	sp.noAgent[w.Name] = time.Now().Add(-time.Minute)
	sp.tick(context.Background())

	event := sp.st.Entries[len(sp.st.Entries)-1]
	if !w.Ended || w.EndedAt.IsZero() || w.EndedAt.After(event.At) || w.Status != "failed" || event.PaneID != w.PaneID || event.Failure == nil ||
		event.Failure.Category != "configuration" || brief.Status != "ignored" ||
		f.count("workspace.close") != 0 || f.count("agent.prompt") != 0 {
		t.Fatalf("worker=%+v event=%+v brief=%+v", w, event, brief)
	}
	if dispatch.Status != "failed" || dispatch.Receipt.Reason != "会话启动失败" {
		t.Fatalf("initial task failed without its launch reason: %+v %+v", dispatch, dispatch.Receipt)
	}
	if followup.Status != "queued" || len(followup.Targets) != 1 || followup.Targets[0] != routerName ||
		followup.Receipt.Reason != "会话启动失败，已转回 Collie" {
		t.Fatalf("follow-up was not routed back with the launch reason: %+v %+v", followup, followup.Receipt)
	}
}

func TestSuperSpawnClassifiesInvalidRequests(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Workers["job"] = &Worker{Name: "job", Status: "idle"}
	for _, tt := range []struct{ name, body string }{
		{"missing task", `{"kind":"claude"}`},
		{"invalid name", `{"kind":"claude","task":"work","name":"?!?"}`},
		{"active name", `{"kind":"claude","task":"work","name":"job"}`},
		{"resume absent", `{"kind":"claude","task":"work","resume":"missing"}`},
		{"resume active", `{"kind":"claude","task":"work","resume":"job"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/super/spawn", strings.NewReader(tt.body))
			w := httptest.NewRecorder()
			sp.s.superSpawn(w, r)
			var response struct {
				Failure launchFailure `json:"launch_failure"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if w.Code != 400 || response.Failure.Category != "configuration" || response.Failure.Next == "" {
				t.Fatalf("want a classified validation error, got %d: %s", w.Code, w.Body)
			}
		})
	}
}

func TestQuietLaunchCleanupWaitsForComputer(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("w1", "other", "", "", "/")
	f.add("w2", "failed launch", "", "", "/")
	w := &Worker{Name: "job", Status: "failed", Ended: true, WorkspaceID: "w2", Conv: "dedicated"}
	sp.st.Workers[w.Name] = w

	sp.finishLaunchCleanup(context.Background(), nil)
	if !w.launchCleanupPending() || f.count("workspace.close") != 0 {
		t.Fatal("attempted cleanup before the computer answered")
	}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if w.launchCleanupPending() || f.ws["w2"] != "" || f.ws["w1"] != "other" || len(errorEntries(sp)) != 0 {
		t.Fatalf("quiet cleanup left the wrong workspaces: %v, worker=%+v", f.ws, w)
	}
}
