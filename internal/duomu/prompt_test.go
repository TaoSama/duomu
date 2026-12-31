package duomu

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func simAgent(t *testing.T) (*fakeHerdr, *Super, *fakePane) {
	t.Helper()
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("wA", "w", "worker-1", "claude", "/")
	p := f.panes["wA:p1"]
	p.sim = true
	return f, sp, p
}

func promptOnce(t *testing.T, sp *Super, text string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return sp.s.herdr.Prompt(ctx, "worker-1", text)
}

const brief = "[collie] 1 new event\n\n#t7 · chat:main · system\n  You are worker \"worker-1\"\n  do the thing"
const inlineBrief = "#t7 · chat:main · do the thing"

func TestPromptTakenFirstTime(t *testing.T) {
	f, sp, p := simAgent(t)
	if err := promptOnce(t, sp, brief); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 1 || f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
		t.Errorf("said %d times, %d prompts, %d pastes", len(p.said), f.count("agent.prompt"), f.count("pane.send_text"))
	}
}

func TestPromptKeepsVisibleApprovalOpen(t *testing.T) {
	const screen = `Run this command?
> 1. Yes, run command
  2. No, cancel

↑/↓ Navigate · enter Confirm`
	for _, source := range []string{"recent", "detection"} {
		t.Run(source, func(t *testing.T) {
			f, sp, p := simAgent(t)
			p.kind, p.status, p.screen, p.sim = "agy", "idle", screen, false
			if source == "detection" {
				f.agentGetError = &HerdrError{Code: "agent_not_ready"}
			}

			var receipt deliveryReceipt
			err := sp.s.herdr.prompt(t.Context(), "wA:p1", brief, receiptProbe("t7"), &receipt)
			if prompts, texts, keys := f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"); prompts+texts+keys != 0 {
				t.Errorf("sent input to approval: agent.prompt=%d pane.send_text=%d pane.send_keys=%d", prompts, texts, keys)
			}
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != "agent_blocked" || receipt.Submitted != nil {
				t.Fatalf("error=%v, receipt=%+v", err, receipt)
			}
		})
	}
}

// The paste arrived with visible prompt identity, but its Enter was lost: Enter again, never the text.
func TestPromptPressesEnterForTextLeftInTheBox(t *testing.T) {
	f, sp, p := simAgent(t)
	p.dropEnters = 1
	if err := promptOnce(t, sp, inlineBrief); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 1 || p.said[0] != inlineBrief || f.count("pane.send_text") != 0 {
		t.Errorf("said %q with %d pastes", p.said, f.count("pane.send_text"))
	}
}

// herdr said ok but nothing reached the agent (it wasn't reading yet): sent
// once more.
func TestPromptResendsALostMessageOnce(t *testing.T) {
	f, sp, p := simAgent(t)
	p.dropPrompts = 1
	if err := promptOnce(t, sp, brief); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 1 || f.count("pane.send_text") != 1 {
		t.Errorf("said %d times with %d pastes", len(p.said), f.count("pane.send_text"))
	}
}

func TestPromptDoesNotResendIntoNewApproval(t *testing.T) {
	f, sp, p := simAgent(t)
	p.onPrompt = func(string) {
		p.sim, p.screen = false, cursorTrust
	}
	err := promptOnce(t, sp, brief)
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" {
		t.Errorf("error=%v, want prompt_unconfirmed", err)
	}
	if prompts, texts, keys := f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"); prompts != 1 || texts != 0 || keys != 0 {
		t.Errorf("agent.prompt=%d pane.send_text=%d pane.send_keys=%d, want 1/0/0", prompts, texts, keys)
	}
}

// Taken without a change of state (a slash command, an agent herdr can't
// track): the words on screen show it went in, so it isn't sent again.
func TestPromptSeesQuietTakeOnScreen(t *testing.T) {
	f, sp, p := simAgent(t)
	p.quiet = true
	if err := promptOnce(t, sp, "/model gpt-5.5"); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 1 || f.count("pane.send_text") != 0 {
		t.Errorf("said %d times with %d pastes", len(p.said), f.count("pane.send_text"))
	}
}

