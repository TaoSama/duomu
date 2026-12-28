package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTopicViewsWaitingOneShotTimers(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	earlier := base.Add(time.Hour)
	later := base.Add(2 * time.Hour)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e-release", Role: "collie", Thread: mainThread, Topic: "发布", Text: "等待发布结果", At: base},
		{ID: "e-recurring", Role: "collie", Thread: mainThread, Topic: "周期", Text: "周期提醒", At: base},
		{ID: "e-pending", Role: "collie", Thread: mainThread, Topic: "待确认", Text: "先选人", At: base},
	}
	sp.st.Workers = map[string]*Worker{
		"release": {Name: "release", Topic: "发布", Status: "done", Ended: true, EndedAt: base, CreatedAt: base.Add(-time.Hour)},
	}
	sp.st.Timers = []*Timer{
		{ID: "m1", Spec: "in 2h", Thread: mainThread, Topic: "发布", NextRun: later, Enabled: true},
		{ID: "m2", Spec: "at 2026-12-09 11:00", Thread: "", Topic: "发布", NextRun: earlier, Enabled: true},
		{ID: "m3", Spec: "every 5m", Thread: mainThread, Topic: "发布", NextRun: base.Add(time.Minute), Enabled: true},
		{ID: "m4", Spec: "in 1m", Thread: mainThread, Topic: "发布", NextRun: base.Add(time.Minute), Enabled: false},
		{ID: "m5", Spec: "in 1m", Thread: "ext:lark:room", Topic: "发布", NextRun: base.Add(time.Minute), Enabled: true},
		{ID: "m6", Spec: "in 1h", Thread: mainThread, Topic: "纯等待", NextRun: later, Enabled: true},
		{ID: "m7", Spec: "in 1h", Thread: mainThread, Topic: "零值", NextRun: time.Time{}, Enabled: true},
		{ID: "m8", Spec: "every 1h", Thread: mainThread, Topic: "周期", NextRun: later, Enabled: true},
		{ID: "m9", Spec: "in 1h", Thread: mainThread, Topic: "待确认", NextRun: later, Enabled: true},
	}
	views := sp.topicViewsLocked([]PendingItem{{ID: "e-pending", At: base}})
	sp.mu.Unlock()

	byName := make(map[string]topicView, len(views))
	for _, view := range views {
		byName[view.Name] = view
	}
	release := byName["发布"]
	if release.State != topicDoing || !release.HasWaitingTimer || release.WaitingTimerNextRun == nil || !release.WaitingTimerNextRun.Equal(earlier) {
		t.Fatalf("release waiting view = %+v, want doing at %v", release, earlier)
	}
	if !release.DoneAt.IsZero() || !release.BusySince.IsZero() {
		t.Fatalf("waiting timer left stale worker timing: %+v", release)
	}
	if pure := byName["纯等待"]; pure.State != topicDoing || pure.WaitingTimerNextRun == nil || !pure.WaitingTimerNextRun.Equal(later) {
		t.Fatalf("timer-only topic = %+v", pure)
	}
	if _, ok := byName["零值"]; ok {
		t.Fatal("zero-time timer created a waiting topic")
	}
	if recurring := byName["周期"]; recurring.State != topicDone || recurring.HasWaitingTimer || recurring.WaitingTimerNextRun != nil {
		t.Fatalf("recurring timer kept topic active: %+v", recurring)
	}
	if pending := byName["待确认"]; pending.State != topicPending || !pending.HasWaitingTimer {
		t.Fatalf("waiting timer overrode pending state: %+v", pending)
	}

	sp.mu.Lock()
	for _, timer := range sp.st.Timers {
		if isOneShotTimerSpec(timer.Spec) {
			timer.advance(later)
		}
	}
	views = sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	for _, view := range views {
		if view.Name == "纯等待" {
			t.Fatal("disabled timer kept timer-only topic alive")
		}
		if view.Name == "发布" && (view.State != topicDone || view.HasWaitingTimer || view.WaitingTimerNextRun != nil) {
			t.Fatalf("disabled timers did not restore done topic: %+v", view)
		}
	}
}

