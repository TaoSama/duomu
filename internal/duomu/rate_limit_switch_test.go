package duomu

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const spentRateLimit = "exceeded retry limit, last status: 429 Too Many Requests"

// spentTurn is a real log of a request that only ever met 429, with everything
// but its structure removed: Duomu told it to carry on three times.
func spentTurn(t *testing.T, trigger string) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex_rate_limit_turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return strings.SplitAfter(strings.TrimSuffix(strings.ReplaceAll(string(raw), "#t900 ", "#"+trigger+" "), "\n"), "\n")
}

func TestTurnProofRateLimitedLog(t *testing.T) {
	prove := func(lines ...string) turnProof {
		t.Helper()
		f := t.TempDir() + "/log.jsonl"
		if err := os.WriteFile(f, []byte(strings.TrimSuffix(strings.Join(lines, ""), "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return proveTurn(f, "codex", "t900")
	}
	lines := spentTurn(t, "t900")
	ends := 0
	for i, line := range lines {
		if !strings.Contains(line, `"task_complete"`) {
			continue
		}
		ends++
		if p := prove(lines[:i+1]...); !p.failedBeforeWork() {
			t.Errorf("429 number %d counts as work: %+v", ends, p)
		}
	}
	if ends != 4 {
		t.Fatalf("log has %d failures, want 4", ends)
	}
	last := len(lines) - 1
	for name, tc := range map[string]struct {
		record string
		work   bool
	}{
		"new bookkeeping":           {`{"type":"response_item","payload":{"type":"brand_new","setting":{"a":1}}}`, false},
		"new top-level bookkeeping": {`{"type":"brand_new"}`, false},
		"usage counter":             {`{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}`, false},
		"function call":             {`{"type":"response_item","payload":{"type":"function_call","name":"x","call_id":"c","arguments":"{}"}}`, true},
		"custom tool":               {`{"type":"response_item","payload":{"type":"custom_tool_call","name":"x","call_id":"c","input":""}}`, true},
		"web search":                {`{"type":"response_item","payload":{"type":"web_search_call","status":"completed","action":{}}}`, true},
		"new kind of call":          {`{"type":"response_item","payload":{"type":"brand_new","call_id":"c"}}`, true},
		"new event of a call":       {`{"type":"event_msg","payload":{"type":"brand_new","command":["x"]}}`, true},
		"new wrapped item":          {`{"type":"brand_new","payload":{"item":{"type":"x"}}}`, true},
		"new named call":            {`{"type":"response_item","payload":{"type":"brand_new","name":"x"}}`, true},
		"new camel-case call":       {`{"type":"response_item","payload":{"type":"brand_new","callId":"c"}}`, true},
		"new output":                {`{"type":"brand_new","payload":{"text":"hi"}}`, true},
		"finished item":             {`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"BrandNew","id":"i"}}}`, true},
		"answer":                    {strings.TrimSuffix(codexConvAssistantLine("hi"), "\n"), true},
		"only the model's usage":    {`{"type":"token_usage_record","payload":{"response_id":"r","usage":{}}}`, true},
	} {
		if p := prove(append(append([]string{}, lines[:last]...), tc.record+"\n", lines[last])...); p.failedBeforeWork() == tc.work {
			t.Errorf("%s: %+v, want work = %v", name, p, tc.work)
		}
	}
}

// newSpentEnv is a dedicated conversation on the default channel whose first
// turn just ended on a spent 429.
func newSpentEnv(t *testing.T, extra string) *replayEnv {
	t.Helper()
	e := newReplayEnv(t, "")
	e.sp.mu.Lock()
	e.sp.st.Settings.WorkerKind, e.sp.st.Settings.WorkerAlias = "codex", "cx"
	e.sp.mu.Unlock()
	e.f.mu.Lock()
	e.f.panes[e.pane].screen = "■ " + spentRateLimit + "\n"
	e.f.mu.Unlock()
	lines := spentTurn(t, e.trig.ID)
	for i, line := range lines {
		if strings.Contains(line, `"task_complete"`) {
			e.log(strings.Join(lines[:i], "") + extra + line)
			return e
		}
	}
	t.Fatal("no failure in the log")
	return nil
}

// wantDispatchUntouched checks that the rate limit left nothing a dispatch reads.
func (e *replayEnv) wantDispatchUntouched() {
	e.t.Helper()
	spec := SpawnSpec{Task: "x", Thread: mainThread}
	if e.sp.resolveDefaultDispatchSpec(&spec) || spec.Kind != "" || spec.Alias != nil {
		e.t.Fatalf("a default dispatch was moved: %+v", spec)
	}
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	if n := len(e.sp.dispatchFailover.Cooldowns); n != 0 {
		e.t.Fatalf("%d dispatch cooldowns recorded, want none", n)
	}
}

func (e *replayEnv) resting() bool {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	return e.sp.ownAIRestingLocked(workerTargetRef(e.w), e.sp.now())
}

func (e *replayEnv) chosen(trig *Trigger) *convChannelTarget {
	e.t.Helper()
	plan := e.h.planConvWorkerLaunch(e.conv, Worker{}, trig, larkBotRoute{}, false)
	return plan.chosen
}

func TestSpentRateLimitSwitchesAtOnce(t *testing.T) {
	e := newSpentEnv(t, "")
	now := time.Now()
	e.sp.nowFn = func() time.Time { return now }
	start := time.Now()
	e.auto("settle")
	if !e.queued() || e.trig.ConvChannel == nil || e.trig.ConvChannel.SlotID != "d1" || e.trig.ConvAttempt != 1 {
		t.Fatalf("not handed to the backup: %+v", e.trig)
	}
	if !e.w.Stopped || !e.w.ResumeAt.IsZero() {
		t.Fatalf("old session still waits to carry on: %+v", e.w)
	}
	e.wantOneSession()
	t.Logf("429 to the request reaching the backup: %s", time.Since(start).Round(time.Millisecond))

	// A new request keeps off the channel until it has rested.
	_, next := seedDedicatedLarkConv(t, e.sp, e.h, "oc_next", larkOwner)
	if got := e.chosen(next); got == nil || got.SlotID != "d1" {
		t.Fatalf("a new request goes to %+v, want the backup", got)
	}
	byHand := *next
	byHand.ID, byHand.Alias = "t-by-hand", "cx"
	if got := e.chosen(&byHand); got != nil {
		t.Fatalf("a request naming its channel was moved to %+v", got)
	}
	_, other := seedDedicatedLarkConv(t, e.sp, e.h, "oc_other", larkMember)
	aiq := *next
	aiq.ID, aiq.LarkRequest = "t-aiq", &larkRequest{Actor: larkOwner, OtherTrigger: true}
	for name, trig := range map[string]*Trigger{"someone else": other, "/aiq": &aiq} {
		if got := e.chosen(trig); got != nil {
			t.Fatalf("a request from %s was moved to %+v", name, got)
		}
	}
	e.h.store.update(e.conv.ID, func(c *InboxConv) { c.Doc, c.DocAI = &extproto.LarkDocSource{}, &larkDocWatch{} })
	e.conv, _ = e.h.store.conv(e.conv.ID)
	doc := *e.trig
	doc.ConvChannel, doc.ConvTriedChannels, doc.ConvFallbackTried = nil, nil, false
	doc.ID, doc.LarkRequest = "t-doc", &larkRequest{Actor: larkOwner, Doc: &larkDocReplyRoute{}}
	if got := e.chosen(&doc); got == nil || got.SlotID != "d1" {
		t.Fatalf("the owner's document request goes to %+v, want the backup", got)
	}
	e.wantDispatchUntouched()
	now = now.Add(ownAIRest + time.Second)
	_, later := seedDedicatedLarkConv(t, e.sp, e.h, "oc_later", larkOwner)
	if got := e.chosen(later); got != nil {
		t.Fatalf("after the rest a request still goes to %+v", got)
	}
}

func TestSpentRateLimitKeepsRetryingInPlace(t *testing.T) {
	for name, tc := range map[string]struct {
		log    string
		change func(*replayEnv)
		others bool // not the owner's own /ai, so its channel does not rest
	}{
		"used a tool":    {log: codexToolCallLine("a", "exec_command", map[string]string{"cmd": "x"})},
		"said something": {log: codexConvAssistantLine("MID")},
		"no backup": {change: func(e *replayEnv) {
			e.sp.st.Settings.DispatchFailover.Chain = e.sp.st.Settings.DispatchFailover.Chain[:0]
			e.sp.st.Settings.RouterFailover.Enabled = false
		}},
		"backups resting": {change: func(e *replayEnv) {
			ensureMap(&e.sp.ownAIRests)
			for _, s := range e.sp.st.Settings.DispatchFailover.Chain {
				e.sp.ownAIRests[s.target().key()] = e.sp.now().Add(ownAIRest)
			}
		}},
		"log unreadable": {change: func(e *replayEnv) {
			if err := os.RemoveAll(e.home); err != nil {
				e.t.Fatal(err)
			}
		}},
		"/aiq": {others: true, change: func(e *replayEnv) { e.trig.LarkRequest.OtherTrigger = true }},
		"someone else": {others: true, change: func(e *replayEnv) {
			e.trig.LarkRequest.Actor, e.w.OwnerSession = larkMember, false
		}},
		"channel named":  {change: func(e *replayEnv) { e.trig.Alias = "cx" }},
		"chosen by hand": {change: func(e *replayEnv) { e.trig.ConvManualChannel = true }},
		"has a draft":    {change: func(e *replayEnv) { e.trig.DraftCards = append(e.trig.DraftCards, "d") }},
		"acted outside": {change: func(e *replayEnv) {
			if _, err := e.sp.db.Exec(`INSERT INTO trigger_actions(trigger_id, action, at) VALUES(?,'send',0)`, e.trig.ID); err != nil {
				e.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSpentEnv(t, tc.log)
			if tc.change != nil {
				e.sp.mu.Lock()
				tc.change(e)
				e.sp.mu.Unlock()
			}
			e.auto("settle")
			e.wantStay(name)
			if e.w.Stopped || e.w.ResumeAt.IsZero() || e.w.Resumed != 1 || e.w.ConvTrigger != e.trig.ID {
				t.Fatalf("the session should carry on by itself: %+v", e.w)
			}
			if want := !tc.others && name != "no backup"; e.resting() != want {
				t.Fatalf("channel resting = %v, want %v", !want, want)
			}
			e.wantDispatchUntouched()
		})
	}
}

// Requests that fail together must not queue on one full backup while another
// has room.
func TestSpentRateLimitSpreadsOverBackups(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"box-a": {ID: "box-a", Online: true, Agents: []string{"claude"}},
			"box-b": {ID: "box-b", Online: true, Agents: []string{"claude"}},
		},
	}
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "box-a"},
		{ID: "d2", Enabled: true, Kind: "claude", Machine: "box-b"},
	})
	failed := routerTargetRef{Kind: "codex", Alias: "cx"}
	const requests = 6
	sp.mu.Lock()
	sp.st.Settings.WorkerKind, sp.st.Settings.WorkerAlias = "codex", "cx"
	sp.st.Settings.MachineMaxWorkers = map[string]int{"box-a": 2, "box-b": 4}
	sp.mu.Unlock()
	type switched struct {
		conv InboxConv
		trig *Trigger
	}
	var all []switched
	for i := range requests { // all fail before any replacement starts
		conv, trig := seedDedicatedLarkConv(t, sp, h, fmt.Sprintf("oc_many_%d", i), larkOwner)
		sp.mu.Lock()
		target, ok := sp.pickDispatchFallbackTargetLocked(failed, []string{failed.key()}, nil, sp.now())
		ok = ok && target.SlotID == "d1" && sp.requeueConvTriggerWithTriedLocked(trig, target, true, []string{failed.key()}, false, true)
		sp.mu.Unlock()
		if !ok {
			t.Fatalf("request %d was not handed to the first backup: %+v", i, target)
		}
		all = append(all, switched{conv, trig})
	}
	var wg sync.WaitGroup
	for _, r := range all {
		name, conv, trig := r.trig.ID, r.conv, r.trig
		wg.Go(func() {
			for range requests {
				chosen := h.planConvWorkerLaunch(conv, Worker{}, trig, larkBotRoute{}, false).chosen
				sp.mu.Lock()
				free := chosen != nil && !sp.machineFullLocked(chosen.Machine)
				if free {
					sp.st.Workers[name] = &Worker{Name: name, Machine: chosen.Machine, Status: "working"}
				}
				sp.mu.Unlock()
				if free {
					return
				}
			}
			t.Errorf("request %s found no room", name)
		})
	}
	wg.Wait()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	a, _ := sp.activeWorkersOnMachineLocked("box-a")
	b, _ := sp.activeWorkersOnMachineLocked("box-b")
	if a != 2 || b != 4 {
		t.Fatalf("box-a runs %d, box-b runs %d; want 2 and 4", a, b)
	}
}

