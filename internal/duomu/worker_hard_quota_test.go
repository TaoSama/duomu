package duomu

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHardQuotaLineMatches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		line string
		want bool
	}{
		{"english quota", "API Error: 429 quota exceeded", true},
		{"english usage limit", "You have reached your usage limit.", true},
		{"insufficient quota", "insufficient_quota: Individual quota reached", true},
		{"chinese explicit", "错误：当前模型额度已用完，请更换模型", true},
		{"chinese upper limit", "已达到模型套餐用量上限", true},
		{"chinese negation veto", "当前还没有超过用量上限，请继续", false},
		{"chinese neutral query", "我想查询用量上限是多少", false},
		{"negation but explicit exhaustion stays", "虽然提示未超限，但实际额度已用完", true},
		{"ordinary prose", "我们给这个功能加一个用量统计面板", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hardQuotaLineMatches(tc.line); got != tc.want {
				t.Fatalf("hardQuotaLineMatches(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

func TestDetectWorkerHardQuotaScreen(t *testing.T) {
	t.Parallel()

	// A CLI stuck retrying a Chinese hard-quota 429 at the bottom of the screen.
	stuck := strings.Join([]string{
		"⏺ 我先梳理一下改造步骤",
		"一些正常的工作输出内容。",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型或等待重置",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(stuck, "实现配额管理功能"); !ok || msg == "" {
		t.Fatalf("stuck hard-quota screen should be detected, got %q %v", msg, ok)
	}

	// The same banner above a newer assistant reply is history, not a live wall.
	recovered := strings.Join([]string{
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型或重置",
		"Retrying in 30s (attempt 2/10)…",
		"⏺ 上一个错误已经恢复，我继续完成任务",
		"正在写入新的代码文件。",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(recovered, ""); ok {
		t.Fatal("a quota banner followed by a fresh assistant reply must not trigger")
	}

	// No retry banner: a one-off quota line could still be a single failed call.
	noRetry := strings.Join([]string{
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(noRetry, ""); ok {
		t.Fatal("hard quota without a retry loop banner must not trigger")
	}

	// Transient per-minute RPM burst stays on the normal backoff path.
	burst := strings.Join([]string{
		"■ API Error: 429",
		"错误：请求频率过高，触发限流",
		"try again in 20s, requests per minute exceeded",
		"Retrying (attempt 2/10)",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(burst, ""); ok {
		t.Fatal("transient RPM burst must not be classified as hard quota")
	}

	// The worker's own brief echoing quota terms never aborts the worker.
	echo := strings.Join([]string{
		"⏺ 任务：排查额度已用完时的重试逻辑",
		"■ API Error: 429",
		"任务：排查额度已用完时的重试逻辑",
		"Retrying (attempt 2/10)",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(echo, "排查额度已用完时的重试逻辑"); ok {
		t.Fatal("task-echo quota prose must not trigger")
	}

	// Detector source code on screen must not self-trigger.
	detector := strings.Join([]string{
		"// hardQuotaLineMatches rejects near-miss prose",
		"■ API Error: 429",
		"// detectWorkerHardQuotaScreen test fixture",
		"Retrying (attempt 2/10)",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(detector, ""); ok {
		t.Fatal("detector source lines must not trigger")
	}
}

func TestConfirmAuthWallTwoPass(t *testing.T) {
	t.Parallel()

	sp := &Super{authWallPending: map[string]authWallPendingHit{}}
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.Local)
	if sp.confirmAuthWall("wk1", "pane1", workerHardQuotaRule, base) {
		t.Fatal("first observation must wait for confirmation")
	}
	// Same pane and rule within the window: still waiting.
	if sp.confirmAuthWall("wk1", "pane1", workerHardQuotaRule, base.Add(2*time.Second)) {
		t.Fatal("confirmation before the 2.5s delay must not pass")
	}
	if !sp.confirmAuthWall("wk1", "pane1", workerHardQuotaRule, base.Add(3*time.Second)) {
		t.Fatal("persistent wall past the confirm delay must pass")
	}
	if _, ok := sp.authWallPending["wk1"]; ok {
		t.Fatal("confirmed candidate should be cleared")
	}

	// A pane change restarts the confirmation window.
	sp.confirmAuthWall("wk2", "pane2", workerHardQuotaRule, base)
	if sp.confirmAuthWall("wk2", "pane3", workerHardQuotaRule, base.Add(3*time.Second)) {
		t.Fatal("pane change must reset the confirmation window")
	}

	// A stale candidate (no re-scan within the stale window) restarts.
	sp.confirmAuthWall("wk3", "pane4", workerHardQuotaRule, base)
	if sp.confirmAuthWall("wk3", "pane4", workerHardQuotaRule, base.Add(20*time.Second)) {
		t.Fatal("stale candidate must restart the window")
	}

	// Negative delay disables the gate for deterministic tests.
	sp.authWallConfirmDelay = -1
	if !sp.confirmAuthWall("wk4", "pane5", workerHardQuotaRule, base) {
		t.Fatal("negative delay should bypass confirmation")
	}
}

func TestFailWorkerHardQuotaEndsWorkerAndClosesPane(t *testing.T) {
	t.Parallel()

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("ws1", "label", "wk-quota", "claude", "/tmp/wk")
	w := &Worker{
		Name: "wk-quota", Kind: "claude", Thread: mainThread, Status: "working",
		PaneID: pane, WorkspaceID: "ws1", CreatedAt: time.Now(), Task: "处理配额任务",
	}
	sp.st.Workers[w.Name] = w

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 额度已用完")

	if !w.Ended || w.Status != "error" || !w.RuntimeError || w.LastError == "" {
		t.Fatalf("worker should end on a terminal non-retryable error: %+v", w)
	}
	// The Router gets an engine-switch trigger and the timeline an error event.
	var foundTrigger, foundEvent bool
	for _, tr := range sp.st.Triggers {
		if tr.Source == "worker" && tr.Ref == w.Name {
			foundTrigger = true
		}
	}
	for _, e := range sp.st.Entries {
		if e.Role == "event" && e.Ref == w.Name && e.Tone == "error" {
			foundEvent = true
		}
	}
	if !foundTrigger || !foundEvent {
		t.Fatalf("missing trigger=%v event=%v", foundTrigger, foundEvent)
	}
	// ESC interrupts the retry loop first, then the pane closes.
	var sawEsc, sawClose bool
	for _, call := range f.calls {
		if call == "pane.send_keys" {
			sawEsc = true
		}
		if call == "pane.close" {
			sawClose = true
		}
	}
	if !sawEsc || !sawClose {
		t.Fatalf("expected esc then pane.close, calls = %v", f.calls)
	}
	if _, ok := f.panes[pane]; ok {
		t.Fatal("pane should be removed after hard-quota fail")
	}

	// A stale generation (same-name new worker) must not be touched by a late fail.
	newPane := f.add("ws2", "label2", "wk-quota2", "claude", "/tmp/wk2")
	w2 := &Worker{Name: "wk-quota", Kind: "claude", Thread: mainThread, Status: "working", PaneID: newPane, WorkspaceID: "ws2", CreatedAt: time.Now().Add(time.Minute)}
	sp.st.Workers[w.Name] = w2
	sp.failWorkerHardQuota(context.Background(), w, "late stale call")
	if w2.Ended || w2.Status != "working" {
		t.Fatalf("superseded worker must be untouched: %+v", w2)
	}
	if _, ok := f.panes[newPane]; !ok {
		t.Fatal("superseded worker pane must stay open")
	}
}

func TestDetectWorkerHardQuotaScreenSurvivesBlankTailLines(t *testing.T) {
	t.Parallel()

	// Many blank/status lines under the quota banner must not push the 429
	// diagnostic out of the 16-line active window.
	lines := []string{
		"⏺ 上一轮正常工作输出",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
		"Retrying in 30s (attempt 2/10)…",
	}
	for i := 0; i < 14; i++ {
		lines = append(lines, "", "   ")
	}
	screen := strings.Join(lines, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(screen, "无关任务"); !ok || msg == "" {
		t.Fatalf("quota line must survive a blank-heavy tail, got %q %v", msg, ok)
	}
}

func TestFailWorkerHardQuotaSkipsStoppingWorker(t *testing.T) {
	t.Parallel()

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("ws-stop", "label", "wk-stopping", "claude", "/tmp/x")
	w := &Worker{
		Name: "wk-stopping", Kind: "claude", Thread: mainThread, Status: "working",
		PaneID: pane, WorkspaceID: "ws-stop", CreatedAt: time.Now(), stopping: true,
	}
	sp.st.Workers[w.Name] = w

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 额度已用完")

	if w.Ended || w.Status != "working" {
		t.Fatalf("a worker already stopping must be left alone: %+v", w)
	}
	if _, ok := f.panes[pane]; !ok {
		t.Fatal("stopping worker pane must not be closed by the hard-quota path")
	}
}

func TestFailWorkerHardQuotaTailReadCannotConsumeCloseBudget(t *testing.T) {
	t.Parallel()

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	// Exercise the production budget split without a multi-second test wait.
	sp.hardQuotaTailTimeout = 200 * time.Millisecond
	pane := f.add("ws1", "label", "wk-quota", "claude", "/tmp/wk")
	w := &Worker{
		Name: "wk-quota", Kind: "claude", Thread: mainThread, Status: "working",
		PaneID: pane, WorkspaceID: "ws1", CreatedAt: time.Now(), Task: "处理配额任务",
	}
	sp.st.Workers[w.Name] = w

	// The tail capture is the abort's first herdr call: route that single
	// connection to a pipe that never answers, while every later call uses the
	// normal fake. The production context deadline decides when the hung read
	// is abandoned, without serializing the other calls behind it.
	var dials atomic.Int32
	originalDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if dials.Add(1) != 1 {
			return originalDial(ctx)
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			buf := make([]byte, 4096)
			for {
				if _, err := server.Read(buf); err != nil {
					return
				}
			}
		}()
		return client, nil
	}

	start := time.Now()
	done := make(chan struct{})
	go func() {
		sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 额度已用完")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("abort stalled behind the hung tail read; the close budget was consumed")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("abort took %s; the tail read must not consume the whole close budget", elapsed)
	}

	if !w.Ended || w.Status != "error" {
		t.Fatalf("worker should still end when the tail read hangs: %+v", w)
	}
	escAt, closeAt := -1, -1
	for i, call := range f.calls {
		switch call {
		case "pane.send_keys":
			escAt = i
		case "pane.close":
			closeAt = i
		}
	}
	if escAt < 0 || closeAt < 0 || escAt >= closeAt {
		t.Fatalf("expected esc before pane.close, calls = %v", f.calls)
	}
	if _, ok := f.panes[pane]; ok {
		t.Fatal("pane must close even when the tail read hangs")
	}
}
