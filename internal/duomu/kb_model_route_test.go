package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const kbRouteReply = `{"summary":"organized","importance":"P1","relevance":80,"points":[]}`

// kbRouteFixture drives the real heartbeat between the hub and the owner, on
// this computer or on a node, against a scripted model service.
type kbRouteFixture struct {
	t        *testing.T
	sp       *Super
	p        *kbPlacement
	owner    *kbOwnerRuntime
	machine  *Machine
	sm       *smallModelHost
	provider map[string]SmallModelProvider
	offset   atomic.Int64
	jobs     int

	mu      sync.Mutex
	handler map[string]http.HandlerFunc // by model; default replies normally
	keys    map[string][]string         // by model: the credentials received
	// Item tagging requests, which can be answered separately.
	itemHandler map[string]http.HandlerFunc
	items       map[string]int
}

func (f *kbRouteFixture) serve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
	}
	// Read to the end, so the server notices a client that hangs up.
	raw, err := io.ReadAll(r.Body)
	if err = errors.Join(err, json.Unmarshal(raw, &in)); err != nil {
		f.t.Errorf("model request: %v", err)
	}
	f.mu.Lock()
	f.keys[in.Model] = append(f.keys[in.Model], strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	h := f.handler[in.Model]
	if in.MaxTokens == kbItemsMaxTokens && strings.Contains(string(raw), "id | 类型 | 标题") {
		f.items[in.Model]++
		if ih := f.itemHandler[in.Model]; ih != nil {
			h = ih
		}
	}
	f.mu.Unlock()
	if h == nil {
		h = kbRouteOK
	}
	h(w, r)
}

func kbRouteOK(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, kbRouteReply)
}

func kbRouteStatus(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "PRIVATE_UPSTREAM_MARKER", code) }
}

func (f *kbRouteFixture) on(model string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler[model] = h
}

func (f *kbRouteFixture) hits(model string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.keys[model])
}

func (f *kbRouteFixture) wantHits(want map[string]int) {
	f.t.Helper()
	for model, n := range want {
		if got := f.hits(model); got != n {
			f.t.Fatalf("%s received %d requests, want %d", model, got, n)
		}
	}
}

func newKBRouteFixture(t *testing.T, remote bool, backups ...string) *kbRouteFixture {
	t.Helper()
	sp, p, node, machine, _ := kbTestPlacement(t)
	sp.kb.stop() // its worker reads the hub's extension host replaced below
	f := &kbRouteFixture{t: t, sp: sp, p: p, owner: p.local, machine: machine, provider: map[string]SmallModelProvider{},
		handler: map[string]http.HandlerFunc{}, keys: map[string][]string{},
		itemHandler: map[string]http.HandlerFunc{}, items: map[string]int{}}
	service := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(service.Close)
	sp.nowFn = f.now
	host := newExtHost(sp.s, sp, sp.dir)
	sp.s.setExt(host)
	f.sm = host.smallModel
	f.sm.failoverNow = f.now
	policy := defaultSmallModelFailoverPolicy()
	for _, model := range append([]string{"main"}, backups...) {
		provider, err := f.sm.upsertProvider(SmallModelUpsert{Name: "svc-" + model, Protocol: smallModelProtoOpenAIChat,
			BaseURL: service.URL + "/v1", Models: []string{model}, APIKey: "key-" + model})
		if err != nil {
			t.Fatal(err)
		}
		f.provider[model] = provider
		if model != "main" {
			policy.Enabled = true
			policy.Chain = append(policy.Chain, SmallModelFallbackSlot{ID: "slot_" + model, Enabled: true, ProviderID: provider.ID, Model: model})
		}
	}
	if _, err := f.sm.saveFailoverPolicy(policy); err != nil {
		t.Fatal(err)
	}
	sp.kb.mu.Lock()
	sp.kb.settings = kbSettings{Enabled: true, ProviderID: f.provider["main"].ID, Model: "main"}
	sp.kb.mu.Unlock()
	machine.kbModelRoute = true
	f.step()
	if remote {
		f.owner = node
		if err := p.requestMove(t.Context(), machine.ID); err != nil {
			t.Fatal(err)
		}
		f.step()
		f.step()
	}
	f.step()
	waitForKBTest(t, func() bool { return f.owner.engine != nil && f.owner.engine.isOn() })
	// Keep the engine on but run its jobs by hand.
	f.owner.engine.cancel()
	f.owner.engine.wg.Wait()
	return f
}

func (f *kbRouteFixture) now() time.Time       { return time.Now().Add(time.Duration(f.offset.Load())) }
func (f *kbRouteFixture) wait(d time.Duration) { f.offset.Add(int64(d)) }
func (f *kbRouteFixture) step()                { f.t.Helper(); stepKBPlacement(f.t, f.p) }

// report delivers queued results to the hub and its answer back to the owner.
func (f *kbRouteFixture) report() { f.t.Helper(); f.step(); f.step() }

