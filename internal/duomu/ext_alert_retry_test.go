package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtensionAlertRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exits   []int
		problem string
	}{
		{"crash-three", []int{2, 6, 11}, extensionCrashing},
		{"exit-before-initialize", []int{1, 3, 7, 15, 31, 63, 127, 255, 511, 811}, extensionCrashing},
		{"failed-before-exec", nil, "启动失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, r := alertHost(t, tc.name)
			m := h.loadExtensionAlerts()
			start := h.sp.now()
			r.set.Machine = "remote"
			r.status = extproto.Status{State: extproto.StateOK}
			var first string
			check := func(sec int, state string, visible bool) {
				t.Helper()
				now := start.Add(time.Duration(sec) * time.Second)
				r.proc.State = state
				m.check(h, now)
				views := h.sp.resourceAlertViews(now)
				if !visible {
					if len(views) != 0 {
						t.Fatalf("T+%ds %s: unexpected %+v", sec, state, views)
					}
					return
				}
				if len(views) != 1 || views[0].MachineID != "remote" || !strings.Contains(views[0].Summary, tc.problem) {
					t.Fatalf("T+%ds %s: want %s, got %+v", sec, state, tc.problem, views)
				}
				if first == "" {
					first = views[0].DismissID
				}
				if first != views[0].DismissID {
					t.Fatalf("T+%ds: changed dismissal identity", sec)
				}
			}
			check(0, extInstalling, false)
			var retry int
			if len(tc.exits) == 0 {
				check(1, extFailed, false)
				check(121, extFailed, true)
				retry = 301
			} else {
				for j, sec := range tc.exits {
					if j > 0 {
						check(sec-1, extInstalling, j >= 3)
						check(sec-1, extStarting, j >= 3)
					}
					if tc.name == "crash-three" {
						check(sec-1, extRunning, false)
					}
					r.proc.LastCrash = &extCrashRef{At: start.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano)}
					check(sec, extFailed, j >= 2)
				}
				retry = tc.exits[len(tc.exits)-1] + 8
			}
			check(retry, extInstalling, true)
			check(retry+1, extStarting, true)
			check(retry+2, extRunning, true)
			check(retry+31, extRunning, true)
			// Even a retry without another failure frame breaks continuous health.
			check(retry+31, extInstalling, true)
			check(retry+32, extStarting, true)
			check(retry+35, extRunning, true)
			check(retry+64, extRunning, true)
			check(retry+65, extRunning, false)
			if rows := activityRows(t, h.sp.db); len(rows) != 1 || rows[0].MergedCount != 1 {
				t.Fatalf("duplicate logs: %+v", rows)
			}
		})
	}
}

func TestExtensionAlertRetryRestartAndDisable(t *testing.T) {
	h, r := alertHost(t, "example")
	m := h.loadExtensionAlerts()
	now := h.sp.now()
	sample := func(state string, seconds int) []resourceAlertView {
		r.proc.State = state
		at := now.Add(time.Duration(seconds) * time.Second)
		m.check(h, at)
		return h.sp.resourceAlertViews(at)
	}
	for _, sec := range []int{1, 3, 7} {
		r.proc.LastCrash = &extCrashRef{At: now.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano)}
		sample(extFailed, sec)
	}
	first := sample(extFailed, 8)[0].DismissID
	w := httptest.NewRecorder()
	h.s.superDismissResourceAlert(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":"`+first+`"}`)))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	// Rebuild both the incident monitor and the dismissal cache from storage.
	h.sp = &Super{s: h.s, db: h.sp.db, st: defaultState()}
	h.s.setSuper(h.sp)
	h.alertViews.Store(nil)
	m = h.loadExtensionAlerts()
	if len(sample(extInstalling, 9)) != 0 {
		t.Fatal("restored without confirmation")
	}
	for j, state := range []string{extFailed, extInstalling, extStarting, extFailed} {
		views := sample(state, 10+j)
		if len(views) != 1 || !views[0].Dismissed || views[0].DismissID != first {
			t.Fatalf("restart retry %s: %+v", state, views)
		}
	}
	if len(activityRows(t, h.sp.db)) != 1 {
		t.Fatal("restart logged twice")
	}
	h.sets["example"] = ExtSetting{ID: "example"}
	if len(sample(extInstalling, 14)) != 0 {
		t.Fatal("disabled extension visible")
	}
	h.sets["example"] = ExtSetting{ID: "example", Enabled: true}
	r.proc.LastCrash = nil
	r.status = extproto.Status{State: extproto.StateOK}
	if len(sample(extInstalling, 15))+len(sample(extRunning, 16)) != 0 {
		t.Fatal("prior alert survived manual disable")
	}
	if len(sample(extFailed, 17)) != 0 || len(sample(extFailed, 137)) != 1 {
		t.Fatal("new failure did not use a fresh timer")
	}
}
