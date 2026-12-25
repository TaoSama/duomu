package duomu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInitialWorkerPromptKeepsReportProtocol(t *testing.T) {
	const bin = "/opt/test tools/duomu"
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	w := &Worker{Name: "worker-test", Thread: mainThread, Task: strings.Repeat("查", workerTaskLimit+20) + "任务结尾"}
	oldBrief := workerBriefHeader(w.Name, w.Thread) + "\n\n" + w.Task + workerBriefFooter +
		"Report this event with --re ID. Report BLOCKED: with what you need."
	legacyHeader := strings.Replace(workerBriefHeader(w.Name, w.Thread), "managed by Duomu", "managed by Collie", 1)
	legacyBrief := legacyHeader + "\n\n" + w.Task + workerBriefFooter +
		"Report to Collie on stdin.\nReport this event with --re ID. Report BLOCKED: with what you need."
	for _, tc := range []struct {
		text, header string
	}{
		{workerBrief(bin, w), workerBriefHeader(w.Name, w.Thread)},
		{oldBrief, workerBriefHeader(w.Name, w.Thread)},
		{legacyBrief, legacyHeader},
	} {
		tr := sp.Ingest("system", w.Thread, routerName, tc.text, "", w.Name, w.Name)
		next := &Trigger{ID: "t100", Source: "router", Thread: mainThread, From: routerName, Text: strings.Repeat("查", 800)}
		prompt := sp.deliveryPrompt(w.Name, bin, []*Trigger{tr, next}, larkDelivery{}, false, 0)
		mustInclude(t, prompt, "#"+tr.ID+" · ", "#"+next.ID+" · ", tc.header,
			"  "+strings.Repeat("查", 750), "spilled; run `"+shellQuote(bin)+" show "+tr.ID+"`", "BLOCKED:", "--re ID", "How this works:")
		if strings.Contains(prompt, "任务结尾") || strings.Count(prompt, "[spilled;") != 2 ||
			strings.Index(prompt, "查查") > strings.Index(prompt, "How this works:") ||
			!collieSession(prompt) || !collieSession(tc.text) {
			t.Fatalf("delivery lost task-first ordering, spill or session markers: %s", prompt)
		}
		full, ok := sp.Show(t.Context(), tr.ID, 0)
		if !ok || !strings.Contains(full, "任务结尾") {
			t.Fatalf("full brief missing from show: %q", full)
		}
	}
	w.Task = "短任务"
	tr := &Trigger{Source: "system", Thread: w.Thread, From: routerName, Ref: w.Name, Text: workerBrief(bin, w)}
	prompt := sp.deliveryPrompt(w.Name, bin, []*Trigger{tr}, larkDelivery{}, false, 0)
	mustInclude(t, prompt, shellQuote(bin)+" report --worker worker-test <<'EOF'", "BLOCKED:")
	if strings.Contains(prompt, "[spilled;") {
		t.Fatal("a short Worker brief spilled")
	}
}

func TestLongComposerPromptKeepsDispatchChoice(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.WorkerMachine = "default-node"
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "default-launcher"
	routerPane := f.add("router", "Router", routerName, "claude", sp.routerDir())
	f.panes[routerPane].sim = true
	long := strings.Repeat("查", deliveryTextLimit+1) + "消息结尾"
	w := httptest.NewRecorder()
	sp.s.superSay(w, httptest.NewRequest("POST", "/api/super/say", strings.NewReader(fmt.Sprintf(
		`{"text":%q,"machine":"local","kind":"codex","model":"ignored-model","effort":"high","alias":"chosen-launcher"}`, long))))
	if w.Code != 200 {
		t.Fatalf("say: %d %s", w.Code, w.Body)
	}
	e, tr := sp.st.Entries[0], sp.st.Triggers[0]
	saved, err := triggerByID(sp.db, tr.ID)
	if err != nil || saved == nil || saved.PromptNote == "" || e.Text != long || saved.Text != long {
		t.Fatalf("dispatch settings were not persisted separately: %+v %v", saved, err)
	}
	tr.Receipt.State = "unknown"
	if err := sp.retryReceiptLocked(e, tr, tr.Receipt); err != nil {
		t.Fatal(err)
	}
	retry := sp.st.Triggers[1]
	if retry.ID == tr.ID || retry.PromptNote != saved.PromptNote {
		t.Fatalf("retry dropped dispatch settings: %+v", retry)
	}
	sp.deliver(t.Context(), routerName, []*Trigger{retry})
	pane := f.panes[routerPane]
	if len(pane.said) != 1 || retry.Receipt.State != "delivered" {
		t.Fatalf("dispatch not confirmed: %q, %+v", pane.said, retry.Receipt)
	}
	mustInclude(t, pane.said[0], "#"+retry.ID+" · ", "--machine hub", "--alias chosen-launcher", "--effort high", "[spilled;")
	if strings.Contains(pane.said[0], "消息结尾") || strings.Contains(pane.said[0], "--model ignored-model") {
		t.Fatalf("incorrect dispatch choice or truncation: %s", pane.said[0])
	}
	full, _ := sp.Show(t.Context(), retry.ID, 0)
	mustInclude(t, full, "--alias chosen-launcher", "消息结尾")
}