// Every batch starts with the same header: the words to look for are the
// first ones not on screen yet, or an old batch passes for the new one.
func TestPromptProbeSkipsWordsAlreadyOnScreen(t *testing.T) {
	f, sp, p := simAgent(t)
	p.quiet, p.said = true, []string{"[collie] 1 new event\n\n#t5 · old"}
	if err := promptOnce(t, sp, "[collie] 1 new event\n\n#t6 · new"); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 2 || f.count("pane.send_text") != 0 {
		t.Errorf("said %d times with %d pastes", len(p.said), f.count("pane.send_text"))
	}
	if got := promptProbe("[collie] 1 new event\n\n#t6 · new", "❯ [collie] 1 new event"); got != "#t6 · new" {
		t.Errorf("probe = %q", got)
	}
}

// The node dropped after typing it: what shows on screen settles it, and
// the caller is not told to send it again.
func TestPromptTransportErrorButTaken(t *testing.T) {
	f, sp, p := simAgent(t)
	p.hangUp = true
	if err := promptOnce(t, sp, brief); err != nil {
		t.Fatalf("err = %v, want it confirmed from the screen", err)
	}
	if len(p.said) != 1 || f.count("pane.send_text") != 0 {
		t.Errorf("said %d times with %d pastes", len(p.said), f.count("pane.send_text"))
	}
}

// Mid-turn nothing tells whether a queued message went in: no resend, and
// no error either.
func TestPromptMidTurnIsNotResent(t *testing.T) {
	f, sp, p := simAgent(t)
	p.status, p.dropPrompts = "working", 1
	if err := promptOnce(t, sp, brief); err != nil {
		t.Fatal(err)
	}
	if f.count("pane.send_text") != 0 {
		t.Errorf("resent mid-turn: %d pastes", f.count("pane.send_text"))
	}
}

func TestPromptGivesUpWhenNothingTakes(t *testing.T) {
	f, sp, p := simAgent(t)
	p.dropPrompts, p.dropEnters = 1, 10
	err := promptOnce(t, sp, brief)
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" {
		t.Fatalf("err = %v, want prompt_unconfirmed", err)
	}
	if len(p.said) != 0 || f.count("pane.send_text") != 1 {
		t.Errorf("said %d times with %d pastes, want one resend", len(p.said), f.count("pane.send_text"))
	}
}

