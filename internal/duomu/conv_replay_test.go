package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	replayQuotaText = "API Error: 429 quota exceeded"
	replayRequest   = "请查一下报错"
)

type replayEnv struct {
	t    *testing.T
	sp   *Super
	h    *extHost
	srv  *Server
	f    *fakeHerdr
	pane string
	conv InboxConv
	trig *Trigger
	w    *Worker
	home string
}

// newReplayEnv is a dedicated conversation whose Codex worker, in a real log,
// has been given request trig. Two backups are configured.
func newReplayEnv(t *testing.T, log string) *replayEnv {
	t.Helper()
	oldRetries := convReplyRetries
	convReplyRetries = 0
	t.Cleanup(func() { convReplyRetries = oldRetries })
	f := newFakeHerdr(t)
	f.onCreate = func(p *fakePane) { p.sim, p.status = true, "idle" }
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online, hrd.local.Agents, hrd.local.conn.dial = true, []string{"claude", "codex"}, f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	e := &replayEnv{t: t, sp: sp, h: h, srv: srv, f: f, home: t.TempDir()}
	srv.home = e.home
	t.Setenv("CODEX_HOME", e.home)
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cx", Kind: "codex"}, {Name: "cx2", Kind: "codex"}}}, nil)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude"},
		{ID: "d2", Enabled: true, Kind: "codex", Alias: "cx2"},
	})
	e.conv, e.trig = seedDedicatedLarkConv(t, sp, h, "oc_replay", larkOwner)
	e.pane = f.add("ws-old", "label", "old", "codex", t.TempDir())
	f.mu.Lock()
	f.panes[e.pane].status, f.panes[e.pane].screen = "idle", replayQuotaText+"\n"
	f.mu.Unlock()
	sp.mu.Lock()
	sp.transcripts = map[string]*transcript{}
	e.trig.Status, e.trig.WaitForConvWorker = "delivered", false
	e.w = &Worker{
		Name: "old", Kind: "codex", Alias: strPtr("cx"), Thread: e.trig.Thread, Conv: e.conv.ID, OwnerSession: true,
		PaneID: e.pane, WorkspaceID: "ws-old", Session: "sess-old", Status: "done", ConvTrigger: e.trig.ID,
		ConvStartedAt: time.Now().Add(-2 * time.Minute), CreatedAt: time.Now().Add(-3 * time.Minute),
	}
	sp.st.Workers[e.w.Name] = e.w
	sp.mu.Unlock()
	h.store.update(e.conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.OwnerWorker = e.w.Name }) })
	e.log(log)
	return e
}

func (e *replayEnv) log(body string) { writeCodexRolloutFixture(e.t, e.home, "sess-old", body) }

func (e *replayEnv) turn() string { return codexUserTurnLine(e.trig.ID, "test") }

func (e *replayEnv) auto(mode string) {
	if mode == "settle" {
		e.sp.workerSettled(e.t.Context(), e.w, false)
		return
	}
	e.sp.mu.Lock()
	e.w.Status = "working"
	e.sp.mu.Unlock()
	e.sp.failWorkerHardQuota(e.t.Context(), e.w, replayQuotaText)
}

// failed is how the turn stands once its failure card is up.
func (e *replayEnv) failed() {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	e.w.Status, e.w.RuntimeError, e.w.LastFailedTrigger, e.w.ConvTrigger = "idle", true, e.trig.ID, ""
}

func (e *replayEnv) click() (int, string) { return e.clickOn("d1") }

func (e *replayEnv) clickOn(channel string) (int, string) {
	body, _ := json.Marshal(map[string]string{"trigger_id": e.trig.ID, "worker": e.w.Name, "channel_id": channel})
	rec := httptest.NewRecorder()
	e.srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	return rec.Code, rec.Body.String()
}

func (e *replayEnv) queued() bool {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	return e.trig.Status == "queued" || e.trig.ConvChannel != nil || e.trig.WaitForConvWorker
}

func (e *replayEnv) wantStay(label string) {
	e.t.Helper()
	if e.queued() || e.trig.ConvAttempt != 0 {
		e.t.Fatalf("%s: request was replayed: %+v", label, e.trig)
	}
}

// launch lets the hub run until the replay has gone out, and returns what every
// pane but the old one was told.
func (e *replayEnv) launch() (live int, said []string) {
	e.t.Helper()
	for range 4 {
		e.sp.tick(e.t.Context())
		waitConvStartClear(e.h, e.conv.ID)
	}
	e.sp.mu.Lock()
	live = liveConvWorkersCount(e.sp, e.conv.ID, true)
	e.sp.mu.Unlock()
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	for id, p := range e.f.panes {
		if id != e.pane {
			said = append(said, p.said...)
		}
	}
	return live, said
}

// wantOneSession checks that one new session, the one the request is bound to,
// got the original request, once.
func (e *replayEnv) wantOneSession() string {
	e.t.Helper()
	live, said := e.launch()
	if live != 1 || len(said) != 1 || !strings.Contains(said[0], "#"+e.trig.ID+" · ") || strings.Count(said[0], "\n  "+replayRequest+"\n") != 1 {
		e.t.Fatalf("live = %d, said = %q; want the request told once to one new session", live, said)
	}
	if e.trig.Status != "delivered" {
		e.t.Fatalf("request is %s", e.trig.Status)
	}
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	w := e.sp.convWorkerForLocked(e.conv, "", true)
	if w == nil || w == e.w || !e.trig.ConvRetryWorker.matches(w) || w.ConvTrigger != e.trig.ID || w.ConvAttempt != e.trig.ConvAttempt {
		e.t.Fatalf("request is bound to %+v, session is %+v", e.trig.ConvRetryWorker, w)
	}
	if got := e.f.panes[w.PaneID]; got == nil || len(got.said) != 1 {
		e.t.Fatalf("the bound session did not get the request: %+v", got)
	}
	return said[0]
}

func (e *replayEnv) retryCards() (n int) {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	for _, en := range e.sp.st.Entries {
		if en.RetryTrigger == e.trig.ID {
			n++
		}
	}
	return n
}

var replayModes = []string{"settle", "hard"}