func (f *kbRouteFixture) run() {
	f.t.Helper()
	if err := f.owner.engine.ingest.runDueJobs(f.t.Context(), 10); err != nil {
		f.t.Fatal(err)
	}
}

func (f *kbRouteFixture) call(ctx context.Context) error {
	_, err := f.owner.engine.executor.CompleteJSON(ctx, kbModelRequest{Lane: kbLaneItems, System: "s", User: "u", MaxTokens: 64})
	return err
}

func (f *kbRouteFixture) addJob() string {
	f.t.Helper()
	f.jobs++
	in := f.owner.engine.ingest
	ref := fmt.Sprintf("route-job-%d", f.jobs)
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: ref, MsgID: ref, ChatKind: "dm", Text: "source text " + ref}); err != nil {
		f.t.Fatal(err)
	}
	if err := in.drainDue(f.t.Context(), 10); err != nil {
		f.t.Fatal(err)
	}
	var object, hash string
	if err := f.owner.engine.db.QueryRow(`SELECT object_id,input_hash FROM kb_objects ORDER BY rowid DESC LIMIT 1`).Scan(&object, &hash); err != nil {
		f.t.Fatal(err)
	}
	if err := in.enqueueJob(kbLaneCompress, object, hash); err != nil {
		f.t.Fatal(err)
	}
	return object
}

func (f *kbRouteFixture) job(object string) (status string, attempt int, lastError string, due bool) {
	f.t.Helper()
	var next int64
	if err := f.owner.engine.db.QueryRow(`SELECT status,attempt,last_error,next_run_at FROM kb_jobs WHERE object_id=? AND lane=?`,
		object, kbLaneCompress).Scan(&status, &attempt, &lastError, &next); err != nil {
		f.t.Fatal(err)
	}
	return status, attempt, lastError, next <= time.Now().Unix()
}

func (f *kbRouteFixture) makeDue() {
	f.t.Helper()
	if _, err := f.owner.engine.db.Exec(`UPDATE kb_jobs SET next_run_at=0 WHERE status='pending'`); err != nil {
		f.t.Fatal(err)
	}
}

func (f *kbRouteFixture) logs(kind string) (n int) {
	f.t.Helper()
	logs, err := f.sp.loadStoredActivityLogs(f.t.Context(), time.Time{})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, l := range logs {
		if l.Kind == kind {
			n++
		}
	}
	return n
}

func (f *kbRouteFixture) channel() string {
	f.owner.model.mu.RLock()
	defer f.owner.model.mu.RUnlock()
	return f.owner.model.model
}

func (f *kbRouteFixture) policy(change func(*SmallModelFailoverPolicy)) {
	f.t.Helper()
	p := f.sm.failoverPolicySnapshot()
	change(&p)
	if _, err := f.sm.saveFailoverPolicy(p); err != nil {
		f.t.Fatal(err)
	}
}

func (f *kbRouteFixture) rotate(model string) {
	f.t.Helper()
	p := f.provider[model]
	if _, err := f.sm.upsertProvider(SmallModelUpsert{ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL,
		Models: p.Models, APIKey: "new-" + model}); err != nil {
		f.t.Fatal(err)
	}
}

func bothKBOwners(t *testing.T, run func(t *testing.T, remote bool)) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "hub", true: "node"}[remote], func(t *testing.T) { run(t, remote) })
	}
}

func TestKBRouteSwitchesAndRestores(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		settings := f.sp.kb.currentSettings()
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		first, second := f.addJob(), f.addJob()
		f.run()
		// One failure is enough: the second job waits for the hub's answer.
		f.run()
		f.wantHits(map[string]int{"main": 1, "b1": 0})
		if status, attempt, lastErr, _ := f.job(first); status != kbJobPending || attempt != 0 || lastErr != "" {
			t.Fatalf("switching spent an attempt: %s %d %q", status, attempt, lastErr)
		}
		f.report()
		if f.channel() != "b1" {
			t.Fatalf("owner uses %q", f.channel())
		}
		raw, err := json.Marshal(f.p.configuration(f.p.record.Epoch))
		if err != nil || strings.Contains(string(raw), "key-main") || !strings.Contains(string(raw), "key-b1") {
			t.Fatalf("config must carry one credential: %v", err)
		}
		if _, _, _, due := f.job(first); !due {
			t.Fatal("the switch did not make the job due")
		}
		f.run()
		for _, id := range []string{first, second} {
			if status, _, _, _ := f.job(id); status != kbJobDone {
				t.Fatalf("job on backup: %s", status)
			}
		}
		f.wantHits(map[string]int{"main": 1, "b1": 2})
		f.report()
		if len(f.sm.failoverView().ActiveTakeovers) != 1 || f.logs(smallModelFailoverLogSwitch) != 1 {
			t.Fatal("takeover is not visible")
		}
		if f.logs(smallModelAlertLogFail) != 0 || f.sp.kb.currentSettings() != settings {
			t.Fatal("a handled switch must stay quiet and leave the user's settings alone")
		}

		f.on("main", nil)
		f.wait(16 * time.Minute)
		f.step()
		third := f.addJob()
		f.run()
		f.report()
		if status, _, _, _ := f.job(third); status != kbJobDone || f.channel() != "main" {
			t.Fatalf("restore: job %s, channel %s", status, f.channel())
		}
		f.wantHits(map[string]int{"main": 2, "b1": 2})
		if len(f.sm.failoverView().ActiveTakeovers) != 0 || f.logs(smallModelFailoverLogRestore) != 1 {
			t.Fatal("restore was not recorded once")
		}
	})
}

