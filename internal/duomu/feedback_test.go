package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSuperFeedbackInjectsReadOnlyTriageNote(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	anchor, _ := sp.Reply(mainThread, "消息操作栏的原始内容", "", nil)
	rec := call("POST", "/api/super/feedback", map[string]any{
		"description":        "点分享后操作钮消失",
		"entry":              anchor.ID,
		"screenshot":         "/tmp/.collie/uploads/20261210/abcdef-feedback.png",
		"screenshot_machine": "router-node",
		"client_id":          "feedback-client-1",
		"prompt_note":        "client-supplied-note",
		"diagnostics": map[string]any{
			"route":        "#/collie?access_token=url-secret",
			"viewport":     "390×844",
			"theme":        "dark",
			"skin":         "default",
			"version":      "v2026.1210.1",
			"user_agent":   "Safari iOS 18.2",
			"online_nodes": 3,
			"router":       "claude · idle · ctx 42%",
			"workers":      []string{"bug-triage-test · working"},
			"errors":       []string{"POST /api/super/pin?token=api-secret → 409 (12ms)", "Authorization: Bearer header-secret"},
			"headers":      map[string]string{"Authorization": "header-secret"},
		},
	})
	if rec.Code != 200 {
		t.Fatalf("feedback status=%d body=%s", rec.Code, rec.Body)
	}
	var ack map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	entry := sp.st.Entries[len(sp.st.Entries)-1]
	trigger := sp.st.trigger(ack["trigger"])
	if entry.ID != ack["entry"] || entry.Text != "[反馈] 点分享后操作钮消失" || entry.Re == nil || entry.Re.Entry != anchor.ID {
		t.Fatalf("visible feedback or anchor is wrong: %+v", entry)
	}
	if trigger == nil || trigger.PromptNote == "" || entry.TriggerID != trigger.ID {
		t.Fatalf("feedback trigger not linked: %+v %+v", entry, trigger)
	}
	for _, want := range []string{
		"[collie-feedback-triage]", "bug-triage-<short_id>", "TaoSama/duomu",
		"#" + anchor.ID, "/tmp/.collie/uploads/20261210/abcdef-feedback.png", "电脑 router-node",
		"#/collie", "Safari iOS 18.2", "根因", "最小复现步骤", "Issue 草稿",
		`collie reply --opt "提交 issue" --opt "修改后提交" --opt "不提交"`,
		"明确点选「提交 issue」之前，严禁创建、评论或修改任何 GitHub Issue",
	} {
		if !strings.Contains(trigger.PromptNote, want) {
			t.Errorf("PromptNote missing %q:\n%s", want, trigger.PromptNote)
		}
	}
	if !strings.Contains(trigger.Text, anchor.Text) {
		t.Fatalf("server-side quote lost the anchored message: %s", trigger.Text)
	}
	for _, secret := range []string{"url-secret", "api-secret", "header-secret", "client-supplied-note", "access_token="} {
		if strings.Contains(trigger.PromptNote, secret) || strings.Contains(trigger.Text, secret) {
			t.Errorf("feedback leaked %q", secret)
		}
	}
	saved, err := triggerByID(sp.db, trigger.ID)
	if err != nil || saved == nil || saved.PromptNote != trigger.PromptNote {
		t.Fatalf("persisted PromptNote differs: %+v, %v", saved, err)
	}
}

func TestSuperFeedbackPromptNoteSurvivesLongVisibleText(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	description := strings.Repeat("反馈详情", 220)
	rec := call("POST", "/api/super/feedback", map[string]any{"description": description})
	if rec.Code != 200 {
		t.Fatalf("feedback status=%d body=%s", rec.Code, rec.Body)
	}
	entry := sp.st.Entries[len(sp.st.Entries)-1]
	trigger := sp.st.Triggers[len(sp.st.Triggers)-1]
	if entry.Text != "[反馈] "+description {
		t.Fatal("visible feedback was unexpectedly truncated")
	}
	prompt := sp.deliveryPrompt(routerName, "collie", []*Trigger{trigger}, larkDelivery{}, false, 0)
	if !strings.Contains(prompt, "[collie-feedback-triage]") || !strings.Contains(prompt, description) {
		t.Fatal("long feedback lost its PromptNote or description during delivery")
	}
}

