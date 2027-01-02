package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func alertHost(t *testing.T, id string) (*extHost, *extRun) {
	t.Helper()
	sp := newActivityTestSuper(t, time.Now())
	sp.push = &webPush{subs: map[string]*pushSub{"test": {}}}
	sp.st.Settings.NotifyWebhook = "https://example.invalid"
	sp.s = withTestSuper(&Server{}, sp)
	m := &ExtManifest{ID: id, Name: "Example"}
	r := &extRun{man: m, proc: extProcState{State: extRunning}, status: extproto.Status{State: extproto.StateError, Error: "unknown flag: --slurp https://example.invalid/secret?token=private"}}
	h := &extHost{s: sp.s, sp: sp, store: newExtStore(sp.db), cat: map[string]*ExtManifest{id: m}, sets: map[string]ExtSetting{id: {ID: id, Enabled: true}}, runs: map[string]*extRun{id: r}}
	sp.s.setExt(h)
	r.h = h
	return h, r
}

func TestExtensionAlertPeriodicAndWebOnly(t *testing.T) {
	h, r := alertHost(t, "example")
	sp := h.sp
	now := sp.now()
	monitor := h.loadExtensionAlerts()
	check := func(d time.Duration, n int) string {
		t.Helper()
		monitor.check(h, now.Add(d))
		views := sp.resourceAlertViews(now.Add(d))
		if len(views) != n {
			t.Fatalf("at %v: %+v, want %d", d, views, n)
		}
		if n == 0 {
			return ""
		}
		if views[0].Reason != "unknown flag: --slurp" || views[0].ExtensionID != "example" {
			t.Fatal(views)
		}
		return views[0].DismissID
	}
	check(0, 0)
	check(119*time.Second, 0)
	id := check(2*time.Minute, 1)
	check(4*time.Minute, 1)
	r.rememberStatus(r.status, now.Add(5*time.Minute))
	monitor = h.loadExtensionAlerts()
	if check(5*time.Minute, 1) != id {
		t.Fatal("restart lost dismissal")
	}
	failure := r.status
	r.status = extproto.Status{State: extproto.StateOK}
	check(310*time.Second, 1)
	check(339*time.Second, 1)
	r.status = failure
	check(340*time.Second, 1)
	r.status = extproto.Status{State: extproto.StateOK}
	check(350*time.Second, 1)
	check(380*time.Second, 0)
	r.status = failure
	check(400*time.Second, 0)
	if check(520*time.Second, 1) != id {
		t.Fatal("flapping changed incident")
	}
	rows := activityRows(t, sp.db)
	data, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "example.invalid") || len(rows) != 1 || rows[0].MergedCount != 1 {
		t.Fatalf("log: %s %v", data, err)
	}
	if len(sp.notifyBuf) != 0 || len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 || len(h.inboxChannelIssues(now)) != 0 {
		t.Fatal("web alert escaped to another channel")
	}
	r.status = extproto.Status{State: extproto.StateOK}
	check(600*time.Second, 1)
	check(630*time.Second, 0)
	r.status = failure
	check(18*time.Minute, 0)
	if check(20*time.Minute, 1) == id || len(activityRows(t, sp.db)) != 2 {
		t.Fatal("new incident suppressed")
	}
}

func TestExtensionAlertSignals(t *testing.T) {
	for _, tc := range []struct {
		id, state, sync, proc, dial, want string
		paused, disabled, updating        bool
	}{
		{id: "disabled", disabled: true, state: "error"},
		{id: "install", proc: extInstalling, state: "error"},
		{id: "update", updating: true, proc: extFailed, paused: true},
		{id: "pause", proc: extFailed, paused: true, want: "系统停用"},
		{id: "failed", proc: extFailed, want: "启动失败"},
		{id: "offline", dial: "secret", want: "连接中断"},
		{id: "login", state: extproto.StateNotSignedIn, want: "重新登录"},
		{id: "sync", state: "ok", sync: extproto.SyncDisconnected, want: "连接中断"},
		{id: larkxID, state: extproto.StateNotSignedIn},
		{id: wechatBuiltin, state: "error"},
		{id: featureKB, want: "运行出错"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			h, r := alertHost(t, tc.id)
			if tc.id == featureKB {
				h.sp.kb = &kbEngine{settings: kbSettings{Enabled: true}, status: kbStatusOn}
				h.s.kbPlacement = &kbPlacement{}
				h.s.kbPlacement.view.Store(&kbPlacementView{Status: kbStatusError, Owner: kbOwnerView{Error: errKBMarkerMissing.message}})
				delete(h.runs, tc.id)
			}
			if tc.disabled {
				h.sets[tc.id] = ExtSetting{ID: tc.id}
			}
			if tc.updating {
				h.updateJobs = map[string]ExtUpdateJob{tc.id: {ID: tc.id}}
			}
			r.proc.State = orStr(tc.proc, extRunning)
			r.proc.Paused = tc.paused
			r.status = extproto.Status{State: tc.state, SyncState: tc.sync}
			r.dialErr = tc.dial
			m := h.loadExtensionAlerts()
			now := h.sp.now()
			m.check(h, now)
			if (len(h.sp.resourceAlertViews(now)) != 0) != (tc.paused && !tc.updating) {
				t.Fatal("wrong immediate visibility")
			}
			m.check(h, now.Add(2*time.Minute))
			views := h.sp.resourceAlertViews(now)
			if tc.want == "" {
				if len(views) > 0 {
					t.Fatal(views)
				}
				return
			}
			if len(views) != 1 || !strings.Contains(views[0].Summary, tc.want) {
				t.Fatal(views)
			}
			if tc.id == featureKB {
				if views[0].Reason != errKBMarkerMissing.message {
					t.Fatal(views)
				}
				h.sp.kb.settings.Enabled = false
			}
			h.sets[tc.id] = ExtSetting{ID: tc.id}
			m.check(h, now.Add(121*time.Second))
			if len(h.sp.resourceAlertViews(now)) > 0 {
				t.Fatal("disabled alert")
			}
		})
	}
}