// One job can fail on every channel before one answers, more failures than it
// has attempts.
func TestKBRouteKeepsJobAliveAcrossAllChannels(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1", "b2", "b3")
		for _, model := range []string{"main", "b1", "b2"} {
			f.on(model, kbRouteStatus(http.StatusServiceUnavailable))
		}
		id := f.addJob()
		for range 7 {
			f.makeDue()
			f.run()
			f.report()
		}
		if status, attempt, _, _ := f.job(id); status != kbJobDone || attempt != 0 {
			t.Fatalf("job %s after %d attempts", status, attempt)
		}
		f.wantHits(map[string]int{"main": 1, "b1": 1, "b2": 1, "b3": 1})
		if f.logs(smallModelAlertLogFail) != 0 {
			t.Fatal("alerted although a backup handled the job")
		}
	})
}

func TestKBRouteAlertsOnlyWhenEveryChannelFails(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		f.on("b1", kbRouteStatus(http.StatusTooManyRequests))
		id := f.addJob()
		for i := range 10 {
			f.makeDue()
			f.run()
			f.report()
			if i == 1 && f.logs(smallModelAlertLogFail) != 0 {
				t.Fatal("alerted before the failures were sustained")
			}
		}
		if status, _, _, _ := f.job(id); status != kbJobFailed {
			t.Fatalf("job %s", status)
		}
		// The primary gets the one free switch, then the usual five attempts.
		f.wantHits(map[string]int{"main": 5, "b1": 1})
		if f.logs(smallModelAlertLogFail) != 1 {
			t.Fatalf("alerts = %d", f.logs(smallModelAlertLogFail))
		}
		// A backup coming back is not the primary recovering.
		f.on("b1", nil)
		f.sm.recordPrimarySuccess(f.provider["b1"].ID, "b1")
		f.step()
		for range 3 {
			if err := f.call(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		f.report()
		if f.logs(smallModelAlertLogOK) != 0 {
			t.Fatal("backup success announced a recovery")
		}
	})
}

func TestKBRouteNeverSendsWithdrawnBackup(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		t.Run("disabled before the next call", func(t *testing.T) {
			f := newKBRouteFixture(t, remote, "b1")
			f.on("main", kbRouteStatus(http.StatusPaymentRequired))
			_ = f.call(t.Context())
			f.report()
			f.policy(func(p *SmallModelFailoverPolicy) { p.Enabled = false })
			if remote {
				f.step()
			}
			_ = f.call(t.Context())
			f.step()
			_ = f.call(t.Context())
			f.wantHits(map[string]int{"b1": 0})
			if f.channel() != "main" {
				t.Fatalf("channel %s", f.channel())
			}
		})
		t.Run("redirect after disabling", func(t *testing.T) {
			f := newKBRouteFixture(t, remote, "b1")
			f.on("main", kbRouteStatus(http.StatusPaymentRequired))
			_ = f.call(t.Context())
			f.report()
			f.on("b1", func(w http.ResponseWriter, r *http.Request) {
				f.policy(func(p *SmallModelFailoverPolicy) { p.Enabled = false })
				f.on("b1", nil)
				http.Redirect(w, r, "/again", http.StatusTemporaryRedirect)
			})
			if err := f.call(t.Context()); err == nil {
				t.Fatal("followed a redirect with a withdrawn key")
			}
			f.wantHits(map[string]int{"b1": 1})
		})
		t.Run("rotated while in flight", func(t *testing.T) {
			f := newKBRouteFixture(t, remote, "b1")
			f.on("main", kbRouteStatus(http.StatusPaymentRequired))
			_ = f.call(t.Context())
			f.report()
			f.on("b1", func(w http.ResponseWriter, r *http.Request) {
				f.rotate("b1")
				f.on("b1", nil)
				kbRouteOK(w, r)
			})
			if err := f.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.report()
			if len(f.sm.failoverView().ActiveTakeovers) != 0 {
				t.Fatal("a result from the old key took over")
			}
			if err := f.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.report()
			if got := f.keys["b1"]; len(got) != 2 || got[1] != "new-b1" || len(f.sm.failoverView().ActiveTakeovers) != 1 {
				t.Fatalf("keys %v", got)
			}
		})
	})
}