// 1. The only automatic switch: everything proved, everything empty, the old
// session stopped.
func TestConvReplay1OnlyProvedTurnSwitches(t *testing.T) {
	for _, mode := range replayModes {
		t.Run(mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.log(e.turn() + codexFailedLine)
			e.auto(mode)
			if e.trig.Status != "queued" || e.trig.ConvChannel == nil || e.trig.ConvChannel.SlotID != "d1" || e.trig.ConvAttempt != 1 {
				t.Fatalf("not switched to the next backup: %+v", e.trig)
			}
			if !e.w.Ended || !e.w.Stopped || e.w.PaneID != "" || e.f.panes[e.pane] != nil {
				t.Fatalf("old session not stopped: %+v", e.w)
			}
			e.wantOneSession()
			if n := e.retryCards(); n != 0 {
				t.Fatalf("a switched turn left %d failure cards", n)
			}
		})
		for name, change := range map[string]func(*replayEnv){
			"chosen by hand": func(e *replayEnv) { e.trig.ConvManualChannel = true },
			"no backup": func(e *replayEnv) {
				e.sp.st.Settings.DispatchFailover.Chain = []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "codex", Alias: "cx"}}
			},
			"backups cooling": func(e *replayEnv) {
				for _, s := range e.sp.st.Settings.DispatchFailover.Chain {
					e.sp.recordDispatchQuotaCooldownLocked(s.target(), replayQuotaText)
				}
			},
			"signed out": nil,
		} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				e := newReplayEnv(t, "")
				e.log(e.turn() + codexFailedLine)
				if change == nil {
					e.sp.failWorkerHardQuota(t.Context(), e.w, "API Error: 403 Forbidden: quota exceeded")
				} else {
					e.sp.mu.Lock()
					change(e)
					e.sp.mu.Unlock()
					e.auto(mode)
				}
				e.wantStay(name)
				if e.retryCards() != 1 {
					t.Fatalf("want one failure card, got %d", e.retryCards())
				}
			})
		}
	}
}

// With no backup chain on, a running request never moves by itself. A person
// still can move it.
func TestConvReplay1NoChainOnlyPrompts(t *testing.T) {
	slots := []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "claude"}}
	off := []RouterFallbackTarget{{ID: "d1", Kind: "claude"}}
	for name, tc := range map[string]struct {
		dispatch, main RouterFailoverPolicy
		switches       bool
	}{
		"nothing set up":    {},
		"switches off":      {dispatch: RouterFailoverPolicy{Chain: slots}, main: RouterFailoverPolicy{Chain: slots}},
		"chains empty":      {dispatch: RouterFailoverPolicy{Enabled: true}, main: RouterFailoverPolicy{Enabled: true}},
		"every backup off":  {dispatch: RouterFailoverPolicy{Enabled: true, Chain: off}, main: RouterFailoverPolicy{Enabled: true, Chain: off}},
		"main chain on":     {main: RouterFailoverPolicy{Enabled: true, Chain: slots}, switches: true},
		"dispatch chain on": {dispatch: RouterFailoverPolicy{Enabled: true, Chain: slots}, switches: true},
	} {
		for _, stage := range []string{"before", "while stopping"} {
			for _, mode := range replayModes {
				if tc.switches && stage != "before" {
					continue
				}
				t.Run(name+"/"+stage+"/"+mode, func(t *testing.T) {
					e := newReplayEnv(t, "")
					e.log(e.turn() + codexFailedLine)
					set := func() {
						e.sp.mu.Lock()
						defer e.sp.mu.Unlock()
						e.sp.st.Settings.DispatchFailover, e.sp.st.Settings.RouterFailover = tc.dispatch, tc.main
					}
					if stage == "before" {
						set()
					} else {
						e.f.beforeClose = set
					}
					e.auto(mode)
					if tc.switches {
						e.wantOneSession()
						return
					}
					e.wantStay(name)
					if live, said := e.launch(); len(said) != 0 || e.retryCards() != 1 {
						t.Fatalf("live = %d, said = %q, cards = %d; want one card only", live, said, e.retryCards())
					}
					if mode == "settle" && stage == "before" && e.w.Stopped {
						t.Fatal("stopped a session that had nowhere to go")
					}
					if code, body := e.clickOn("default"); code != http.StatusAccepted {
						t.Fatalf("click = %d %s", code, body)
					}
					e.wantOneSession()
				})
			}
		}
	}
	t.Run("a session that cannot start still follows the main channel", func(t *testing.T) {
		e := newReplayEnv(t, "")
		e.sp.mu.Lock()
		e.sp.st.Settings.DispatchFailover, e.sp.st.Settings.RouterFailover = RouterFailoverPolicy{}, RouterFailoverPolicy{}
		delete(e.sp.st.Workers, e.w.Name)
		e.sp.mu.Unlock()
		if !e.sp.tryAutoFallbackConvLaunch(e.conv, e.trig, routerTargetRef{Kind: "codex"}, "codex: command not found") {
			t.Fatal("the request was left without a session")
		}
		e.wantOneSession()
	})
}

