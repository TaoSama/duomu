package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// recoveryFixture is a rule on "prim" with "bak" as its backup, both answered
// by a scripted service.
type recoveryFixture struct {
	t    *testing.T
	sp   *Super
	sm   *smallModelHost
	rule *ExtWatchRule
	ids  map[string]string // model → provider
	now  time.Time

	mu      sync.Mutex
	answers map[string]http.HandlerFunc // by model; the default matches
	calls   map[string]int
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	f := &recoveryFixture{t: t, now: time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC),
		ids: map[string]string{}, answers: map[string]http.HandlerFunc{}, calls: map[string]int{}}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		// Read to the end, so the server notices a client that hangs up.
		raw, err := io.ReadAll(r.Body)
		if err = errors.Join(err, json.Unmarshal(raw, &in)); err != nil {
			t.Errorf("model request: %v", err)
		}
		f.mu.Lock()
		f.calls[in.Model]++
		answer := f.answers[in.Model]
		f.mu.Unlock()
		if answer == nil {
			answer = saying(`{"match":true,"reason":"ok"}`)
		}
		answer(w, r)
	}))
	t.Cleanup(service.Close)
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	f.sp, f.sm = sp, h.smallModel
	sp.nowFn = func() time.Time { return f.now }
	f.sm.failoverNow = sp.nowFn
	for _, model := range []string{"prim", "bak"} {
		p, err := f.sm.upsertProvider(SmallModelUpsert{Name: "svc-" + model, Protocol: smallModelProtoOpenAIChat,
			BaseURL: service.URL + "/v1", Models: []string{model}, APIKey: "key-" + model})
		if err != nil {
			t.Fatal(err)
		}
		f.ids[model] = p.ID
	}
	f.policy(func(p *SmallModelFailoverPolicy) {
		p.Enabled = true
		p.Chain = []SmallModelFallbackSlot{{ID: "slot_bak", Enabled: true, ProviderID: f.ids["bak"], Model: "bak"}}
	})
	rule := addAlertTestSemanticRule(t, sp, "分流", f.ids["prim"], "prim")
	f.rule = &rule
	return f
}

func saying(content string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, content)
	}
}

func failing(code int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, fmt.Sprintf(`{"error":{"message":%q}}`, message), code)
	}
}

func (f *recoveryFixture) answer(model string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[model] = h
}

func (f *recoveryFixture) policy(change func(*SmallModelFailoverPolicy)) {
	f.t.Helper()
	p := f.sm.failoverPolicySnapshot()
	change(&p)
	if _, err := f.sm.saveFailoverPolicy(p); err != nil {
		f.t.Fatal(err)
	}
}

func (f *recoveryFixture) message() error {
	_, err := f.sm.classify(context.Background(), *f.rule, IngressEvent{Channel: larkxID, ChatKind: "dm", Chat: "c", Sender: "u", Text: "hello"})
	return err
}

// want sends one message and checks who was asked and whether it was answered.
func (f *recoveryFixture) want(answered bool, prim, bak int) {
	f.t.Helper()
	f.mu.Lock()
	clear(f.calls)
	f.mu.Unlock()
	err := f.message()
	f.mu.Lock()
	defer f.mu.Unlock()
	if (err == nil) != answered || f.calls["prim"] != prim || f.calls["bak"] != bak {
		f.t.Fatalf("answered=%v (%v) prim=%d bak=%d, want %v %d %d", err == nil, err, f.calls["prim"], f.calls["bak"], answered, prim, bak)
	}
}

func (f *recoveryFixture) wantBar(shown bool) {
	f.t.Helper()
	if views := f.sp.resourceAlertViews(f.now); (len(views) == 1) != shown || len(views) > 1 {
		f.t.Fatalf("alert bar = %+v, want shown=%v", views, shown)
	}
}

func (f *recoveryFixture) target(model string) smallModelCooldownEntry {
	f.sm.mu.Lock()
	defer f.sm.mu.Unlock()
	return f.sm.failoverRuntime.Targets[smallModelTargetKey(f.ids[model], model)]
}