// A call can sit in the recovery ledger's queue while its channel is dropped.
func TestKBRouteRechecksAfterWaitingForRecoveryBudget(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		meter := f.owner.model.recovery
		if err := meter.configure(t.Context(), &kbRecoveryBudget{ID: "wait", Limit: 3}); err != nil {
			t.Fatal(err)
		}
		f.p.record.Recovery = &kbRecoveryState{ID: "wait", Limit: 3, Started: true}
		_ = f.call(t.Context())
		f.report()
		meter.mu.Lock()
		done := make(chan error, 1)
		go func() { done <- f.call(t.Context()) }()
		time.Sleep(50 * time.Millisecond)
		f.policy(func(p *SmallModelFailoverPolicy) { p.Enabled = false })
		if remote {
			f.owner.model.mu.Lock()
			f.owner.model.route = kbModelRoute{} // what the next heartbeat applies
			f.owner.model.mu.Unlock()
		}
		meter.mu.Unlock()
		if err := <-done; !errors.Is(err, errKBModelUnbound) {
			t.Fatalf("withdrawn call: %v", err)
		}
		f.wantHits(map[string]int{"main": 1, "b1": 0})
		if used := meter.active().Used; used != 1 {
			t.Fatalf("used %d for one request", used)
		}
	})
}

func TestKBRouteCountsRealRequests(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		f.p.record.Recovery = &kbRecoveryState{ID: "count", Limit: 2, Started: true}
		f.step()
		_ = f.call(t.Context())
		f.report()
		if err := f.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := f.call(t.Context()); !errors.Is(err, errKBModelUnbound) {
			t.Fatalf("over budget: %v", err)
		}
		f.report()
		f.wantHits(map[string]int{"main": 1, "b1": 1})
		if used := f.owner.model.recovery.active().Used; used != 2 {
			t.Fatalf("used %d", used)
		}
		if _, failed := f.sm.failoverRuntime.Targets[smallModelTargetKey(f.provider["b1"].ID, "b1")]; failed {
			t.Fatal("a refused budget counted as a backup failure")
		}
	})
	t.Run("item batch limit", func(t *testing.T) {
		f := newKBRouteFixture(t, false, "b1", "b2")
		for _, model := range []string{"main", "b1", "b2"} {
			f.on(model, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/again", http.StatusTemporaryRedirect)
			})
		}
		e := f.owner.engine
		if err := e.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "items", ChatName: "g", MsgID: "items", Sender: "A", SenderID: "ou_a",
			ChatKind: "group", Mine: true, At: time.Now(), Text: "看 [方案](https://team.feishu.cn/docx/BudgetDoc123)"}); err != nil {
			t.Fatal(err)
		}
		if err := e.ingest.drainDue(t.Context(), 10); err != nil {
			t.Fatal(err)
		}
		if _, err := e.tagDueItems(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		f.wantHits(map[string]int{"main": 1, "b1": 0, "b2": 0})
	})
}

func TestKBRouteRefusesOvertakenConfig(t *testing.T) {
	f := newKBRouteFixture(t, true, "b1")
	f.on("main", kbRouteStatus(http.StatusPaymentRequired))
	_ = f.call(t.Context())
	f.report()
	withBackup := f.p.configuration(f.p.record.Epoch)
	if withBackup.Key != "key-b1" {
		t.Fatal("setup: backup is not in use")
	}
	f.policy(func(p *SmallModelFailoverPolicy) { p.Enabled = false })
	refused := func() {
		t.Helper()
		if _, err := f.owner.activate(t.Context(), withBackup, false); !errors.Is(err, errKBOwnerGeneration) || f.channel() != "main" {
			t.Fatalf("overtaken config: err=%v channel=%s", err, f.channel())
		}
	}
	f.step()
	refused()
	// The same holds once another hub process has taken over, and the first
	// process may still come back later with a newer config.
	first := f.p.issuer
	f.p.issuer = ""
	f.step()
	refused()
	f.p.issuer = first
	f.step()
}

func TestKBRouteHubRestart(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.policy(func(p *SmallModelFailoverPolicy) { p.AutoRestore = false })
		f.step()
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		_ = f.call(t.Context())
		f.report()
		if err := f.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.report()
		before := f.p.configuration(f.p.record.Epoch).Route.ID

		// A failure is still queued on the owner when the hub process ends.
		f.on("b1", kbRouteStatus(http.StatusServiceUnavailable))
		_ = f.call(t.Context())
		host := newExtHost(f.sp.s, f.sp, f.sp.dir)
		f.sp.s.setExt(host)
		f.sm = host.smallModel
		f.sm.failoverNow = f.now
		f.owner.model.hub = nil
		if !remote {
			f.owner.model.hub = f.sm
		}
		f.p.router.reset()
		f.p.issuer, f.p.issueSeq, f.p.outcomeInstance, f.p.outcomeAck = "", 0, "", 0
		f.report()
		if after := f.p.router.id; after == before || f.channel() != "b1" {
			t.Fatalf("after restart: same ID %t, channel %s", after == before, f.channel())
		}
		if _, counted := f.sm.failoverRuntime.Targets[smallModelTargetKey(f.provider["b1"].ID, "b1")]; counted {
			t.Fatal("a report made before the restart was applied")
		}
		f.on("b1", nil)
		if err := f.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Manual mode stays on the backup until the user switches back.
		f.on("main", nil)
		f.wait(16 * time.Minute)
		f.report()
		if f.channel() != "b1" {
			t.Fatalf("manual mode left the backup for %s", f.channel())
		}
		if res, err := f.sm.probePrimary(t.Context(), f.provider["main"].ID, "main", nil, true); err != nil || !res.Restored {
			t.Fatalf("manual restore: %+v %v", res, err)
		}
		f.step()
		main := f.hits("main")
		if err := f.call(t.Context()); err != nil || f.hits("main") != main+1 {
			t.Fatalf("manual restore did not reach the owner: %v", err)
		}
	})
}