// A session that cannot start borrows a row of the main backup chain only while
// that chain is on, checked again right before the replacement starts. With it
// off the request may only follow the main channel.
func TestConvReplayFailedLaunchObeysMainSwitch(t *testing.T) {
	const mainSlot = "d2"
	setup := func(t *testing.T, on bool) *replayEnv {
		e := newReplayEnv(t, "")
		e.sp.mu.Lock()
		defer e.sp.mu.Unlock()
		st := &e.sp.st.Settings
		st.DispatchFailover.Enabled = false
		st.RouterFailover = RouterFailoverPolicy{Enabled: on, Chain: []RouterFallbackTarget{{ID: mainSlot, Enabled: true, Kind: "codex"}}}
		delete(e.sp.st.Workers, e.w.Name)
		e.trig.Status, e.trig.WaitForConvWorker = "queued", true
		return e
	}
	set := func(e *replayEnv, change func(*Settings)) {
		e.sp.mu.Lock()
		defer e.sp.mu.Unlock()
		change(&e.sp.st.Settings)
	}
	failFirstStart := func(e *replayEnv) {
		failed := false
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		e.f.onStart = func() {
			e.f.startError = nil
			if !failed {
				failed = true
				e.f.startError = &HerdrError{Code: "agent_name_invalid", Message: "claude: command not found"} // a code herdrStart does not retry
			}
			for id, p := range e.f.panes {
				if id == e.pane || p.kind != "" {
					continue
				}
				if p.status = "idle"; e.f.startError != nil {
					p.sim, p.status, p.shellPID, p.screen = false, "unknown", 100, "claude: command not found\nuser@host:~$ "
				}
			}
		}
	}
	wantKind := func(e *replayEnv, kind string) {
		t := e.t
		t.Helper()
		e.wantOneSession()
		e.sp.mu.Lock()
		defer e.sp.mu.Unlock()
		if w := e.sp.convWorkerForLocked(e.conv, "", true); w.Kind != kind {
			t.Fatalf("request went to %s, want %s", w.Kind, kind)
		}
	}
	wantCard := func(e *replayEnv) {
		t := e.t
		t.Helper()
		if live, said := e.launch(); live != 0 || len(said) != 0 || e.retryCards() != 1 || e.trig.Status != "failed" {
			t.Fatalf("live = %d, said = %q, cards = %d, request is %s; want one failure card only", live, said, e.retryCards(), e.trig.Status)
		}
	}
	pick := func(e *replayEnv) {
		e.t.Helper()
		if !e.sp.tryAutoFallbackConvLaunch(e.conv, e.trig, routerTargetRef{Kind: "claude"}, "claude: command not found") ||
			e.trig.ConvChannel == nil || e.trig.ConvChannel.SlotID != mainSlot {
			e.t.Fatalf("no backup picked: %+v", e.trig.ConvChannel)
		}
	}

	t.Run("switch off", func(t *testing.T) {
		e := setup(t, false)
		failFirstStart(e)
		wantCard(e)
	})
	t.Run("switch on", func(t *testing.T) {
		e := setup(t, true)
		failFirstStart(e)
		wantKind(e, "codex")
	})
	t.Run("switch off follows another main channel", func(t *testing.T) {
		e := setup(t, false)
		set(e, func(st *Settings) { st.RouterKind = "codex" })
		failFirstStart(e)
		wantKind(e, "codex")
	})
	t.Run("switch off follows the row the main channel is on", func(t *testing.T) {
		e := setup(t, false)
		set(e, func(st *Settings) {
			st.RouterFailover.Chain[0].Args = []string{"--search"}
			e.sp.routerFallback.Active, e.sp.routerFallback.Current = true, st.RouterFailover.Chain[0].target()
		})
		failFirstStart(e)
		wantKind(e, "codex")
	})
	t.Run("switched off after the pick", func(t *testing.T) {
		e := setup(t, true)
		pick(e)
		set(e, func(st *Settings) { st.RouterFailover.Enabled = false })
		failFirstStart(e)
		wantCard(e)
	})
	t.Run("switched off after the pick, own channel is back", func(t *testing.T) {
		e := setup(t, true)
		pick(e)
		set(e, func(st *Settings) { st.RouterFailover.Enabled = false })
		wantKind(e, "claude")
		if e.trig.ConvAutoSwitched != "" {
			t.Fatalf("request still says it moved to %s", e.trig.ConvAutoSwitched)
		}
	})
	t.Run("switch off, chosen by hand", func(t *testing.T) {
		e := setup(t, false)
		failFirstStart(e)
		wantCard(e)
		if code, body := e.clickOn(mainSlot); code != http.StatusAccepted {
			t.Fatalf("click = %d %s", code, body)
		}
		wantKind(e, "codex")
	})
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("asked for an alias, switch on = %t", on), func(t *testing.T) {
			e := setup(t, on)
			e.trig.Alias = "cx"
			handled, wake := e.h.handleConvStartError(e.conv, e.trig, convLaunchPlan{}, routerTargetRef{Kind: "codex", Alias: "cx"}, errAliasMissing, false)
			if handled || wake || e.trig.ConvChannel != nil {
				t.Fatalf("handled = %t, wake = %t, channel = %+v; want the alias kept", handled, wake, e.trig.ConvChannel)
			}
		})
	}
}

// 2. Take away any one condition and the switch is left to the human. A click
// goes ahead once the old session has stopped.
func TestConvReplay2MissingEvidenceOnlyPrompts(t *testing.T) {
	tool := func(name string) string { return codexToolCallLine("a", name, map[string]string{"file_path": "a"}) }
	for name, after := range map[string]string{
		"nothing after the request": "",
		"started, not ended":        codexStartedLine,
		"ended without an error":    codexEmptyEndLine,
		"thinking":                  codexThinkingLine + codexFailedLine,
		"narration":                 codexConvAssistantLine("MID") + codexFailedLine,
		"Read":                      tool("Read") + codexFailedLine,
		"MCP":                       tool("mcp__team__get_and_execute") + codexFailedLine,
		"command":                   tool("exec_command") + codexFailedLine,
		"unknown call":              `{"type":"brand_new","payload":{"call_id":"a"}}` + "\n" + codexFailedLine,
		"newer turn":                codexFailedLine + codexUserTurnLine("t999", "next"),
	} {
		for _, mode := range replayModes {
			t.Run(name+"/"+mode, func(t *testing.T) {
				e := newReplayEnv(t, "")
				e.log(e.turn() + after)
				e.auto(mode)
				e.wantStay(name)
			})
		}
		t.Run(name+"/click", func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.log(e.turn() + after)
			e.failed()
			if code, body := e.click(); code != http.StatusAccepted || !e.queued() {
				t.Fatalf("click = %d %s", code, body)
			}
			if !e.w.Stopped {
				t.Fatal("click went ahead without stopping the old session")
			}
			e.wantOneSession()
		})
	}
	good := func(e *replayEnv) turnProof {
		return turnProof{Version: turnProofVersion, Session: "sess-old", Trigger: e.trig.ID, Outcome: turnOutcomeFailed}
	}
	for name, change := range map[string]func(*turnProof){
		"old node":        func(p *turnProof) { *p = turnProof{} },
		"another version": func(p *turnProof) { p.Version++ },
		"another session": func(p *turnProof) { p.Session = "x" },
		"another request": func(p *turnProof) { p.Trigger = "x" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.sp.turnProofFn = func(context.Context, turnProofRequest) turnProof {
				p := good(e)
				change(&p)
				return p
			}
			e.auto("hard")
			e.wantStay(name)
		})
	}
	t.Run("running for over a minute", func(t *testing.T) {
		e := newReplayEnv(t, "")
		e.log(e.turn() + codexStartedLine)
		e.sp.mu.Lock()
		e.w.Status, e.w.BusySince = "working", time.Now().Add(-2*time.Minute)
		e.sp.mu.Unlock()
		e.sp.sendConvProgress()
		e.wantStay("running")
		if e.w.Ended || e.w.ConvTrigger != e.trig.ID {
			t.Fatalf("a slow turn was disturbed: %+v", e.w)
		}
		if outs := e.h.store.outs("conv = ?", e.conv.ID); len(outs) != 1 || outs[0].Kind != extproto.KindProgress {
			t.Fatalf("want one progress reminder, got %+v", outs)
		}
	})
}

