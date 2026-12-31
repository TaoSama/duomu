package duomu

import (
	"net"
	"regexp"
	"slices"
	"strings"
)

type approvalMark struct {
	Label string `json:"label"`
	Tone  string `json:"tone"`
}

var (
	approvalGitStatus = regexp.MustCompile(`^git status(?: --short| -s)?$`)
	approvalGitPush   = regexp.MustCompile(`^git push(?: |$)`)
	approvalDelete    = regexp.MustCompile(`^(?:(?:sudo )?rm(?: |$)|git clean(?: |$)|find(?: .*?)? -delete(?: |$))`)
	// Skip quoted text and escapes before recognizing command separators.
	approvalShellParts = regexp.MustCompile(`'[^']*'|"(?:[^"\\]|\\.)*"|\\(?s:.)|([;&|\n]+)`)
	approvalDomain     = regexp.MustCompile(`(?i)^[a-z0-9-]+(?:\.[a-z0-9-]+)+\.?$`)
	claudeDescription  = regexp.MustCompile(`^[A-Z][a-z]+ [a-zA-Z]`)
)

const (
	loginApprovalLabel = "登录 · 选择认证方式"
	termsApprovalLabel = "条款确认 · 数据使用"
)

func isTerminalOnlyLoginTitle(title string) bool {
	return title == codexAuthTitle || title == claudeAuthTitle || title == agyAuthTitle
}

func isNonLoginPermissionChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return l == "yes" || l == "no" || l == "allow" || l == "deny" || l == "reject" ||
		strings.HasPrefix(l, "yes,") || strings.HasPrefix(l, "yes ") ||
		strings.HasPrefix(l, "no,") || strings.HasPrefix(l, "no ") ||
		strings.HasPrefix(l, "allow ") || strings.HasPrefix(l, "always allow") ||
		strings.HasPrefix(l, "skip until ") || strings.HasPrefix(l, "update now") ||
		l == "review hooks"
}

func isClaudeLoginChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	switch l {
	case "anthropic account", "claude account", "claude.ai", "claude console",
		"anthropic console", "api key":
		return true
	}
	return strings.HasPrefix(l, "claude account ") ||
		strings.HasPrefix(l, "anthropic console ") ||
		strings.HasPrefix(l, "use anthropic console") ||
		strings.HasPrefix(l, "use an anthropic api key") ||
		strings.HasPrefix(l, "sign in with claude")
}

func isCodexLoginChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	switch l {
	case "sign in with chatgpt", "sign in with device code",
		"sign in in another way", "sign in another way",
		"use an openai api key", "use an api key",
		"provide your own api key", "api key":
		return true
	}
	return strings.HasPrefix(l, "sign in with chatgpt") ||
		strings.HasPrefix(l, "sign in with device code") ||
		strings.HasPrefix(l, "use an openai api key")
}

func isAgyLoginChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	switch l {
	case "google oauth", "use a google cloud project", "vertex ai",
		"gemini api key", "continue with advanced sso", "sign in with google":
		return true
	}
	return strings.HasPrefix(l, "google oauth") ||
		strings.HasPrefix(l, "use a google cloud project") ||
		strings.HasPrefix(l, "sign in with google")
}

func matchLoginMenuApproval(lines, labels []string) bool {
	return matchLoginMenuApprovalForKind(lines, labels, "")
}

func matchLoginMenuApprovalForKind(lines, labels []string, kind string) bool {
	if len(labels) < 2 {
		return false
	}
	if slices.ContainsFunc(labels, isNonLoginPermissionChoice) {
		return false
	}
	if isAgyProxyError(strings.Join(lines, "\n")) {
		return false
	}
	nk := normalizeAuthKind(kind)
	var claudeHead, codexHead, agyHead bool
	for _, line := range lines {
		h := strings.ToLower(strings.TrimSpace(line))
		switch {
		case h == "select login method:" || h == "select authentication method:" || h == "how would you like to authenticate?":
			claudeHead, agyHead = true, true
		case h == "choose how you want to use codex" || h == "choose how you want to use codex." ||
			h == "sign in another way" || strings.HasPrefix(h, "welcome to codex") ||
			strings.HasPrefix(h, "sign in with chatgpt to use codex"):
			codexHead = true
		case strings.HasPrefix(h, "welcome to the antigravity cli"):
			agyHead = true
		}
	}
	if (nk == "" || nk == "claude") && claudeHead && slices.ContainsFunc(labels, isClaudeLoginChoice) {
		return true
	}
	if (nk == "" || nk == "codex") && codexHead && slices.ContainsFunc(labels, isCodexLoginChoice) {
		return true
	}
	if (nk == "" || nk == "antigravity") && agyHead && slices.ContainsFunc(labels, isAgyLoginChoice) {
		return true
	}
	return false
}