// breakAll makes every channel fail until the bar shows.
func (f *recoveryFixture) breakAll() {
	f.t.Helper()
	f.answer("prim", failing(http.StatusServiceUnavailable, "down"))
	f.answer("bak", failing(http.StatusServiceUnavailable, "down"))
	for range smallModelAlertConsecutiveFailures {
		f.wantBar(false)
		if f.message() == nil {
			f.t.Fatal("answered although every channel is down")
		}
	}
	f.wantBar(true)
}

func (f *recoveryFixture) logs(kind string) (n int) {
	for _, row := range activityRows(f.t, f.sp.db) {
		if row.Kind == kind {
			n++
		}
	}
	return n
}

func TestSmallModelBackupCoversEveryPrimaryFault(t *testing.T) {
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		reason string
		asked  int // calls until the primary cools
	}{
		"rate limit":                {failing(http.StatusTooManyRequests, "slow down"), "rate_limit", 1},
		"no quota":                  {failing(http.StatusPaymentRequired, "pay"), "quota", 1},
		"no quota as a 502":         {failing(http.StatusBadGateway, "[upstream error] You have exceeded your usage quota for this period."), "quota", 1},
		"no monthly quota as a 502": {failing(http.StatusBadGateway, "status code: 429, message: You have exceeded the monthly usage quota. It will reset at 2027-01-01 00:00:00 +0800 CST"), "quota", 1},
		"bad key":                   {failing(http.StatusUnauthorized, "invalid key"), "auth", 1},
		"error":                     {failing(http.StatusBadGateway, "bad gateway"), "server", 2},
		"unreadable":                {saying("maybe"), "invalid_reply", 2},
		"timeout":                   {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "timeout", 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.sm.classifyTO = 2 * time.Second
			if name == "timeout" {
				f.sm.classifyTO = time.Second
			}
			f.answer("prim", tc.answer)
			for i := range 6 {
				f.want(true, map[bool]int{true: 1}[i < tc.asked], 1)
				f.wantBar(false)
			}
			if got := f.target("prim").Reason; got != tc.reason {
				t.Fatalf("reason %q, want %q", got, tc.reason)
			}
			if view := f.sm.failoverView(); len(view.ActiveTakeovers) != 1 || view.Slots[0].Status != "active" {
				t.Fatalf("settings do not show the takeover: %+v", view)
			}

			// Still failing when the cooldown ends: the call is saved again.
			f.now = f.target("prim").CooldownEnd
			if view := f.sm.failoverView(); len(view.ActiveTakeovers) != 0 {
				t.Fatalf("settings show a takeover that is over: %+v", view.ActiveTakeovers)
			}
			f.want(true, 1, 1)
			f.want(true, 0, 1)

			// Working again: the next call after the cooldown switches back.
			f.answer("prim", nil)
			f.now = f.target("prim").CooldownEnd
			f.want(true, 1, 0)
			f.want(true, 1, 0)
			if f.target("prim").ProviderID != "" || f.logs(smallModelFailoverLogRestore) != 1 || f.logs(smallModelAlertLogFail) != 0 {
				t.Fatal("the primary is not fully back")
			}
			f.wantBar(false)
		})
	}
}

func TestSmallModelAlertEndsWithAnyAnswer(t *testing.T) {
	for name, recover := range map[string]func(*recoveryFixture){
		"backup": func(f *recoveryFixture) {
			f.answer("bak", nil)
			f.now = f.target("bak").CooldownEnd
			f.sm.mu.Lock() // the primary is out for longer
			key := smallModelTargetKey(f.ids["prim"], "prim")
			entry := f.sm.failoverRuntime.Targets[key]
			entry.CooldownEnd = f.now.Add(time.Hour)
			f.sm.failoverRuntime.Targets[key] = entry
			f.sm.mu.Unlock()
			f.want(true, 0, 1)
		},
		"primary as the last resort": func(f *recoveryFixture) {
			f.answer("prim", nil)
			f.want(true, 1, 0)
			f.want(true, 1, 0)
		},
		"primary checked by hand": func(f *recoveryFixture) {
			f.answer("prim", nil)
			if res, err := f.sm.probePrimary(context.Background(), f.ids["prim"], "prim", nil, false); err != nil || !res.Restored {
				f.t.Fatalf("probe: %+v %v", res, err)
			}
		},
		// Success has to count also where failures are not alerted.
		"backups switched off": func(f *recoveryFixture) {
			f.policy(func(p *SmallModelFailoverPolicy) { p.Enabled = false })
			f.answer("prim", saying("text"))
			prefs := promptButtonsPreviewPrefs{PreviewProviderID: f.ids["prim"], PreviewModel: "prim"}
			if _, _, _, err := f.sp.s.runSmallModelPreview(context.Background(), "q", "?", prefs); err != nil {
				f.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.breakAll()
			recover(f)
			f.wantBar(false)
			if want := map[bool]int{true: 1}[name != "backup"]; f.logs(smallModelAlertLogOK) != want {
				t.Fatalf("recoveries logged = %d, want %d", f.logs(smallModelAlertLogOK), want)
			}
			// One failure after that is not an outage.
			f.answer("prim", failing(http.StatusServiceUnavailable, "down"))
			f.answer("bak", failing(http.StatusServiceUnavailable, "down"))
			if f.message() == nil {
				t.Fatal("answered although every channel is down")
			}
			f.wantBar(false)
		})
	}
}