func TestConvReplay2NodeWithoutProof(t *testing.T) {
	for name, tc := range map[string]struct {
		answer     string
		switchable bool
	}{
		"old node":   {`{"text":"OLD TURN"}`, false},
		"no reply":   {`{"no_reply":true,"trigger":"t1"}`, false},
		"new node":   {`{"proof":{"version":1,"session":"sess-old","trigger":"t1","outcome":"failed"}}`, true},
		"used tools": {`{"proof":{"version":1,"session":"sess-old","trigger":"t1","outcome":"failed","tools":1}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReplayEnv(t, "")
			client := mockRemoteNodeClient(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/last") || r.URL.Query().Get("proof") != "1" {
					http.NotFound(rw, r)
					return
				}
				fmt.Fprint(rw, tc.answer)
			}))
			hrd := e.srv.herdr
			hrd.mu.Lock()
			hrd.remote = map[string]*Machine{"fake": {ID: "fake", Online: true, conn: hrd.local.conn, client: client}}
			hrd.mu.Unlock()
			proof := e.srv.readTurnProof(t.Context(), turnProofRequest{"fake", e.pane + "@fake", "codex", "sess-old", "t1"})
			if got := proof.matches("sess-old", "t1") && proof.failedBeforeWork(); got != tc.switchable {
				t.Fatalf("proof %+v accepted = %v, want %v", proof, got, tc.switchable)
			}
		})
	}
	e := newReplayEnv(t, "")
	if p := e.srv.readTurnProof(t.Context(), turnProofRequest{"gone", e.pane + "@gone", "codex", "sess-old", "t1"}); p != (turnProof{}) {
		t.Fatalf("unreachable node proved %+v", p)
	}
}

// The node side answers from its own log, and refuses another session.
func TestConvReplay2NodeServesProof(t *testing.T) {
	e := newReplayEnv(t, "")
	e.log(e.turn() + codexFailedLine)
	ask := func(session string) turnProof {
		req := httptest.NewRequest(http.MethodGet, "/api/panes/x/last?proof=1&screen=0&session="+session+"&trigger="+e.trig.ID, nil)
		req.SetPathValue("id", e.pane)
		rec := httptest.NewRecorder()
		e.srv.lastMessage(rec, req)
		var out struct {
			Proof turnProof `json:"proof"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		return out.Proof
	}
	if p := ask("sess-old"); !p.matches("sess-old", e.trig.ID) || !p.failedBeforeWork() {
		t.Fatalf("proof = %+v", p)
	}
	e.f.mu.Lock()
	e.f.panes[e.pane].log = filepath.Join(e.home, "other.jsonl")
	e.f.mu.Unlock()
	if p := ask("sess-old"); p.matches("sess-old", e.trig.ID) {
		t.Fatalf("pane now runs another session, yet %+v", p)
	}
}

// 3. No confirmed stop, no replay: not automatically, not by hand, not on a
// second click.
func TestConvReplay3UnconfirmedStopBlocks(t *testing.T) {
	for name, cause := range map[string]func(*replayEnv){
		"close refused": func(e *replayEnv) {
			e.f.mu.Lock()
			e.f.closeError = &HerdrError{Code: "worker_pane_in_use"}
			e.f.mu.Unlock()
		},
		"computer offline": func(e *replayEnv) {
			e.sp.mu.Lock()
			e.w.Machine, e.w.PaneID = "gone", e.pane+"@gone"
			e.sp.mu.Unlock()
		},
	} {
		for _, mode := range append([]string{"click"}, replayModes...) {
			t.Run(name+"/"+mode, func(t *testing.T) {
				e := newReplayEnv(t, "")
				proveConvTurn(e.sp, e.w, e.trig)
				cause(e)
				pane := e.w.PaneID
				if mode == "click" {
					e.failed()
					for range 2 {
						if code, body := e.click(); code != http.StatusConflict || !strings.Contains(body, convRetryOldSessionRunningCode) {
							t.Fatalf("click = %d %s", code, body)
						}
					}
				} else {
					e.sp.failWorkerHardQuotaOrFallback(t.Context(), e.w, e.trig, mode)
					if n := e.retryCards(); n != 1 {
						t.Fatalf("want one card, got %d", n)
					}
				}
				e.wantStay(name)
				if e.w.Ended || e.w.PaneID != pane {
					t.Fatalf("old session lost its link: %+v", e.w)
				}
				if e.sp.mu.Lock(); e.sp.convRetryInFlight[e.trig.ID] {
					t.Fatal("in-flight mark left behind")
				}
				e.sp.mu.Unlock()
			})
		}
	}
	// Another path can mark the record stopped while the close itself fails. The
	// record then shows nothing alive, and only the failed stop says otherwise.
	for _, mode := range append([]string{"click"}, replayModes...) {
		t.Run("marked stopped, close refused/"+mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			proveConvTurn(e.sp, e.w, e.trig)
			fired := false
			e.f.mu.Lock()
			e.f.closeError = &HerdrError{Code: "worker_pane_in_use"}
			e.f.beforeClose = func() {
				e.sp.mu.Lock()
				defer e.sp.mu.Unlock()
				fired = true
				e.w.Stopped, e.w.Ended, e.w.PaneID, e.w.WorkspaceID = true, true, "", ""
			}
			e.f.mu.Unlock()
			if mode == "click" {
				e.failed()
				if code, body := e.click(); code != http.StatusConflict || !strings.Contains(body, convRetryOldSessionRunningCode) {
					t.Fatalf("click = %d %s", code, body)
				}
			} else {
				e.sp.failWorkerHardQuotaOrFallback(t.Context(), e.w, e.trig, mode)
			}
			if !fired || e.f.panes[e.pane] == nil {
				t.Fatalf("want a close that was tried and refused, tried = %v", fired)
			}
			e.wantStay(mode)
		})
	}
	t.Run("a new worker took the name", func(t *testing.T) {
		e := newReplayEnv(t, "")
		proveConvTurn(e.sp, e.w, e.trig)
		read := e.sp.turnProofFn
		e.sp.turnProofFn = func(ctx context.Context, req turnProofRequest) turnProof {
			if end, ok := ctx.Deadline(); !ok || time.Until(end) > turnProofWait {
				t.Error("one stuck computer can hold up the tick")
			}
			next := *e.w
			next.CreatedAt = time.Now()
			e.sp.mu.Lock()
			e.sp.st.Workers[e.w.Name] = &next
			e.sp.mu.Unlock()
			return read(ctx, req)
		}
		e.auto("hard")
		e.wantStay("same name")
		if e.f.panes[e.pane] == nil {
			t.Fatal("the new worker's pane was closed")
		}
	})
}

// failWorkerHardQuotaOrFallback drives one automatic path to its stop.
func (sp *Super) failWorkerHardQuotaOrFallback(ctx context.Context, w *Worker, t *Trigger, mode string) {
	if mode == "hard" {
		sp.failWorkerHardQuota(ctx, w, replayQuotaText)
		return
	}
	sp.tryAutoFallbackConvWithStop(ctx, w, t, replayQuotaText)
}

