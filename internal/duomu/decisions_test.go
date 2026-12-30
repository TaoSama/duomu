package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const testDialog = "╭────╮\n│ Bash command\n│   git push origin main\n│ Do you want to proceed?\n│ ❯ 1. Yes\n│   2. No, and tell Claude what to do differently (esc)\n╰────╯"

// flushTestNotifications waits for the outbound workers before a test
// inspects recorded requests or tears down its transport.
func flushTestNotifications(sp *Super) {
	sp.sendNotifications()
	sp.notifications.wg.Wait()
}

// webhookSink records what the hub posts to its notification webhook.
func webhookSink(t *testing.T) (url string, got func() []string) {
	t.Helper()
	ch := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- string(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		var out []string
		for {
			select {
			case s := <-ch:
				out = append(out, s)
			default:
				return out
			}
		}
	}
}

func decisionTestSuper(t *testing.T) (*Super, *fakeHerdr, *Worker, func() []string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	// These fixtures exercise human decisions unless a test enables automation.
	sp.st.Settings.AutoApproveCommand = false
	pane := f.add("w1", "readme", "collie-readme", "claude", "/")
	f.panes[pane].screen, f.panes[pane].status = testDialog, "blocked"
	hook, got := webhookSink(t)
	sp.s.publicURLs = []string{"https://c.example"}
	sp.st.Settings.NotifyWebhook = hook
	sp.seenAt = time.Now().Add(-5 * time.Minute)
	w := &Worker{Name: "collie-readme", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.st.Workers[w.Name] = w
	return sp, f, w, got
}

func decide(t *testing.T, sp *Super, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	sp.s.superDecide(rec, httptest.NewRequest("POST", "/api/super/decide", bytes.NewReader(b)))
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func decisionOf(t *testing.T, sp *Super, q string) Decision {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superDecision(rec, httptest.NewRequest("GET", "/api/super/decision?"+q, nil))
	var d Decision
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
		t.Fatalf("decision %s: %d %s", q, rec.Code, rec.Body)
	}
	return d
}

func TestDialogDecisionNotifiesOnceAndLinks(t *testing.T) {
	sp, _, w, got := decisionTestSuper(t)
	ctx := context.Background()
	sp.workerSettled(ctx, w, true)
	e := sp.st.Entries[len(sp.st.Entries)-1]
	if e.Ask == nil || e.Ask.Pane != w.PaneID || len(e.Ask.Choices) != 2 {
		t.Fatalf("no dialog decision recorded: %+v", e)
	}
	if len(sp.notifyBuf) != 1 {
		t.Fatalf("expected one pending notice, got %d", len(sp.notifyBuf))
	}
	p := noticeNote(sp.notifyBuf[0])
	if p == nil || p.Answer["id"] != e.ID || p.Answer["pane"] != w.PaneID || p.Answer["sig"] != e.Ask.Sig {
		t.Fatalf("notification doesn't carry the displayed dialog: %+v", p)
	}
	flushTestNotifications(sp)
	sent := got()
	if len(sent) != 1 {
		t.Fatalf("want one webhook post, got %d", len(sent))
	}
	var body struct {
		Text string `json:"text"`
		Link string `json:"link"`
	}
	json.Unmarshal([]byte(sent[0]), &body)
	if want := "https://c.example/#/d/" + e.ID; body.Link != want || !strings.Contains(body.Text, want) {
		t.Errorf("link = %q, text %q; want %s", body.Link, body.Text, want)
	}
	if !strings.Contains(body.Text, "collie-readme 需要你选：Yes / No, and tell Claude what") {
		t.Errorf("text doesn't say whose it is and what it needs: %q", body.Text)
	}
	if strings.Contains(body.Text, "git push") || strings.Contains(body.Text, "Bash command") {
		t.Errorf("the screen leaked into the notification: %q", body.Text)
	}

	// The same dialog showing again is the same decision: no new line, no second push.
	n := len(sp.st.Entries)
	sp.mu.Lock()
	sp.settleAskLocked(w.PaneID, "", "") // a status flicker
	sp.mu.Unlock()
	sp.workerSettled(ctx, w, true)
	sp.notifyAt = time.Time{}
	flushTestNotifications(sp)
	if len(sp.st.Entries) != n || len(got()) != 0 {
		t.Fatalf("pushed the same decision again (%d → %d entries)", n, len(sp.st.Entries))
	}
	if d := decisionOf(t, sp, "id="+e.ID); d.Status != "open" || d.Kind != "dialog" || d.Task != "collie-readme" {
		t.Fatalf("reopened decision: %+v", d)
	}
}

func TestDecideDialogFromNotification(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	sp.workerSettled(context.Background(), w, true)
	id := sp.st.Entries[len(sp.st.Entries)-1].ID

	if code, _ := decide(t, sp, map[string]any{"id": id, "choice": "Maybe"}); code != 409 {
		t.Errorf("a choice the dialog doesn't have: %d", code)
	}
	// Another dialog took its place: the button for the old one must not answer it.
	f.panes[w.PaneID].screen = strings.Replace(testDialog, "git push origin main", "rm -rf build", 1)
	f.panes[w.PaneID].screen = strings.Replace(f.panes[w.PaneID].screen, "Bash command", "Bash command (destructive)", 1)
	if code, _ := decide(t, sp, map[string]any{"id": id, "choice": "Yes"}); code != 409 {
		t.Errorf("answered a different dialog: %d", code)
	}
	f.panes[w.PaneID].screen = testDialog
	if code, out := decide(t, sp, map[string]any{"id": id, "choice": "Yes"}); code != 200 || out["picked"] != "Yes" {
		t.Fatalf("decide = %d %v", code, out)
	}
	d := decisionOf(t, sp, "id="+id)
	if d.Status != "done" || d.Answer == nil || d.Answer.Choice != "Yes" || d.Answer.By != "你" {
		t.Fatalf("after deciding: %+v %+v", d, d.Answer)
	}
	if d2 := decisionOf(t, sp, "pane="+w.PaneID); d2.ID != id {
		t.Errorf("by pane: %+v", d2)
	}
	if code, _ := decide(t, sp, map[string]any{"id": id, "choice": "Yes"}); code != 409 {
		t.Errorf("a settled decision answered twice: %d", code)
	}
}

func TestDecisionSettledBeforeSendingIsDropped(t *testing.T) {
	sp, _, w, got := decisionTestSuper(t)
	sp.notifyAt = time.Now() // the last batch just went: this one waits
	sp.workerSettled(context.Background(), w, true)
	sp.mu.Lock()
	sp.settleAskLocked(w.PaneID, "Yes", "Collie") // collie answer, within the 20 s
	sp.mu.Unlock()
	sp.notifyAt = time.Time{}
	flushTestNotifications(sp)
	if s := got(); len(s) != 0 {
		t.Fatalf("pushed a decision Collie already answered: %v", s)
	}
	d := decisionOf(t, sp, "pane="+w.PaneID)
	if d.Status != "done" || d.Answer.By != "Collie" || d.Answer.Choice != "Yes" {
		t.Fatalf("%+v %+v", d, d.Answer)
	}
	// The page then says what it clicked: an answer already known stays.
	sp.mu.Lock()
	sp.settleAskLocked(w.PaneID, "No", "你")
	sp.mu.Unlock()
	if d := decisionOf(t, sp, "pane="+w.PaneID); d.Answer.Choice != "Yes" {
		t.Errorf("a known answer was overwritten: %+v", d.Answer)
	}
}

func TestNotificationOptionKeepsCanonicalLabel(t *testing.T) {
	sp, _, _, _ := decisionTestSuper(t)
	e, _ := sp.Reply(mainThread, "要继续吗？", "", []string{"Continue"})
	if code, out := decide(t, sp, map[string]any{"id": e.ID, "choice": "continue"}); code != 200 || out["picked"] != "Continue" {
		t.Fatalf("decide: %d %v", code, out)
	}
	if d := decisionOf(t, sp, "id="+e.ID); d.Status != decisionDone || d.Answer == nil || d.Answer.Choice != "Continue" {
		t.Fatalf("notification choice did not settle decision: %+v", d)
	}
}

func TestEntryDecisions(t *testing.T) {
	sp, _, _, got := decisionTestSuper(t)
	qe, _ := sp.Reply(mainThread, "README 里的授权怎么写？", "", []string{"授权一并配置", "由其他 worker 配置"})
	check, _ := sp.Reply(mainThread, "部署完了，看一眼线上", "", nil, true)
	q := qe.ID

	flushTestNotifications(sp)
	sent := strings.Join(got(), "\n")
	if !strings.Contains(sent, "Duomu 需要你选：授权一并配置 / 由其他 worker 配置") || !strings.Contains(sent, "#/d/"+q) {
		t.Errorf("options notice: %s", sent)
	}

	if d := decisionOf(t, sp, "id="+q); d.Kind != "options" || d.Status != "open" {
		t.Fatalf("%+v", d)
	}
	if code, _ := decide(t, sp, map[string]any{"id": q, "choice": "随便"}); code != 400 {
		t.Errorf("an option it doesn't offer: %d", code)
	}
	if code, _ := decide(t, sp, map[string]any{"id": q, "choice": "授权一并配置"}); code != 200 {
		t.Fatalf("decide option: %d", code)
	}
	d := decisionOf(t, sp, "id="+q)
	if d.Status != "done" || d.Answer == nil || d.Answer.Choice != "授权一并配置" {
		t.Fatalf("answered option: %+v %+v", d, d.Answer)
	}
	if code, out := decide(t, sp, map[string]any{"id": check.ID}); code != 200 || out["ok"] != true {
		t.Fatalf("check: %d %v", code, out)
	}
	if d := decisionOf(t, sp, "id="+check.ID); d.Kind != "check" || d.Status != "done" || !d.Answer.Dismissed {
		t.Fatalf("check after: %+v %+v", d, d.Answer)
	}
}

// A dialog answered from its card on the page: the page names the choice,
// the hub counts it answered only once the dialog is gone.
func TestPageNamesTheChoiceItClicked(t *testing.T) {
	sp, _, w, _ := decisionTestSuper(t)
	sp.workerSettled(context.Background(), w, true)
	body, _ := json.Marshal(map[string]string{"pane": w.PaneID, "choice": "No,  and tell Claude what to do differently (esc)"})
	sp.s.superDecided(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/super/decided", bytes.NewReader(body)))
	if d := decisionOf(t, sp, "pane="+w.PaneID); d.Status != "open" {
		t.Fatalf("settled before the dialog went away: %+v", d)
	}
	sp.mu.Lock()
	sp.settleAskLocked(w.PaneID, "", "") // the tick sees it leave "blocked"
	sp.mu.Unlock()
	d := decisionOf(t, sp, "pane="+w.PaneID)
	if d.Status != "done" || d.Answer.By != "你" || d.Answer.Choice != "No, and tell Claude what to do differently (esc)" {
		t.Fatalf("%+v %+v", d, d.Answer)
	}
}

// Collie stuck on a confirm while dreaming still notifies; it is not a
// decision the page can open, so it links to the chat as before.
func TestDreamBlockedStillNotifies(t *testing.T) {
	sp, _, _, got := decisionTestSuper(t)
	sp.mu.Lock()
	sp.addEntryLocked("event", mainThread, "Collie 整理记忆时停在一个确认上，点这里看看", dreamName, "blocked")
	sp.mu.Unlock()
	flushTestNotifications(sp)
	sent := strings.Join(got(), "\n")
	if !strings.Contains(sent, "整理记忆时停在一个确认上") || strings.Contains(sent, "#/d/") {
		t.Fatalf("dream notice: %q", sent)
	}
}

// Every device draws the same pending list: once one of them settles an item,
// the others stop listing it and a late answer is refused. Handing the item to
// Duomu is only a message, so it stays open everywhere.
func TestWorkbenchAnswerSettlesOnEveryDevice(t *testing.T) {
	say, dismiss, decide := "/api/super/say", "/api/super/dismiss", "/api/super/decide"
	cases := []struct {
		name  string
		opts  []string
		check bool
		path  string
		body  func(id string) map[string]any
		open  bool
	}{
		{name: "pick", opts: []string{"灰度", "全量"}, path: say, body: func(id string) map[string]any {
			return map[string]any{"text": "灰度", "re": id, "pick": true}
		}},
		{name: "ignore", opts: []string{"灰度", "全量"}, path: dismiss, body: func(id string) map[string]any { return map[string]any{"id": id} }},
		{name: "ack", check: true, path: dismiss, body: func(id string) map[string]any { return map[string]any{"id": id} }},
		{name: "hand over", opts: []string{"灰度", "全量"}, open: true, path: say, body: func(id string) map[string]any {
			return map[string]any{"text": "请接手工作台事项「选部署方式」（待确认 " + id + "）。\n\n请给建议"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			e, problem := sp.Reply(mainThread, "选部署方式", "", tc.opts, tc.check)
			if problem != "" {
				t.Fatal(problem)
			}
			if got := pendingIDs(t, call); !slices.Equal(got, []string{e.ID}) {
				t.Fatalf("pending before = %v", got)
			}
			if rec := call(http.MethodPost, tc.path, tc.body(e.ID)); rec.Code != http.StatusOK {
				t.Fatalf("first device = %d: %s", rec.Code, rec.Body)
			}
			want, code := []string{}, http.StatusConflict
			if tc.open {
				want, code = []string{e.ID}, http.StatusOK
			}
			if got := pendingIDs(t, call); !slices.Equal(got, want) {
				t.Fatalf("second device lists %v, want %v", got, want)
			}
			late := map[string]any{"id": e.ID}
			if !tc.check {
				late["choice"] = "全量"
			}
			if rec := call(http.MethodPost, decide, late); rec.Code != code {
				t.Fatalf("second device answers = %d, want %d: %s", rec.Code, code, rec.Body)
			}
		})
	}
}

const dialogRule = "────────────────────────"

// longDialog is testDialog under a rule, with lines echoed after the command.
func longDialog(command string, lines int) string {
	body := "│   " + command + "\n" + strings.Repeat("│   echo ok\n", lines)
	return strings.Replace(strings.Replace(testDialog, "╭────╮", dialogRule, 1), "│   git push origin main\n", body, 1)
}

func readAsk(t *testing.T, sp *Super, pane string) (sig string, a Approval) {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/panes/"+pane+"/ask", nil)
	req.SetPathValue("id", pane)
	rec := httptest.NewRecorder()
	sp.s.paneAsk(rec, req)
	var out struct {
		Sig      string
		Approval Approval
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Sig == "" {
		t.Fatalf("ask = %s (%v)", rec.Body, err)
	}
	return out.Sig, out.Approval
}

func TestLongDialogIsAnsweredOnlyWhenReadInFull(t *testing.T) {
	for _, tc := range []struct {
		name      string
		truncated bool
	}{{"bounded by its rule", false}, {"its top is off the screen", true}} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = longDialog("git push origin main", 55)
			if tc.truncated {
				_, f.panes[w.PaneID].screen, _ = strings.Cut(f.panes[w.PaneID].screen, "main\n")
			}
			sig, a := readAsk(t, sp, w.PaneID)
			if a.Truncated != tc.truncated || strings.Contains(a.Question, "git push origin main") == tc.truncated {
				t.Fatalf("truncated = %v, question = %q", a.Truncated, a.Question)
			}
			yes := map[string]any{"pane": w.PaneID, "sig": sig, "choice": "Yes"}
			if tc.truncated {
				code, out := decide(t, sp, yes)
				if code != http.StatusConflict || out["truncated"] != true {
					t.Fatalf("answering a dialog cut short = %d %v", code, out)
				}
				return
			}
			f.panes[w.PaneID].screen = longDialog("git push origin other", 55)
			if code, out := decide(t, sp, yes); code != http.StatusConflict {
				t.Fatalf("an old Yes on another command = %d %v", code, out)
			}
			f.panes[w.PaneID].screen = longDialog("git push origin main", 55)
			if code, out := decide(t, sp, yes); code != http.StatusOK {
				t.Fatalf("Yes on the dialog that was read = %d %v", code, out)
			}
		})
	}
}

func TestApprovalKnowsWhereItBegins(t *testing.T) {
	menu := "\n❯ 1. Yes\n  2. No\nEnter to confirm · Esc to cancel"
	history := strings.Repeat("an earlier reply\n", 40)
	for _, tc := range []struct {
		name, screen string
		truncated    bool
	}{
		{"scrolled off a short terminal", "  && rm -rf build\n  && git push\nProceed?" + menu, true},
		{"whole on a short screen", "Run it?\n  git push\nProceed?" + menu, false},
		{"Antigravity below a long reply", history + "\nRequesting permission for:\n  git push\n\nRun this command?" + menu, false},
		{"unknown dialog below a long reply", history + "\nSomething new\n  git push\nProceed?" + menu, true},
	} {
		if a := parseApproval(tc.screen); a.Truncated != tc.truncated || len(a.Choices) != 2 {
			t.Errorf("%s: truncated = %v, question = %q", tc.name, a.Truncated, a.Question)
		}
	}
}

func TestApprovalKeepsARuleInsideTheCommand(t *testing.T) {
	a := parseApproval(longDialog("git push origin main\n│   ────────────────────────", 3))
	if a.Truncated || !strings.Contains(a.Question, "git push origin main") {
		t.Fatalf("truncated = %v, question = %q", a.Truncated, a.Question)
	}
}

func TestCodexApprovalWithoutARuleStartsAtItsHeading(t *testing.T) {
	screen := strings.Repeat("• Ran git status\n", 30) + "\n  Would you like to run the following command?\n\n  $ git push origin main\n" +
		strings.Repeat("    echo ok\n", 40) + "\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel"
	a := parseApproval(screen)
	if a.Truncated || !strings.HasPrefix(strings.TrimSpace(a.Question), "Would you like to run") || !strings.Contains(a.Question, "git push") {
		t.Fatalf("truncated = %v, question = %q", a.Truncated, a.Question)
	}
}

func TestLateDismissKeepsTheAnswer(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	e, problem := sp.Reply(mainThread, "选部署方式", "", []string{"是", "否"}, false)
	if problem != "" {
		t.Fatal(problem)
	}
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "否", "re": e.ID, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("answer = %d: %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": e.ID}); rec.Code != http.StatusConflict {
		t.Fatalf("late dismiss = %d: %s", rec.Code, rec.Body)
	}
	if d := decisionOf(t, sp, "id="+e.ID); d.Answer == nil || d.Answer.Choice != "否" || d.Answer.Dismissed {
		t.Fatalf("answer after a late dismiss = %+v", d.Answer)
	}
}