func TestSuperFeedbackValidationAndOptionalDiagnostics(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	before := len(sp.st.Triggers)
	for _, body := range []map[string]any{
		{"description": " \n"},
		{"description": "有效描述", "entry": "not-an-entry"},
		{"description": "有效描述", "screenshot": "/etc/passwd"},
		{"description": "有效描述", "screenshot": "/tmp/.collie/uploads/20261210/abcdef-file.txt"},
		{"description": "有效描述", "screenshot": "/tmp/.collie/uploads/not-a-day/abcdef-file.png"},
		{"description": "有效描述", "screenshot": "/tmp\nINJECTED/uploads/20261210/abcdef-file.png"},
	} {
		if rec := call("POST", "/api/super/feedback", body); rec.Code != 400 {
			t.Fatalf("invalid feedback status=%d body=%s", rec.Code, rec.Body)
		}
	}
	if len(sp.st.Triggers) != before {
		t.Fatal("invalid feedback created a trigger")
	}
	rec := call("POST", "/api/super/feedback", map[string]any{"description": "不附带环境信息"})
	if rec.Code != 200 {
		t.Fatalf("feedback status=%d body=%s", rec.Code, rec.Body)
	}
	trigger := sp.st.Triggers[len(sp.st.Triggers)-1]
	if !strings.Contains(trigger.PromptNote, "用户选择不附带自动诊断") {
		t.Fatalf("missing omitted-diagnostics note: %s", trigger.PromptNote)
	}
}

func TestFeedbackScreenshotAcceptsUploadedNames(t *testing.T) {
	prefix := "/tmp/.collie/uploads/20261210/abcdef-"
	if name := prefix + strings.Repeat("长", 60) + ".png"; !validFeedbackScreenshot(name) {
		t.Fatalf("valid uploaded long name was rejected: %q", name)
	}
	for _, name := range []string{
		prefix + strings.Repeat("长", 61) + ".png",
		"/tmp/.collie/uploads/20261210/no-random-prefix.png",
	} {
		if validFeedbackScreenshot(name) {
			t.Errorf("invalid uploaded name was accepted: %q", name)
		}
	}
}

func TestNewUploadReturnsAbsolutePathFromRelativeHome(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.Rel(cwd, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLLIE_HOME", home)
	f, err := newUpload("shot.png")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close upload: %v", err)
		}
	}()
	if !filepath.IsAbs(f.Name()) || !validFeedbackScreenshot(f.Name()) {
		t.Fatalf("relative COLLIE_HOME produced an unusable feedback path: %q", f.Name())
	}
}

func TestSuperFeedbackClientIDPreventsDuplicateDispatch(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	body := map[string]any{"description": "网络重试只应派发一次", "client_id": "feedback-retry-1"}
	first := call("POST", "/api/super/feedback", body)
	second := call("POST", "/api/super/feedback", body)
	if first.Code != 200 || second.Code != 200 || first.Body.String() != second.Body.String() {
		t.Fatalf("retry acknowledgements differ: %d %s / %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	if len(sp.st.Entries) != 1 || len(sp.st.Triggers) != 1 {
		t.Fatalf("retry duplicated feedback: entries=%d triggers=%d", len(sp.st.Entries), len(sp.st.Triggers))
	}
}

func TestSuperFeedbackRequiresAuthentication(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/super/feedback", strings.NewReader(`{"description":"unauthenticated"}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(sp.st.Triggers) != 0 {
		t.Fatalf("unauthenticated feedback status=%d triggers=%d", rec.Code, len(sp.st.Triggers))
	}
}

func TestLocalMachineVersionAvailableForFeedbackDiagnostics(t *testing.T) {
	h := newHerdr("", "test-hub", "")
	if h.local.Version == "" || h.local.Version != version {
		t.Fatalf("local machine version = %q, want %q", h.local.Version, version)
	}
}

func TestFeedbackTextRedactsCredentialsAndBoundsInput(t *testing.T) {
	input := "token = token-secret\nCookie: first=cookie-one; second=cookie-two\nAuthorization: Basic Zm9vOmJhcg==\nhttps://user:pass@example.test/private\n下一行 https://example.test/callback?code=url-secret"
	got := feedbackText(input, 2000)
	for _, secret := range []string{"token-secret", "cookie-one", "cookie-two", "url-secret", "Zm9vOmJhcg==", "user:pass"} {
		if strings.Contains(got, secret) {
			t.Errorf("redaction left %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "下一行 https://example.test/callback") || strings.Contains(got, "?code=") {
		t.Fatalf("URL redaction damaged the wrong content: %q", got)
	}
	if strings.ContainsAny(got, "\r\n\t") {
		t.Fatalf("metadata retained prompt-injecting whitespace: %q", got)
	}
	if got := feedbackText("Bearer bearer-secret", 100); strings.Contains(got, "bearer-secret") {
		t.Fatalf("bearer credential survived: %q", got)
	}
	if got := feedbackText(strings.Repeat("长", 100), 40); utf8.RuneCountInString(got) != 40 || !strings.HasSuffix(got, "…") {
		t.Fatalf("feedback text was not clipped at the rune limit: %q (%d runes)", got, utf8.RuneCountInString(got))
	}
}