func TestSmallModelAlertEndsWhenTheModelIsNoLongerUsed(t *testing.T) {
	bind := func(f *recoveryFixture, model string) {
		cp := *f.rule
		cp.Semantic = map[string]any{"provider_id": f.ids[model], "model": model, "filter_prompt": "x"}
		f.sp.mu.Lock()
		f.sp.watches[0] = &cp
		f.sp.mu.Unlock()
	}
	for name, tc := range map[string]struct {
		change   func(*recoveryFixture)
		stays    bool
		previews string // the model chosen for previews; "" takes the first provider
	}{
		// "prim" is the first provider, so previews would use it.
		"other model, previews not set": {change: func(f *recoveryFixture) { bind(f, "bak") }},
		"nothing changed":               {func(*recoveryFixture) {}, true, "bak"},
		"other model":                   {func(f *recoveryFixture) { bind(f, "bak") }, false, "bak"},
		"still used by another rule": {func(f *recoveryFixture) {
			addAlertTestSemanticRule(f.t, f.sp, "另一条", f.ids["prim"], "prim")
			bind(f, "bak")
		}, true, "bak"},
		"switched off": {func(f *recoveryFixture) {
			if _, err := f.sp.s.currentExt().configure(featureSmallModel, func(x *ExtSetting) { x.Enabled = false }); err != nil {
				f.t.Fatal(err)
			}
		}, false, "bak"},
		"new key": {func(f *recoveryFixture) {
			p, _, _ := f.sm.providerWithSecret(f.ids["prim"])
			if _, err := f.sm.upsertProvider(SmallModelUpsert{ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, Models: p.Models, APIKey: "new"}); err != nil {
				f.t.Fatal(err)
			}
		}, false, "bak"},
		"backups reordered": {func(f *recoveryFixture) {
			f.policy(func(p *SmallModelFailoverPolicy) {
				p.Chain = append([]SmallModelFallbackSlot{{ID: "slot_self", Enabled: true, ProviderID: f.ids["prim"], Model: "prim"}}, p.Chain...)
			})
		}, true, "bak"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.sp.s.promptButtonsMu.Lock()
			cfg := &f.sp.s.ensurePromptButtonsLoadedLocked().cfg
			cfg.PreviewProviderID, cfg.PreviewModel = f.ids[tc.previews], tc.previews
			f.sp.s.promptButtonsMu.Unlock()
			f.breakAll()
			tc.change(f)
			f.sp.dropUnusedSmallModelAlerts()
			f.wantBar(tc.stays)
		})
	}
}

