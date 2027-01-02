package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func visibleCriticalDriver(t *testing.T) (*guardDriver, time.Time) {
	t.Helper()
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	d := newGuardDriver(t, base)
	d.sample = memSample(2)
	for _, sec := range []int{0, 15, 30, 45, 60, 75, 90, 105} {
		d.run(base.Add(time.Duration(sec) * time.Second))
	}
	if views := d.sp.resourceAlertViews(d.cur); len(views) != 1 {
		t.Fatalf("critical alert should be visible: %+v", views)
	}
	return d, base
}

func postResourceMuteMachine(sp *Super, machineID string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/super/resource-alert/mute",
		strings.NewReader(`{"machine_id":"`+machineID+`","kind":"resource_critical"}`))
	(withTestSuper(&Server{}, sp)).superMuteResourceAlert(rec, req)
	return rec
}

func postResourceMute(sp *Super) *httptest.ResponseRecorder {
	return postResourceMuteMachine(sp, "hub")
}

func TestResourceGuardCooldownKeepsSurfacedMarker(t *testing.T) {
	d, base := visibleCriticalDriver(t)
	sp := d.sp
	sp.resGuard.mu.Lock()
	sp.resGuard.machines[""].lastCritAt = base.Add(-guardAlertCooldown)
	sp.resGuard.mu.Unlock()
	d.run(base.Add(120 * time.Second))

	var critical []ActivityLog
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == "res_crit" {
			critical = append(critical, row)
		}
	}
	if len(critical) != 1 {
		t.Fatalf("critical cooldown should fold into one row, got %+v", critical)
	}
	if critical[0].MergedCount != 2 {
		t.Fatalf("cooldown did not produce the expected second record: %+v", critical[0])
	}
	if critical[0].Surfaced != "已升级提示主会话状态条" {
		t.Fatalf("cooldown overwrote visible routing: %q", critical[0].Surfaced)
	}
}

func TestResourceAlertMuteKeepsViewWithoutFurtherPush(t *testing.T) {
	d, base := visibleCriticalDriver(t)
	sp := d.sp
	ps := withPush(t, sp)
	sp.mu.Lock()
	sp.notifyBuf = nil // Initial surface push is covered by the 90s lifecycle test.
	sp.mu.Unlock()

	if rec := postResourceMute(sp); rec.Code != http.StatusOK {
		t.Fatalf("mute status = %d body %s", rec.Code, rec.Body.String())
	}
	for _, sec := range []int{120, 135} {
		d.run(base.Add(time.Duration(sec) * time.Second))
	}
	sp.mu.Lock()
	buf := len(sp.notifyBuf)
	sp.mu.Unlock()
	if buf != 0 {
		t.Fatalf("mute queued another push notice, buf=%d", buf)
	}
	if got := ps.take(); len(got) != 0 {
		t.Fatalf("mute allowed another push: %+v", got)
	}

	views := sp.resourceAlertViews(d.cur)
	if len(views) != 1 {
		t.Fatalf("mute must not hide active status: %+v", views)
	}
	wantMute := base.Add(105 * time.Second).Add(resourceAlertMuteDuration)
	if !views[0].MutedUntil.Equal(wantMute) {
		t.Fatalf("muted_until = %v, want %v", views[0].MutedUntil, wantMute)
	}
}

func TestResourceAlertMuteValidatesMachine(t *testing.T) {
	d := newGuardDriver(t, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	if rec := postResourceMuteMachine(d.sp, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty machine_id status = %d, want 400", rec.Code)
	}
	if rec := postResourceMuteMachine(d.sp, "ghost"); rec.Code != http.StatusConflict {
		t.Fatalf("unknown machine status = %d, want 409", rec.Code)
	}
}

func TestResourceAlertMuteRejectsHiddenOrStale(t *testing.T) {
	d, base := visibleCriticalDriver(t)
	sp := d.sp
	sp.resGuard.mu.Lock()
	sp.resGuard.machines[""].alertVisible = false
	sp.resGuard.mu.Unlock()
	if rec := postResourceMute(sp); rec.Code != http.StatusConflict {
		t.Fatalf("hidden alert mute status = %d, want 409", rec.Code)
	}

	sp.resGuard.mu.Lock()
	sp.resGuard.machines[""].alertVisible = true
	sp.resGuard.mu.Unlock()
	d.cur = base.Add(166 * time.Second)
	if rec := postResourceMute(sp); rec.Code != http.StatusConflict {
		t.Fatalf("stale alert mute status = %d, want 409", rec.Code)
	}
	sp.resGuard.mu.Lock()
	mutedUntil := sp.resGuard.machines[""].mutedUntil
	sp.resGuard.mu.Unlock()
	if !mutedUntil.IsZero() {
		t.Fatalf("rejected mute changed muted_until: %v", mutedUntil)
	}
}