func TestTopicViewOmitsZeroWaitingTimerTime(t *testing.T) {
	raw, err := json.Marshal(topicView{Name: "零值", State: topicDoing, HasWaitingTimer: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "waiting_timer_next_run") {
		t.Fatalf("zero waiting time serialized: %s", raw)
	}
}

func TestTimerAddTopicCLIAndPersistence(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers", sp.s.superAddTimer)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", home)
	for name, value := range map[string]string{"addr": srv.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cliTimer([]string{"add", "--topic", "发布跟进", "in 30m", "check release"}); err != nil {
		t.Fatalf("timer add --topic: %v", err)
	}
	sp.mu.Lock()
	timerCount := len(sp.st.Timers)
	if timerCount != 1 {
		sp.mu.Unlock()
		t.Fatalf("timers = %d, want 1", timerCount)
	}
	created := *sp.st.Timers[0]
	sp.mu.Unlock()
	if created.Topic != "发布跟进" || created.Thread != mainThread || !isOneShotTimerSpec(created.Spec) {
		t.Fatalf("created timer = %+v", created)
	}
	var raw string
	if err := sp.db.QueryRow(`SELECT data FROM timers WHERE id = ?`, created.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var persisted Timer
	if err := json.Unmarshal([]byte(raw), &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Topic != "发布跟进" {
		t.Fatalf("persisted timer topic = %q", persisted.Topic)
	}
}

func TestRecurringTopicListsPausedTimerAndReadsPastRuns(t *testing.T) {
	sp := manualCloseTestSuper(t)
	t.Cleanup(func() { waitRouterLaunch(t, sp) })
	timer := &Timer{ID: "m1", Spec: "daily 09:00", Thread: mainThread, Topic: "每日简报", Enabled: true}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{
		timer,
		{ID: "m2", Spec: "daily 09:00", Thread: "ext:lark:room", Topic: "外部简报", Enabled: true},
		{ID: "m3", Spec: "every 1h", Thread: mainThread, Enabled: true},
	}
	sp.mu.Unlock()

	var results []*Entry
	var previousTrigger string
	for _, text := range []string{"第一期简报", "第二期简报"} {
		sp.mu.Lock()
		timer.NextRun = time.Now().Add(-time.Minute)
		sp.mu.Unlock()
		sp.tick(t.Context())
		sp.mu.Lock()
		var trigger string
		for _, tr := range sp.st.Triggers {
			if tr.Source == "timer" && tr.Ref == timer.ID {
				trigger = tr.ID
			}
		}
		sp.mu.Unlock()
		if trigger == "" || trigger == previousTrigger {
			t.Fatal("recurring timer did not fire")
		}
		previousTrigger = trigger
		result, _, err := sp.reply("", text, trigger, nil, false, nil, nil, "", "", "")
		if err != nil || result == nil || result.Topic != timer.Topic {
			t.Fatalf("reply to timer trigger %s = %+v, %v", trigger, result, err)
		}
		results = append(results, result)
	}
	sp.mu.Lock()
	timer.Enabled = false
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Entries = nil
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if len(views) != 1 || views[0].Name != timer.Topic || !views[0].Scheduled || views[0].State != topicDone || !views[0].LastChatAt.Equal(results[1].At) {
		t.Fatalf("paused recurring topic after memory trim = %+v", views)
	}
	res := topicsAPI(t, sp)("GET", "/api/super/topic?name=每日简报", nil)
	var got struct{ Entries []Entry }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &got) != nil || len(got.Entries) != 2 ||
		got.Entries[0].ID != results[0].ID || got.Entries[1].ID != results[1].ID {
		t.Fatalf("saved recurring runs: %d %s", res.Code, res.Body)
	}
}

func TestTopicReadPagesByEntryID(t *testing.T) {
	sp := topicsTestSuper(t)
	sp.mu.Lock()
	sp.st.Entries = nil
	for n := 1; n <= topicReadLimit+2; n++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{ID: fmt.Sprintf("e%d", n), Thread: mainThread, Topic: "设备巡检", Role: "collie"})
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Entries = sp.st.Entries[topicReadLimit:]
	sp.mu.Unlock()

	call := topicsAPI(t, sp)
	read := func(query string) (entries []Entry, before string) {
		t.Helper()
		res := call("GET", "/api/super/topic?name=设备巡检"+query, nil)
		var page struct {
			Entries []Entry
			Before  string
		}
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &page) != nil {
			t.Fatalf("read topic page: %d %s", res.Code, res.Body)
		}
		return page.Entries, page.Before
	}
	first, before := read("")
	if len(first) != topicReadLimit || before != "e3" || first[0].ID != before {
		t.Fatalf("first page length = %d, cursor = %q", len(first), before)
	}
	last, before := read("&before=" + before)
	if len(last) != 2 || before != "" || last[0].ID != "e1" || last[1].ID != "e2" {
		t.Fatalf("last page = %+v, cursor = %q", last, before)
	}
}

func TestTopicReadFillsPageAfterUnflushedRemovals(t *testing.T) {
	sp := topicsTestSuper(t)
	const topic = "Audit"
	sp.mu.Lock()
	sp.st.Entries = nil
	for n := 1; n <= topicReadLimit+4; n++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{ID: fmt.Sprintf("e%d", n), Thread: mainThread, Topic: topic, Role: "collie"})
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Entries = sp.st.Entries[len(sp.st.Entries)-2:]
	sp.st.Entries[0].Removed = true
	sp.st.Entries[1].Topic = "Other"
	sp.mu.Unlock()

	call := topicsAPI(t, sp)
	res := call("GET", "/api/super/topic?name="+topic, nil)
	var got struct {
		Entries []Entry
		Before  string
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &got) != nil ||
		len(got.Entries) != chatHistoryPageSize || got.Before != "e3" ||
		got.Entries[len(got.Entries)-1].ID != fmt.Sprintf("e%d", topicReadLimit+2) {
		t.Fatalf("topic page lost visible entries: HTTP %d length=%d before=%q", res.Code, len(got.Entries), got.Before)
	}
}
