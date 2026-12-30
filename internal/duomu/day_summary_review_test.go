package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func (d *daySummaryHub) say(id, role, text string, at time.Time) *Entry {
	d.Super.mu.Lock()
	defer d.Super.mu.Unlock()
	e := &Entry{ID: id, Role: role, Thread: mainThread, Text: text, At: at}
	d.st.Entries = append(d.st.Entries, e)
	return e
}

// One hit anywhere in a message keeps all of it back, wherever it would be cut.
func TestDaySummaryHoldsBackCredentials(t *testing.T) {
	d := newDaySummaryHub(t)
	d.say("e0", "user", "对照句照常发出", daySummaryAt(9, 8, 0))
	secrets := map[string]string{
		"past the cut":            strings.Repeat("字", 200) + " password: hunter2hunter2X9",
		"in a code block":         "看这个\n```\nexport API_KEY=abcd1234efgh5678\n```",
		"account in a link":       "连 postgres://admin:letmein@db.example.com/app 试试",
		"signed link":             "下载 https://files.example.com/a.zip?token=a1b2c3d4e5",
		"link behind words":       "[下载](https://files.example.com/a.zip?sig=a1b2c3d4e5)",
		"bare bearer":             "请求头带 Bearer abc123def456",
		"bare token":              "用 token abc123def456 登录",
		"bare random string":      "新的是 Zk3v9Qm2Lx8Rt5Wp7Yc1Bn6Hd4",
		"sk-ant":                  "key 换成 sk-ant-a1b2c3d4",
		"short sk":                "key 换成 sk-a1b2c3d4e5f6",
		"short ghp":               "ghp_a1B2c3D4e5F6g7H8i9 到期了",
		"key with dots, slashes":  "api_key=ab.cd/ef.gh12",
		"password of only words":  "password: correcthorse",
		"password without a sign": "密码 hunter22",
		"password in Chinese":     "密码是 letmein",
		"words after a space":     "密码 correcthorse",
		"another word for it":     "口令 mysecretpass",
		"in English":              "password mysecretpass",
		"passwd, wide space":      "passwd　correct-horse",
		"wide space after 是":      "密码是　correcthorse",
		"one-time code":           "验证码：402817",
	}
	i := 0
	for _, text := range secrets {
		i++
		d.say(fmt.Sprintf("e%d", i), "user", fmt.Sprintf("标记%d号 ", i)+text, daySummaryAt(9, 9, i))
	}
	d.say("e91", "user", "对照链接 https://docs.example.com/wiki/Zk3v9Qm2Lx8Rt5Wp7Yc1Bn6Hd4 看这个", daySummaryAt(9, 10, 1))
	d.say("e93", "user", "对照口令 密码已更新，密码 已经换好了，password 页面照旧", daySummaryAt(9, 10, 3))
	d.say("e92", "collie", "对照机器 demovm7542972224099999744 已开机", daySummaryAt(9, 10, 2))
	d.say("e90", "collie", "token 花了 401.28 元，密码页面也改好了，bearer 认证照旧，token: 1200000，见 1Password VPS/demo-2", daySummaryAt(9, 10, 0))
	items, err := d.daySummaryItems(t.Context(), daySummaryDayAt(daySummaryAt(9, 12, 0)))
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, item := range items {
		sent = append(sent, item.line())
	}
	all := strings.Join(sent, "\n")
	for _, item := range items {
		if strings.Contains(item.text, "标记") {
			t.Errorf("sent: %s", item.text)
		}
	}
	if !strings.Contains(all, "对照句照常发出") || !strings.Contains(all, "401.28") || !strings.Contains(all, "对照链接") || !strings.Contains(all, "对照机器") || !strings.Contains(all, "对照口令") {
		t.Errorf("ordinary talk was held back: %s", all)
	}
}