func TestKBRouteNodeReconnect(t *testing.T) {
	f := newKBRouteFixture(t, true, "b1")
	f.on("main", kbRouteStatus(http.StatusPaymentRequired))
	id := f.addJob()
	f.run() // the failure is queued but the hub never hears about it
	f.sp.s.herdr.detach(f.machine.ID, f.machine)
	f.p.mu.Lock()
	if err := f.p.step(t.Context()); err == nil {
		t.Error("step reached an offline node")
	}
	f.p.mu.Unlock()
	f.run()
	f.wantHits(map[string]int{"main": 1, "b1": 0})
	f.machine.Online = true
	f.sp.s.herdr.attach(f.machine)
	for range 3 {
		f.report()
		f.makeDue()
		f.run()
	}
	if status, attempt, _, _ := f.job(id); status != kbJobDone || attempt != 0 || f.channel() != "b1" {
		t.Fatalf("after reconnect: job %s/%d on %s", status, attempt, f.channel())
	}
}

func TestKBRouteOldNodeKeepsPrimary(t *testing.T) {
	f := newKBRouteFixture(t, true, "b1")
	f.machine.kbModelRoute = false
	f.step()
	f.on("main", kbRouteStatus(http.StatusPaymentRequired))
	id := f.addJob()
	for range kbJobMaxAttempts {
		f.makeDue()
		f.run()
		f.report()
	}
	if status, _, _, _ := f.job(id); status != kbJobFailed || f.p.configuration(f.p.record.Epoch).Route.ID != "" {
		t.Fatalf("job %s", status)
	}
	f.wantHits(map[string]int{"main": kbJobMaxAttempts, "b1": 0})
	if f.logs(smallModelAlertLogFail) != 1 {
		t.Fatalf("alerts = %d", f.logs(smallModelAlertLogFail))
	}
}

func TestKBRouteIgnoresReportsFromEarlierDecision(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		for range 3 {
			if err := f.call(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		f.rotate("main")
		main := f.provider["main"]
		for range smallModelAlertConsecutiveFailures {
			f.sm.observeCallOutcome(smallModelOutcome{providerID: main.ID, providerName: main.Name, model: "main", caller: "x", err: errors.New("down")})
		}
		f.report()
		if f.logs(smallModelAlertLogFail) != 1 || f.logs(smallModelAlertLogOK) != 0 {
			t.Fatal("successes from before the key change announced a recovery")
		}
	})
}

// A restore and the next failure can arrive in one heartbeat.
func TestKBRouteRestoreAndFailureInOneReport(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		_ = f.call(t.Context())
		f.report()
		if err := f.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.report()
		f.on("main", nil)
		f.wait(16 * time.Minute)
		f.step()
		if err := f.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		_ = f.call(t.Context())
		f.report()
		if err := f.call(t.Context()); err != nil || f.channel() != "b1" {
			t.Fatalf("channel %s, err %v", f.channel(), err)
		}
		f.report()
		if n := len(f.sm.failoverView().ActiveTakeovers); n != 1 || f.logs(smallModelFailoverLogRestore) != 1 || f.logs(smallModelFailoverLogSwitch) != 2 {
			t.Fatalf("takeovers=%d", n)
		}
	})
}

func TestKBRouteTimeoutCountsButCancelDoesNot(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		key := smallModelTargetKey(f.provider["main"].ID, "main")
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer stop()
		_, _ = f.call(canceled), f.call(expired)
		f.wantHits(map[string]int{"main": 0})

		started := make(chan struct{}, 3)
		f.on("main", func(_ http.ResponseWriter, r *http.Request) { started <- struct{}{}; <-r.Context().Done() })
		inFlight, cancelInFlight := context.WithCancel(t.Context())
		go func() { <-started; cancelInFlight() }()
		_ = f.call(inFlight)
		f.report()
		if _, counted := f.sm.failoverRuntime.Targets[key]; counted {
			t.Fatal("a canceled or never sent call counted as a failure")
		}
		short, done := context.WithTimeout(t.Context(), 50*time.Millisecond)
		_ = f.call(short)
		done()
		f.report()
		if f.sm.failoverRuntime.Targets[key].Reason != "timeout" || f.channel() != "b1" {
			t.Fatalf("a timeout left the channel at %s", f.channel())
		}
	})
}