func TestSmallModelCooldownLengthensOncePerCooldown(t *testing.T) {
	f := newRecoveryFixture(t)
	// Four rules ask at the same moment, as they do for one message.
	var arrived sync.WaitGroup
	arrived.Add(4)
	f.answer("prim", func(w http.ResponseWriter, r *http.Request) {
		arrived.Done()
		arrived.Wait()
		failing(http.StatusTooManyRequests, "slow down")(w, r)
	})
	var calls sync.WaitGroup
	for range 4 {
		calls.Go(func() {
			if err := f.message(); err != nil {
				t.Error(err)
			}
		})
	}
	calls.Wait()
	first := f.target("prim")
	if first.ConsecutiveCooldowns != 1 || !first.CooldownEnd.Equal(f.now.Add(15*time.Minute)) {
		t.Fatalf("four failures at once: %+v", first)
	}

	// With the backup cooling too, the primary is the last resort.
	f.answer("prim", failing(http.StatusBadGateway, "down"))
	f.answer("bak", failing(http.StatusTooManyRequests, "slow down"))
	f.now = f.now.Add(time.Minute)
	f.want(false, 0, 1)
	for range 5 {
		f.want(false, 1, 0)
	}
	if got := f.target("prim"); got != first {
		t.Fatalf("last-resort calls changed the cooldown: %+v", got)
	}

	// The upstream names a later time: that one counts, without a further step.
	f.answer("prim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7200")
		failing(http.StatusTooManyRequests, "slow down")(w, r)
	})
	f.want(false, 1, 0)
	if got := f.target("prim"); got.ConsecutiveCooldowns != 1 || !got.CooldownEnd.Equal(f.now.Add(2*time.Hour)) {
		t.Fatalf("Retry-After during a cooldown: %+v", got)
	}

	// Only the retry after the cooldown makes the next one a step longer.
	f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
	f.answer("bak", nil)
	f.now = f.now.Add(2 * time.Hour)
	f.want(true, 1, 1)
	if got := f.target("prim"); got.ConsecutiveCooldowns != 2 {
		t.Fatalf("after the retry: %+v", got)
	}
}

func TestSmallModelCooldownSurvivesRestart(t *testing.T) {
	f := newRecoveryFixture(t)
	f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
	f.want(true, 1, 1)
	f.answer("prim", nil)
	f.now = f.now.Add(10 * time.Minute)
	f.sm.reloadFromDB()
	f.want(true, 0, 1)
	f.now = f.now.Add(5 * time.Minute)
	f.sm.reloadFromDB()
	f.want(true, 1, 0)
}

// Settings must not call a backup active that is cooling itself.
func TestSmallModelCoolingBackupIsNotShownAsActive(t *testing.T) {
	f := newRecoveryFixture(t)
	f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
	f.want(true, 1, 1)
	f.answer("bak", failing(http.StatusTooManyRequests, "slow down"))
	f.want(false, 0, 1)
	if slot := f.sm.failoverView().Slots[0]; slot.Status != "limited" || slot.CooldownEnd.IsZero() {
		t.Fatalf("slot = %+v", slot)
	}
}

// Jobs that failed together are reported together under one route.
func TestKBRouteLengthensCooldownOnceForConcurrentJobs(t *testing.T) {
	bothKBOwners(t, func(t *testing.T, remote bool) {
		f := newKBRouteFixture(t, remote, "b1")
		main := f.provider["main"]
		key := smallModelTargetKey(main.ID, "main")
		f.on("main", kbRouteStatus(http.StatusPaymentRequired))
		_ = f.call(t.Context())
		f.report()
		f.wait(16 * time.Minute)
		f.step()
		if f.channel() != "main" {
			t.Fatalf("channel %s", f.channel())
		}
		route := f.owner.model.route
		for range 4 {
			out := smallModelOutcome{providerID: main.ID, model: "main", err: errors.New("down")}
			f.p.router.settle(f.sm, route.ID, &out)
		}
		if got := f.sm.failoverRuntime.Targets[key].ConsecutiveCooldowns; got != 2 {
			t.Fatalf("consecutive cooldowns = %d, want 2", got)
		}
	})
}

// Switching to a backup asks again, but the message is answered once.
func TestSmallModelFixedReplyIsSentOnceAfterSwitching(t *testing.T) {
	f := newRecoveryFixture(t)
	f.sp.nowFn, f.sm.failoverNow = time.Now, time.Now // sending waits on a clock that moves
	h := f.sp.s.currentExt()
	startExt(t, h, "fake")
	if _, err := h.configure("fake", func(x *ExtSetting) { x.NoWrites = false }); err != nil {
		t.Fatal(err)
	}
	f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
	rule, _, err := f.sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Fixed", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{"provider_id": f.ids["prim"], "model": "prim", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "ID: 100001", "reply_mode": watchReplyModeAuto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(h.cat["fake"], incomingMsg{Chat: "dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m1", Sender: "u", SenderName: "Alice", Text: "what is your id?", At: time.Now(), Live: true}); err != nil {
		t.Fatal(err)
	}
	f.sp.semanticWg.Wait()
	waitFor(t, "the fixed reply", func() bool {
		stats, _, err := f.sp.watchStatsByWindow([]string{rule.ID}, "all")
		return err == nil && stats[rule.ID].AutoReplied == 1
	})
	if n := len(h.store.outs("conv = ?", "fake:dm")); n != 1 || f.calls["prim"] != 1 || f.calls["bak"] != 1 {
		t.Fatalf("replies=%d prim=%d bak=%d, want one each", n, f.calls["prim"], f.calls["bak"])
	}
}