func TestDaySummaryLeavesOutPrivateParts(t *testing.T) {
	d := newDaySummaryHub(t)
	d.say("e1", "user", "看看截图\n\n附件：\n/tmp/uploads/工资条.xlsx", daySummaryAt(9, 9, 0))
	d.say("e2", "user", "附件：\n/tmp/uploads/身份证.png", daySummaryAt(9, 9, 1))
	d.say("e3", "collie", "写好了 [体检报告.pdf](/data/体检报告.pdf)，[官网](https://example.com/x) 也更新了 [image:/tmp/合影.png]", daySummaryAt(9, 9, 2))
	d.say("e4", "collie", "Leader 卡片", daySummaryAt(9, 9, 3)).Tone = "leader"
	d.say("e5", "collie", "群里原话：明天见", daySummaryAt(9, 9, 4)).InboxReminder = &inboxReminder{Href: "#/inbox"}
	d.say("e6", "collie", "监听草稿", daySummaryAt(9, 9, 5)).Ref = "rule-1"
	d.say("e7", "user", "私人问题", daySummaryAt(9, 9, 6)).Thread = "wbask:1"
	d.say("e8", "user", "联系李雷 13800138000 或 +86 138-0013-8001 或 8613800138002，li.lei@example.com", daySummaryAt(9, 9, 7))
	d.say("e10", "user", "见附件：/tmp/up loads/病历.pdf", daySummaryAt(9, 9, 9))
	d.say("e11", "collie", "放在 /srv/uploads/合同.docx 了，还有 `~/draft/遗嘱 2.md`，12/18/22 点会更新", daySummaryAt(9, 9, 10))
	d.say("e12", "collie", "附件：\n/tmp/uploads/房产证.pdf", daySummaryAt(9, 9, 11))
	d.say("e13", "collie", "技能卡片", daySummaryAt(9, 9, 12)).Tone = dreamSkillCard
	d.say("e9", "user", strings.Repeat("长", 500), daySummaryAt(9, 9, 8))
	writeTaskProjectFixture(t, d.Super, "tasks/done/mail.md", "# 回复 han@example.com 的问题\n正文\n")
	d.st.TaskFollowups["tasks/mail.md"] = &TaskFollowup{Path: "tasks/mail.md", ClosedAt: daySummaryAt(9, 9, 0), Outcome: taskOutcomeDone}
	d.expect(daySummaryAt(9, 12, 0), 1)
	for text, want := range map[string]bool{"看看截图": true, "写好了": true, "官网": true, "联系李雷": true, strings.Repeat("长", 130): true,
		"工资条": false, "身份证": false, "体检报告": false, "合影": false, "/x": false, "Leader 卡片": false, "群里原话": false, "监听草稿": false,
		"私人问题": false, "病历": false, "合同": false, "遗嘱": false, "房产证": false, "技能卡片": false, "12/18/22 点会更新": true, "0013800": false, "13800138000": false, "0013-8001": false, "@example.com": false, strings.Repeat("长", 141): false} {
		if strings.Contains(d.asked[0], text) != want {
			t.Errorf("the model's input: contains %q = %v", text, !want)
		}
	}
}

// A point about a Leader opens its message, or nothing when it has none.
func TestDaySummaryLeaderLinks(t *testing.T) {
	d := newDaySummaryHub(t)
	d.leaders.runs = map[string]leaderRun{}
	for id, run := range map[string]leaderRun{"card": {Card: "e1", Decision: "e2"}, "decision": {Decision: "e3"}, "neither": {}} {
		run.Title, run.State, run.FinishedAt = id, "completed", daySummaryAt(9, 9, 0)
		d.leaders.runs[id] = run
	}
	items, err := d.daySummaryItems(t.Context(), daySummaryDayAt(daySummaryAt(9, 12, 0)))
	if err != nil || len(items) != 3 {
		t.Fatalf("%+v %v", items, err)
	}
	want := map[string]string{"card": routerEntryHash("e1"), "decision": routerEntryHash("e3"), "neither": ""}
	for _, item := range items {
		if item.href != want[item.title] {
			t.Errorf("%s links to %q, want %q", item.title, item.href, want[item.title])
		}
	}
}

// Made-up people; the hub learns names from accounts and talk while it runs.
func TestDaySummaryHidesMailboxNames(t *testing.T) {
	d := newDaySummaryHub(t)
	hub := d.s.usageHub()
	hub.mu.Lock()
	hub.acctState["demo"] = &acctCacheEntry{acct: subUsageAccount{Email: "Demo.Owner7@example.com"}}
	hub.mu.Unlock()
	for i, text := range []string{
		"发给 zhang.demo99@example.org 了",          // with @
		"用 zhang.demo99 登录，别用demo.owner7。",       // without
		"引用：除了 demo.own… 都登录",                    // cut off before it got here
		"引用：…demo99 这个号",                         // from the other side
		"引用：zhang.demo99@exam…",                  // inside the domain
		strings.Repeat("字", 134) + "demo.owner7", // our own cut falls inside
		strings.Repeat("字", 134) + "new.person5@example.com",
		"demonstration 和 ownership 是普通词",
	} {
		d.say(fmt.Sprintf("e%d", i), "user", text, daySummaryAt(9, 9, i))
	}
	d.expect(daySummaryAt(9, 12, 0), 1)
	for _, part := range []string{"zhang", "demo99", "demo.o", "owner7", "new.p", "example", "exam…"} {
		if strings.Contains(strings.ToLower(d.asked[0]), part) {
			t.Errorf("%q was sent: %s", part, d.asked[0])
		}
	}
	if !strings.Contains(d.asked[0], "demonstration 和 ownership 是普通词") {
		t.Error("ordinary words were hidden")
	}
}