// The background worker, the heartbeat and settings edits run at the same time.
func TestKBRouteWhileWorkerRuns(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		ids := []string{f.addJob(), f.addJob(), f.addJob()}
		ctx, stop := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			for ctx.Err() == nil {
				if err := f.owner.engine.ingest.runDueJobs(ctx, 10); err != nil && ctx.Err() == nil {
					t.Error(err)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
		done := func() (n int) {
			if err := f.owner.engine.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status='done' AND lane=?`, kbLaneCompress).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		for i := 0; i < 200 && done() < len(ids); i++ {
			f.step()
			if i == 1 {
				f.rotate("b1")
			}
			time.Sleep(10 * time.Millisecond)
		}
		stop()
		wg.Wait()
		if done() != len(ids) || f.hits("main") != 1 {
			t.Fatalf("done %d, primary requests %d", done(), f.hits("main"))
		}
	})
}

// Each piece of work moves on after one failure and the primary cools on its
// second, the same counts callWithFallback gives other callers.
func TestKBRouteMatchesCallWithFallbackCounts(t *testing.T) {
	block := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	for _, tc := range []struct {
		name    string
		primary http.HandlerFunc
		timeout time.Duration
		want    [][2]int // primary/backup requests after each piece of work
	}{
		{"503", kbRouteStatus(http.StatusServiceUnavailable), 0, [][2]int{{1, 1}, {2, 2}, {2, 3}}},
		{"timeout", block, 300 * time.Millisecond, [][2]int{{1, 1}, {2, 2}, {2, 3}}},
		{"429", kbRouteStatus(http.StatusTooManyRequests), 0, [][2]int{{1, 1}, {1, 2}, {1, 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bothKBOwners(t, func(t *testing.T, remote bool) {
				f := newKBRouteFixture(t, remote, "b1")
				f.on("main", tc.primary)
				for round, want := range tc.want {
					var err error
					for range 3 {
						ctx, cancel := t.Context(), context.CancelFunc(func() {})
						if tc.timeout > 0 {
							ctx, cancel = context.WithTimeout(ctx, tc.timeout)
						}
						err = f.call(ctx)
						cancel()
						f.report()
						if err == nil {
							break
						}
					}
					if err != nil || f.hits("main") != want[0] || f.hits("b1") != want[1] {
						t.Fatalf("after round %d primary/backup = %d/%d, want %v (err %v)", round+1, f.hits("main"), f.hits("b1"), want, err)
					}
				}
				if f.logs(smallModelAlertLogFail) != 0 {
					t.Fatal("alerted although the backup answered")
				}
			})
		})
	}
}

func (f *kbRouteFixture) seedDuplicateProjects() {
	f.t.Helper()
	f.sp.kb.mu.Lock()
	f.sp.kb.settings.AutoDedupe = true
	f.sp.kb.mu.Unlock()
	f.step()
	sp := &Super{kb: f.owner.engine}
	seedKBNode(f.t, sp, "chat-1", kbKindChat, "会话")
	for id, title := range map[string]string{"auto-project-a": "Storage Shard", "auto-project-b": "Storage Platform"} {
		seedAutoProject(f.t, sp, id, title, kbEntityMeta{OneLine: "Storage"})
		seedKBLink(f.t, sp, id, "chat-1", kbDerivedLinkRelation)
	}
}

func (f *kbRouteFixture) dedupe() {
	f.t.Helper()
	if _, err := f.owner.engine.dedupeProjectsIfDue(f.t.Context(), f.now()); err != nil {
		f.t.Fatal(err)
	}
	f.report()
}

// A pair that hit a channel failure is asked again on the next channel soon,
// not after the next pass, by which time the primary would be offered again.
func TestKBRouteDedupeRetriesOnNextChannel(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.seedDuplicateProjects()
		f.on("main", kbRouteStatus(http.StatusTooManyRequests))
		f.dedupe()
		f.wait(time.Minute)
		f.dedupe()
		f.wantHits(map[string]int{"main": 1, "b1": 1})
	})
}

// When every channel fails the pass ends as before and waits for the next one.
func TestKBRouteDedupeDoesNotHammerWhenAllFail(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.seedDuplicateProjects()
		f.on("main", kbRouteStatus(http.StatusTooManyRequests))
		f.on("b1", kbRouteStatus(http.StatusServiceUnavailable))
		for range 10 {
			f.dedupe()
			f.wait(2 * time.Second)
		}
		f.wantHits(map[string]int{"main": 1, "b1": 1})
		f.wait(kbDedupeInterval)
		f.dedupe()
		if f.hits("main")+f.hits("b1") != 3 {
			t.Fatalf("next pass sent %d/%d", f.hits("main"), f.hits("b1"))
		}
	})
}

func (f *kbRouteFixture) addItem() {
	f.t.Helper()
	e := f.owner.engine
	if err := e.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "items", ChatName: "g", MsgID: "items", Sender: "A", SenderID: "ou_a",
		ChatKind: "group", Mine: true, At: time.Now(), Text: "看 [方案](https://team.feishu.cn/docx/BudgetDoc123)"}); err != nil {
		f.t.Fatal(err)
	}
	if err := e.ingest.drainDue(f.t.Context(), 10); err != nil {
		f.t.Fatal(err)
	}
}

// tagTick runs item tagging the way the engine's loop does, before jobs.
func (f *kbRouteFixture) tagTick(jobs bool) {
	f.t.Helper()
	if _, err := f.owner.engine.tagDueItemsIfDue(f.t.Context(), f.now()); err != nil {
		f.t.Fatal(err)
	}
	if jobs {
		f.run()
	}
	f.report()
}

func (f *kbRouteFixture) itemHits(model string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[model]
}

// The batch goes to the backup on the next tick, even when the provider's own
// cooldown ends before the next interval would have come round.
func TestKBRouteItemTaggingUsesBackupBeforeRetryAfterEnds(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.addItem()
		f.itemHandler["main"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "busy", http.StatusTooManyRequests)
		}
		for round := 1; round <= 4; round++ {
			f.makeItemsDue()
			f.step() // heartbeats kept running while the time passed
			f.tagTick(false)
			f.wait(2 * time.Second)
			f.tagTick(false)
			if f.itemHits("main") != round || f.itemHits("b1") != round {
				t.Fatalf("round %d: primary/backup item requests %d/%d", round, f.itemHits("main"), f.itemHits("b1"))
			}
			f.wait(70 * time.Second)
		}
	})
}

// A job finishing in between does not send the waiting batch back to the
// primary.
func TestKBRouteItemTaggingResumesBeforeJobs(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.addItem()
		f.itemHandler["main"] = kbRouteStatus(http.StatusServiceUnavailable)
		for range 3 {
			f.makeItemsDue()
			f.addJob()
			f.tagTick(false)
			f.wait(2 * time.Second)
			f.tagTick(true)
			f.wait(2 * kbItemsTagInterval)
		}
		// The second failure cools the primary, so the third batch skips it.
		if f.itemHits("main") != 2 || f.itemHits("b1") != 3 {
			t.Fatalf("primary/backup item requests %d/%d", f.itemHits("main"), f.itemHits("b1"))
		}
	})
}

// When every channel fails the batch backs off as before.
func TestKBRouteItemTaggingDoesNotHammerWhenAllFail(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		f.addItem()
		f.itemHandler["main"] = kbRouteStatus(http.StatusTooManyRequests)
		f.itemHandler["b1"] = kbRouteStatus(http.StatusServiceUnavailable)
		for range 4 {
			f.tagTick(false)
			f.wait(2 * time.Second)
			f.tagTick(false)
			f.wait(2 * kbItemsTagInterval)
		}
		if f.itemHits("main") != 1 || f.itemHits("b1") != 1 {
			t.Fatalf("primary/backup item requests %d/%d", f.itemHits("main"), f.itemHits("b1"))
		}
	})
}

func (f *kbRouteFixture) makeItemsDue() {
	f.t.Helper()
	if _, err := f.owner.engine.db.Exec(`UPDATE kb_items SET next_tag_at=0, tagged_at=0`); err != nil {
		f.t.Fatal(err)
	}
}

func TestKBRouteItemTaggingRetriesOnNextChannel(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		e := f.owner.engine
		f.addItem()
		f.on("main", kbRouteStatus(http.StatusTooManyRequests))
		for range 2 {
			if _, err := e.tagDueItemsIfDue(t.Context(), f.now()); err != nil {
				t.Fatal(err)
			}
			f.report()
			f.wait(2 * kbItemsTagInterval)
		}
		f.wantHits(map[string]int{"main": 1, "b1": 1})
	})
}

// Rejections of the request itself follow the normal retry schedule.
func TestKBRouteKeepsNormalRetryForRejectedRequest(t *testing.T) {
	f := newKBRouteFixture(t, false, "b1")
	f.on("main", kbRouteStatus(http.StatusBadRequest))
	id := f.addJob()
	f.run()
	f.report()
	if status, attempt, lastErr, _ := f.job(id); status != kbJobPending || attempt != 1 || lastErr == "" || f.channel() != "main" {
		t.Fatalf("job %s/%d %q on %s", status, attempt, lastErr, f.channel())
	}
}

func TestKBRouteBoundsUncountedRetries(t *testing.T) {
	e := &kbEngine{}
	err := fmt.Errorf("generate: %w", kbChannelFailure{errKBInvalidJSON})
	for range kbChannelRetryMax {
		if !e.retryOnNextChannel("job", err) {
			t.Fatal("refused too early")
		}
	}
	if e.retryOnNextChannel("job", err) || e.retryOnNextChannel("other", errKBInvalidJSON) {
		t.Fatal("unbounded retry")
	}
}

// The knowledge base must not hop to a backup and back while a different
// caller briefly holds the primary's recovery probe.
func TestKBRouteStaysOnPrimaryDuringOtherProbe(t *testing.T) {
	f := newKBRouteFixture(t, false, "b1")
	f.on("main", kbRouteStatus(http.StatusPaymentRequired))
	_ = f.call(t.Context())
	f.report()
	f.wait(16 * time.Minute)
	f.step()
	id := f.p.router.id
	plan := f.sm.resolveFailoverPlan(f.provider["main"].ID, "main", false)
	if !plan.PrimaryProbeReserved {
		t.Fatal("setup: probe not reserved")
	}
	f.step()
	if f.channel() != "main" || f.p.router.id != id {
		t.Fatalf("moved to %s", f.channel())
	}
	plan.Release()
}

func TestKBRouteWithoutBackupIsUnchanged(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote)
		cfg := f.p.configuration(f.p.record.Epoch)
		raw, err := json.Marshal(cfg)
		if err != nil || strings.Contains(string(raw), `"route"`) || cfg.Key != "key-main" || cfg.Settings.Model != "main" {
			t.Fatalf("config changed without a backup: %v", err)
		}
		f.step()
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		ids := []string{f.addJob(), f.addJob()}
		f.run()
		f.wantHits(map[string]int{"main": 2}) // nothing waits for the hub
		for _, id := range ids {
			if status, attempt, lastErr, _ := f.job(id); status != kbJobPending || attempt != 1 || lastErr == "" {
				t.Fatalf("job %s/%d %q", status, attempt, lastErr)
			}
		}
		f.report()
		if len(f.sm.failoverRuntime.Targets) != 0 {
			t.Fatal("recorded channel state without a backup")
		}
		f.on("main", func(w http.ResponseWriter, r *http.Request) {
			f.on("main", nil)
			http.Redirect(w, r, "/again", http.StatusTemporaryRedirect)
		})
		if err := f.call(t.Context()); err != nil {
			t.Fatalf("redirects worked before: %v", err)
		}
	})
}

// The hub's own knowledge base can still send through a chosen computer.
func TestKBRouteThroughLegacyTarget(t *testing.T) {
	f := newKBRouteFixture(t, false, "b1")
	f.p.record.LegacyTarget = f.machine.ID
	f.step()
	f.on("main", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusTemporaryRedirect)
	})
	_ = f.call(t.Context())
	f.report()
	if err := f.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.wantHits(map[string]int{"main": 1, "b1": 1})

	f.report()
	before := f.channel()
	f.sp.s.herdr.detach(f.machine.ID, f.machine)
	_ = f.call(t.Context())
	f.report()
	if f.channel() != before || f.hits("main")+f.hits("b1") != 2 {
		t.Fatal("an offline computer was blamed on the model")
	}
}

// Marking entries for colleagues can wait. When it fails, only it pauses: the
// main chat keeps the channel, and the requests of a batch are one failure.
func TestKBRouteStaysWhenGroupChecksFail(t *testing.T) {
	for _, backups := range [][]string{nil, {"b1"}} {
		for _, code := range []int{http.StatusInternalServerError, http.StatusPaymentRequired} {
			t.Run(fmt.Sprintf("%d backups, status %d", len(backups), code), func(t *testing.T) {
				bothKBOwners(t, func(t *testing.T, remote bool) {
					f := newKBRouteFixture(t, remote, backups...)
					f.on("main", kbRouteStatus(code))
					policy, err := newKBGroupPolicy([]kbGroupBlock{{Text: "X 计划", Mention: true}})
					if err != nil {
						t.Fatal(err)
					}
					batch := []kbGroupTodo{{kbGroupUnit: &kbGroupUnit{ref: "a", kbGroupResult: kbGroupResult{Text: "压测通过"}}}}
					for i := range smallModelAlertConsecutiveFailures {
						if n := f.logs(smallModelAlertLogFail); n != 0 {
							t.Fatalf("alert after %d failed batches", i)
						}
						if _, err := f.owner.engine.askGroupReasons(t.Context(), policy, batch); err == nil || kbWaitsForChannel(err) {
							t.Fatalf("err = %v", err)
						}
						f.report()
					}
					if n := f.logs(smallModelAlertLogFail); n != 1 {
						t.Errorf("%d alerts after %d failed batches", n, smallModelAlertConsecutiveFailures)
					}
					if got := f.channel(); got != "main" || len(f.sm.failoverRuntime.Targets) != 0 {
						t.Errorf("channel %q, state %+v", got, f.sm.failoverRuntime.Targets)
					}
				})
			})
		}
	}
}