// Previews that fail on the provider they fall back to are still in use.
func TestSmallModelAlertStaysWhileUnsetPreviewsFail(t *testing.T) {
	f := newRecoveryFixture(t)
	f.sp.mu.Lock()
	f.sp.watches = nil
	f.sp.mu.Unlock()
	f.answer("prim", failing(http.StatusServiceUnavailable, "down"))
	f.answer("bak", failing(http.StatusServiceUnavailable, "down"))
	for range smallModelAlertConsecutiveFailures {
		if _, _, _, err := f.sp.s.runSmallModelPreview(context.Background(), "q", "?", promptButtonsPreviewPrefs{}); err == nil {
			t.Fatal("answered although every channel is down")
		}
	}
	f.sp.dropUnusedSmallModelAlerts()
	f.wantBar(true)
}

// pushes counts what is waiting to be pushed.
func (f *recoveryFixture) pushes() int {
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	return len(f.sp.notifyBuf)
}

// flap lets the primary answer once and then breaks everything again.
func (f *recoveryFixture) flap(after time.Duration) {
	f.t.Helper()
	f.now = f.now.Add(after)
	f.answer("prim", nil)
	if err := f.message(); err != nil {
		f.t.Fatal(err)
	}
	f.breakAll()
}

func TestSmallModelMuteOutlastsAnAnswer(t *testing.T) {
	f := newRecoveryFixture(t)
	f.sp.st.Settings.NotifyLark = true
	f.breakAll()
	if !f.sp.muteSmallModelAlerts(f.now) {
		t.Fatal("not muted")
	}
	before := f.pushes()
	f.flap(65 * time.Minute) // past the hour between two pushes
	f.flap(50 * time.Minute)
	if got := f.pushes() - before; got != 0 {
		t.Fatalf("%d pushes while muted", got)
	}
	f.flap(65 * time.Minute)
	if got := f.pushes() - before; got == 0 {
		t.Fatal("still muted after two hours")
	}
}

// An outage that comes back within the hour is neither pushed nor logged again.
func TestSmallModelLogSkipsRepeatsWithinTheHour(t *testing.T) {
	f := newRecoveryFixture(t)
	f.sp.st.Settings.NotifyLark = true
	f.breakAll()
	for range 5 {
		f.flap(16 * time.Minute / 2)
	}
	logged := f.logs(smallModelAlertLogFail) + f.logs(smallModelAlertLogOK)
	if pushed := f.pushes(); logged != pushed || logged != 2 {
		t.Fatalf("logged %d, pushed %d, want 2 each", logged, pushed)
	}
}

func TestSmallModelMutedOutagesAreLogged(t *testing.T) {
	f := newRecoveryFixture(t)
	f.sp.st.Settings.NotifyLark = true
	f.breakAll()
	f.sp.muteSmallModelAlerts(f.now)
	before := f.pushes()
	f.flap(65 * time.Minute) // recovers, and breaks again past the hour
	for range 3 {
		f.flap(10 * time.Minute) // repeats
	}
	got := map[string]int{}
	for _, row := range activityRows(t, f.sp.db) {
		if row.Kind == smallModelAlertLogFail || row.Kind == smallModelAlertLogOK {
			got[row.Kind+" "+row.Surfaced] += row.MergedCount
		}
	}
	want := map[string]int{
		smallModelAlertLogFail + " 已升级提示主会话状态条并推送": 1,
		smallModelAlertLogFail + " 已静音，未推送":        1,
		smallModelAlertLogOK + " 已静音，未推送":          2,
	}
	if !maps.Equal(got, want) || f.pushes() != before {
		t.Fatalf("logged %v, want %v; %d pushes while muted", got, want, f.pushes()-before)
	}
}

