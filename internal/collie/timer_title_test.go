package collie

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAutoTimerTitle(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"定时任务：工作简报（工作日 10:00，build-box）。派 --machine build-box", "工作简报"},
		{"消息群巡检定时（每天 10:35/13:30；按需调整）· 按 instructions.md 派活", "消息群巡检定时"},
		{"提醒续费 Cloud（周四「记得续费」）：直接提醒一句即可。", "提醒续费 Cloud"},
		{"检查 box 是否回线；回线则派 worker 清空会话", "检查 box 是否回线"},
		{"每日代码巡检：按 notes/daily-review.md 派 build-box 跑一遍", "每日代码巡检"},
		{"CI outage check 1 of 2 · memory/notes/ci-outage.md", "CI outage check…"},
		{"定时任务：service-edge-us-west-01（每日 10:05）。按 notes 派", "service-edge-us…"},
		{"## **周报** 提醒\n第二行", "周报 提醒"},
		{"【周报】检查进度，再汇总", "周报 检查进度"},
		{"[ops] check builds, then report", "ops check builds"},
		{"在 09:00 前检查部署", "在 09:00 前检查部署"},
		{"  \n\n（只有括号）", "（只有括号）"},
		{"", ""},
	} {
		if got := autoTimerTitle(tc.text); got != tc.want {
			t.Errorf("autoTimerTitle(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestAutoTimerTitleStaysShortAndValid(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("很长的中文标题没有标点", 5),
		strings.Repeat("word ", 20),
		"bad \xff\xfe bytes\x00 and ​ zero width",
		"上游项目 + 插件仓 + 示例仓增量对齐：按 notes 执行",
	} {
		got := autoTimerTitle(text)
		if n := utf8.RuneCountInString(got); n == 0 || n > timerAutoTitleMax {
			t.Errorf("autoTimerTitle(%q) = %q (%d runes)", text, got, n)
		}
		if !utf8.ValidString(got) || strings.ContainsAny(got, "\x00​\n") {
			t.Errorf("autoTimerTitle(%q) = %q has invalid characters", text, got)
		}
		if again := autoTimerTitle(text); again != got {
			t.Errorf("autoTimerTitle is not stable: %q then %q", got, again)
		}
	}
}

func TestCleanTimerTitle(t *testing.T) {
	if got := cleanTimerTitle("  CLI\n定时\t汇报 "); got != "CLI 定时 汇报" {
		t.Fatalf("cleanTimerTitle = %q", got)
	}
	if got := cleanTimerTitle(strings.Repeat("长", 60)); utf8.RuneCountInString(got) != timerTitleMax {
		t.Fatalf("cleanTimerTitle kept %d runes", utf8.RuneCountInString(got))
	}
}

func TestTimerTitleAfterTextChange(t *testing.T) {
	old := "每日代码巡检：按笔记跑"
	if got := timerTitleAfterTextChange(autoTimerTitle(old), old, "每周依赖清扫：按笔记跑"); got != "每周依赖清扫" {
		t.Fatalf("derived title should follow the text, got %q", got)
	}
	if got := timerTitleAfterTextChange("代码巡检", old, "每周依赖清扫：按笔记跑"); got != "代码巡检" {
		t.Fatalf("chosen title should stay, got %q", got)
	}
}

func timerTitleTestServer(t *testing.T) *Super {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers", sp.s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", sp.s.superUpdateTimer)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", home)
	for name, value := range map[string]string{"addr": srv.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return sp
}

func persistedTimerTitle(t *testing.T, sp *Super, id string) string {
	t.Helper()
	var raw string
	if err := sp.db.QueryRow(`SELECT data FROM timers WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var persisted Timer
	if err := json.Unmarshal([]byte(raw), &persisted); err != nil {
		t.Fatal(err)
	}
	return persisted.Title
}

func TestTimerTitleCLIAddDerivesAndKeeps(t *testing.T) {
	sp := timerTitleTestServer(t)
	if err := cliTimer([]string{"add", "--title", "  CLI 定时汇报 ", "daily 13:00", "按笔记跑本次窗口，回报后发人"}); err != nil {
		t.Fatalf("timer add --title: %v", err)
	}
	if err := cliTimer([]string{"add", "daily 22:00", "每周项目简报（22:00）· 按笔记执行"}); err != nil {
		t.Fatalf("timer add: %v", err)
	}
	sp.mu.Lock()
	given, derived := *sp.st.Timers[0], *sp.st.Timers[1]
	sp.mu.Unlock()
	if given.Title != "CLI 定时汇报" || persistedTimerTitle(t, sp, given.ID) != "CLI 定时汇报" {
		t.Fatalf("given title = %q", given.Title)
	}
	if derived.Title != "每周项目简报" || persistedTimerTitle(t, sp, derived.ID) != "每周项目简报" {
		t.Fatalf("derived title = %q", derived.Title)
	}
}

func TestTimerTitleUpdateChangesOnlyTitle(t *testing.T) {
	sp := timerTitleTestServer(t)
	if err := cliTimer([]string{"add", "weekly mon 10:00", "构建巡检：按笔记执行"}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	before := *sp.st.Timers[0]
	sp.mu.Unlock()
	if err := cliTimer([]string{"title", before.ID, "每周构建巡检"}); err != nil {
		t.Fatalf("timer title: %v", err)
	}
	sp.mu.Lock()
	after := *sp.st.Timers[0]
	sp.mu.Unlock()
	if after.Title != "每周构建巡检" || persistedTimerTitle(t, sp, before.ID) != "每周构建巡检" {
		t.Fatalf("title = %q", after.Title)
	}
	if after.Spec != before.Spec || after.Text != before.Text || !after.NextRun.Equal(before.NextRun) ||
		after.Timezone != before.Timezone || after.Enabled != before.Enabled || after.Target != before.Target || after.Thread != before.Thread {
		t.Fatalf("title update changed more than the title:\nbefore %+v\nafter  %+v", before, after)
	}
	// A chosen title survives a text edit; an empty one is derived again.
	res := timerTitlePost(t, sp, before.ID, `{"text":"发布周报：按新笔记执行"}`)
	if res.Code != http.StatusOK || timerTitleOf(sp, before.ID) != "每周构建巡检" {
		t.Fatalf("text edit: %d %s title=%q", res.Code, res.Body, timerTitleOf(sp, before.ID))
	}
	if err := cliTimer([]string{"title", before.ID}); err != nil {
		t.Fatal(err)
	}
	if got := timerTitleOf(sp, before.ID); got != "发布周报" {
		t.Fatalf("reset title = %q", got)
	}
	res = timerTitlePost(t, sp, before.ID, `{"title":"新标题","if_match":{"title":"旧标题"}}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"title"`) {
		t.Fatalf("stale title edit: %d %s", res.Code, res.Body)
	}
}

func timerTitlePost(t *testing.T, sp *Super, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/super/timers/"+id, strings.NewReader(body))
	req.SetPathValue("id", id)
	res := httptest.NewRecorder()
	sp.s.superUpdateTimer(res, req)
	return res
}

func timerTitleOf(sp *Super, id string) string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, timer := range sp.st.Timers {
		if timer.ID == id {
			return timer.Title
		}
	}
	return ""
}

func TestTimerTriggerCarriesTitle(t *testing.T) {
	sp := manualCloseTestSuper(t)
	sp.mu.Lock()
	sp.st.Timers = []*Timer{
		{ID: "m1", Spec: "daily 09:00", Thread: mainThread, Title: "每日简报", Text: "按笔记写今天的简报", Enabled: true, NextRun: time.Now().Add(-time.Minute)},
		{ID: "m2", Spec: "daily 09:00", Thread: mainThread, Text: "旧定时没有标题：按笔记执行", Enabled: true, NextRun: time.Now().Add(-time.Minute)},
	}
	now := time.Now()
	for _, timer := range sp.st.Timers {
		sp.fireTimerLocked(timer, now)
	}
	titles := map[string]string{}
	var fired []*Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == "timer" {
			titles[tr.Ref] = tr.Title
			fired = append(fired, tr)
		}
	}
	sp.mu.Unlock()
	if titles["m1"] != "每日简报" || titles["m2"] != "旧定时没有标题" {
		t.Fatalf("trigger titles = %v", titles)
	}
	prompt := sp.deliveryPromptWithNonce(routerName, "collie", fired[:1], larkDelivery{}, false, 0, "")
	if !strings.Contains(prompt, "timer · from m1「每日简报」") {
		t.Fatalf("delivery header lacks the title:\n%s", prompt)
	}
}

func persistedTriggerTitle(t *testing.T, sp *Super, id string) string {
	t.Helper()
	var raw string
	if err := sp.db.QueryRow(`SELECT data FROM triggers WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var tr Trigger
	if err := json.Unmarshal([]byte(raw), &tr); err != nil {
		t.Fatal(err)
	}
	return tr.Title
}

// A hub from before titles answers 200 without saving; the CLI must not report success.
func TestTimerTitleCLIRejectsHubWithoutTitles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": "m1", "spec": "daily 09:00", "text": "每周项目简报", "enabled": true})
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", home)
	for name, value := range map[string]string{"addr": srv.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := cliTimer([]string{"title", "m1", "每周简报"})
	if err == nil || !strings.Contains(err.Error(), "did not save the title") {
		t.Fatalf("timer title against an old hub: %v", err)
	}
}

func TestTimerTitleCLIMissingTimer(t *testing.T) {
	timerTitleTestServer(t)
	err := cliTimer([]string{"title", "m404", "每周简报"})
	if err == nil || !strings.Contains(err.Error(), "no timer m404") {
		t.Fatalf("timer title on a deleted timer: %v", err)
	}
}

func TestTimerUpdateResponseShowsDerivedTitle(t *testing.T) {
	sp := timerTitleTestServer(t)
	sp.mu.Lock()
	sp.st.Timers = []*Timer{{ID: "m7", Spec: "daily 09:00", Thread: mainThread, Text: "每周项目简报：按笔记整理", Enabled: true, NextRun: time.Now().Add(time.Hour)}}
	sp.mu.Unlock()
	res := timerTitlePost(t, sp, "m7", `{"target":"helper"}`)
	var out Timer
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &out) != nil || out.Title != "每周项目简报" {
		t.Fatalf("update response: %d %s", res.Code, res.Body)
	}
	if got := timerTitleOf(sp, "m7"); got != "" {
		t.Fatalf("a display-only title was stored: %q", got)
	}
}
