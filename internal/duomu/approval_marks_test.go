package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestApprovalMarks(t *testing.T) {
	const codexMenu = "\n› 1. Allow once\n  2. Deny\n\n  Enter to confirm · Esc to cancel"
	const sandboxMenu = "\n› 1. Yes, proceed\n  2. No, and tell Codex what to do differently\n  Press enter to confirm or esc to cancel"
	const claudeMenu = "\n❯ 1. Yes\n  2. No\n\nEsc to cancel · Tab to amend"
	const agyMenu = "\n> 1. Allow once\n  2. Always allow\n  3. Deny\n  ↑/↓ Navigate · enter Confirm · esc Cancel"
	const hooks = "Hooks need review\n 1 hook is new or changed.\n Hooks can run outside the sandbox after you trust them."
	const hooksMenu = "\n› 1. Review hooks\n  2. Trust all and continue"
	for _, tc := range []struct {
		name, fixture, screen, label, tone string
	}{
		{name: "codex repository trust", fixture: "codex-folder-child", label: "目录信任 · Git 仓库", tone: "attn"},
		{name: "codex folder trust", screen: "Folder access\n  /workspace\n  Trust this folder? Codex can read, edit, and run files here.\n› 1. Trust and continue\n  2. Back to Agent Command Center", label: "目录信任 · 工作区", tone: "attn"},
		{name: "codex global hooks", screen: hooks + "\n Source: global" + hooksMenu, label: "Hooks · 全局", tone: "ok"},
		{name: "codex project hooks", screen: hooks + "\n Source: project" + hooksMenu, label: "Hooks · 项目", tone: "attn"},
		{name: "codex hooks missing source", screen: hooks + hooksMenu, label: "Hooks · 来源不明", tone: "attn"},
		{name: "codex hooks mixed sources", screen: hooks + "\n Source: global\n Source: project" + hooksMenu, label: "Hooks · 项目", tone: "attn"},
		{name: "codex network", screen: "Allow network access?\n\n  example.com" + codexMenu, label: "联网 · 域名", tone: "attn"},
		{name: "codex sandbox", screen: "Would you like to run the following command outside the sandbox?\n\n  git status --short" + sandboxMenu, label: "执行命令 · 沙箱外", tone: "attn"},
		{name: "codex npm update", fixture: "codex-update-npm", label: "CLI 升级 · 全局安装", tone: "attn"},
		{name: "codex narrow update", fixture: "codex-update-narrow", label: "CLI 升级 · 全局安装", tone: "attn"},
		{name: "codex standalone update", fixture: "codex-update-curl", label: "CLI 升级 · 安装脚本", tone: "attn"},
		{name: "codex question", fixture: "codex-question-expanded", label: "用户问答 · 任务选项", tone: "ok"},
		{name: "claude folder trust", fixture: "claude-folder-trust", label: "目录信任 · 工作区", tone: "attn"},
		{name: "claude status", screen: "Bash command\n  git status --short\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 查看状态", tone: "ok"},
		{name: "claude command with countdown", screen: "Bash command\n  git status\n\n Do you want to proceed?\n ⚠ Claude Code will automatically block this request in 0:45, to avoid holding up an unattended session" + claudeMenu, label: "执行命令 · 查看状态", tone: "ok"},
		{name: "claude earlier status command", screen: "Bash command\n  git status\nDo you want to proceed?\n\nPermission request pending" + claudeMenu},
		{name: "claude wrapped compound command", screen: "Bash command\n  git status\n  && git push origin main\n\nDo you want to proceed?" + claudeMenu},
		{name: "claude push", screen: "Bash command\n  git push origin main\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 推送远端", tone: "attn"},
		{name: "claude read", screen: wrappedMenu, label: "读取文件 · 会话授权", tone: "attn"},
		{name: "claude edit", screen: "Edit file\n  README.md\n\nDo you want to make this edit?" + claudeMenu, label: "改文件 · 工作区", tone: "attn"},
		{name: "claude mcp", screen: "Approve this project MCP server?\n\n  documentation\n❯ 1. Allow once\n  2. Always allow for this project\n  3. Deny", label: "MCP 授权 · 项目配置", tone: "attn"},
		{name: "claude question", screen: askBox, label: "用户问答 · 任务选项", tone: "ok"},
		{name: "agy folder trust", screen: agyTrust, label: "目录信任 · 工作区", tone: "attn"},
		{name: "agy delete", screen: "Run command?\n  rm -rf /tmp/demo" + agyMenu, label: "执行命令 · 可能删除", tone: "danger"},
		{name: "agy prints rm", screen: "Run command?\n  echo rm -rf /tmp/demo" + agyMenu},
		{name: "agy browser", screen: "Allow this tool to open a browser?\n\n  Open example.com" + agyMenu, label: "工具授权 · 浏览器", tone: "attn"},
		{name: "agy login", fixture: "agy-login", label: "登录 · 选择认证方式", tone: "attn"},
		{name: "claude login", screen: "Select login method:\n❯ 1. Anthropic account\n  2. API key\n\nEnter to confirm · Esc to cancel", label: "登录 · 选择认证方式", tone: "attn"},
		{name: "codex login", screen: "Welcome to Codex\nChoose how you want to use Codex.\n› 1. Sign in with ChatGPT\n  2. Sign in with Device Code\n  3. Sign in in another way\n\nEnter to confirm", label: "登录 · 选择认证方式", tone: "attn"},
		{name: "claude earlier edit heading", screen: "Edit file\n  README.md\n\nChoose an option:" + codexMenu},
		{name: "codex local access", screen: "Allow network access?\n\n  service.local" + codexMenu, label: "联网 · 域名", tone: "attn"},
		{name: "codex internal domain", screen: "Allow network access?\n\n  git.corp.example" + codexMenu, label: "联网 · 域名", tone: "attn"},
		{name: "codex localhost", screen: "Allow network access?\n\n  localhost" + codexMenu, label: "联网 · 域名", tone: "attn"},
		{name: "codex IP", screen: "Allow network access?\n\n  10.0.0.1" + codexMenu, label: "联网 · IP 地址", tone: "attn"},
		{name: "codex command with reason", screen: "Would you like to run the following command?\n\n  Reason: Clean temporary files\n\n  $ rm -rf /tmp/demo" + sandboxMenu, label: "执行命令 · 可能删除", tone: "danger"},
		{name: "codex sandbox deletion", screen: "Would you like to run the following command outside the sandbox?\n  $ rm -rf /tmp/demo" + sandboxMenu, label: "执行命令 · 可能删除", tone: "danger"},
		{name: "claude status with labelled description", screen: "Bash command\n  git status\n  Description: inspect working tree\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 查看状态", tone: "ok"},
		{name: "claude status with description", screen: "Bash command\n  git status --short\n\n  Show the working tree status\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 查看状态", tone: "ok"},
		{name: "claude push with description", screen: "Bash command\n  git push origin main\n  Push branch to origin\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 推送远端", tone: "attn"},
		{name: "claude push then wrapped deletion", screen: "Bash command\n  git push origin main &&\n  rm -rf .\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 可能删除", tone: "danger"},
		{name: "claude deletion after blank line", screen: "Bash command\n  git status\n\n  rm -rf .\n\nDo you want to proceed?" + claudeMenu, label: "执行命令 · 可能删除", tone: "danger"},
		{name: "unknown visible menu", screen: "Choose an option:" + codexMenu},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := tc.screen
			if tc.fixture != "" {
				screen = readDialogFixture(t, tc.fixture)
			}
			a, visible := visibleApproval(screen)
			if !visible {
				t.Fatalf("fixture is no longer a visible dialog: %+v", a)
			}
			sig := askSig(a)
			a.Mark = classifyApproval(a)
			if tc.label == "" {
				if a.Mark != nil {
					t.Fatalf("unexpected classification: %+v", a.Mark)
				}
			} else if want := (approvalMark{tc.label, tc.tone}); a.Mark == nil || *a.Mark != want {
				t.Fatalf("mark = %+v, want %+v; parsed question %q", a.Mark, want, a.Question)
			}
			if askSig(a) != sig {
				t.Fatal("classification changed the dialog signature")
			}
		})
	}
}