func TestExtensionAlertCrashes(t *testing.T) {
	h, r := alertHost(t, "example")
	r.status = extproto.Status{State: "ok"}
	m := h.loadExtensionAlerts()
	now := h.sp.now()
	for i, d := range []time.Duration{0, 9 * time.Minute, 11 * time.Minute, 12 * time.Minute} {
		at := now.Add(d)
		r.proc.LastCrash = &extCrashRef{At: at.Format(time.RFC3339Nano)}
		m.check(h, at)
		m.check(h, at)
		if (len(h.sp.resourceAlertViews(at)) > 0) != (i == 3) {
			t.Fatalf("crash %d", i)
		}
	}
	m.check(h, now.Add(13*time.Minute))
	if len(h.sp.resourceAlertViews(now)) != 0 {
		t.Fatal("stale crash re-triggered")
	}
}

func TestExtensionAlertAlternatingFailures(t *testing.T) {
	h, r := alertHost(t, "example")
	m := h.loadExtensionAlerts()
	now := h.sp.now()
	m.check(h, now)
	m.check(h, now.Add(2*time.Minute))
	first := h.sp.resourceAlertViews(now)[0].DismissID
	r.dialErr = "connection refused"
	m.check(h, now.Add(3*time.Minute))
	r.dialErr = ""
	m.check(h, now.Add(4*time.Minute))
	if h.sp.resourceAlertViews(now)[0].DismissID != first || len(activityRows(t, h.sp.db)) > 2 {
		t.Fatal("same failure reported twice")
	}
}

func TestExtensionAlertChannelFunction(t *testing.T) {
	h, r := alertHost(t, wechatBuiltin)
	r.status.State = extproto.StateOK
	m := h.loadExtensionAlerts()
	now := h.sp.now()
	m.check(h, now)
	m.check(h, now.Add(2*time.Minute))
	if len(h.sp.resourceAlertViews(now)) != 1 {
		t.Fatal("healthy channel lost a separate functional error")
	}
}

func TestExtensionAlertUpdateCooldown(t *testing.T) {
	h, _ := alertHost(t, "example")
	m := h.loadExtensionAlerts()
	now := h.sp.now()
	m.check(h, now)
	m.check(h, now.Add(2*time.Minute))
	h.setUpdateJob(ExtUpdateJob{ID: "example"})
	m.check(h, now.Add(3*time.Minute))
	if len(h.sp.resourceAlertViews(now)) != 0 {
		t.Fatal("visible during upgrade")
	}
	h.finishUpdateJob("example")
	m.check(h, now.Add(4*time.Minute))
	m.check(h, now.Add(6*time.Minute))
	if len(h.sp.resourceAlertViews(now)) != 1 || len(activityRows(t, h.sp.db)) != 1 {
		t.Fatal("update lost cooldown")
	}
}

func TestExtensionAlertRestartInstall(t *testing.T) {
	h, r := alertHost(t, "example")
	now := h.sp.now()
	m := h.loadExtensionAlerts()
	m.check(h, now)
	m.check(h, now.Add(2*time.Minute))
	first := h.sp.resourceAlertViews(now)[0].DismissID
	h.alertViews.Store(nil)
	m = h.loadExtensionAlerts()
	for j, state := range []string{extStarting, extInstalling, extStarting, extRunning} {
		r.proc.State = state
		m.check(h, now.Add(3*time.Minute+time.Duration(j)*time.Second))
		views := h.sp.resourceAlertViews(now)
		if state != extRunning {
			if len(views) != 0 {
				t.Fatalf("stale alert during %s", state)
			}
		} else if len(views) != 1 || views[0].DismissID != first || len(activityRows(t, h.sp.db)) != 1 {
			t.Fatalf("restart lost alert: %+v", views)
		}
	}
}
