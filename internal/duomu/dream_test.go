package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDreamInputOmitsPrivateWorkbenchTurn(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	root := filepath.Join(sp.s.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	project := filepath.Join(root, "projects", "router")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	session := "router-dream-input"
	ask := sp.wbAskDeliveryPrompt(&Trigger{ID: "t21", Source: wbAskSource, At: time.Now()}, "private question\nprivate snapshot", wbAskTestRef, true)
	log := fmt.Sprintf(`{"type":"user","message":{"content":"ordinary question before"}}
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"ordinary answer before"}]}}
{"type":"user","message":{"content":%q}}
{"type":"assistant","message":{"id":"m2","content":[{"type":"text","text":"private answer one"},{"type":"tool_use","id":"call-private","name":"Bash","input":{"command":"private command"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call-private","content":"private tool output"}]}}
{"type":"user","isCompactSummary":true,"message":{"content":"private compaction summary"}}
{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"private answer two"}]}}
{"type":"user","message":{"content":"ordinary question after"}}
{"type":"assistant","message":{"id":"m4","content":[{"type":"text","text":"ordinary answer after"}]}}
{"type":"user","isCompactSummary":true,"message":{"content":[{"type":"text","text":"private later compaction"}]}}
`, ask)
	if err := os.WriteFile(filepath.Join(project, session+".jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.list, history.loaded = nil, true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
	sp.s.rememberRouter(&Ended{Kind: "claude", Session: session, Ended: time.Now(), Title: "Router before dream"})
	if err := sp.writeDreamInput(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(sp.routerDir(), "dream", "input.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, text := range []string{"ordinary question before", "ordinary answer before", "ordinary question after", "ordinary answer after"} {
		if !strings.Contains(got, text) {
			t.Errorf("normal turn missing %q:\n%s", text, got)
		}
	}
	for _, text := range []string{"private question", "private snapshot", "private answer", "private command", "private tool output", "private compaction", "private later compaction", wbAskTestRef} {
		if strings.Contains(got, text) {
			t.Errorf("private turn leaked %q:\n%s", text, got)
		}
	}
}

func TestWithoutWBAskTurnsStartsAtKnownBoundary(t *testing.T) {
	msgs := []*Message{
		{Kind: "tool", Input: "unowned command"},
		{Kind: "assistant", Text: "unowned answer", TurnMS: 1},
		{Kind: "user", Text: "ordinary question about workbench-ask"},
		{Kind: "assistant", Text: "ordinary answer"},
	}
	if got := withoutWBAskTurns(msgs, true); !slices.Equal(got, msgs[2:]) {
		t.Errorf("truncated transcript = %+v, want only the known normal turn", got)
	}
	if got := withoutWBAskTurns(msgs, false); !slices.Equal(got, msgs) {
		t.Errorf("full transcript = %+v, want all normal messages", got)
	}
}

func TestFinishDreamSkillOptionsPendingDBAndLark(t *testing.T) {
	sent := fakeLark(t)
	sp, db, call := newPendingTestEnv(t)
	sp.bin = "collie"
	sp.st.Settings.NotifyLark = true
	sp.st.Settings.NotifyLevel = "quiet"
	sp.seenAt = time.Now().Add(-5 * time.Minute)
	sp.seenPage("", "http://hub:7788", false, 0)
	sp.seenAt = time.Now().Add(-5 * time.Minute)

	at := time.Date(2026, 11, 24, 4, 5, 0, 0, time.Local)
	dreamsDir := filepath.Join(sp.routerDir(), "dreams")
	if err := os.MkdirAll(dreamsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := strings.Join([]string{
		"精简了 instructions.md 并归档 2 个已完成任务。",
		"可做成 skill：整理故障日志、归档巡检结果。",
		"可改进 skill：chat-todo（补齐群话题游标容错）。",
		"",
		"- 移除了已有活跃定时器覆盖的重复指令",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dreamsDir, journalName(at)+".md"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	sp.dream = &dreamRun{at: at, started: true, worked: true}
	sp.mu.Unlock()

	sp.finishDream(context.Background(), &dreamRun{at: at}, true)

	sp.checkDreamSkillCard(at)
	if got := pendingIDs(t, call); len(got) != 1 {
		t.Fatalf("nighttime pending = %v, want only the existing fix card", got)
	}
	for _, note := range sp.notifyBuf {
		if strings.Contains(note.text, dreamSkillPersonal) {
			t.Fatalf("nighttime notification contained a skill candidate: %+v", note)
		}
	}
	morning := at.Add(6 * time.Hour)
	sp.checkDreamSkillCard(morning)
	sp.checkDreamSkillCard(morning.Add(time.Minute))

	wantSkillOpts := []string{dreamSkillPersonal, dreamSkillProject, dreamSkillSkip}
	wantFixOpts := []string{"派人去修", "先不用"}

	snapRec := call("GET", "/api/super", nil)
	if snapRec.Code != 200 {
		t.Fatalf("GET /api/super = %d", snapRec.Code)
	}
	var snap superView
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 3 {
		t.Fatalf("entries len = %d, want 3: %+v", len(snap.Entries), snap.Entries)
	}
	ev, eFix, eSkill := snap.Entries[0], snap.Entries[1], snap.Entries[2]
	if ev.Role != "event" || !strings.Contains(ev.Text, "精简了 instructions.md") {
		t.Fatalf("unexpected dream wake event: %+v", ev)
	}
	if eSkill.Role != "collie" || !strings.Contains(eSkill.Text, "- 整理故障日志\n- 归档巡检结果") || !slices.Equal(eSkill.Options, wantSkillOpts) {
		t.Fatalf("unexpected skills entry: %+v", eSkill)
	}
	if eFix.Role != "collie" || !strings.Contains(eFix.Text, "chat-todo（补齐群话题游标容错）") || !slices.Equal(eFix.Options, wantFixOpts) {
		t.Fatalf("unexpected fixes entry: %+v", eFix)
	}

	// Both appear in Pending in order, with their options intact.
	if len(snap.Pending) != 2 || snap.Pending[0].ID != eFix.ID || snap.Pending[1].ID != eSkill.ID {
		t.Fatalf("pending = %+v, want [%s, %s]", snap.Pending, eFix.ID, eSkill.ID)
	}
	if !slices.Equal(snap.Pending[0].Options, wantFixOpts) || !slices.Equal(snap.Pending[1].Options, wantSkillOpts) || !snap.Pending[1].RequireChoice {
		t.Fatalf("pending options mismatch: %+v", snap.Pending)
	}

	// Lark notification in quiet mode: both option messages notify as orange "Duomu · 需要你" card.
	sp.notifyAt = time.Time{}
	flushTestNotifications(sp)
	larkRaw, err := os.ReadFile(sent)
	if err != nil {
		t.Fatalf("expected lark notification for dream skill options: %v", err)
	}
	larkStr := string(larkRaw)
	for _, want := range []string{
		`"template":"orange"`,
		"Duomu · 需要你",
		"Duomu 需要你选：做成个人 skill / 放到项目仓库 / 先不用",
		"Duomu 需要你选：派人去修 / 先不用",
		"#/d/" + eSkill.ID,
		"#/d/" + eFix.ID,
	} {
		if !strings.Contains(larkStr, want) {
			t.Errorf("lark card missing %q in:\n%s", want, larkStr)
		}
	}

	// Persistence across SQLite flush + loadState.
	sp.flush()
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Entries) != 3 || !slices.Equal(reloaded.Entries[1].Options, wantFixOpts) || !slices.Equal(reloaded.Entries[2].Options, wantSkillOpts) {
		t.Fatalf("reloaded entries lost options: %+v", reloaded.Entries)
	}

	// Clicking option on eSkill (POST /api/super/say with re: eSkill.ID) resolves eSkill while keeping eFix pending.
	if rec := call("POST", "/api/super/say", map[string]any{"text": "做成个人 skill", "re": eSkill.ID}); rec.Code != 200 {
		t.Fatalf("say status = %d", rec.Code)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{eFix.ID}) {
		t.Fatalf("pending after answering eSkill = %v, want [%s]", got, eFix.ID)
	}

	// Clicking option on eFix resolves eFix too.
	if rec := call("POST", "/api/super/say", map[string]any{"text": "派人去修", "re": eFix.ID}); rec.Code != 200 {
		t.Fatalf("say status = %d", rec.Code)
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("pending after answering eFix = %v, want empty", got)
	}
}

func TestMemoryUpFrontSplitAnd10KBBudget(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.bin = "collie"

	if upFrontBudget != 10<<10 {
		t.Fatalf("upFrontBudget = %d, want %d (10 KB)", upFrontBudget, 10<<10)
	}

	// Verify routerDoc and dreamPrompt carry 10 KB budget, have no hardcoded "6 KB",
	// and dreamPrompt explicitly allows removing recurring items covered by active timers + notes/.
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	routerBytes, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
	if err != nil {
		t.Fatal(err)
	}
	routerStr := string(routerBytes)
	if !strings.Contains(routerStr, "~10 KB") || strings.Contains(routerStr, "6 KB") {
		t.Fatalf("ROUTER.md budget text unexpected:\n%s", routerStr)
	}
	renderedDream := strings.ReplaceAll(dreamPrompt, "{{BUDGET}}", "10")
	if !strings.Contains(renderedDream, "~10 KB") || strings.Contains(renderedDream, "6 KB") {
		t.Fatalf("dreamPrompt budget text unexpected:\n%s", renderedDream)
	}

	// Seed controllable up-front files (~5.5 KB) + large hub-written messages.md (~6 KB)
	// + non-upfront notes/topic.md & tasks/done/old.md (~8 KB).
	memDir := sp.memDir()
	insBody := "# 指令\n" + strings.Repeat("中文规则测试行\n", 120)        // ~2.6 KB
	idxBody := "# 笔记索引\n" + strings.Repeat("- topic.md：说明\n", 60) // ~1.5 KB
	taskBody := "# 进行中任务\n" + strings.Repeat("步骤详情\n", 90)        // ~1.2 KB
	doneBody := "# 已归档任务\n" + strings.Repeat("历史记录\n", 300)       // not counted in upFront
	noteBody := "# 专题笔记\n" + strings.Repeat("长篇复盘经验\n", 300)      // not counted in upFront
	msgBody := "# 近期消息\n" + strings.Repeat("- 11-24 08:00 [chat:main] 最近回复内容\n", 120)

	mustWrite := func(rel, content string) int64 {
		p := filepath.Join(memDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return int64(len(content))
	}
	wantUpFront := mustWrite("instructions.md", insBody) +
		mustWrite("notes/index.md", idxBody) +
		mustWrite("tasks/active.md", taskBody)
	mustWrite("tasks/done/old.md", doneBody)
	mustWrite("notes/topic.md", noteBody)
	wantMsgs := mustWrite("messages.md", msgBody)

	if got := sp.upFrontSize(); got != wantUpFront {
		t.Fatalf("upFrontSize() = %d, want %d", got, wantUpFront)
	}
	if got := sp.messagesSize(); got != wantMsgs {
		t.Fatalf("messagesSize() = %d, want %d", got, wantMsgs)
	}

	rec := call("GET", "/api/super/memory", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/super/memory = %d: %s", rec.Code, rec.Body.String())
	}
	var apiOut struct {
		UpFront  int64 `json:"up_front"`
		Messages int64 `json:"messages"`
		Loaded   int64 `json:"loaded"`
		Budget   int64 `json:"budget"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &apiOut); err != nil {
		t.Fatal(err)
	}
	if apiOut.UpFront != wantUpFront || apiOut.Messages != wantMsgs || apiOut.Loaded != wantUpFront+wantMsgs || apiOut.Budget != 10<<10 {
		t.Fatalf("/api/super/memory = %+v, want up_front=%d messages=%d loaded=%d budget=%d",
			apiOut, wantUpFront, wantMsgs, wantUpFront+wantMsgs, 10<<10)
	}
	// Even though loaded (up_front + messages) > 10 KB, up_front itself is well under 10 KB!
	if apiOut.Loaded <= apiOut.Budget || apiOut.UpFront >= apiOut.Budget {
		t.Fatalf("expected loaded (%d) > budget (%d) while up_front (%d) < budget", apiOut.Loaded, apiOut.Budget, apiOut.UpFront)
	}

	// sessionStart only warns when upFrontSize > upFrontBudget*2 (20 KB).
	if s := sp.sessionStart(); strings.Contains(s, "a lot for every session") {
		t.Fatalf("unexpected sessionStart bloat warning below 20 KB:\n%s", s)
	}
	mustWrite("tasks/huge.md", strings.Repeat("超长活跃任务内容\n", 900)) // pushes upFrontSize > 20 KB
	if s := sp.sessionStart(); !strings.Contains(s, "bring them to ~10 KB") {
		t.Fatalf("expected ~10 KB sessionStart warning above 20 KB, got:\n%s", s)
	}
}

// 11-26: Collie ran on another computer, and the clean-up only looked at the
// hub's herdr. The last dream's session there kept the name collie-dream, so
// every new dream's agent failed to be named, and each failure left its
// workspace behind.
func TestOldDreamsClosedOnCollieComputer(t *testing.T) {
	hub, mac := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	h := sp.s.herdr
	h.mu.Lock()
	h.remote["mac"] = &Machine{ID: "mac", Name: "mac", Online: true, conn: &herdrConn{dial: mac.dial}}
	h.mu.Unlock()
	hub.add("w1", dreamLabel, "", "", "/hub") // the hub's own: not this computer's to clear
	mac.add("w21", dreamLabel, dreamName, "claude", "/router")
	mac.add("w22", "renamed by hand", dreamName+"-x", "claude", "/router")
	mac.add("w23", "renamed by hand", "", "claude", "/router")
	mac.panes["w23:p1"].name = dreamName
	delete(mac.panes, "w21:p1") // a workspace whose agent is gone
	mac.add("w5", "work", "worker-1", "claude", "/work")

	sp.closeOldDreams(context.Background(), "mac")

	if _, ok := mac.ws["w21"]; ok {
		t.Error("the last dream's workspace on Collie's computer stayed open")
	}
	if _, ok := mac.ws["w23"]; ok {
		t.Error("the agent holding the dream's name stayed")
	}
	for _, ws := range []string{"w22", "w5"} {
		if _, ok := mac.ws[ws]; !ok {
			t.Errorf("%s closed, but it is not a dream", ws)
		}
	}
	if _, ok := hub.ws["w1"]; !ok {
		t.Error("closed the hub's workspace while clearing mac")
	}
}

// A dream whose agent came up but could not start closes its workspace.
func TestDreamFailedStartClosesWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	// Holds the name but isn't listed as an agent, so nothing clears it first.
	f.add("w9", "shell", dreamName, "", "/x")
	if err := sp.StartDream(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(10 * time.Second); sp.dreaming(); {
		if time.Now().After(until) {
			t.Fatal("the dream neither started nor failed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, label := range f.ws {
		if label == dreamLabel {
			t.Errorf("failed dream left its workspace %s", id)
		}
	}
	if _, ok := f.ws["w9"]; !ok {
		t.Error("closed a workspace that is not a dream's")
	}
}

func TestDreamRetriesRejectedPrompt(t *testing.T) {
	const backoff = 100 * time.Millisecond
	oldWait := dreamPromptRetryWait
	dreamPromptRetryWait = []time.Duration{backoff, backoff, backoff}
	oldBin, hadBin := binCache.Swap("agy", "/usr/bin/true")
	t.Cleanup(func() {
		dreamPromptRetryWait = oldWait
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
	})

	for _, tc := range []struct {
		name, refusal string
		attempts      int
		succeeds      bool
	}{
		{"recovers", sendFailure, 2, true},
		{"exhausted", sendFailure, 1 + len(dreamPromptRetryWait), false},
		{"oversized", "⚠ Send Message Error\n  ⎿  Failed to start a conversation: HTTP 413 Payload Too Large", 1, false},
		{"login required", "⚠ Send Message Error\n  ⎿  Failed to start a conversation: Not logged in, please run /login", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.RouterKind = "agy"
			var sent []string
			var sentAt []time.Time
			f.onCreate = func(pane *fakePane) {
				pane.screen = "❯"
				pane.onPrompt = func(prompt string) {
					sent = append(sent, prompt)
					sentAt = append(sentAt, time.Now())
					if tc.succeeds && len(sent) == tc.attempts {
						pane.screen += " " + prompt + "\n❯"
						pane.status = "working"
					} else {
						pane.screen = strings.TrimSuffix(pane.screen, "❯") + tc.refusal + "\n❯"
					}
				}
			}

			if err := sp.StartDream(t.Context(), "test"); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				sp.mu.Lock()
				started := sp.dream != nil && sp.dream.started
				failed := !sp.dreamFailAt.IsZero()
				sp.mu.Unlock()
				if started || failed {
					if started != tc.succeeds || failed == tc.succeeds {
						t.Errorf("dream started=%v, failure recorded=%v, want success=%v", started, failed, tc.succeeds)
					}
					break
				}
				if time.Now().After(until) {
					t.Fatal("the dream neither started nor failed")
				}
			}

			f.mu.Lock()
			defer f.mu.Unlock()
			if f.next != 1 || len(sent) != tc.attempts {
				t.Errorf("created %d workspaces and sent %d prompts, want 1 workspace and %d prompts", f.next, len(sent), tc.attempts)
			}
			for i := 1; i < len(sent); i++ {
				if sent[i] != sent[0] || sentAt[i].Sub(sentAt[i-1]) < promptPoll+backoff {
					t.Errorf("attempt %d changed the prompt or skipped backoff", i+1)
				}
			}
			closeAt := slices.Index(f.calls, "workspace.close")
			switch {
			case tc.succeeds && (closeAt >= 0 || len(f.ws) != 1):
				t.Error("successful retry did not keep its workspace")
			case !tc.succeeds && (closeAt < 0 || slices.Contains(f.calls[closeAt+1:], "agent.prompt") || len(f.ws) != 0):
				t.Error("failed dream did not close its workspace after the last attempt")
			}
		})
	}
}

func TestDreamPromptOfflineScopeAndWorkbenchSnapshots(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	at := time.Date(2026, 1, 2, 3, 4, 0, 0, time.Local)
	const bin = "/opt/test tools/duomu"
	prompt := sp.renderDreamPrompt(at, bin)
	// The hub reads the two skill lines back out of the journal.
	mustInclude(t, prompt, "[collie] Dream.", "可做成 skill：", "可改进 skill：",
		"running-session snapshot in dream/input.md", "dreams/2026-01-02-0304.md")
	if strings.Contains(prompt, "'/opt/test tools/duomu' list") {
		t.Fatalf("dream prompt must not tell the offline pass to run list:\n%s", prompt)
	}
	if strings.Contains(prompt, "wb/index.md") || strings.Contains(prompt, "{{") {
		t.Fatalf("workbench disabled or prompt placeholders unresolved: %s", prompt)
	}
	turnOnWorkbench(t, h)
	prompt = sp.renderDreamPrompt(at, bin)
	mustInclude(t, prompt, "wb/index.md", "7. Workbench.")
}

func TestDreamInputIncludesRunningSessionSnapshot(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	sp.mu.Lock()
	sp.st.Workers["active-worker"] = &Worker{
		Name:      "active-worker",
		Kind:      "claude",
		Status:    "working",
		Thread:    mainThread,
		Task:      "check nightly build",
		CreatedAt: now,
	}
	sp.st.Threads[mainThread] = &Thread{
		ID:          mainThread,
		LastAt:      now,
		Subscribers: []string{"active-worker"},
	}
	sp.st.Timers = append(sp.st.Timers, &Timer{
		ID:      "tm1",
		Spec:    "0 9 * * *",
		Text:    "morning standup check",
		Enabled: true,
		NextRun: now.Add(time.Hour),
	})
	sp.mu.Unlock()

	if err := sp.writeDreamInput(context.Background()); err != nil {
		t.Fatalf("writeDreamInput: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(sp.routerDir(), "dream", "input.md"))
	if err != nil {
		t.Fatalf("read dream input: %v", err)
	}
	got := string(b)
	mustInclude(t, got,
		"## Running sessions and timers (Hub snapshot)",
		"\nmachines:\n",
		"workers:",
		"active-worker",
		"check nightly build",
		"threads:",
		mainThread,
		"timers:",
		`tm1 "0 9 * * *"`,
		"morning standup check",
	)
	if strings.Contains(got, "duomu spawn") {
		t.Fatalf("dream input snapshot must not tell dream session to run duomu spawn:\n%s", got)
	}
	if !strings.Contains(sp.List(), "duomu spawn") {
		t.Fatalf("sp.List() header unexpectedly changed:\n%s", sp.List())
	}
}

func TestDreamInputRunningSnapshotTruncation(t *testing.T) {
	t.Run("exact_cutoff_line", func(t *testing.T) {
		var raw strings.Builder
		raw.WriteString("machines (pass the name to `duomu spawn -machine`):\n")
		raw.WriteString("  hub            online   Hub  home=/home/test\n")
		raw.WriteString("workers:\n")
		for i := range 20 {
			fmt.Fprintf(&raw, "  worker-%02d      claude   working  thread=chat:main  task description %02d\n", i, i)
		}
		raw.WriteString("threads:\n")
		raw.WriteString("  chat:main                    last=01-02 12:00 subscribers=worker-00\n")
		raw.WriteString("timers:\n")
		raw.WriteString("  tm1 \"0 9 * * *\" next=01-03 09:00 → standup\nsecond line\n")

		const limit = 600
		got := formatDreamRunningSnapshot(raw.String(), limit)
		if len(got) > limit {
			t.Fatalf("len(got) = %d, want <= %d:\n%s", len(got), limit, got)
		}
		if strings.Contains(got, "duomu spawn") {
			t.Fatalf("truncated snapshot leaked spawn hint:\n%s", got)
		}
		if !strings.HasPrefix(got, "machines:\n") {
			t.Fatalf("truncated snapshot missing neutral machines header:\n%s", got)
		}
		lines := strings.Split(got, "\n")
		last := lines[len(lines)-1]
		if last != dreamRunningSnapshotCutoff {
			t.Fatalf("last line = %q, want %q\nfull:\n%s", last, dreamRunningSnapshotCutoff, got)
		}
		// Every kept line must match an original complete line (cut on line boundary).
		origLines := strings.Split(strings.Replace(strings.TrimRight(raw.String(), "\n"),
			"machines (pass the name to `duomu spawn -machine`):", "machines:", 1), "\n")
		for i, line := range lines[:len(lines)-1] {
			if line != origLines[i] {
				t.Fatalf("line %d = %q, want %q (not cut cleanly on line boundary)", i, line, origLines[i])
			}
		}
	})

	t.Run("writeDreamInput_enforces_snapshot_budget", func(t *testing.T) {
		sp, _, _ := newPendingTestEnv(t)
		now := time.Now()
		sp.mu.Lock()
		for i := range 220 {
			name := fmt.Sprintf("w-%03d", i)
			sp.st.Workers[name] = &Worker{
				Name:      name,
				Kind:      "claude",
				Status:    "working",
				Thread:    mainThread,
				Task:      fmt.Sprintf("check nightly worker task number %03d with details", i),
				CreatedAt: now,
			}
		}
		sp.mu.Unlock()

		if err := sp.writeDreamInput(context.Background()); err != nil {
			t.Fatalf("writeDreamInput: %v", err)
		}
		b, err := os.ReadFile(filepath.Join(sp.routerDir(), "dream", "input.md"))
		if err != nil {
			t.Fatalf("read dream input: %v", err)
		}
		got := string(b)
		_, rest, ok := strings.Cut(got, "## Running sessions and timers (Hub snapshot)\n\n")
		if !ok {
			t.Fatalf("missing snapshot heading:\n%s", got)
		}
		section, _, ok := strings.Cut(rest, "\n\n## Chat with the human")
		if !ok {
			t.Fatalf("missing chat heading after snapshot:\n%s", got)
		}
		if len(section) > dreamRunningSnapshotBudget {
			t.Fatalf("snapshot section len = %d, want <= %d", len(section), dreamRunningSnapshotBudget)
		}
		if strings.Contains(section, "duomu spawn") {
			t.Fatalf("snapshot section contains duomu spawn:\n%s", section)
		}
		if !strings.HasSuffix(section, "\n"+dreamRunningSnapshotCutoff) {
			t.Fatalf("snapshot section missing cutoff line:\n%s", section)
		}
	})
}
