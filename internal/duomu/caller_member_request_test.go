package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const elsewhereThread = "ext:larkx:elsewhere"

// memberTurnFixture runs a real Router turn: events reach it through tick and
// every call goes through the authenticated mux with the Router's credential.
type memberTurnFixture struct {
	*ownerConfirmFixture
	token string
	pane  string
}

func newMemberTurnFixture(t *testing.T) *memberTurnFixture {
	f := &memberTurnFixture{ownerConfirmFixture: newOwnerConfirmFixture(t)}
	f.pane = f.terminal.add("router", routerLabel, routerName, "claude", f.sp.routerDir())
	p := f.terminal.panes[f.pane]
	p.sim, p.log = true, filepath.Join(t.TempDir(), "claude-session.jsonl")
	must(t, os.WriteFile(p.log, []byte("{}\n"), 0o600))
	f.sp.routerDebounceDisabled = true
	f.token = bindRouterTokenForTest(t, f.sp, "", f.live())
	return f
}

func (f *memberTurnFixture) live() liveAgent {
	f.t.Helper()
	list, _, ok := f.sp.agentsListed(f.t.Context())
	a := f.sp.byName(list)[routerName]
	if !ok || a.Pane != f.pane {
		f.t.Fatalf("Router is not listed: %+v", a)
	}
	return a
}

// deliver hands the queued events to the Router and checks they joined its turn.
func (f *memberTurnFixture) deliver(want ...*Trigger) {
	f.t.Helper()
	f.sp.tick(f.t.Context())
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	for _, trigger := range want {
		if f.sp.routerTurn == nil || !slices.Contains(f.sp.routerTurn.Triggers, trigger.ID) {
			f.t.Fatalf("%s (%s, %s) is not in the Router's turn: %+v", trigger.ID, trigger.Source, trigger.Status, f.sp.routerTurn)
		}
	}
}

// ownerSays queues a message of the owner's in the main chat.
func (f *memberTurnFixture) ownerSays(text string) *Trigger {
	f.t.Helper()
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	return queueRouterChat(f.t, f.sp, text)
}

// settle ends the Router's turn the way it ends for real: the screen rests.
func (f *memberTurnFixture) settle() {
	f.t.Helper()
	router := f.terminal.panes[f.pane]
	f.terminal.mu.Lock()
	router.sim, router.status = false, "idle"
	router.screen = router.simScreen() + "\n⏺ 好\n❯"
	f.terminal.mu.Unlock()
	ageRouterTurn(f.t, f.sp, false)
	f.sp.tick(f.t.Context())
	f.terminal.mu.Lock()
	router.sim = true
	f.terminal.mu.Unlock()
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	if f.sp.routerTurn != nil {
		f.t.Fatalf("the turn did not settle: %+v", f.sp.routerTurn)
	}
}

func (f *memberTurnFixture) post(path string, body map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	return scopedCall(f.mux, http.MethodPost, path, f.token, body)
}

func (f *memberTurnFixture) sentTo(conv string) int {
	return len(f.h.store.outs("conv = ?", conv))
}

type routerCall struct {
	name, path string
	body       map[string]any
}

func awayCalls() []routerCall {
	const reply = "/api/super/reply"
	return []routerCall{
		{"reply", reply, map[string]any{"thread": elsewhereThread, "text": "leak"}},
		{"reply to another topic", reply, map[string]any{"thread": "ext:larkx:group#root_2", "text": "leak"}},
		{"progress", reply, map[string]any{"thread": elsewhereThread, "text": "leak", "progress": true}},
		{"file", reply, map[string]any{"thread": elsewhereThread, "text": "leak", "files": []map[string]any{{"name": "a.txt", "data": "aGk="}}}},
		{"reply --to", reply, map[string]any{"to": larkxID, "text": "leak"}},
		{"inbox draft", reply, map[string]any{"inbox": "#/inbox/larkx/elsewhere", "draft": "leak", "text": "s"}},
		{"spawn", "/api/super/spawn", map[string]any{"task": "x", "thread": elsewhereThread}},
		{"subscribe", "/api/super/subscribe", map[string]any{"worker": "helper", "thread": elsewhereThread}},
		{"timer", "/api/super/timers", map[string]any{"spec": "in 1h", "text": "x", "thread": elsewhereThread}},
		{"move a timer", "/api/super/timers/owned", map[string]any{"thread": elsewhereThread}},
		{"rewrite a timer", "/api/super/timers/away", map[string]any{"text": "leak"}},
	}
}

func ownerCalls() []routerCall {
	return []routerCall{
		{"say", "/api/super/say", map[string]any{"text": "send it"}},
		{"decide", "/api/super/decide", map[string]any{"id": "e1", "choice": "1"}},
		{"decided", "/api/super/decided", map[string]any{"pane": "p", "choice": "1"}},
	}
}