func TestAnOldYesNeverFitsChangedWhitespace(t *testing.T) {
	const command = "git push origin main"
	screen := func(edge, cmd string) string {
		return strings.Replace(strings.Replace(testDialog, "╭────╮", edge, 1), command, cmd, 1)
	}
	for _, edge := range []string{"╭────╮", "╭" + strings.Repeat("─", 78) + "╮"} {
		for _, tc := range [][2]string{
			{"echo git push origin main", "echo\n│   git push origin main"},
			{`echo "a  b"`, `echo "a b"`},
			{"if x; then\n│     a\n│   fi", "if x; then\n│   a\n│   fi"},
			{"a\n│   b", "a\n│\n│   b"},
		} {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = screen(edge, tc[0])
			sig, a := readAsk(t, sp, w.PaneID)
			if a.Truncated {
				t.Fatalf("%q reads as cut short", tc[0])
			}
			yes := map[string]any{"pane": w.PaneID, "sig": sig, "choice": "Yes"}
			f.panes[w.PaneID].screen = screen(edge, tc[1])
			if code, out := decide(t, sp, yes); code != http.StatusConflict {
				t.Errorf("Yes for %q on %q = %d %v", tc[0], tc[1], code, out)
			}
			f.panes[w.PaneID].screen = screen(edge, tc[0])
			if code, out := decide(t, sp, yes); code != http.StatusOK {
				t.Errorf("Yes for %q = %d %v", tc[0], code, out)
			}
		}
	}
}