// isLoginApproval reports whether a parsed dialog is a CLI sign-in / auth
// method wall across Claude, Codex and Antigravity (agy), a post-choice
// terminal-only sign-in screen, or Antigravity's terminal-only Terms of
// Service & Data Use onboarding screen. Proxy CONNECT 407/403 failures and
// ordinary command/permission dialogs are explicitly excluded.
func isLoginApproval(a Approval) bool {
	return isLoginApprovalMark(classifyApproval(a))
}

func isLoginApprovalForKind(a Approval, kind string) bool {
	return isLoginApprovalMark(classifyApprovalForKind(a, kind))
}

func isLoginApprovalMark(mark *approvalMark) bool {
	return mark != nil && (mark.Label == loginApprovalLabel || mark.Label == termsApprovalLabel)
}

// classifyApprovalForKind uses the pane's observed CLI for login marks. A
// menu from a different CLI remains an ordinary selectable approval.
func classifyApprovalForKind(a Approval, kind string) *approvalMark {
	mark := classifyApproval(a)
	if !isLoginApprovalMark(mark) {
		return mark
	}
	nk := normalizeAuthKind(kind)
	if nk == "" || a.loginProxyError {
		return nil
	}
	if a.TerminalOnly {
		cli := normalizeAuthKind(a.AuthCLI)
		if a.Title == agyTermsTitle {
			cli = "antigravity"
		}
		if cli == nk {
			return mark
		}
		return nil
	}
	lines := trimBlank(strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, ""), "\n"))
	if matchLoginMenuApprovalForKind(lines, choiceLabels(a), nk) {
		return mark
	}
	return nil
}

// classifyApproval describes a parsed dialog for display. Keep these labels
// out of detection, auto-answering and the signature used to submit a choice.
func classifyApproval(a Approval) *approvalMark {
	if a.TerminalOnly && a.Title == agyTermsTitle {
		return &approvalMark{termsApprovalLabel, "attn"}
	}
	if a.TerminalOnly && isTerminalOnlyLoginTitle(a.Title) {
		return &approvalMark{loginApprovalLabel, "attn"}
	}
	labels := choiceLabels(a)
	hint := strings.ToLower(a.Hint)
	if strings.HasPrefix(hint, "enter submit") && strings.Contains(hint, "main prompt") ||
		slices.Contains(labels, "Chat about this") && strings.HasPrefix(hint, "enter to select") {
		return &approvalMark{"用户问答 · 任务选项", "ok"}
	}

	lines := trimBlank(strings.Split(claudeApprovalCountdown.ReplaceAllString(a.Question, ""), "\n"))
	if len(lines) == 0 {
		return nil
	}
	if a.TerminalOnly {
		return nil
	}
	if a.foldedScreen != "" {
		return foldedApprovalMark(a.foldedScreen, lines)
	}
	prompt := strings.TrimSpace(lines[len(lines)-1])
	for i := len(lines) - 1; i >= 0; i-- {
		heading := strings.ToLower(strings.TrimSpace(lines[i]))
		switch {
		case heading == "folder access" && slices.ContainsFunc(labels, isTrustChoice):
			body := strings.ToLower(oneLine(strings.Join(lines[i+1:], "\n")))
			if strings.Contains(body, "trust this folder?") {
				if strings.Contains(body, "apply to the repository root:") {
					return &approvalMark{"目录信任 · Git 仓库", "attn"}
				}
				return &approvalMark{"目录信任 · 工作区", "attn"}
			}
		case heading == "accessing workspace:" && slices.ContainsFunc(labels, isTrustChoice):
			if trustDialogDir(a) != "" {
				return &approvalMark{"目录信任 · 工作区", "attn"}
			}
		case heading == "hooks need review" && slices.Contains(labels, "Review hooks"):
			return hooksApprovalMark(lines[i+1:])
		case strings.HasPrefix(heading, "update available ·") && slices.Contains(labels, "Skip until next version"):
			for _, label := range labels {
				if strings.HasPrefix(label, "Update now (runs `npm install -g ") ||
					strings.HasPrefix(label, "Update now (runs `npm install --global ") {
					return &approvalMark{"CLI 升级 · 全局安装", "attn"}
				}
				if strings.HasPrefix(label, "Update now (runs ") && strings.Contains(label, "https://chatgpt.com/codex/install.sh") {
					return &approvalMark{"CLI 升级 · 安装脚本", "attn"}
				}
			}
			return &approvalMark{"CLI 升级 · 来源不明", "attn"}
		case heading == "read file" && prompt == "Do you want to proceed?" && slices.Contains(labels, "Yes"):
			return &approvalMark{"读取文件 · 会话授权", "attn"}
		case heading == "edit file" && prompt == "Do you want to make this edit?" && slices.Contains(labels, "Yes"):
			return &approvalMark{"改文件 · 工作区", "attn"}
		case heading == "approve this project mcp server?" && slices.Contains(labels, "Always allow for this project"):
			return &approvalMark{"MCP 授权 · 项目配置", "attn"}
		case heading == "allow this tool to open a browser?" && slices.Contains(labels, "Always allow") &&
			strings.HasPrefix(prompt, "Open ") && strings.TrimSpace(strings.Join(lines[i+1:], "\n")) == prompt:
			return &approvalMark{"工具授权 · 浏览器", "attn"}
		case heading == "allow network access?" && slices.Contains(labels, "Allow once"):
			host := strings.ToLower(strings.TrimSpace(strings.Join(lines[i+1:], "\n")))
			if net.ParseIP(host) != nil {
				return &approvalMark{"联网 · IP 地址", "attn"}
			}
			if host == "localhost" || approvalDomain.MatchString(host) {
				return &approvalMark{"联网 · 域名", "attn"}
			}
		case heading == "would you like to run the following command outside the sandbox?" && slices.Contains(labels, "Yes, proceed"):
			if mark := commandApprovalMark(codexApprovalCommand(lines[i+1:])); mark != nil && mark.Tone == "danger" {
				return mark
			}
			return &approvalMark{"执行命令 · 沙箱外", "attn"}
		case heading == "bash command":
			// Claude's command ends at the prompt, after any wrapped lines.
			if prompt == "Do you want to proceed?" && i+1 < len(lines)-1 {
				return claudeApprovalMark(lines[i+1 : len(lines)-1])
			}
			return nil
		case heading == "would you like to run the following command?":
			return commandApprovalMark(codexApprovalCommand(lines[i+1:]))
		case heading == "run command?":
			return commandApprovalMark(strings.Join(lines[i+1:], "\n"))
		}
	}
	if !isPermissionApproval(a) && !isTrustDialog(a) && matchLoginMenuApproval(lines, labels) {
		return &approvalMark{loginApprovalLabel, "attn"}
	}
	return nil
}