func TestLongDocumentHandoffKeepsReviewRoute(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.bin = "/opt/test tools/duomu"
	w := httptest.NewRecorder()
	req := extproto.LarkDocRequest{Text: "请整理", Comment: "comment-1"}
	sp.s.sendLarkDocHandoff(w, InboxConv{Chat: "document-1", Name: "测试文档"}, req,
		[]string{strings.Repeat("文", 900) + "文档结尾"}, false)
	if w.Code != 200 {
		t.Fatalf("handoff: %d %s", w.Code, w.Body)
	}
	var res map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	tr := sp.st.trigger(res["trigger"])
	prompt := sp.deliveryPrompt(routerName, sp.bin, []*Trigger{tr}, larkDelivery{}, false, 150)
	mustInclude(t, prompt, "任何飞书回复都须由用户审阅", "'/opt/test tools/duomu' reply --inbox", "/document-1/comment-1",
		"--draft", "请整理", "[spilled;")
	if strings.Contains(prompt, "文档结尾") {
		t.Fatalf("long excerpt did not spill: %s", prompt)
	}
}

func TestLongDraftPromptKeepsItsReturnRoute(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	context := []InboxMsg{
		{Text: strings.Repeat("近", 400), At: time.Now()},
		{Text: strings.Repeat("远", 400), At: time.Now()},
	}
	const draftThread = "draft:d123"
	text := sp.s.buildDraftPrompt(InboxConv{Ext: "fake"}, context, "", "", strings.Repeat("改", 450), nil)
	tr := &Trigger{ID: "t23", Source: inboxDraftSource, Thread: draftThread, Text: text}
	router := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{tr}, larkDelivery{}, false, 100)
	mustInclude(t, router, "用户在收件箱确认后发送", "/opt/bin/collie reply --thread "+draftThread+" <<'EOF'", "[spilled;")
	worker := sp.deliveryPrompt("dedicated", "/opt/bin/collie", []*Trigger{tr}, larkDelivery{}, false, 100)
	mustInclude(t, worker, "用户在收件箱确认后发送", "最后一条消息", "[spilled;")
	if strings.Contains(worker, "reply --thread") {
		t.Fatalf("dedicated draft got a Router command: %s", worker)
	}
}

func TestAutomaticGitHubDeliveryUsesTrustedSource(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const bin = "/opt/bin/collie"
	const automated = "Automatic GitHub event."
	payload := "GitHub review request\n" + strings.Repeat("文", 900)
	hook := &Trigger{ID: "t1", Source: "webhook:" + managedGitHubID, Action: "candidate", Thread: "github:org/repo#3", Text: payload}
	prompt := sp.deliveryPrompt(routerName, bin, []*Trigger{hook}, larkDelivery{}, false, 120)
	mustInclude(t, prompt, automated, "external reference material", "existing authorization and confirmation",
		bin+" reply --inbox LINK --draft TEXT", "only if a rule or memory says so", "spilled;")
	if strings.Index(prompt, automated) > strings.Index(prompt, payload[:len("GitHub review request")]) {
		t.Fatalf("policy appears after the untrusted data: %s", prompt)
	}
	worker := sp.deliveryPrompt("subscribed-worker", bin, []*Trigger{hook}, larkDelivery{}, false, 120)
	mustInclude(t, worker, automated, "external reference material", "existing authorization and confirmation", "spilled;")
	if strings.Contains(worker, "reply --inbox") {
		t.Fatal("GitHub subscriber received a Router-only reply command")
	}
	manual := &Trigger{ID: "t2", Source: "chat", Thread: mainThread, From: "you", Text: "Review this change.\n" + payload}
	prompt = sp.deliveryPrompt(routerName, bin, []*Trigger{manual}, larkDelivery{}, false, 120)
	if strings.Contains(prompt, automated) || strings.Contains(prompt, "candidate") {
		t.Fatalf("explicit human request was treated as an automatic webhook: %s", prompt)
	}
}