// Common words and short names are not worth hiding, nor is part of a word.
func TestDaySummaryMailboxNamesAreWholeWords(t *testing.T) {
	d := newDaySummaryHub(t)
	d.say("e1", "user", "test@example.com admin@example.com user@example.com support@example.com root@example.com info@example.com "+
		"noreply@example.com no-reply@example.com short@example.com harbor@example.com", daySummaryAt(9, 9, 0))
	kept := "test 过了，admin 和 user 权限、support 页、root 目录、info 级别、noreply 与 no-reply 都在，short 也在，" +
		"harbors harbor-gate old.harbor harbor.md harbor_x 不动"
	d.say("e2", "user", kept, daySummaryAt(9, 9, 1))
	d.say("e3", "user", "单独的harbor，Harbor. (harbor) /harbor/ 都遮", daySummaryAt(9, 9, 2))
	d.expect(daySummaryAt(9, 12, 0), 1)
	if !strings.Contains(d.asked[0], kept) {
		t.Errorf("ordinary words were hidden: %s", d.asked[0])
	}
	if want := "单独的〔已隐去〕，〔已隐去〕. (〔已隐去〕) /〔已隐去〕/ 都遮"; !strings.Contains(d.asked[0], want) {
		t.Errorf("a name standing alone was sent: %s", d.asked[0])
	}
}