// 4. A decision belongs to the turn it was read from. Whatever changes while
// the log is read or the session is stopped drops it.
func TestConvReplay4ChangedTurnDropsDecision(t *testing.T) {
	changes := map[string]func(*replayEnv){
		"next request": func(e *replayEnv) { e.w.ConvTrigger = "t999" },
		"next attempt": func(e *replayEnv) {
			e.sp.updateDeliveryLocked([]*Trigger{e.trig}, nil, func(t *Trigger) { t.ConvAttempt = 7 })
		},
		"worker attempt": func(e *replayEnv) { e.w.ConvAttempt = 7 },
		"other session":  func(e *replayEnv) { e.w.Session = "sess-new" },
		"other instance": func(e *replayEnv) { e.w.InstanceID = "inst-new" },
		"answered": func(e *replayEnv) {
			if _, err := e.sp.db.Exec(`INSERT INTO ext_trigger_answers(conv, trigger_id, ref, state, at) VALUES(?,?,?,?,?)`, e.conv.ID, e.trig.ID, "r", outPending, 1); err != nil {
				e.t.Error(err)
			}
		},
		"acted": func(e *replayEnv) {
			if _, err := recordTriggerAction(e.sp.db, e.trig.ID, "larkx.send_message", time.Now()); err != nil {
				e.t.Error(err)
			}
		},
		"being answered": func(e *replayEnv) { e.sp.convAnswering = map[string]bool{e.trig.ID: true} },
	}
	turnMoved := map[string]bool{"next request": true, "next attempt": true, "worker attempt": true, "other session": true, "other instance": true}
	for name, change := range changes {
		for _, stage := range []string{"read", "stop"} {
			for _, mode := range append([]string{"click"}, replayModes...) {
				if mode == "click" && (stage == "read" || strings.HasPrefix(name, "other") || name == "worker attempt" || name == "next request") {
					continue // a click reads no log, and stops whatever holds the conversation
				}
				if stage == "stop" && name == "next request" {
					continue // refused while the session is being replaced, see below
				}
				t.Run(name+"/"+stage+"/"+mode, func(t *testing.T) {
					e := newReplayEnv(t, "")
					proveConvTurn(e.sp, e.w, e.trig)
					fired := false
					fire := func() {
						e.sp.mu.Lock()
						defer e.sp.mu.Unlock()
						fired = true
						change(e)
					}
					if read := e.sp.turnProofFn; stage == "read" {
						e.sp.turnProofFn = func(ctx context.Context, req turnProofRequest) turnProof {
							if !fired { // it is read again after the stop
								fire()
							}
							return read(ctx, req)
						}
					} else {
						e.f.beforeClose = fire
					}
					if mode == "click" {
						e.failed()
						if code, body := e.click(); code != http.StatusConflict {
							t.Fatalf("click = %d %s", code, body)
						}
					} else {
						e.sp.failWorkerHardQuotaOrFallback(t.Context(), e.w, e.trig, mode)
					}
					if !fired {
						t.Fatal("the change never happened")
					}
					if e.queued() {
						t.Fatalf("an outdated decision replayed the request: %+v", e.trig)
					}
					// A session that moved on to another turn is left running.
					if stage == "read" && mode != "click" && turnMoved[name] && (e.w.Stopped || e.f.panes[e.pane] == nil) {
						t.Fatalf("stopped a session that moved on: %+v", e.w)
					}
				})
			}
		}
	}
}