// withLog gives p's agent a Claude session log for Prompt to read.
func withLog(t *testing.T, sp *Super, p *fakePane) {
	t.Helper()
	root := filepath.Join(sp.s.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	dir := filepath.Join(root, "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p.log = filepath.Join(dir, "5e55-1d.jsonl")
	if err := os.WriteFile(p.log, []byte(`{"type":"user","message":{"role":"user","content":"[collie] 1 new event"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Mid-turn the agent queues the message and takes it without a change of
// state; once it's taken the input box is empty again, which herdr reads as
// a bare "❯". That box must not be mistaken for the echo of the message
// above it, which read as "still in the input box" (2026-11-26, #t4109).
func TestPromptTakenMidTurnIsNotLeftInTheBox(t *testing.T) {
	f, sp, p := simAgent(t)
	p.status, p.quiet = "working", true
	if err := promptOnce(t, sp, brief); err != nil {
		t.Fatalf("err = %v, want it taken", err)
	}
	if len(p.said) != 1 || f.count("pane.send_keys") != 0 {
		t.Errorf("said %d times, %d extra keys", len(p.said), f.count("pane.send_keys"))
	}
	if l := screenPrompt("❯ [collie] 1 new event\n  #t7 · chat:main\n────\n❯\n────\n", "[collie] 1 new e", "claude"); l.typed != 0 || l.seen != 1 {
		t.Errorf("empty box read as %+v", l)
	}
}

// The agent's log has it: taken, whatever the screen still draws.
func TestPromptConfirmedFromAgentLog(t *testing.T) {
	for _, status := range []string{"idle", "working"} {
		t.Run(status, func(t *testing.T) {
			f, sp, p := simAgent(t)
			withLog(t, sp, p)
			p.status, p.quiet, p.staleBox = status, true, true
			if err := promptOnce(t, sp, brief); err != nil {
				t.Fatalf("err = %v, want it confirmed from the log", err)
			}
			if len(p.said) != 1 || f.count("pane.send_keys") != 0 || f.count("pane.send_text") != 0 {
				t.Errorf("said %d times, %d keys, %d pastes", len(p.said), f.count("pane.send_keys"), f.count("pane.send_text"))
			}
		})
	}
}

// Without the log, the same screen showing this prompt's identity gets Enter
// and, still showing it, an error: the screen is all there is to go by.
func TestPromptStaleBoxWithoutLogIsUnconfirmed(t *testing.T) {
	f, sp, p := simAgent(t)
	p.status, p.quiet, p.staleBox = "working", true, true
	err := promptOnce(t, sp, inlineBrief)
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || he.Message != promptTyped.why() {
		t.Fatalf("err = %v, want it left in the box", err)
	}
	if f.count("pane.send_keys") != promptTries-1 {
		t.Errorf("%d Enters, want %d", f.count("pane.send_keys"), promptTries-1)
	}
}

// Not in the log and still in the box with visible identity: one more Enter
// takes it, and only once it's in the log is it done.
func TestPromptEnterWhenNotInLog(t *testing.T) {
	f, sp, p := simAgent(t)
	withLog(t, sp, p)
	p.dropEnters = 1
	if err := promptOnce(t, sp, inlineBrief); err != nil {
		t.Fatal(err)
	}
	if len(p.said) != 1 || f.count("pane.send_keys") != 1 || f.count("pane.send_text") != 0 {
		t.Errorf("said %d times, %d Enters, %d pastes", len(p.said), f.count("pane.send_keys"), f.count("pane.send_text"))
	}
	if _, found, ok := logHas(p.log, "#t7 · chat:main", 0); !ok || !found {
		t.Errorf("log lacks the brief: found %v ok %v", found, ok)
	}
}

func TestPromptPressesEnterForPasteOnContinuation(t *testing.T) {
	wait := promptConfirmWait // simAgent shortens it
	synctest.Test(t, func(t *testing.T) {
		f, sp, p := simAgent(t)
		promptConfirmWait = wait
		withLog(t, sp, p)
		p.sim, p.status, p.screen = false, "idle", "────\n❯\n────\n"
		p.onPrompt = func(string) { p.screen = "────\n❯ [collie] 1 new event\n\n  #t7 · chat:main\n  [Pasted text #1 +4 lines]\n────\n" }
		p.onKeys = func([]string) { p.box = brief; p.enter(); p.screen = "❯ #t7 · chat:main\n────\n❯\n────\n" }
		var receipt deliveryReceipt
		if err := sp.s.herdr.prompt(context.Background(), "worker-1", brief, "#t7 · ", &receipt); err != nil {
			t.Fatal(err)
		}
		if len(p.said) != 1 || p.said[0] != brief || f.count("pane.send_keys") != 1 ||
			f.count("agent.prompt") != 1 || receipt.Confirmed == nil {
			t.Fatalf("said %q with %d prompts, %d extra keys, receipt %+v", p.said, f.count("agent.prompt"), f.count("pane.send_keys"), receipt)
		}
	})
}

func TestPromptDistinguishesNewPasteFromPreexistingDraft(t *testing.T) {
	const probe = "#t7 · "
	const existing = "[Pasted text #1 +3 lines]"
	const added = "[Pasted text #2 +3 lines]"
	draft := func(body string) promptLook {
		return screenPrompt("────\n❯ "+body+"\n────", probe, "claude")
	}
	before := draft("draft\n  " + existing)
	for _, tc := range []struct {
		name string
		text string
		want promptVerdict
	}{
		{"new paste", "draft\n  " + existing + added, promptTyped},
		{"new event ID", "draft\n  #t7 · chat:main\n  > quoted text\n  " + existing, promptTyped},
		{"edited draft", "edited\n  " + existing, promptMissing},
		{"rewrapped draft", "draft " + existing, promptMissing},
		{"removed paste", "draft", promptMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := draft(tc.text)
			if got := judgePrompt(before, after); got != tc.want || after.seen != 0 {
				t.Fatalf("draft read as %+v, verdict %v, want %v", after, got, tc.want)
			}
		})
	}
}

func TestScreenPromptKeepsTheCurrentInputBox(t *testing.T) {
	const probe = "#t7 · "
	const history = "────\n❯ [Pasted text #1 +3 lines]\n────\n#t7 · chat:main\n"
	for _, tc := range []struct {
		kind, screen string
		seen, typed  int
	}{
		{"codex", history + "›", 1, 0},
		{"codex", history + "› #t7 · draft", 1, 1},
		{"codex", "› [collie] 1 new event #t7 · chat:main\n    + Show details\n›", 1, 0},
		{"codex", "❯ [collie] 1 new event #t7 · chat:main\n❯", 1, 0},
		{"codex", "• Tool output refers to #t7 · chat:main\n›", 0, 0},
		{"codex", "› [collie] 1 new event #t7 · draft", 0, 1},
		{"agy", history + "╭────╮\n│ > draft\n╰────╯", 1, 0},
		{"agy", history + "╭────╮\n│ > #t7 · draft\n╰────╯", 1, 1},
		{"claude", history + "❯ another input", 1, 0},
		{"claude", "────\n❯ 1. Yes [Pasted text #1 +3 lines]\n  2. No\n────", 0, 0},
	} {
		if got := screenPrompt(tc.screen, probe, tc.kind); got.seen != tc.seen || got.typed != tc.typed {
			t.Errorf("%s screen %q read as %+v, want seen=%d typed=%d", tc.kind, tc.screen, got, tc.seen, tc.typed)
		}
	}
}

func TestLogHasReadsOnlyPastTheMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	old := `{"type":"user","message":{"content":"say \"hi\" · 你好"}}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	size, found, ok := logHas(path, `say "hi" · 你好`, 0)
	if !ok || !found || size != int64(len(old)) {
		t.Fatalf("logHas = %d %v %v", size, found, ok)
	}
	if _, found, _ := logHas(path, `say "hi"`, size); found {
		t.Error("found a line from before the mark")
	}
	if _, found, _ := logHas(path, `say "hi"`, -5); found {
		t.Error("a tail of 5 bytes holds the line")
	}
	if _, _, ok := logHas(path+".gone", "x", 0); ok {
		t.Error("a missing log reads as ok")
	}
}

// A delivery that can't be confirmed stops (no second copy next tick) and
// shows in the chat and the inbox.
func TestDeliverShowsUnconfirmedMessage(t *testing.T) {
	_, sp, p := simAgent(t)
	p.dropPrompts, p.dropEnters = 1, 10
	sp.mu.Lock()
	tr := sp.ingestLocked("router", mainThread, routerName, "look again", "", "worker-1", "")
	sp.mu.Unlock()
	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	if tr.Status != "failed" || len(tr.Targets) != 0 {
		t.Errorf("trigger %s → %v, want failed", tr.Status, tr.Targets)
	}
	if ev := chatEvents(sp); !strings.Contains(ev, "没能把消息送进 worker-1 的终端（#"+tr.ID+"）") {
		t.Errorf("no error in the chat:\n%s", ev)
	}
}

// The tick lists every computer, which can take seconds; a worker spawned
// or done starting meanwhile isn't in that list. It must not be taken for
// gone, and its brief must wait for it rather than go to the Router.
func TestTickKeepsWorkerThatStartedDuringTheList(t *testing.T) {
	for _, spawnedDuring := range []bool{false, true} {
		f, sp, _ := simAgent(t)
		delete(f.panes, "wA:p1")
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, CreatedAt: time.Now(), Status: "starting"}
		// A stopped worker of the same name, which a resume replaces.
		old := &Worker{Name: w.Name, Kind: "claude", Thread: mainThread, Status: "gone", Ended: true}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		if spawnedDuring {
			sp.st.Workers[w.Name] = old
		}
		sp.mu.Unlock()
		var brief *Trigger
		f.afterList = func() {
			f.afterList = nil
			// What Spawn does once the agent is up, while the tick still waits.
			f.add("wA", "w", "worker-1", "claude", "/")
			f.panes["wA:p1"].sim = true
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			w.Status, w.PaneID = "idle", "wA:p1"
			brief = sp.ingestLocked("system", mainThread, routerName, "You are worker", "", "worker-1", "worker-1")
			sp.mu.Unlock()
		}
		sp.tick(context.Background())
		if w.Ended || w.Status == "gone" {
			t.Fatalf("spawned during the list %v: worker taken for gone", spawnedDuring)
		}
		if len(brief.Targets) != 1 || brief.Targets[0] != "worker-1" {
			t.Fatalf("spawned during the list %v: brief retargeted to %v", spawnedDuring, brief.Targets)
		}
		sp.tick(context.Background())
		if said := f.panes["wA:p1"].said; brief.Status != "delivered" || len(said) != 1 || !strings.Contains(said[0], "You are worker") {
			t.Errorf("spawned during the list %v: brief %s, worker got %q", spawnedDuring, brief.Status, said)
		}
		if strings.Contains(chatEvents(sp), "已退出") {
			t.Errorf("spawned during the list %v: chat says the worker exited:\n%s", spawnedDuring, chatEvents(sp))
		}
	}
}

// A computer that hangs (half-dropped, its node stuck) used to eat the whole
// tick: the list waited out the tick's time and every delivery then failed
// on it. Now it is left out of the list, the rest is delivered at once, and
// the workers on it keep their events until it answers.
func TestTickDeliversPastAHangingComputer(t *testing.T) {
	_, sp, p := simAgent(t)
	sp.tickAgentPolls.wait = 0 // as in the hub: a slow list is left to a later tick
	var asked atomic.Int32
	hang := func(context.Context) (net.Conn, error) {
		c, computer := net.Pipe()
		go func() { // it reads and never answers
			for in := bufio.NewScanner(computer); in.Scan(); {
				if strings.Contains(in.Text(), `"agent.list"`) {
					asked.Add(1)
				}
			}
		}()
		return c, nil
	}
	h := sp.s.herdr
	h.mu.Lock()
	h.remote["slow"] = &Machine{ID: "slow", Name: "slow", Online: true, conn: &herdrConn{dial: hang}}
	h.mu.Unlock()
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
	far := &Worker{Name: "far", Kind: "claude", Machine: "slow", Thread: mainThread, Status: "idle", PaneID: "wB:p1@slow"}
	sp.st.Workers[far.Name] = far
	near := sp.ingestLocked("chat", mainThread, "you", "hello near", "", "worker-1", "")
	toFar := sp.ingestLocked("chat", mainThread, "you", "hello far", "", "far", "")
	sp.mu.Unlock()
	// On a busy computer even the near list may miss the first tick.
	waitFor(t, "the near worker to get its message", func() bool {
		sp.tick(t.Context())
		return near.Status == "delivered"
	})
	sp.tickAgentPolls.mu.Lock()
	first := sp.tickAgentPolls.poll["slow"]
	sp.tickAgentPolls.mu.Unlock()
	pending := first != nil && asked.Load() == 1
	if pending {
		select {
		case <-first.done:
			pending = false
		default:
		}
	}
	if !pending {
		t.Error("delivered only after giving up on the hanging computer")
	}
	if len(p.said) != 1 {
		t.Errorf("near: said %q", p.said)
	}
	if far.Ended || toFar.Status != "queued" || len(toFar.Targets) != 1 || toFar.Targets[0] != "far" {
		t.Errorf("far worker ended=%v, its message %s → %v", far.Ended, toFar.Status, toFar.Targets)
	}
}

func TestPromptRetryWithoutScreenBaselineIsUnconfirmed(t *testing.T) {
	f, sp, p := simAgent(t)
	p.seq, p.dropPrompts = 7, 1
	dials := 0
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		dials++
		if dials <= 2 {
			return nil, errors.New("temporarily disconnected")
		}
		return f.dial(ctx)
	}
	h := sp.s.herdr
	var receipt deliveryReceipt
	err := h.prompt(t.Context(), "wA:p1", brief, "#t7 · ", &receipt)
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || len(p.said) != 0 || receipt.Confirmed != nil || f.count("pane.send_text") != 0 {
		t.Fatalf("retry error=%v, submitted=%q, receipt=%+v, pastes=%d", err, p.said, receipt, f.count("pane.send_text"))
	}
	if _, _, ok := h.lookPrompt(t.Context(), "wA:p1", ""); !ok {
		t.Fatal("expected the pane to respond after the disconnect")
	}
}

func TestReceiptWithoutScreenBaselineIgnoresOldEchoAndRejection(t *testing.T) {
	probe := receiptProbe("t7")
	for _, tc := range []struct{ name, kind, screen string }{
		{"echo", "claude", "❯ request\n" + probe + "chat:main\nWorking\n❯"},
		{"rejection", "agy", sendFailure + "\n❯"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, p := simAgent(t)
			p.kind, p.sim, p.screen = tc.kind, false, tc.screen
			var receipt deliveryReceipt
			h := sp.s.herdr
			look, _, ok := h.lookPrompt(t.Context(), "wA:p1", probe)
			if !ok || (tc.name == "echo" && look.seen == 0) ||
				(tc.name == "rejection" && !look.rejectedAfter(promptLook{})) {
				t.Fatalf("fixture did not expose an old signal: %+v", look)
			}
			agentReads, paneReads := f.count("agent.get"), f.count("pane.read")
			err := h.awaitReceipt(t.Context(), "wA:p1", probe, promptLook{}, promptMark{}, false, &receipt)
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" || he.Message != promptUnknown.why() || receipt.Confirmed != nil {
				t.Fatalf("receipt=%+v, error=%v", receipt, err)
			}
			if f.count("agent.get") != agentReads || f.count("pane.read") != paneReads {
				t.Fatal("receipt polling read the terminal without a baseline")
			}
		})
	}
}