// The terminal's own wrapping cannot be told from a break in the command, so a
// Yes only holds for the lines it was given on.
func TestAnOldYesNeverFitsACommandMovedOntoOtherLines(t *testing.T) {
	x := strings.Repeat("x", 23)
	screen := func(width int, command string) string {
		return strings.Repeat("─", width) + "\n Bash command\n\n   " + strings.ReplaceAll(command, "\n", "\n   ") +
			"\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No"
	}
	python := func(indent string) string {
		return "python - <<'PY'\nif False:\n    pass # 123456789012345678\n" + indent + "print('publish')\nPY"
	}
	entries := map[string]func(*testing.T, *Super, string, string) int{
		"hub": func(t *testing.T, sp *Super, pane, sig string) int {
			code, _ := decide(t, sp, map[string]any{"pane": pane, "sig": sig, "choice": "Yes"})
			return code
		},
		"node": func(t *testing.T, sp *Super, pane, sig string) int {
			b, _ := json.Marshal(map[string]any{"sig": sig, "choice": "Yes"})
			req := httptest.NewRequest("POST", "/", bytes.NewReader(b))
			req.SetPathValue("id", pane)
			rec := httptest.NewRecorder()
			sp.s.paneDecide(rec, req)
			return rec.Code
		},
	}
	for name, tc := range map[string]struct{ before, after string }{
		"a statement leaves its block": {screen(34, python("    ")), screen(34, python(""))},
		"an argument becomes a command": {screen(80, "echo "+x+" git push origin main"),
			screen(34, "echo "+x+"\ngit push origin main")},
	} {
		for entry, answer := range entries {
			t.Run(name+"/"+entry, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.panes[w.PaneID].screen = tc.before
				sig, a := readAsk(t, sp, w.PaneID)
				if a.Truncated {
					t.Fatal("reads as cut short")
				}
				f.panes[w.PaneID].screen = tc.after
				if code := answer(t, sp, w.PaneID, sig); code != http.StatusConflict {
					t.Errorf("old Yes = %d", code)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				if p := f.panes[w.PaneID]; len(p.sentKeys)+len(p.writes) != 0 {
					t.Errorf("wrote %q %q", p.sentKeys, p.writes)
				}
			})
		}
	}
}

func TestADialogWithNothingButChoicesIsNotAnswered(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.panes[w.PaneID].screen = "❯ 1. Yes\n  2. No\n\nEnter to confirm · Esc to cancel"
	sig, a := readAsk(t, sp, w.PaneID)
	if !a.Truncated {
		t.Fatalf("question = %q reads as complete", a.Question)
	}
	if code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "sig": sig, "choice": "Yes"}); code != http.StatusConflict || out["truncated"] != true {
		t.Fatalf("Yes on it = %d %v", code, out)
	}
}