func TestApprovalMarkDoesNotEnableFlatMenu(t *testing.T) {
	screen := "Approve this project MCP server?\nAccept  Decline"
	if _, visible := visibleApproval(screen); visible {
		t.Fatal("a flat MCP menu should still have no visible choices")
	}
}

func TestCommandApprovalMark(t *testing.T) {
	for _, tc := range []struct{ command, tone string }{
		{"git push origin main && rm -rf .", "danger"},
		{"false || sudo rm file", "danger"},
		{"cd x && rm file", "danger"},
		{"cd x; git clean -fdx", "danger"},
		{"find . -name '*.tmp' -delete", "danger"},
		{"printf x | rm file", "danger"},
		{"git status && git push origin main", ""},
		{"git push origin main; echo done", ""},
		{"echo 'x && rm file'", ""},
		{"echo \"x | rm file\"", ""},
	} {
		t.Run(tc.command, func(t *testing.T) {
			mark := commandApprovalMark(tc.command)
			if tc.tone == "" && mark != nil || tc.tone != "" && (mark == nil || mark.Tone != tc.tone) {
				t.Fatalf("mark = %+v, want tone %q", mark, tc.tone)
			}
		})
	}
}

func TestPaneAskIncludesApprovalMark(t *testing.T) {
	sp, _, worker, _ := decisionTestSuper(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/panes/{id}/ask", sp.s.paneAsk)
	req := httptest.NewRequest(http.MethodGet, "/api/panes/"+worker.PaneID+"/ask", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var response struct {
		Asking   bool
		Approval Approval
		Sig      string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	want := approvalMark{"执行命令 · 推送远端", "attn"}
	if rec.Code != http.StatusOK || !response.Asking || response.Approval.Mark == nil || *response.Approval.Mark != want ||
		response.Sig != askSig(parseApproval(testDialog)) {
		t.Fatalf("pane ask (%d): %s", rec.Code, rec.Body.String())
	}
}