// A folded dialog hides its heading, so the question and the bar Claude draws
// beside a command tell what it is. Only a visible deletion is worth naming.
func foldedApprovalMark(screen string, question []string) *approvalMark {
	prompt := claudeFoldedQuestion(question)
	if prompt != "Do you want to proceed?" {
		if strings.HasPrefix(prompt, "Do you want to make this edit") || strings.HasPrefix(prompt, "Do you want to create ") {
			return &approvalMark{"改文件 · 显示不全", "attn"}
		}
		return nil
	}
	var command []string
	for _, line := range strings.Split(screen, "\n") {
		if row, ok := strings.CutPrefix(strings.TrimSpace(line), "│"); ok {
			command = append(command, row)
		}
	}
	if len(command) == 0 && screen != claudeWithheldNotice {
		return nil
	}
	if mark := commandApprovalMark(strings.Join(command, "\n")); mark != nil && mark.Tone == "danger" {
		return mark
	}
	return &approvalMark{"执行命令 · 显示不全", "attn"}
}

func hooksApprovalMark(lines []string) *approvalMark {
	var global, project bool
	for _, line := range lines {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "source: global":
			global = true
		case "source: project":
			project = true
		}
	}
	switch {
	case project:
		return &approvalMark{"Hooks · 项目", "attn"}
	case global:
		return &approvalMark{"Hooks · 全局", "ok"}
	default:
		return &approvalMark{"Hooks · 来源不明", "attn"}
	}
}

// Codex prefixes the command with "$ " when it displays a reason.
func codexApprovalCommand(lines []string) string {
	for i, line := range lines {
		if command, ok := strings.CutPrefix(strings.TrimSpace(line), "$ "); ok {
			return strings.Join(append([]string{command}, lines[i+1:]...), "\n")
		}
	}
	return strings.Join(lines, "\n")
}

func claudeApprovalMark(lines []string) *approvalMark {
	lines = trimBlank(lines)
	if mark := commandApprovalMark(strings.Join(lines, "\n")); mark != nil {
		return mark
	}
	// Claude may show a separate description below a simple command.
	if len(lines) < 2 {
		return nil
	}
	description := trimBlank(lines[1:])
	if len(description) == 1 {
		text := strings.TrimSpace(description[0])
		if !approvalShellParts.MatchString(text) &&
			(strings.HasPrefix(text, "Description: ") || claudeDescription.MatchString(text)) {
			return commandApprovalMark(lines[0])
		}
	}
	return nil
}

func commandApprovalMark(command string) *approvalMark {
	command = strings.TrimSpace(command)
	start := 0
	for _, part := range approvalShellParts.FindAllStringSubmatchIndex(command, -1) {
		if part[2] < 0 {
			continue
		}
		if approvalDelete.MatchString(oneLine(command[start:part[0]])) {
			return &approvalMark{"执行命令 · 可能删除", "danger"}
		}
		start = part[1]
	}
	flat := oneLine(command[start:])
	switch {
	case approvalDelete.MatchString(flat):
		return &approvalMark{"执行命令 · 可能删除", "danger"}
	case start == 0 && approvalGitPush.MatchString(flat):
		return &approvalMark{"执行命令 · 推送远端", "attn"}
	case start == 0 && approvalGitStatus.MatchString(flat):
		return &approvalMark{"执行命令 · 查看状态", "ok"}
	default:
		return nil
	}
}