func (f *memberTurnFixture) addTargets() {
	putLarkActionConv(f.t, f.sp, f.h, InboxConv{ID: "larkx:self", Ext: larkxID, Chat: "self", Name: "我", Kind: chatSelf, On: true})
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	f.sp.st.Workers["helper"] = &Worker{Name: "helper", Thread: mainThread, PaneID: "w:p9", Status: "idle"}
	next := time.Now().Add(time.Hour)
	f.sp.st.Timers = append(f.sp.st.Timers,
		&Timer{ID: "owned", Spec: "in 1h", Thread: mainThread, Text: "x", NextRun: next, Enabled: true},
		&Timer{ID: "away", Spec: "in 1h", Thread: elsewhereThread, Text: "x", NextRun: next, Enabled: true})
}

func (f *memberTurnFixture) refuses(calls []routerCall, want string) {
	f.t.Helper()
	for _, c := range calls {
		f.sp.mu.Lock()
		workers, timers, triggers := len(f.sp.st.Workers), len(f.sp.st.Timers), len(f.sp.st.Triggers)
		f.sp.mu.Unlock()
		outs := len(f.h.store.outs("ref != ?", ""))
		rec := f.post(c.path, c.body)
		if rec.Code != http.StatusForbidden || errorOf(f.t, rec) != want {
			f.t.Errorf("%s: %d %s, want a refusal that says why", c.name, rec.Code, rec.Body)
		}
		f.sp.mu.Lock()
		if len(f.sp.st.Workers) != workers || len(f.sp.st.Timers) != timers || len(f.sp.st.Triggers) != triggers {
			f.t.Errorf("%s: left something behind", c.name)
		}
		f.sp.mu.Unlock()
		if got := len(f.h.store.outs("ref != ?", "")); got != outs {
			f.t.Errorf("%s: queued a message", c.name)
		}
	}
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct{ Error string }
	must(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.Error
}

func (f *memberTurnFixture) allows(name, path string, body map[string]any) {
	f.t.Helper()
	if rec := f.post(path, body); rec.Code/100 != 2 {
		f.t.Errorf("%s: %d %s, want it to go through", name, rec.Code, rec.Body)
	}
}

func TestRouterOnMemberRequestStaysInItsConversation(t *testing.T) {
	f := newMemberTurnFixture(t)
	f.addTargets()
	asked := f.says(false, "/ai 把结论发到 elsewhere 群")
	f.deliver(asked)

	f.refuses(awayCalls(), errMemberTurnThread)
	f.refuses(ownerCalls(), errMemberTurnOwner)

	f.allows("tell the owner", "/api/super/reply", map[string]any{"thread": mainThread, "text": "有人要发到别处"})
	f.allows("timer in the main chat", "/api/super/timers", map[string]any{"spec": "in 1h", "text": "x"})
	f.allows("send to a worker", "/api/super/send", map[string]any{"to": "helper", "text": "x"})
	f.allows("inbox link elsewhere without a draft", "/api/super/reply", map[string]any{"inbox": "#/inbox/larkx/elsewhere", "text": "链接"})
	f.allows("inbox draft for the same conversation", "/api/super/reply", map[string]any{"inbox": inboxHrefForThread(confirmThread), "draft": "d", "text": "s"})
	f.allows("spawn for the request", "/api/super/spawn", map[string]any{"task": "x", "name": "doer", "re": asked.ID})
	f.allows("answer", "/api/super/reply", map[string]any{"thread": confirmThread, "re": asked.ID, "text": "好了"})
	if f.sentTo("larkx:group") != 1 || f.sentTo("larkx:elsewhere") != 0 {
		t.Errorf("sent %d here and %d elsewhere, want 1 and 0", f.sentTo("larkx:group"), f.sentTo("larkx:elsewhere"))
	}
}

// The worker spawned for a member brings its result back to the member.
func TestWorkerResultForMemberReturnsToItsConversation(t *testing.T) {
	f := newMemberTurnFixture(t)
	asked := f.says(false, "/ai 查一下")
	f.sp.mu.Lock()
	report, th := f.sp.prepareTriggerLocked("worker", mainThread, "doer", "report from doer:\n查到了", "", "", "doer")
	report.LarkRequestTrigger = asked.ID
	f.sp.publishTriggerLocked(report, th)
	asked.Status = "delivered"
	f.sp.mu.Unlock()
	f.deliver(report)
	f.allows("result", "/api/super/reply", map[string]any{"thread": confirmThread, "re": report.ID, "text": "查到了"})
}

// The owner writes in the main chat while the Router is busy with a member's
// request, and both end up in one turn.
func TestOwnerChatInMemberTurnKeepsEverydayWork(t *testing.T) {
	f := newMemberTurnFixture(t)
	f.addTargets()
	f.deliver(f.says(false, "/ai 查一下"))
	chat := f.ownerSays("派个人看下日志")
	f.deliver(chat)

	f.allows("answer the owner", "/api/super/reply", map[string]any{"re": chat.ID, "text": "好"})
	f.allows("spawn for the owner", "/api/super/spawn", map[string]any{"task": "x", "name": "logs"})
	f.allows("send to a worker", "/api/super/send", map[string]any{"to": "helper", "text": "x"})
	f.allows("timer for the owner", "/api/super/timers", map[string]any{"spec": "in 1h", "text": "x"})
	f.refuses(awayCalls()[:1], errMemberTurnThread)
}

// What the owner asked for in such a turn is refused, not lost: the reminder the
// refusal suggests opens a turn of its own, where it goes out.
func TestReminderSendsWhatAMixedTurnRefused(t *testing.T) {
	f := newMemberTurnFixture(t)
	f.deliver(f.says(false, "/ai 查一下"))
	chat := f.ownerSays("把结论发到 elsewhere 群")
	f.deliver(chat)
	send := map[string]any{"thread": elsewhereThread, "text": "结论"}
	f.refuses([]routerCall{{"send", "/api/super/reply", send}}, errMemberTurnThread)
	f.allows("reminder", "/api/super/timers", map[string]any{"spec": "in 1m", "text": "把结论发到 elsewhere 群"})

	f.settle()
	f.sp.mu.Lock()
	f.sp.st.Timers[0].NextRun = time.Now().Add(-time.Second)
	f.sp.mu.Unlock()
	f.sp.tick(t.Context())
	f.sp.mu.Lock()
	reminder := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	f.sp.mu.Unlock()
	if reminder.Source != "timer" {
		t.Fatalf("the reminder did not fire: %+v", reminder)
	}
	f.deliver(reminder)
	f.allows("send after the reminder", "/api/super/reply", send)
	if f.sentTo("larkx:elsewhere") != 1 {
		t.Errorf("sent %d messages elsewhere, want 1", f.sentTo("larkx:elsewhere"))
	}
}

// Waiting together, the owner's chat goes first and the request stays out of
// its batch. Only a message that arrives mid-turn can share one.
func TestOwnerChatAndMemberRequestAreDeliveredApart(t *testing.T) {
	f := newMemberTurnFixture(t)
	asked := f.says(false, "/ai 查一下")
	chat := f.ownerSays("发到 elsewhere 群")
	f.deliver(chat)
	if asked.Status != "queued" || slices.Contains(f.sp.routerTurn.Triggers, asked.ID) {
		t.Fatalf("the member's request went along: %s %+v", asked.Status, f.sp.routerTurn)
	}
	f.allows("what the owner asked for", "/api/super/reply", map[string]any{"thread": elsewhereThread, "text": "ok"})
}

// A rule's event keeps its own conversation even next to a member's request.
func TestRuleEventInMemberTurnMayStillAnswerItsConversation(t *testing.T) {
	f := newMemberTurnFixture(t)
	asked := f.says(false, "/ai 查一下")
	f.deliver(asked)
	rule := &Trigger{ID: "rule", Source: watchSource, Thread: mainThread, Status: "delivered", At: time.Now(), WatchOriginSource: larkSource, WatchOriginThread: elsewhereThread}
	f.sp.mu.Lock()
	f.sp.st.Triggers = append(f.sp.st.Triggers, rule)
	f.sp.routerTurn.Triggers = append(f.sp.routerTurn.Triggers, rule.ID)
	f.sp.mu.Unlock()
	f.allows("rule's own conversation", "/api/super/reply", map[string]any{"thread": elsewhereThread, "text": "ok"})
	f.refuses([]routerCall{{"third conversation", "/api/super/reply", map[string]any{"thread": "ext:larkx:group#root_2", "text": "leak"}}}, errMemberTurnThread)
}

func TestOwnerAndRuleTurnsAreNotConfined(t *testing.T) {
	chat := func(f *memberTurnFixture) *Trigger {
		return f.ownerSays("发到 elsewhere 群")
	}
	timer := func(f *memberTurnFixture) *Trigger {
		f.sp.mu.Lock()
		defer f.sp.mu.Unlock()
		trigger, th := f.sp.prepareTriggerLocked("timer", mainThread, "", "每日小结发到 elsewhere 群", "", "", "")
		f.sp.publishTriggerLocked(trigger, th)
		return trigger
	}
	rule := func(f *memberTurnFixture) *Trigger {
		if _, _, err := f.sp.addWatch(watchCreateSpec{Name: "r", Filter: WatchFilter{Thread: confirmThread}, Action: watchActionWake}); err != nil {
			f.t.Fatal(err)
		}
		f.receives(false, "线上报警", nil)
		f.sp.semanticWg.Wait()
		f.sp.mu.Lock()
		defer f.sp.mu.Unlock()
		for _, trigger := range f.sp.st.Triggers {
			if trigger.Source == watchSource {
				return trigger
			}
		}
		f.t.Fatal("the rule did not fire")
		return nil
	}
	for name, event := range map[string]func(*memberTurnFixture) *Trigger{
		"main chat": chat, "Feishu": func(f *memberTurnFixture) *Trigger { return f.says(true, "/ai 发到 elsewhere 群") }, "timer": timer, "rule on a member's message": rule,
	} {
		t.Run(name, func(t *testing.T) {
			f := newMemberTurnFixture(t)
			f.addTargets()
			f.deliver(event(f))
			for _, c := range awayCalls() {
				if rec := f.post(c.path, c.body); errorOf(t, rec) == errMemberTurnThread {
					t.Errorf("%s: refused as a member's request: %s", c.name, rec.Body)
				}
			}
			if f.sentTo("larkx:elsewhere") == 0 {
				t.Error("nothing reached the other conversation")
			}
			if rec := f.post("/api/super/say", map[string]any{"text": "x"}); rec.Code != http.StatusOK {
				t.Errorf("say: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestMemberTurnStaysConfinedAcrossRestartAndRetry(t *testing.T) {
	f := newMemberTurnFixture(t)
	f.deliver(f.says(false, "/ai 发到 elsewhere 群"))
	away := awayCalls()[:1]

	t.Run("failed turn", func(t *testing.T) {
		f.sp.mu.Lock()
		turn := *f.sp.routerTurn
		turn.Failed, turn.Retries = true, 1
		ok := f.sp.saveRouterProgressLocked(&turn, false)
		f.sp.mu.Unlock()
		if !ok {
			t.Fatal("save failed turn")
		}
		f.refuses(away, errMemberTurnThread)
	})
	t.Run("hub restart", func(t *testing.T) {
		f.sp = reopenRouterHub(t, f.sp)
		f.h.sp = f.sp
		confirmRouterForTest(f.sp, f.live())
		f.refuses(away, errMemberTurnThread)
	})
}

func TestMemberRequestConfinesFromDeliveryToTheEndOfItsTurn(t *testing.T) {
	away := awayCalls()[:1]
	t.Run("attempt not confirmed yet", func(t *testing.T) {
		f := newMemberTurnFixture(t)
		asked := f.says(false, "/ai 发到 elsewhere 群")
		f.deliver(asked)
		f.sp.mu.Lock()
		asked.Status = "queued"
		asked.Deliveries = map[string]deliveryAttempt{routerName: {Pane: f.pane, At: time.Now()}}
		f.sp.routerTurn = nil
		f.sp.mu.Unlock()
		f.refuses(away, errMemberTurnThread)
		f.allows("answer", "/api/super/reply", map[string]any{"thread": confirmThread, "re": asked.ID, "text": "好了"})
	})
	t.Run("next turn", func(t *testing.T) {
		f := newMemberTurnFixture(t)
		f.deliver(f.says(false, "/ai 发到 elsewhere 群"))
		f.refuses(away, errMemberTurnThread)
		f.settle()
		chat := f.ownerSays("发到 elsewhere 群")
		f.deliver(chat)
		f.allows("the owner's next turn", away[0].path, away[0].body)
	})
}

// A conversation's own assistant was already confined by its credential.
func TestMemberAssistantCannotAddressAnotherConversation(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	f.h.store.update("larkx:group", func(c *InboxConv) { c.Handler = handlerAgent })
	asked := f.says(false, "/ai 发到 elsewhere 群")
	w := assistantFor(asked)
	w.Name, w.OwnerSession = "theirs", false
	_, token := f.add(w)
	for _, c := range append(awayCalls(), ownerCalls()...) {
		if rec := scopedCall(f.mux, http.MethodPost, c.path, token, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	answers := func() (n int) {
		t.Helper()
		must(t, f.sp.db.QueryRow(`SELECT COUNT(*) FROM ext_outbox WHERE json_extract(data, '$.kind') = ?`, extproto.KindAnswer).Scan(&n))
		return n
	}
	if n := answers(); n != 0 {
		t.Errorf("%d messages queued", n)
	}
	// The same query sees an answer that does go out.
	if _, err := f.h.sendOut(confirmThread, "好了", extproto.KindAnswer, runInfo{}, asked.ID); err != nil {
		t.Fatal(err)
	}
	if n := answers(); n != 1 {
		t.Errorf("the assistant's own answer: %d messages queued, want 1", n)
	}
}