func TestSuperDeliveryContextHintLines(t *testing.T) {
	const bin = "/opt/test tools/duomu"
	quotedBin := shellQuote(bin)
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Date(2026, 12, 26, 1, 30, 0, 0, time.Local)

	hasMoreLine := func(id string) string {
		return fmt.Sprintf("  （以上为近期上文；需查更早记录运行：`%s context --re %s`）\n", quotedBin, id)
	}
	unavailLine := func(id string) string {
		return fmt.Sprintf("  （未能自动拉取近期上文；可稍后运行：`%s context --re %s`）\n", quotedBin, id)
	}

	t.Run("has_more_short_and_spilled", func(t *testing.T) {
		shortTr := &Trigger{
			ID:             "t10",
			Source:         "ext:larkx",
			Thread:         "ext:larkx:c1",
			At:             now,
			Text:           "[飞书 · 群 · 你 01:30] 查一下",
			ContextHasMore: true,
		}
		got := sp.deliveryPrompt(routerName, bin, []*Trigger{shortTr}, larkDelivery{}, false, 120)
		if strings.Count(got, hasMoreLine("t10")) != 1 {
			t.Fatalf("expected exactly 1 has_more hint line, got:\n%s", got)
		}
		if strings.Contains(got, "未能自动拉取近期上文") {
			t.Fatalf("unexpected unavailable hint when ContextHasMore=true:\n%s", got)
		}

		spilledTr := &Trigger{
			ID:             "t11",
			Source:         "ext:larkx",
			Thread:         "ext:larkx:c1",
			At:             now,
			Text:           strings.Repeat("文", deliveryTextLimit+50) + "消息结尾",
			ContextHasMore: true,
		}
		gotSpilled := sp.deliveryPrompt(routerName, bin, []*Trigger{spilledTr}, larkDelivery{}, false, 120)
		spillMark := fmt.Sprintf("[spilled; run `%s show t11`]", quotedBin)
		mustInclude(t, gotSpilled, spillMark, hasMoreLine("t11"))
		if strings.Contains(gotSpilled, "消息结尾") {
			t.Fatalf("expected long body to spill:\n%s", gotSpilled)
		}
		if strings.Index(gotSpilled, hasMoreLine("t11")) <= strings.Index(gotSpilled, spillMark) {
			t.Fatalf("expected context hint after spilled truncation marker:\n%s", gotSpilled)
		}
	})

	t.Run("unavailable_short_and_spilled", func(t *testing.T) {
		shortTr := &Trigger{
			ID:                 "t12",
			Source:             "ext:larkx",
			Thread:             "ext:larkx:c1",
			At:                 now,
			Text:               "[飞书 · 群 · 你 01:30] 查一下",
			ContextUnavailable: true,
		}
		got := sp.deliveryPrompt(routerName, bin, []*Trigger{shortTr}, larkDelivery{}, false, 120)
		if strings.Count(got, unavailLine("t12")) != 1 {
			t.Fatalf("expected exactly 1 unavailable hint line, got:\n%s", got)
		}
		if strings.Contains(got, "以上为近期上文") {
			t.Fatalf("unexpected has_more hint when only ContextUnavailable=true:\n%s", got)
		}

		spilledTr := &Trigger{
			ID:                 "t13",
			Source:             "ext:larkx",
			Thread:             "ext:larkx:c1",
			At:                 now,
			Text:               strings.Repeat("文", deliveryTextLimit+50) + "消息结尾",
			ContextUnavailable: true,
		}
		gotSpilled := sp.deliveryPrompt(routerName, bin, []*Trigger{spilledTr}, larkDelivery{}, false, 120)
		spillMark := fmt.Sprintf("[spilled; run `%s show t13`]", quotedBin)
		mustInclude(t, gotSpilled, spillMark, unavailLine("t13"))
		if strings.Contains(gotSpilled, "消息结尾") {
			t.Fatalf("expected long body to spill:\n%s", gotSpilled)
		}
		if strings.Index(gotSpilled, unavailLine("t13")) <= strings.Index(gotSpilled, spillMark) {
			t.Fatalf("expected unavailable hint after spilled truncation marker:\n%s", gotSpilled)
		}
	})

	t.Run("both_true_prefers_has_more_single_line", func(t *testing.T) {
		tr := &Trigger{
			ID:                 "t14",
			Source:             "ext:larkx",
			Thread:             "ext:larkx:c1",
			At:                 now,
			Text:               "hello",
			ContextHasMore:     true,
			ContextUnavailable: true,
		}
		got := sp.deliveryPrompt(routerName, bin, []*Trigger{tr}, larkDelivery{}, false, 120)
		if strings.Count(got, hasMoreLine("t14")) != 1 || strings.Contains(got, "未能自动拉取近期上文") {
			t.Fatalf("expected only has_more hint line when both flags set:\n%s", got)
		}
	})

	t.Run("both_false_appends_zero_lines", func(t *testing.T) {
		tr := &Trigger{
			ID:     "t15",
			Source: "ext:larkx",
			Thread: "ext:larkx:c1",
			At:     now,
			Text:   "[飞书 · 私聊 · 你 01:30] 简短请求",
		}
		got := sp.deliveryPrompt(routerName, bin, []*Trigger{tr}, larkDelivery{}, false, 120)
		for _, forbidden := range []string{"以上为近期上文", "未能自动拉取近期上文", "context --re"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("unexpected context hint %q when both flags false:\n%s", forbidden, got)
			}
		}
	})
}

func mustInclude(t *testing.T, text string, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if !strings.Contains(text, phrase) {
			t.Errorf("missing %q in %s", phrase, text)
		}
	}
}