// The session can still use a tool or finish its answer until its pane closes,
// so its log is read again once it has stopped.
func TestConvReplay4LastWordBeforeStop(t *testing.T) {
	const done = `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"FINAL"}}` + "\n"
	tool := codexToolCallLine("c1", "shell", map[string]any{"command": []string{"ls"}})
	for name, tc := range map[string]struct {
		last     string
		answered bool
	}{
		"tool call":                 {tool, false},
		"narration":                 {codexConvAssistantLine("working on it"), false},
		"final answer":              {codexConvAssistantLine("FINAL") + done, true},
		"tool call, then an answer": {tool + codexConvAssistantLine("FINAL") + done, true},
	} {
		for _, mode := range append([]string{"click"}, replayModes...) {
			t.Run(name+"/"+mode, func(t *testing.T) {
				e := newReplayEnv(t, "")
				e.log(e.turn() + codexFailedLine)
				e.f.beforeClose = func() { e.log(e.turn() + codexFailedLine + tc.last) }
				answers := func() int {
					return len(e.h.store.outs("conv = ? AND json_extract(data, '$.kind') = 'answer'", e.conv.ID))
				}
				hinted := strings.Contains(tc.last, "function_call")
				if mode == "click" {
					e.failed()
					code, body := e.click()
					if code != http.StatusAccepted || strings.Contains(body, "answer_sent") != tc.answered {
						t.Fatalf("click = %d %s", code, body)
					}
				} else {
					e.auto(mode)
					e.wantStay(name)
				}
				if !e.w.Stopped {
					t.Fatal("the old session was never stopped")
				}
				if tc.answered {
					e.wantStay(name)
					if live, said := e.launch(); live != 0 || len(said) != 0 || answers() != 1 || e.retryCards() != 0 {
						t.Fatalf("live = %d, said = %q, answers = %d, cards = %d; want the answer sent once and nothing else", live, said, answers(), e.retryCards())
					}
					if e.w.RuntimeError || e.w.LastFailedTrigger != "" {
						t.Fatalf("an answered request still shows as failed: %+v", e.w)
					}
					return
				}
				if mode != "click" {
					if live, said := e.launch(); live != 0 || len(said) != 0 || answers() != 0 || e.retryCards() != 1 {
						t.Fatalf("live = %d, said = %q, answers = %d, cards = %d; want one card and nothing else", live, said, answers(), e.retryCards())
					}
					if e.w.LastFailedTrigger != e.trig.ID {
						t.Fatalf("the failed request is not on its session: %+v", e.w)
					}
					if code, body := e.click(); code != http.StatusAccepted {
						t.Fatalf("click = %d %s", code, body)
					}
				}
				if said := e.wantOneSession(); strings.Contains(said, convPriorWorkNote) != hinted {
					t.Fatalf("note in %q, want %v", said, hinted)
				}
			})
		}
	}
	t.Run("the answer cannot be queued", func(t *testing.T) {
		for _, mode := range replayModes {
			e := newReplayEnv(t, "")
			e.log(e.turn() + codexFailedLine)
			e.f.beforeClose = func() { e.log(e.turn() + codexFailedLine + codexConvAssistantLine("FINAL") + done) }
			if _, err := e.sp.db.Exec(`CREATE TRIGGER no_out BEFORE INSERT ON ext_outbox BEGIN SELECT RAISE(FAIL,'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			e.auto(mode)
			e.wantStay(mode)
			if n := e.retryCards(); n != 1 || e.trig.ConvUnsentAnswer != "FINAL" {
				t.Fatalf("%s: cards = %d, kept %q", mode, n, e.trig.ConvUnsentAnswer)
			}
		}
	})
}

// A session being replaced takes no new request: stopping it would lose that.
func TestConvReplay4ReplacedSessionTakesNoRequest(t *testing.T) {
	for _, mode := range []string{"click", "settle", "hard"} {
		t.Run(mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			proveConvTurn(e.sp, e.w, e.trig)
			if mode == "click" {
				e.failed()
			}
			fired, taken := false, false
			e.f.beforeClose = func() {
				e.sp.mu.Lock()
				defer e.sp.mu.Unlock()
				next, th := e.sp.prepareTriggerLocked(larkSource, e.trig.Thread, "owner", "second", "om_second", "", "")
				e.sp.publishTriggerLocked(next, th)
				// An old request is only in the database.
				if err := e.sp.flushLocked(); err != nil {
					t.Error(err)
				}
				e.sp.st.Triggers = slices.DeleteFunc(e.sp.st.Triggers, func(tr *Trigger) bool { return tr == e.trig })
				stopping := e.w.stopping
				e.w.stopping = false // the mark must hold on its own
				fired, taken = true, e.sp.beginDeliveryLocked(e.w.Name, e.pane, []*Trigger{next}, false)
				e.w.stopping = stopping
			}
			if mode == "hard" {
				e.f.beforeClose = func() { fired, taken = true, !e.w.stopping }
			}
			if mode == "click" {
				e.click()
			} else {
				e.sp.failWorkerHardQuotaOrFallback(t.Context(), e.w, e.trig, mode)
			}
			if !fired || taken {
				t.Fatalf("fired = %v, taken = %v", fired, taken)
			}
		})
	}
}

// 5. An outside action is noted before it runs. No note, no action; once
// noted, no replay, with or without backups configured.
func TestConvReplay5ActionsAreNotedFirst(t *testing.T) {
	calls := 0
	var fail error
	sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MActionsDo {
			calls++
			if fail != nil {
				return nil, fail
			}
		}
		return extproto.ActionResult{Text: "ok"}, nil
	})
	conv := InboxConv{ID: convID(larkxID, "group"), Ext: larkxID, Chat: "group", Name: "群", Kind: chatGroup, On: true, Anyone: true, LarkPublicEpoch: 1}
	putLarkActionConv(t, sp, h, conv)
	putLarkActionConv(t, sp, h, InboxConv{ID: convID(larkxID, "elsewhere"), Ext: larkxID, Chat: "elsewhere", Name: "目标群", Kind: chatGroup, On: true})
	confirm := ownerConfirm{ID: "o_1", Ext: larkxID, Action: "send_message", Args: map[string]any{"chat": "elsewhere", "text": "hello"}, At: sp.now(), Approved: true}
	h.store.update(conv.ID, func(c *InboxConv) {
		c.setAsk("", func(a *ConvAsk) { a.Confirms = []ownerConfirm{confirm} })
	})
	sp.mu.Lock()
	trig, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "owner", "/ai 确认", "om_c1", "", "")
	trig.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	trig.OwnerApproved = []ownerConfirm{confirm}
	sp.publishTriggerLocked(trig, th)
	w := Worker{Name: "w-act", PaneID: "w-act:p1", InstanceID: "inst-1", Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, OwnerSession: true}
	sp.st.Workers[w.Name] = &w
	sp.mu.Unlock()
	token := issueWorkerTokenForTest(t, sp, &w)
	do := func(args map[string]any) int {
		return scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{"action": "send_message", "args": args}).Code
	}
	direct := map[string]any{"chat": "group", "text": "hello"}
	acted := func() bool {
		hit, err := hasTriggerAction(sp.db, trig.ID)
		if err != nil {
			t.Fatal(err)
		}
		return hit
	}
	exec := func(q string) {
		if _, err := sp.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	exec(`CREATE TRIGGER no_notes BEFORE INSERT ON trigger_actions BEGIN SELECT RAISE(FAIL,'disk full'); END`)
	if code := do(direct); code < 400 || calls != 0 {
		t.Fatalf("unnoted action: HTTP %d, %d calls", code, calls)
	}
	exec(`DROP TRIGGER no_notes`)
	h.store.db.Exec(`DROP TRIGGER IF EXISTS no_confirm`)
	if _, err := h.store.db.Exec(`CREATE TRIGGER no_confirm BEFORE UPDATE ON ext_convs BEGIN SELECT RAISE(FAIL,'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if code := do(map[string]any{confirmArg: confirm.ID}); code < 400 || calls != 0 {
		t.Fatalf("unclaimed confirmation: HTTP %d, %d calls", code, calls)
	}
	if _, err := h.store.db.Exec(`DROP TRIGGER no_confirm`); err != nil {
		t.Fatal(err)
	}

	fail = extproto.Errorf(extproto.ErrCannotSend, "no")
	if do(direct); calls != 1 || acted() {
		t.Fatalf("an action that certainly did not run stays noted (%d calls)", calls)
	}
	fail = nil
	if code := do(direct); code != http.StatusOK || calls != 2 || !acted() {
		t.Fatalf("action: HTTP %d, %d calls, noted %v", code, calls, acted())
	}
}

func TestConvReplay5ActedOrUncertainNeverReplays(t *testing.T) {
	confirm := func(state string) func(*replayEnv) {
		return func(e *replayEnv) {
			e.trig.OwnerApproved = []ownerConfirm{{ID: "o_1", Ext: larkxID, Action: "send_message", At: time.Now(), Approved: true}}
			e.h.store.update(e.conv.ID, func(c *InboxConv) {
				c.setAsk("", func(a *ConvAsk) {
					a.ConfirmStates = []ownerConfirmState{{ID: "o_1", State: state, At: time.Now()}}
				})
			})
		}
	}
	for name, cause := range map[string]func(*replayEnv){
		"acted": func(e *replayEnv) {
			if _, err := recordTriggerAction(e.sp.db, e.trig.ID, "larkx.send_message", time.Now()); err != nil {
				e.t.Error(err)
			}
		},
		"being answered":             func(e *replayEnv) { e.sp.convAnswering = map[string]bool{e.trig.ID: true} },
		"confirmed action done":      confirm(ownerConfirmStateSucceeded),
		"confirmed action uncertain": confirm(ownerConfirmStateUncertain),
	} {
		for _, configured := range []bool{true, false} {
			for _, mode := range append([]string{"click"}, replayModes...) {
				t.Run(fmt.Sprintf("%s/backups=%v/%s", name, configured, mode), func(t *testing.T) {
					e := newReplayEnv(t, "")
					proveConvTurn(e.sp, e.w, e.trig)
					e.sp.mu.Lock()
					cause(e)
					channel := "d1"
					if !configured {
						e.sp.st.Settings.DispatchFailover = RouterFailoverPolicy{}
						channel = "default"
					}
					e.sp.mu.Unlock()
					if mode != "click" {
						e.auto(mode)
						if mode == "settle" && e.w.Stopped {
							t.Fatal("stopped a session whose request may not run again")
						}
					} else {
						e.failed()
						body := fmt.Sprintf(`{"trigger_id":%q,"worker":"old","channel_id":%q}`, e.trig.ID, channel)
						rec := httptest.NewRecorder()
						e.srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
						if rec.Code != http.StatusConflict {
							t.Fatalf("click = %d %s", rec.Code, rec.Body.String())
						}
						if e.w.Stopped {
							t.Fatal("a refused click still stopped the session")
						}
					}
					e.wantStay(name)
				})
			}
		}
	}
}

// 6. The attempt, the channel chosen by hand and the queued replay survive a
// restart; nobody starts a second one, and the old worker cannot answer.
func TestConvReplay6SurvivesRestart(t *testing.T) {
	e := newReplayEnv(t, "")
	e.log(e.turn() + codexFailedLine)
	e.auto("settle")
	e.sp.mu.Lock()
	if err := e.sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	e.sp.mu.Unlock()
	saved, err := triggerByID(e.sp.db, e.trig.ID)
	if err != nil || saved == nil {
		t.Fatalf("saved request: %v", err)
	}
	if saved.Status != "queued" || saved.ConvAttempt != 1 || saved.ConvChannel == nil || saved.ConvChannel.SlotID != "d1" || saved.ConvAutoSwitched == "" {
		t.Fatalf("saved = %+v", saved)
	}
	e.sp.mu.Lock()
	*e.trig = *saved // what a restarted hub loads
	e.sp.convRetryInFlight, e.sp.convAnswering = nil, nil
	e.sp.mu.Unlock()

	e.log(e.turn() + codexConvAssistantLine("LATE") + codexTurnCompleteLine())
	e.sp.workerSettled(t.Context(), e.w, false)
	if outs := e.h.store.outs("conv = ?", e.conv.ID); len(outs) != 0 {
		t.Fatalf("the replaced worker answered: %+v", outs)
	}
	e.wantOneSession()

	hand := newReplayEnv(t, "")
	hand.log(hand.turn() + codexFailedLine)
	hand.failed()
	if code, body := hand.click(); code != http.StatusAccepted {
		t.Fatalf("click = %d %s", code, body)
	}
	saved, err = triggerByID(hand.sp.db, hand.trig.ID)
	if err != nil || !saved.ConvManualChannel || saved.ConvAttempt != 1 || saved.ConvAutoSwitched != "" {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	hand.sp.mu.Lock()
	defer hand.sp.mu.Unlock()
	if hand.sp.convAllowsAutoFallbackLocked(hand.conv, saved) {
		t.Fatal("a channel chosen by hand may be switched automatically after a restart")
	}
}

// A worker takes the attempt it was given, so evidence from an earlier one
// never matches.
func TestConvReplay6DeliveryCarriesAttempt(t *testing.T) {
	e := newReplayEnv(t, "")
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	e.w.ConvTrigger, e.w.Status = "", "idle"
	e.trig.Status, e.trig.ConvAttempt = "queued", 3
	if !e.sp.beginDeliveryLocked(e.w.Name, e.pane, []*Trigger{e.trig}, false) {
		t.Fatal("delivery refused")
	}
	if e.w.ConvTrigger != e.trig.ID || e.w.ConvAttempt != 3 {
		t.Fatalf("worker = %s attempt %d", e.w.ConvTrigger, e.w.ConvAttempt)
	}
}

// 7. One quiet line, once, when the new channel has answered.
func TestConvReplay7OneQuietLine(t *testing.T) {
	e := newReplayEnv(t, "")
	lines := func() (out []string) {
		e.sp.mu.Lock()
		defer e.sp.mu.Unlock()
		for _, en := range e.sp.st.Entries {
			if strings.HasPrefix(en.Text, "已自动换到") {
				if en.Role != "event" || en.Tone != "info" || en.Thread != mainThread || en.Ref != "" {
					t.Fatalf("line is not quiet: %+v", en)
				}
				out = append(out, en.Text)
			}
		}
		return out
	}
	e.log(e.turn() + codexFailedLine)
	e.auto("settle")
	if got := lines(); len(got) != 0 {
		t.Fatalf("noted before it answered: %v", got)
	}
	e.wantOneSession()
	e.sp.mu.Lock()
	next := e.sp.convWorkerForLocked(e.conv, "", true)
	next.Kind, next.Session, next.Status = "codex", "sess-new", "done" // the fake writes Codex logs
	e.sp.mu.Unlock()
	e.f.mu.Lock()
	e.f.panes[next.PaneID].kind, e.f.panes[next.PaneID].sim, e.f.panes[next.PaneID].screen = "codex", false, "› "
	e.f.mu.Unlock()
	writeCodexRolloutFixture(t, e.home, "sess-new", e.turn()+codexConvAssistantLine("FINAL")+`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"FINAL"}}`+"\n")
	e.sp.workerSettled(t.Context(), next, false)
	e.sp.workerSettled(t.Context(), next, false)
	if outs := e.h.store.outs("conv = ? AND json_extract(data, '$.kind') = 'answer'", e.conv.ID); len(outs) != 1 || !strings.Contains(outs[0].Text, "FINAL") {
		t.Fatalf("answers = %+v", outs)
	}
	got := lines()
	if len(got) != 1 || !strings.Contains(got[0], "Claude") || !strings.Contains(got[0], "研发讨论群") {
		t.Fatalf("lines = %v", got)
	}
	saved, err := triggerByID(e.sp.db, e.trig.ID)
	if err != nil || saved.ConvAutoSwitched != "" {
		t.Fatalf("a restart would note it again: %+v, %v", saved, err)
	}
}

// An answer the log already holds is sent, never written again.
func TestConvReplay4FinishedAnswerIsOnlySent(t *testing.T) {
	answered := func(e *replayEnv) string {
		return e.turn() + codexConvAssistantLine("FINAL") + `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"FINAL"}}` + "\n"
	}
	sent := func(e *replayEnv) int {
		n := 0
		for _, o := range e.h.store.outs("conv = ?", e.conv.ID) {
			if o.Kind != extproto.KindAnswer || !strings.Contains(o.Text, "FINAL") {
				t.Fatalf("sent %+v", o)
			}
			n++
		}
		return n
	}
	t.Run("click sends it once", func(t *testing.T) {
		e := newReplayEnv(t, "")
		e.log(answered(e))
		e.failed()
		if code, body := e.click(); code != http.StatusAccepted || !strings.Contains(body, "answer_sent") {
			t.Fatalf("click = %d %s", code, body)
		}
		if code, _ := e.click(); code != http.StatusConflict {
			t.Fatalf("second click = %d", code)
		}
		e.wantStay("answered")
		if n := sent(e); n != 1 {
			t.Fatalf("sent %d times", n)
		}
	})
	t.Run("quota text after the answer", func(t *testing.T) {
		e := newReplayEnv(t, "")
		e.log(answered(e))
		e.auto("hard")
		e.wantStay("answered")
		if e.w.Ended {
			t.Fatal("a finished turn was cut off before its answer went out")
		}
	})
	for _, how := range []string{"settled", "exited"} {
		t.Run("queue failed, then the hub restarted without the old session/"+how, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.log(answered(e))
			e.f.mu.Lock()
			e.f.panes[e.pane].screen = "$ "
			e.f.mu.Unlock()
			block := func(q string) {
				if _, err := e.sp.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			block(`CREATE TRIGGER no_out BEFORE INSERT ON ext_outbox BEGIN SELECT RAISE(FAIL,'disk full'); END`)
			if how == "exited" {
				e.sp.settleExitedConvTurn(t.Context(), e.w)
			} else {
				e.auto("settle")
			}
			if n := e.retryCards(); n != 1 {
				t.Fatalf("want a failure card, got %d", n)
			}
			if code, body := e.click(); code != http.StatusBadGateway || !strings.Contains(body, convRetryAnswerUnsentMsg) {
				t.Fatalf("click while the queue is broken = %d %s", code, body)
			}
			block(`DROP TRIGGER no_out`)
			saved, err := triggerByID(e.sp.db, e.trig.ID)
			if err != nil || saved == nil || !strings.Contains(saved.ConvUnsentAnswer, "FINAL") {
				t.Fatalf("answer not kept: %+v, %v", saved, err)
			}
			e.sp.mu.Lock()
			*e.trig = *saved
			delete(e.sp.st.Workers, e.w.Name)
			e.sp.mu.Unlock()
			if code, body := e.click(); code != http.StatusAccepted || !strings.Contains(body, "answer_sent") {
				t.Fatalf("click after restart = %d %s", code, body)
			}
			e.wantStay("kept answer")
			if n := sent(e); n != 1 {
				t.Fatalf("sent %d times", n)
			}
		})
	}
}

// The notes go with the request, never before it.
func TestConvReplayActionNotesGoWithRequest(t *testing.T) {
	e := newReplayEnv(t, "")
	db := e.sp.db
	note := func(id string) {
		if _, err := recordTriggerAction(db, id, "larkx.send_message", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	if err := e.sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	prune := func() (kept bool) {
		note(e.trig.ID)
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := deleteTerminalTriggerBatch(tx, []string{e.trig.ID}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if kept, err = hasTriggerAction(db, e.trig.ID); err != nil {
			t.Fatal(err)
		}
		return kept
	}
	if _, err := db.Exec(`UPDATE triggers SET status = 'queued' WHERE id = ?`, e.trig.ID); err != nil {
		t.Fatal(err)
	}
	if !prune() {
		t.Fatal("a request still kept lost its notes")
	}
	if _, err := db.Exec(`UPDATE triggers SET status = 'delivered' WHERE id = ?`, e.trig.ID); err != nil {
		t.Fatal(err)
	}
	if prune() {
		t.Fatal("notes outlived their request")
	}
}

// A node gives no proof for a pane that now runs another session, even one
// resumed from the session asked about, whose log repeats the failed turn.
func TestTurnProofPaneRunsAnotherSession(t *testing.T) {
	e := newReplayEnv(t, "")
	e.log(e.turn() + codexFailedLine)
	writeCodexRolloutFixture(t, e.home, "sess-new", e.turn()+codexFailedLine)
	read := func(paneSession string) turnProof {
		e.f.mu.Lock()
		e.f.panes[e.pane].session = paneSession
		e.f.mu.Unlock()
		return e.srv.readTurnProof(t.Context(), turnProofRequest{pane: e.pane, kind: "codex", session: "sess-old", trigger: e.trig.ID})
	}
	if p := read("sess-old"); !p.matches("sess-old", e.trig.ID) || !p.failedBeforeWork() {
		t.Fatalf("same session: %+v", p)
	}
	if p := read("sess-new"); p.Outcome != "" || p.failedBeforeWork() {
		t.Fatalf("another session in the pane gave %+v", p)
	}
}

// herdr can name a session by the path of its log, while a worker keeps the id.
func TestConvReplaySessionReportedAsPath(t *testing.T) {
	const id, other = "01a2c878-94cc-73fc-956d-42fab139f673", "01a2c878-94cc-73fc-956d-42fab139f674"
	for kind, tc := range map[string]struct {
		path func(e *replayEnv, id string) string
		body func(e *replayEnv) string
	}{
		"codex": {
			func(e *replayEnv, id string) string {
				return filepath.Join(e.home, "sessions/2026/12/30/rollout-2026-12-30T20-00-00-"+id+".jsonl")
			},
			func(e *replayEnv) string { return e.turn() + codexFailedLine },
		},
		"claude": {
			func(e *replayEnv, id string) string {
				return filepath.Join(claudeRoot(e.home), "projects/-home-user-shop/"+id+".jsonl")
			},
			func(e *replayEnv) string { return claudeUserTurnLine(e.trig.ID) + claudeFailedLine },
		},
	} {
		for _, mode := range replayModes {
			for _, same := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/same=%v", kind, mode, same), func(t *testing.T) {
					e := newReplayEnv(t, "")
					shown := id
					if !same {
						shown = other // the pane has moved on to another session
					}
					for _, sess := range []string{id, shown} {
						p := tc.path(e, sess)
						if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(p, []byte(tc.body(e)), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					e.f.mu.Lock()
					pane := e.f.panes[e.pane]
					pane.kind, pane.log, pane.sessionPath = kind, tc.path(e, shown), true
					e.f.mu.Unlock()
					e.sp.mu.Lock()
					e.w.Kind, e.w.Session = kind, sessionID("path", tc.path(e, id)) // as a tick records it
					if kind == "claude" {
						e.w.Alias = strPtr("cc1") // so the first backup is another channel
					}
					e.sp.mu.Unlock()
					proof := e.srv.readTurnProof(t.Context(), turnProofRequest{pane: e.pane, kind: kind, session: id, trigger: e.trig.ID})
					if proof.failedBeforeWork() != same {
						t.Fatalf("proof = %+v", proof)
					}
					e.auto(mode)
					if !same {
						e.wantStay("another session")
						return
					}
					e.wantOneSession()
				})
			}
		}
	}
}

// A kept answer is sent by a person; no automatic switch runs the request again.
func TestConvReplayKeptAnswerIsNotRerun(t *testing.T) {
	for _, mode := range replayModes {
		t.Run(mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			proveConvTurn(e.sp, e.w, e.trig)
			e.sp.mu.Lock()
			e.trig.ConvUnsentAnswer = "FINAL"
			e.sp.mu.Unlock()
			e.auto(mode)
			e.wantStay("kept answer")
			if mode == "settle" && e.w.Stopped {
				t.Fatal("stopped a session whose answer is ready")
			}
		})
	}
}