func TestSmallModelChecksDoNotLengthenARunningCooldown(t *testing.T) {
	f := newRecoveryFixture(t)
	f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
	f.want(true, 1, 1)
	first := f.target("prim")
	for range 5 {
		f.now = f.now.Add(time.Minute)
		res, err := f.sm.probePrimary(context.Background(), f.ids["prim"], "prim", nil, false)
		if err != nil || res.Status != "limited" || !res.CooldownEnd.Equal(first.CooldownEnd) {
			t.Fatalf("check: %+v %v", res, err)
		}
	}
	got := f.target("prim")
	if got.ConsecutiveCooldowns != 1 || !got.CooldownEnd.Equal(first.CooldownEnd) || !got.LastProbeAt.Equal(f.now) {
		t.Fatalf("after the checks: %+v, before: %+v", got, first)
	}
}

// One caller's backup can be another caller's primary, with a bar of its own.
func TestSmallModelBackupAnswerEndsItsOwnAlert(t *testing.T) {
	prefs := func(f *recoveryFixture) promptButtonsPreviewPrefs {
		return promptButtonsPreviewPrefs{PreviewProviderID: f.ids["prim"], PreviewModel: "prim"}
	}
	for name, call := range map[string]func(*recoveryFixture) error{
		"rule": (*recoveryFixture).message,
		"preview": func(f *recoveryFixture) error {
			_, _, _, err := f.sp.s.runSmallModelPreview(context.Background(), "q", "?", prefs(f))
			return err
		},
		"streamed preview": func(f *recoveryFixture) error {
			_, _, _, _, err := f.sp.s.runSmallModelPreviewStream(context.Background(), "q", "?", prefs(f),
				func(string) error { return nil }, func(string) error { return nil })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			other := addAlertTestSemanticRule(t, f.sp, "另一条", f.ids["bak"], "bak")
			f.answer("bak", failing(http.StatusServiceUnavailable, "down"))
			for range smallModelAlertConsecutiveFailures {
				if _, err := f.sm.classify(context.Background(), other, IngressEvent{Channel: larkxID, ChatKind: "dm", Chat: "c", Sender: "u", Text: "hello"}); err == nil {
					t.Fatal("answered although its only channel is down")
				}
			}
			f.wantBar(true)
			f.now = f.target("bak").CooldownEnd
			f.answer("prim", failing(http.StatusTooManyRequests, "slow down"))
			f.answer("bak", nil)
			if name == "streamed preview" {
				f.answer("bak", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				})
			}
			if err := call(f); err != nil {
				t.Fatal(err)
			}
			f.wantBar(false)
		})
	}
}

func TestSmallModelTunnelAlertEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*recoveryFixture)
		stays  bool
	}{
		"still used": {func(*recoveryFixture) {}, true},
		"one answer": {func(f *recoveryFixture) {
			f.sp.observeSmallModelOutcome(smallModelOutcome{providerID: f.ids["prim"], model: "prim", machine: "old"})
		}, false},
		"used by a rule for every channel": {func(f *recoveryFixture) {
			f.sp.mu.Lock()
			f.sp.watches[0].Filter = WatchFilter{Keywords: []string{"x"}}
			f.sp.mu.Unlock()
		}, true},
		"moved to another computer": {func(f *recoveryFixture) { setSmallModelTestRuntime(f.sp.s.currentExt(), larkxID, "new", true, true) }, false},
		"no rule uses a model": {func(f *recoveryFixture) {
			f.sp.mu.Lock()
			f.sp.watches[0].Enabled = false
			f.sp.mu.Unlock()
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			setSmallModelTestRuntime(f.sp.s.currentExt(), larkxID, "old", true, true)
			fail := func() {
				for range smallModelAlertConsecutiveFailures {
					f.sp.observeSmallModelOutcome(smallModelOutcome{providerID: f.ids["prim"], model: "prim", machine: "old", caller: "飞书规则「分流」",
						err: &smallModelCallError{message: "machine offline", failure: smallModelCallMachineOffline, machine: "old"}})
				}
			}
			fail()
			f.wantBar(true)
			tc.change(f)
			f.sp.dropUnusedSmallModelAlerts()
			f.wantBar(tc.stays)
			if name == "one answer" { // it breaks again within the hour
				fail()
				f.wantBar(true)
			}
		})
	}
}
