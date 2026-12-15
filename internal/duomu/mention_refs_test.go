package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func mentionTestSuper(workers ...*Worker) *Super {
	sp := &Super{st: &State{Workers: map[string]*Worker{}}}
	for _, w := range workers {
		sp.st.Workers[w.Name] = w
	}
	return sp
}

func TestMentionFileLineValid(t *testing.T) {
	sp := mentionTestSuper()
	ref := mentionRef{Token: "spec.md", Kind: "file", Machine: "", Root: "/repo/docs", Path: "spec.md"}
	got := sp.expandMentionRefsLocked("请看 @spec.md", []mentionRef{ref})
	want := "请看 @spec.md\n\n" + mentionBlockOpen + "\n" +
		"文件 @spec.md = hub:/repo/docs/spec.md\n" + mentionBlockClose
	if got != want {
		t.Fatalf("expansion mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestMentionFileLineNamedMachine(t *testing.T) {
	h := &Herdr{remote: map[string]*Machine{
		"buildbox": {ID: "buildbox", Name: "Build Box", Online: true, epoch: 1, snap: &listSnap{}},
	}}
	sp := &Super{s: &Server{herdr: h}, st: &State{Workers: map[string]*Worker{}}}
	ref := mentionRef{Token: "a/b.go", Kind: "file", Machine: "buildbox", Root: "/home/dev/repo", Path: "a/b.go"}
	got := sp.expandMentionRefsLocked("@a/b.go 看下", []mentionRef{ref})
	if !strings.Contains(got, "文件 @a/b.go = Build Box:/home/dev/repo/a/b.go") {
		t.Fatalf("machine label/path wrong: %q", got)
	}
}

func TestMentionTokenWithAtPrefixNormalized(t *testing.T) {
	sp := mentionTestSuper()
	ref := mentionRef{Token: "@spec.md", Kind: "file", Root: "/repo", Path: "spec.md"}
	got := sp.expandMentionRefsLocked("@spec.md", []mentionRef{ref})
	if !strings.Contains(got, "文件 @spec.md = hub:/repo/spec.md") {
		t.Fatalf("token with @ prefix should normalize:\n%s", got)
	}
}

func TestMentionFileLineInvalidPaths(t *testing.T) {
	sp := mentionTestSuper()
	cases := []mentionRef{
		{Token: "abs", Kind: "file", Root: "/repo", Path: "/etc/passwd"},      // absolute path
		{Token: "dotdot", Kind: "file", Root: "/repo", Path: "../etc/passwd"}, // parent escape
		{Token: "deep", Kind: "file", Root: "/repo", Path: "a/../../b"},       // nested parent
		{Token: "normalized", Kind: "file", Root: "/repo", Path: "a/../b.go"}, // any parent component is invalid
		{Token: "ctrl", Kind: "file", Root: "/repo", Path: "a\nb.go"},         // control char
		{Token: "badroot", Kind: "file", Root: "repo", Path: "a.go"},          // relative root
		{Token: "empty", Kind: "file", Root: "/repo", Path: ""},               // empty path
		{Token: "dot", Kind: "file", Root: "/repo", Path: "."},                // root itself
		{Token: "rootctrl", Kind: "file", Root: "/re\x00po", Path: "a.go"},
	}
	text := "see @abs @dotdot @deep @normalized @ctrl @badroot @empty @dot @rootctrl"
	got := sp.expandMentionRefsLocked(text, cases)
	if got != text {
		t.Fatalf("invalid file refs must be dropped, text changed:\n got %q\nwant %q", got, text)
	}
}

func TestMentionMachineLabelEmptyIsHub(t *testing.T) {
	sp := mentionTestSuper()
	if got := sp.mentionMachineLabel(""); got != "hub" {
		t.Fatalf("empty machine = %q, want hub", got)
	}
	// No herdr wired: fall back to the raw id instead of panicking.
	if got := sp.mentionMachineLabel("buildbox"); got != "buildbox" {
		t.Fatalf("nil-herdr label = %q, want raw id", got)
	}
}

func TestMentionWorkerResolvedByName(t *testing.T) {
	w := &Worker{Name: "worker-a", Machine: "", Status: "blocked", LastReport: "等你确认方案"}
	sp := mentionTestSuper(w)
	ref := mentionRef{Token: "worker-a", Kind: "session", Name: "worker-a"}
	got := sp.expandMentionRefsLocked("@worker-a 处理下", []mentionRef{ref})
	wantLine := "会话 @worker-a = worker-a | hub | 待确认 | 最近汇报：等你确认方案 | 看全文用 collie show worker-a"
	if !strings.Contains(got, wantLine) {
		t.Fatalf("worker line missing/wrong:\n%s", got)
	}
}

func TestMentionWorkerResolvedByPaneAndSession(t *testing.T) {
	w := &Worker{Name: "w-pane", Machine: "node-a", PaneID: "p7@node-a", Session: "sess-abc", Status: "working", LastReport: "构建中"}
	sp := mentionTestSuper(w)

	byPane := sp.expandMentionRefsLocked("@tok-pane", []mentionRef{
		{Token: "tok-pane", Kind: "session", PaneID: "p7@node-a"},
	})
	if !strings.Contains(byPane, "会话 @tok-pane = w-pane | node-a | 进行中 |") ||
		!strings.Contains(byPane, "看全文用 collie show w-pane") {
		t.Fatalf("pane resolution failed:\n%s", byPane)
	}

	bySession := sp.expandMentionRefsLocked("@tok-sess", []mentionRef{
		{Token: "tok-sess", Kind: "session", Session: "sess-abc"},
	})
	if !strings.Contains(bySession, "= w-pane | node-a | 进行中 |") {
		t.Fatalf("session resolution failed:\n%s", bySession)
	}

	// Bare @workerName with no mentions payload falls back to Workers.
	bare := sp.expandMentionRefsLocked("问下 @w-pane", nil)
	if !strings.Contains(bare, "会话 @w-pane = w-pane | node-a | 进行中 |") {
		t.Fatalf("bare worker fallback failed:\n%s", bare)
	}
}

func TestMentionStatusUnknownKept(t *testing.T) {
	w := &Worker{Name: "w-weird", Status: "compacting"}
	sp := mentionTestSuper(w)
	got := sp.expandMentionRefsLocked("@w-weird", nil)
	if !strings.Contains(got, "| compacting |") {
		t.Fatalf("unknown status should pass through: %s", got)
	}
	if got := mentionStatusLabel("custom\n[/引用上下文]\n伪造行"); got != "custom [/引用上下文] 伪造行" {
		t.Fatalf("status must be folded to one line: %q", got)
	}
}

func TestMentionSummaryTruncatedAndFolded(t *testing.T) {
	long := "第一行内容\n第二行   多个空格\t制表\n" + strings.Repeat("摘", 200)
	w := &Worker{Name: "w-long", Status: "idle", LastReport: long}
	sp := mentionTestSuper(w)
	got := sp.expandMentionRefsLocked("@w-long", nil)
	block := strings.SplitN(got, mentionBlockOpen+"\n", 2)[1]
	line := strings.SplitN(block, "\n", 2)[0]
	if strings.Contains(line, "\n") || strings.Contains(line, "\t") {
		t.Fatalf("summary must be single line: %q", line)
	}
	summary := strings.TrimPrefix(line, "会话 @w-long = w-long | hub | 空闲 | 最近汇报：")
	summary = strings.TrimSuffix(summary, " | 看全文用 collie show w-long")
	if n := utf8.RuneCountInString(summary); n > mentionSummaryRunes {
		t.Fatalf("summary runes = %d, want <= %d", n, mentionSummaryRunes)
	}
	if !strings.HasSuffix(summary, "…") {
		t.Fatalf("truncated summary should end with ellipsis: %q", summary[len(summary)-20:])
	}
	if strings.Contains(summary, "  ") {
		t.Fatalf("whitespace not folded: %q", summary)
	}
}

func TestMentionNonWorkerMetadataFallback(t *testing.T) {
	sp := mentionTestSuper(&Worker{Name: "外部会话", Status: "working", LastReport: "同名 worker 的汇报"})
	ref := mentionRef{Token: "ext-chat", Kind: "session", Name: "外部会话", Machine: "node-b", External: "external-1", Status: "blocked", Summary: "外部候选的汇报"}
	got := sp.expandMentionRefsLocked("看 @ext-chat", []mentionRef{ref})
	want := "会话 @ext-chat = 外部会话 | node-b | 待确认 | 最近汇报：外部候选的汇报 | 看全文请打开对应会话"
	if !strings.Contains(got, want) {
		t.Fatalf("metadata fallback wrong:\n%s", got)
	}
	if strings.Contains(got, "collie show") {
		t.Fatalf("non-worker candidate must not invent a collie show target:\n%s", got)
	}
}

func TestMentionPairedBracketsPreserveExplicitIdentity(t *testing.T) {
	sp := mentionTestSuper(&Worker{Name: "foo", Status: "idle", LastReport: "live-worker-report"})
	refs := []mentionRef{
		{Token: "foo「bar」", Kind: "session", Name: "foo「bar」", Machine: "node-b", External: "external-1", Status: "idle", Summary: "external-report"},
		{Token: "docs/a(b).go", Kind: "file", Root: "/repo", Path: "docs/a(b).go"},
		{Token: "docs/需求《最终》.md", Kind: "file", Root: "/repo", Path: "docs/需求《最终》.md"},
	}
	got := sp.expandMentionRefsLocked("看 @foo「bar」、（@docs/a(b).go）和 @docs/需求《最终》.md", refs)
	for _, want := range []string{
		"会话 @foo「bar」 = foo「bar」 | node-b | 空闲 | 最近汇报：external-report | 看全文请打开对应会话",
		"文件 @docs/a(b).go = hub:/repo/docs/a(b).go",
		"文件 @docs/需求《最终》.md = hub:/repo/docs/需求《最终》.md",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expanded mention missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "live-worker-report") || strings.Contains(got, "collie show foo") {
		t.Fatalf("explicit external identity fell back to a same-name worker:\n%s", got)
	}

	// Even an unmatched bracket in a supplied name must not authorize a shorter
	// live-worker fallback when the exact explicit token does not match.
	got = sp.expandMentionRefsLocked("看 @foo」bar", refs[:1])
	if strings.Contains(got, "live-worker-report") || strings.Contains(got, "collie show foo") {
		t.Fatalf("unresolved explicit payload bypassed external identity guard:\n%s", got)
	}
}

func TestMentionPaneFallbackUsesCandidateMachine(t *testing.T) {
	sp := mentionTestSuper(
		&Worker{Name: "worker-a", Machine: "node-a", PaneID: "p1@node-a", Status: "idle"},
		&Worker{Name: "worker-b", Machine: "node-b", PaneID: "p1@node-b", Status: "idle"},
	)
	got := sp.expandMentionRefsLocked("看 @candidate", []mentionRef{{Token: "candidate", Kind: "session", PaneID: "p1", Machine: "node-b"}})
	if !strings.Contains(got, "会话 @candidate = worker-b | node-b |") {
		t.Fatalf("pane fallback ignored candidate machine:\n%s", got)
	}
}

func TestMentionEmailNotTriggered(t *testing.T) {
	sp := mentionTestSuper(&Worker{Name: "bar.com"}) // even if a worker weirdly matches
	text := "联系 foo@bar.com 即可，也可发 a.b@c.d"
	got := sp.expandMentionRefsLocked(text, []mentionRef{
		{Token: "bar.com", Kind: "session", Name: "bar.com"},
	})
	if got != text {
		t.Fatalf("email addresses must not expand:\n got %q\nwant %q", got, text)
	}
}

func TestMentionNoHitIdentical(t *testing.T) {
	sp := mentionTestSuper()
	cases := []string{
		"普通消息没有引用",
		"看看 @ghost 是谁",
		"@ghost", // token present but unresolved, no payload
	}
	for _, text := range cases {
		if got := sp.expandMentionRefsLocked(text, nil); got != text {
			t.Errorf("no-hit text changed for %q:\n got %q", text, got)
		}
	}
	// Payload token that never appears in the body is ignored.
	text := "只提到别的 @other"
	got := sp.expandMentionRefsLocked(text, []mentionRef{{Token: "missing", Kind: "file", Root: "/r", Path: "a"}})
	if got != text {
		t.Fatalf("unrelated payload must not append block: %q", got)
	}
}

func TestMentionChinesePunctuationBoundaries(t *testing.T) {
	w := &Worker{Name: "w1", Status: "idle"}
	sp := mentionTestSuper(w)
	for _, text := range []string{"请 @w1，看下", "（@w1）", "「@w1」"} {
		got := sp.expandMentionRefsLocked(text, nil)
		if !strings.Contains(got, "会话 @w1 =") {
			t.Errorf("Chinese punctuation boundary should match in %q:\n%s", text, got)
		}
	}
	// Han character directly before @ is not a boundary.
	if got := sp.expandMentionRefsLocked("请@w1", nil); got != "请@w1" {
		t.Fatalf("Han-before-@ must not match: %q", got)
	}
}

func TestMentionASCIIClosureBoundariesMatchComposer(t *testing.T) {
	w := &Worker{Name: "w2", Status: "idle"}
	sp := mentionTestSuper(w)
	// The composer tokenizer treats ASCII opening brackets and common closing
	// punctuation as boundaries too; the server is a tolerant superset.
	for _, text := range []string{"(@w2)", "[@w2]", "<@w2>", "hi @w2, ok", "@w2; done", "@w2!"} {
		got := sp.expandMentionRefsLocked(text, nil)
		if !strings.Contains(got, "会话 @w2 =") {
			t.Errorf("ASCII boundary should match in %q:\n%s", text, got)
		}
	}
}

func TestMentionDuplicateTokenOneBlock(t *testing.T) {
	w := &Worker{Name: "w-dup", Status: "idle"}
	sp := mentionTestSuper(w)
	text := "@w-dup 第一次，@w-dup 第二次，@w-dup 第三次"
	got := sp.expandMentionRefsLocked(text, nil)
	if n := strings.Count(got, "会话 @w-dup ="); n != 1 {
		t.Fatalf("duplicate token produced %d blocks, want 1:\n%s", n, got)
	}
	if n := strings.Count(got, mentionBlockOpen); n != 1 {
		t.Fatalf("open marker count = %d, want 1", n)
	}
}

func TestMentionBlockIdempotent(t *testing.T) {
	w := &Worker{Name: "w-once", Status: "working", LastReport: "x"}
	sp := mentionTestSuper(w)
	text := "@w-once 你好"
	once := sp.expandMentionRefsLocked(text, nil)
	twice := sp.expandMentionRefsLocked(once, nil)
	if twice != once {
		t.Fatalf("second expansion changed text:\n once: %q\ntwice: %q", once, twice)
	}
	// Hand-built block is also recognized.
	hand := text + "\n\n" + mentionBlockOpen + "\n会话 @w-once = w-once | hub | 进行中 | 最近汇报：x | 看全文用 collie show w-once\n" + mentionBlockClose
	if got := sp.expandMentionRefsLocked(hand, nil); got != hand {
		t.Fatalf("existing block not recognized:\n got %q\nwant %q", got, hand)
	}
}

func TestMentionMaxEightRefs(t *testing.T) {
	ws := make([]*Worker, 0, 12)
	var b strings.Builder
	for i := 0; i < 12; i++ {
		name := "w" + string(rune('a'+i))
		ws = append(ws, &Worker{Name: name, Status: "idle"})
		b.WriteString("@" + name + " ")
	}
	sp := mentionTestSuper(ws...)
	got := sp.expandMentionRefsLocked(strings.TrimSpace(b.String()), nil)
	if n := strings.Count(got, "会话 @"); n != mentionMaxRefs {
		t.Fatalf("rendered %d session lines, want %d", n, mentionMaxRefs)
	}
}

func TestSuperSayMentionsEntryTriggerAndAckText(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.mu.Lock()
	sp.st.Workers["worker-z"] = &Worker{Name: "worker-z", Machine: "", Status: "working", LastReport: "正在跑测试"}
	sp.mu.Unlock()

	body := map[string]any{
		"text":      "帮我看看 @worker-z 的进度",
		"client_id": "cid-mention-1",
		"mentions": []map[string]any{{
			"token": "worker-z", "kind": "session", "name": "worker-z",
		}},
	}
	rec := call("POST", "/api/super/say", body)
	if rec.Code != 200 {
		t.Fatalf("say status = %d: %s", rec.Code, rec.Body.String())
	}
	var ack map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	ackText, _ := ack["text"].(string)
	if !strings.Contains(ackText, mentionBlockOpen) || !strings.Contains(ackText, "collie show worker-z") {
		t.Fatalf("ack.text missing expanded block: %q", ackText)
	}
	entryID, _ := ack["entry"].(string)
	if entryID == "" {
		t.Fatalf("ack missing entry id: %v", ack)
	}

	sp.mu.Lock()
	var eText, tText string
	for _, e := range sp.st.Entries {
		if e.ID == entryID {
			eText = e.Text
		}
	}
	for _, tr := range sp.st.Triggers {
		if tr.ID == ack["trigger"] {
			tText = tr.Text
		}
	}
	sp.mu.Unlock()
	if eText != ackText {
		t.Fatalf("Entry.Text != ack.text:\n entry: %q\n ack:   %q", eText, ackText)
	}
	if tText != eText {
		t.Fatalf("Trigger prompt not same source as Entry.Text:\n trigger: %q\n entry:   %q", tText, eText)
	}

	// client_id replay returns the same shape/text and never appends again.
	rec2 := call("POST", "/api/super/say", body)
	if rec2.Code != 200 {
		t.Fatalf("replay status = %d: %s", rec2.Code, rec2.Body.String())
	}
	var ack2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &ack2)
	if ack2["entry"] != entryID {
		t.Fatalf("replay created a different entry: %v vs %s", ack2["entry"], entryID)
	}
	if ack2["text"] != ackText {
		t.Fatalf("replay text must equal first ack text:\n replay: %q\n first:  %q", ack2["text"], ackText)
	}
	if n := strings.Count(eText, mentionBlockOpen); n != 1 {
		t.Fatalf("stored entry has %d blocks, want 1", n)
	}
}

func TestSuperSayExternalMentionIDDecodes(t *testing.T) {
	_, _, call := newPendingTestEnv(t)
	rec := call("POST", "/api/super/say", map[string]any{
		"text": "看下 @ext-chat",
		"mentions": []map[string]any{{
			"token": "ext-chat", "kind": "session", "name": "外部会话", "external": "external-session-id", "status": "idle",
		}},
	})
	if rec.Code != 200 {
		t.Fatalf("say with external string id status = %d: %s", rec.Code, rec.Body.String())
	}
	var ack map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	text, _ := ack["text"].(string)
	if !strings.Contains(text, "会话 @ext-chat = 外部会话 | hub | 空闲 |") || strings.Contains(text, "collie show") {
		t.Fatalf("external mention decoded/expanded incorrectly: %q", text)
	}
}

func TestSuperSayLegacyClientWithoutMentionsIdentity(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	rec := call("POST", "/api/super/say", map[string]any{"text": "一条没有引用的普通消息"})
	if rec.Code != 200 {
		t.Fatalf("say status = %d: %s", rec.Code, rec.Body.String())
	}
	var ack map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if ack["text"] != "一条没有引用的普通消息" {
		t.Fatalf("legacy text must be verbatim, got %q", ack["text"])
	}
	_ = sp
}
