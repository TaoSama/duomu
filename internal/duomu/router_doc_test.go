package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouterDocPermissionModeAndRichReply(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	for _, tc := range []struct {
		ask  bool
		mode string
	}{{false, "bypass"}, {true, "ask-before-tool"}} {
		sp.st.Settings.AskPermissions = tc.ask
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"ROUTER.md", "CLAUDE.md", "AGENTS.md", "GEMINI.md"} {
			data, err := os.ReadFile(filepath.Join(sp.routerDir(), name))
			if err != nil {
				t.Fatal(err)
			}
			doc := string(data)
			// The wording is reviewed in the template. Check what code
			// fills in and the sections the events refer to.
			mustInclude(t, doc, "is `"+tc.mode+"`.", "## Replies", "## Memory", "## Task follow-up", "## Worker and webhook events", "## Authorization and recovery")
			if strings.Contains(doc, "{{") {
				t.Errorf("%s: placeholder left in generated prompt", name)
			}
			if strings.Contains(string(data), "{{PERMS}}") {
				t.Errorf("%s: permission placeholder left in generated prompt", name)
			}
		}
	}
}

// The manual names every command and flag an event or reply flow relies on.
func TestRouterDocWorkflowCommands(t *testing.T) {
	mustInclude(t, routerDoc,
		"task start SLUG", "task review SLUG --worker WORKER", "task progress SLUG --detail",
		"task list", "task review SLUG --version N", "task wait SLUG --decision ENTRY",
		"task resolve SLUG --detail", "task close SLUG --outcome done", "task close SLUG --outcome abandoned",
		"tasks/done/", "--file PATH", "machine:/absolute/path", "[--opt CHOICE]", "[--check]",
		"reply --re wbask-", "reply --inbox LINK", "--draft TEXT", "ext list", "ext do",
		"reply --thread THREAD --re WORKER_EVENT_ID", "reply --to wechat", "spawn --re ID",
		"timer add", "timer ls", "timer rm ID")
}

func TestRouterDocLateReplyContextLead(t *testing.T) {
	const guidance = `For external or forwarded request acknowledgements and asynchronous, delayed,
topic-switching or timer updates, make the first sentence identify who is
reporting, the original conversation and request, and why the update is
arriving now; use the actual worker name when one did the work.`
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ROUTER.md", "help/replies.md"} {
		data, err := os.ReadFile(filepath.Join(sp.routerDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		mustInclude(t, string(data), guidance)
	}
}

func TestRouterDocWorkerDefaultsAndColdStart(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	sp.st.Settings.WorkerAgentSettings = WorkerAgentSettings{
		WorkerKind: "codex", WorkerMachine: "node-1", WorkerCwd: "/opt/work",
		WorkerModel: "stored-model", WorkerEffort: "high", WorkerAlias: "test-launcher",
	}
	read := func() string {
		t.Helper()
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	doc := read()
	mustInclude(t, doc, `kind "codex", computer "node-1", cwd "/opt/work"`, `alias "test-launcher" (supplies the model)`, `effort "high"`)
	if strings.Contains(doc, "stored-model") || strings.Contains(doc, "{{WDEFAULTS}}") {
		t.Fatal("manual has a stale model or unresolved defaults")
	}
	sp.st.Settings.WorkerAlias = ""
	sp.st.Settings.WorkerMachine = ""
	mustInclude(t, read(), `computer "hub"`, `model "stored-model"`)
	mustInclude(t, sp.sessionStart(), sessionStartMark, "ROUTER.md", "memory/instructions.md")
}

func TestRouterConditionalReplyKeepsScreenBoundary(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	prompt := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{{ID: "t3", Text: "rate limit reached"}}, larkDelivery{}, false, 120)
	_, guide, found := strings.Cut(prompt, "\n"+routerReplyGuidance)
	if !found {
		t.Fatal("delivery is missing the reply and screen boundary")
	}
	mustInclude(t, guide, "only for an answer, verified result or decision", "/opt/bin/collie reply", "≤120 characters", "Follow each event’s return instructions")
	for _, boundary := range []string{routerReplyGuidance + guide, "Reply with `collie reply`, usually ≤120 characters."} {
		screen := "rate limit reached\n" + boundary
		if msg, _ := routerScreenError(screen+"\nDone\n❯", false); msg != "" {
			t.Fatalf("counted a prompt echo as an API stop: %q", msg)
		}
		if msg, kind := routerScreenError(screen+"\nrate limit reached\n❯", false); msg != "rate limit reached" || kind != stopQuota {
			t.Fatalf("missed a real failure following the prompt: %q (%v)", msg, kind)
		}
	}
}

func TestReplyLengthWarningIsForPlainUpdates(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Settings.ReplyChars = 5
	long := "one two three four five six seven"
	if _, warn, err := sp.reply("", long, "", nil, false, nil, nil, "", "", ""); err != nil || !strings.Contains(warn, "reply is 7 characters") {
		t.Fatalf("plain update: warning = %q", warn)
	}
	if _, warn, err := sp.reply("", long, "", []string{"Ship it", "Hold"}, false, nil, nil, "", "", ""); err != nil || warn != "" {
		t.Fatalf("decision message: warning = %q", warn)
	}
	if _, warn, err := sp.reply("", long, "", nil, false, nil, []replyFile{{}}, "", "", ""); err != nil || warn != "" {
		t.Fatalf("reply with a report attached: warning = %q", warn)
	}
}

func TestRouterDocTopicCheckAcknowledgement(t *testing.T) {
	const rule = "quote it in a reply, or send a chat message\n  in the same topic"
	if count := strings.Count(routerDoc, rule); count != 2 {
		t.Fatalf("topic acknowledgement rule occurs %d times, want quick and full rules", count)
	}
}
