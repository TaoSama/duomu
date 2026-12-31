package duomu

import (
	"strings"
	"testing"
	"time"
)

func TestQuotaResumeNoticeBeijingTime(t *testing.T) {
	sp, w := resumeTestSuper()
	now := time.Date(2026, 12, 30, 20, 25, 0, 0, time.UTC)
	sp.workerStoppedLocked(w, "API Error: Request rejected (429) · 可于 21:02 UTC (in 37m)", "", now)
	want := time.Date(2026, 12, 30, 21, 3, 0, 0, time.UTC)
	if !w.ResumeAt.Equal(want) {
		t.Fatalf("resume scheduled at %v, want %v", w.ResumeAt, want)
	}
	const stamp = "12-31 05:03 UTC+08:00"
	if got := routerHeard(sp); len(got) != 1 || !strings.Contains(got[0], "carry on at "+stamp) {
		t.Errorf("router notice = %q, want %s", got, stamp)
	}
	if len(sp.st.Entries) != 1 {
		t.Fatalf("got %d worker events, want 1", len(sp.st.Entries))
	}
	if got := sp.st.Entries[0].Text; !strings.Contains(got, stamp) {
		t.Errorf("worker event = %q, want %s", got, stamp)
	}
}

func TestQuotaCooldownNoticeBeijingTime(t *testing.T) {
	sp, _ := resumeTestSuper()
	now := time.Date(2026, 12, 31, 15, 59, 0, 0, time.UTC)
	primary := routerTargetRef{Kind: "claude"}
	runtime := routerFallbackRuntime{Primary: primary, Cooldowns: map[string]routerCooldownEntry{
		primary.key(): {CooldownEnd: now.Add(time.Minute)},
	}}
	notice := sp.coldRouterPublishedNoticeLocked(routerSwitchIntent{TargetActive: true}, runtime, now)
	if notice == nil || !strings.Contains(notice.Text, "冷却至 01-01 00:00 UTC+08:00") {
		t.Errorf("cooldown notice = %+v", notice)
	}
}