func TestDispatchedWorkerRateLimitChangesNothing(t *testing.T) {
	e := newSpentEnv(t, "")
	e.sp.mu.Lock()
	e.w.Conv, e.w.ConvTrigger, e.w.OwnerSession, e.w.Thread = "", "", false, mainThread
	e.sp.mu.Unlock()
	e.auto("settle")
	if e.w.Stopped || e.w.ResumeAt.IsZero() || e.w.Resumed != 1 {
		t.Fatalf("a dispatched worker should carry on by itself: %+v", e.w)
	}
	if e.resting() {
		t.Fatal("a dispatch put its channel to rest")
	}
	e.wantDispatchUntouched()
}

// A default dispatch takes the first backup in the list, full computer or not,
// and ignores the channels the owner's /ai is resting.
func TestDispatchFallbackIgnoresOwnAIRules(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"box-a": {ID: "box-a", Online: true, Agents: []string{"claude"}},
			"box-b": {ID: "box-b", Online: true, Agents: []string{"claude"}},
		},
	}
	sp, _, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: true, Kind: "claude", Machine: "box-a"},
		{ID: "d2", Enabled: true, Kind: "claude", Machine: "box-b"},
	})
	sp.mu.Lock()
	sp.st.Settings.WorkerKind, sp.st.Settings.WorkerAlias = "codex", "cx"
	sp.st.Settings.MachineMaxWorkers = map[string]int{"box-a": 1}
	sp.st.Workers["busy"] = &Worker{Name: "busy", Machine: "box-a", Status: "working"}
	sp.recordDispatchQuotaCooldownLocked(primaryDispatchTarget(sp.st.Settings), replayQuotaText)
	full := sp.machineFullLocked("box-a")
	sp.mu.Unlock()
	sp.restOwnAIChannel(routerTargetRef{Kind: "claude", Machine: "box-a"})
	spec := SpawnSpec{Task: "x", Thread: mainThread}
	if !full || !sp.resolveDefaultDispatchSpec(&spec) || spec.Machine != "box-a" {
		t.Fatalf("box-a full = %v, dispatch goes to %+v, want box-a", full, spec)
	}
}