func TestDaySummaryEntryWithoutText(t *testing.T) {
	d := newDaySummaryHub(t)
	for i, data := range []string{`{"id":"e1","role":"user","ref":"a@b"}`, `{"id":"e2","role":"user","text":null,"ref":"a@b"}`} {
		if _, err := d.db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES(?, ?, ?, ?, ?)`,
			fmt.Sprintf("e%d", i+1), i+1, daySummaryAt(8, 9, 0).Unix(), mainThread, data); err != nil {
			t.Fatal(err)
		}
	}
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.expect(daySummaryAt(9, 12, 0), 1)
}

func TestDaySummaryTaskTitles(t *testing.T) {
	d := newDaySummaryHub(t)
	for i, c := range []struct{ heading, want string }{
		{"今日总结做成真的（今日总结方案 · t102280 · l2053）细节见 notes「15:06」", "今日总结做成真的"},
		{"规划重写（晋升与规划 · t102561）动手前必读 `notes/plan.md`", "规划重写"},
		{"每日拓展第 6 期（每日拓展）口径 `notes/daily.md`", "每日拓展第 6 期（每日拓展）"},
		{"结算（l1874 · 修复）执行前必读 notes", "结算"},
		{"折叠屏底部优化（底部优化 · l2039/#t101832）", "折叠屏底部优化"},
		{"整理 notes 目录（文档）", "整理 notes 目录（文档）"},
		{"接入 l10n 文案", "接入 l10n 文案"},
	} {
		path := fmt.Sprintf("tasks/title-%d.md", i)
		writeTaskProjectFixture(t, d.Super, path, "# "+c.heading+"\n正文\n")
		d.st.TaskFollowups = map[string]*TaskFollowup{path: {Path: path, LastProgressAt: daySummaryAt(9, 9, 0)}}
		items, err := d.daySummaryItems(t.Context(), daySummaryDayAt(daySummaryAt(9, 12, 0)))
		if err != nil || len(items) != 1 || items[0].title != c.want {
			t.Errorf("%q became %+v, want %q (%v)", c.heading, items, c.want, err)
		}
	}
}

func TestDaySummaryFixedHourNews(t *testing.T) {
	d := newDaySummaryHub(t)
	d.say("e1", "user", "先看导出", daySummaryAt(9, 9, 0))
	d.expect(daySummaryAt(9, 12, 0), 1) // talk alone is news
	d.st.TaskFollowups["tasks/slow.md"] = &TaskFollowup{Path: "tasks/slow.md", LastProgressAt: daySummaryAt(9, 17, 0)}
	d.expect(daySummaryAt(9, 17, 0), 0)
	d.expect(daySummaryAt(9, 18, 0), 1) // and so is progress
	for i := range 9 {
		d.say(fmt.Sprintf("e%d", i+2), "user", "聊几句", daySummaryAt(9, 18, 10))
	}
	d.expect(daySummaryAt(9, 20, 45), 0) // neither earns an extra write
	d.expect(daySummaryAt(9, 22, 0), 1)
}

func TestDaySummarySkippedHour(t *testing.T) {
	d := newDaySummaryHub(t)
	d.expect(daySummaryAt(9, 12, 0), 0)
	d.finish(daySummaryAt(9, 12, 5), 5)
	d.expect(daySummaryAt(9, 12, 6), 0) // not right after the skipped one
	d.expect(daySummaryAt(9, 14, 29), 0)
	d.expect(daySummaryAt(9, 14, 30), 1)
}

func TestDaySummaryLateStartBeforeFixedHour(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.expect(daySummaryAt(9, 17, 30), 1)
	d.expect(daySummaryAt(9, 18, 0), 0)
}

// The model answers slowly, and the human taps while the hub starts its own write.
func TestDaySummaryManualDuringAutomatic(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	noon := daySummaryAt(9, 12, 0)
	d.set(func() { d.now = noon; d.during = func() { d.set(func() { d.now = noon.Add(3 * time.Minute) }) } })
	d.daySummary.busy = true // planning, not yet marked as writing
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusAccepted)
	job, err := d.planDaySummary(t.Context(), noon, "", time.Time{})
	if err != nil || job == nil {
		t.Fatalf("plan: %+v %v", job, err)
	}
	if err := d.writeDaySummary(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	d.daySummary.busy = false
	d.expect(noon.Add(3*time.Minute), 0) // what was asked for is already covered
	if row := d.row("2026-12-09"); row.Auto != 1 || row.Manual != 0 {
		t.Fatalf("row %+v", row)
	}
}

// A hub that lost its turn while the model was answering must not overwrite
// what the next one wrote.
func TestDaySummaryOneWriterAcrossHubs(t *testing.T) {
	d := newDaySummaryHub(t)
	other := &Super{s: d.s, db: d.db, dir: d.dir, st: d.st, nowFn: d.nowFn}
	at := func(when time.Time) time.Time { d.set(func() { d.now = when }); return when }
	d.finish(daySummaryAt(9, 9, 0), 1)
	first, err := d.planDaySummary(t.Context(), at(daySummaryAt(9, 12, 0)), "", time.Time{})
	if err != nil || first == nil {
		t.Fatalf("plan: %+v %v", first, err)
	}
	// Neither another reason nor other settings start a second one meanwhile.
	if job, err := other.planDaySummary(t.Context(), at(daySummaryAt(9, 12, 0).Add(time.Minute)), "2026-12-09", time.Time{}); err != nil || job != nil {
		t.Fatalf("a second write started: %+v %v", job, err)
	}
	d.set(func() {
		d.during = func() {
			d.set(func() { d.during, d.reply = nil, `{"overview":"后来的一份。","points":[]}` })
			job, err := other.planDaySummary(t.Context(), at(daySummaryAt(9, 12, 31)), "", time.Time{})
			if err != nil || job == nil {
				t.Errorf("takeover: %+v %v", job, err)
				return
			}
			if err := other.writeDaySummary(t.Context(), job); err != nil {
				t.Error(err)
			}
			d.set(func() { d.reply = `{"overview":"先前的一份。","points":[]}` })
		}
	})
	if err := d.writeDaySummary(t.Context(), first); err == nil {
		t.Error("the late result was saved without a complaint")
	}
	if row := d.row("2026-12-09"); row.Summary == nil || row.Summary.Text != "后来的一份。" || row.Auto != 1 {
		t.Fatalf("row %+v", row.Summary)
	}
}

func TestDaySummaryRefreshOnReadOnlyHub(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.set(func() { d.now = daySummaryAt(9, 10, 0) })
	today := daySummaryRequest{Date: "2026-12-09", Lang: "zh"}
	if v := d.post("/refresh", today, http.StatusAccepted); v.State != "writing" {
		t.Fatalf("got %+v", v)
	}
	d.s.ha = &haManager{role: "standby"} // before a tick took the request
	if v := d.get("2026-12-09", "zh"); v.State != "none" {
		t.Errorf("stuck at %q", v.State)
	}
	r := httptest.NewRequest(http.MethodPost, "/refresh", strings.NewReader(`{"date":"2026-12-09","lang":"zh"}`))
	w := httptest.NewRecorder()
	d.s.wbDaySummaryRefresh(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"read_only"`) {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}

// Whatever still waits counts, however old; what came up after the day does not.
func TestDaySummaryDecisionDays(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 23, 0), 1)
	for id, at := range map[string]time.Time{"e1": daySummaryAt(8, 20, 0), "e2": daySummaryAt(9, 20, 0), "e3": daySummaryAt(10, 1, 0)} {
		d.say(id, "collie", "选哪个 "+id, at).Options = []string{"甲", "乙"}
	}
	d.expect(daySummaryAt(10, 4, 0), 1)
	var got []string
	for _, p := range d.get("2026-12-09", "zh").Summary.Points {
		got = append(got, p.Href)
	}
	if want := []string{"#/d/e1", "#/d/e2"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDaySummaryPlainReply(t *testing.T) {
	d := newDaySummaryHub(t)
	d.say("e1", "user", "导出太慢", daySummaryAt(9, 9, 0))
	d.set(func() {
		d.reply = `{"overview":"<b>导出</b>修好了，见 [详情](https://evil.example/x)。","points":[
			{"source":"c1","kind":"done","title":"**导出**<img src=x onerror=alert(1)>","text":"耗时 < 从前，[点这里](javascript:alert(1)) https://evil.example/y"}]}`
	})
	d.expect(daySummaryAt(9, 12, 0), 1)
	got := d.row("2026-12-09").Summary
	if got.Text != "导出修好了，见 详情。" || len(got.Points) != 1 || got.Points[0].Title != "导出" || got.Points[0].Text != "耗时 < 从前，点这里" {
		t.Fatalf("got %+v", got)
	}
}

// The computer the model runs through is away, the service is slow, or it is
// gone: never stuck, the last summary stays, and the human learns why.
func TestDaySummaryModelOutOfReach(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.expect(daySummaryAt(9, 12, 0), 1)
	first := d.row("2026-12-09").Summary
	check := func(state, code string) {
		t.Helper()
		v := d.get("2026-12-09", "zh")
		if v.State != state || v.Summary == nil || v.Summary.Text != first.Text || code != "" && (v.Notice == nil || v.Notice.Code != code || v.Notice.Text != daySummaryReasons["zh"][code]) {
			t.Fatalf("want %s %s: %+v %+v", state, code, v, v.Notice)
		}
	}
	placed := func(machine string) { setSmallModelTestRuntime(d.h, larkBotID, machine, true, true) }
	placed("away")
	d.finish(daySummaryAt(9, 17, 0), 9)
	d.expect(daySummaryAt(9, 18, 0), 0) // it never got as far as the service
	check("failed", "offline")
	d.set(func() { d.now = daySummaryAt(9, 18, 5) })
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusAccepted)
	d.expect(daySummaryAt(9, 18, 5), 0) // asking by hand fails the same way
	check("failed", "offline")
	placed("")
	d.expect(daySummaryAt(9, 18, 31), 0) // back, but the next try is at 22:00
	d.expect(daySummaryAt(9, 22, 0), 1)
	check("ready", "")

	placed("away")
	d.finish(daySummaryAt(9, 22, 30), 1)
	d.set(func() { d.now = daySummaryAt(9, 22, 31) })
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusAccepted)
	d.expect(daySummaryAt(9, 22, 31), 0)
	check("failed", "offline")

	for failure, code := range map[smallModelCallFailure]string{
		smallModelCallTimeout: "timeout", smallModelCallTunnelTimeout: "timeout", smallModelCallNetwork: "network",
		smallModelCallMachineOffline: "offline", smallModelCallModelNotFound: "model", smallModelCallInvalidReply: "reply"} {
		if got := daySummaryFailure(fmt.Errorf("call: %w", &smallModelCallError{failure: failure})); got != code {
			t.Errorf("failure %d is %q, want %q", failure, got, code)
		}
	}
}
