package duomu

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	defaultAutoPickSeconds         = 900
	maxAutoPickRollback            = 600
	maxAutoPickEvidenceFiles       = 3
	autoPickActionLocalFixRound    = "local_fix_round"
	autoPickActionReadonlyDiagnose = "readonly_diagnose"
	autoPickSource                 = "auto-pick"
	autoPickCorrectionSource       = "auto-pick-correction"
	autoPickScheduled              = "scheduled"
	autoPickFired                  = "fired"
	autoPickCancelled              = "cancelled"
	autoPickFiredWhere             = `json_valid(data) AND data->>'$.auto_pick.state' = 'fired'`
)

var autoPickDurations = map[int]time.Duration{
	0: 0, 180: 3 * time.Minute, 300: 5 * time.Minute, 600: 10 * time.Minute,
	900: 15 * time.Minute, 1800: 30 * time.Minute, 3600: time.Hour,
	7200: 2 * time.Hour, 10800: 3 * time.Hour, 18000: 5 * time.Hour,
	43200: 12 * time.Hour, 86400: 24 * time.Hour,
}

// AutoPick is the durable business state. The timer owns the deadline; this
// record owns the whitelisted action, selected choice, rollback instruction
// and immutable outcome.
type AutoPick struct {
	Action        string              `json:"action,omitempty"`
	Choice        string              `json:"choice"`
	Rollback      string              `json:"rollback"`
	TimerID       string              `json:"timer_id"`
	State         string              `json:"state"`
	SettledAt     time.Time           `json:"settled_at,omitzero"`
	ReceiptSeq    int64               `json:"receipt_seq,omitempty"`
	InvalidatedAt time.Time           `json:"invalidated_at,omitzero"`
	Correction    *AutoPickCorrection `json:"correction,omitempty"`
}

type AutoPickCorrection struct {
	Choice string    `json:"choice"`
	At     time.Time `json:"at"`
}

type AutoPickPending struct {
	Choice   string    `json:"choice"`
	Deadline time.Time `json:"deadline"`
}

type AutoPickReceipt struct {
	ID        string    `json:"id"`
	Choice    string    `json:"choice"`
	SettledAt time.Time `json:"settled_at"`
	Cursor    int64     `json:"cursor"`
}

type autoPickDeclaration struct {
	Action   string
	Choice   string
	Rollback string
}

type autoPickHardRejectError struct {
	gate string
	msg  string
}

func (e *autoPickHardRejectError) Error() string { return e.msg }

func autoPickHardGate(err error) string {
	var reject *autoPickHardRejectError
	if errors.As(err, &reject) {
		return reject.gate
	}
	return ""
}

func isWhitelistedAutoPickAction(action string) bool {
	switch action {
	case autoPickActionLocalFixRound, autoPickActionReadonlyDiagnose:
		return true
	default:
		return false
	}
}

func autoPickDuration(seconds int) (time.Duration, bool) {
	d, ok := autoPickDurations[seconds]
	return d, ok
}

func parseAutoPickDeclaration(index *int, action *string, rollback *string, options []string, incompatible, incompatibleGate string) (*autoPickDeclaration, error) {
	if index == nil && action == nil && rollback == nil {
		return nil, nil
	}
	if index == nil || action == nil || rollback == nil {
		return nil, &autoPickHardRejectError{
			gate: "incomplete_flags",
			msg:  "--auto-pick, --auto-pick-action and --auto-pick-rollback must be provided together",
		}
	}
	if incompatible != "" {
		gate := orStr(incompatibleGate, "incompatible_context")
		return nil, &autoPickHardRejectError{
			gate: gate,
			msg:  fmt.Sprintf("auto-pick is only supported for ordinary main-chat option cards (%s)", incompatible),
		}
	}
	act := strings.TrimSpace(*action)
	if !isWhitelistedAutoPickAction(act) {
		return nil, &autoPickHardRejectError{
			gate: "action_not_whitelisted",
			msg:  fmt.Sprintf("auto-pick action %q is not whitelisted (allowed: %s, %s)", act, autoPickActionLocalFixRound, autoPickActionReadonlyDiagnose),
		}
	}
	cleaned := cleanOptions(options)
	if len(cleaned) != len(options) {
		return nil, &autoPickHardRejectError{
			gate: "invalid_options",
			msg:  "auto-pick requires unique, non-empty options without cleanup index drift",
		}
	}
	if *index < 1 || *index > len(cleaned) {
		return nil, &autoPickHardRejectError{
			gate: "invalid_index",
			msg:  fmt.Sprintf("auto-pick index must be between 1 and %d", len(cleaned)),
		}
	}
	instruction := oneLine(*rollback)
	if instruction == "" {
		return nil, &autoPickHardRejectError{
			gate: "invalid_rollback",
			msg:  "auto-pick rollback instruction is required",
		}
	}
	if len([]rune(instruction)) > maxAutoPickRollback {
		return nil, &autoPickHardRejectError{
			gate: "invalid_rollback",
			msg:  fmt.Sprintf("auto-pick rollback instruction exceeds %d characters", maxAutoPickRollback),
		}
	}
	return &autoPickDeclaration{Action: act, Choice: cleaned[*index-1], Rollback: instruction}, nil
}

// containsAutoPickTerm gives ASCII keywords word boundaries so "rent" does
// not reject "current". CJK terms retain substring matching.
func containsAutoPickTerm(text, term string) bool {
	if term == "" {
		return false
	}
	isWordByte := func(b byte) bool {
		return isASCIIAlpha(b) || b >= '0' && b <= '9' || b == '_'
	}
	boundLeft := isWordByte(term[0])
	boundRight := isWordByte(term[len(term)-1])
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], term)
		if index < 0 {
			return false
		}
		index += offset
		end := index + len(term)
		leftOK := !boundLeft || index == 0 || !isWordByte(text[index-1])
		rightOK := !boundRight || end == len(text) || !isWordByte(text[end])
		if leftOK && rightOK {
			return true
		}
		offset = index + 1
	}
	return false
}

type autoPickTermGroup struct {
	reason string
	terms  []string
}

type autoPickBlockResult struct {
	Reason string
	Scope  string
}

var (
	autoPickGroupSpending = autoPickTermGroup{
		reason: "spending or metered resources",
		terms: []string{
			"支付", "付款", "采购", "购买", "付费", "充值", "价格", "费用", "租用", "租赁", "云真机",
			"额度", "配额", "账单", "套餐", "计费", "买号", "扩容",
			"payment", "purchase", "billing", "price", "spend", "buy", "rent",
			"quota", "credit", "credits", "subscription", "invoice", "pricing",
		},
	}
	autoPickGroupDeleteChoice = autoPickTermGroup{
		reason: "deleting or overwriting data",
		terms: []string{
			"删除", "删掉", "删库", "清库", "清空", "抹掉", "销毁", "清理", "都删", "全删", "删了",
			"覆盖数据", "覆盖写", "强推",
			"force-push", "force push", "git reset", "reset", "rm -rf", "drop table", "truncate",
			"overwrite", "delete", "wipe", "purge", "destroy", "remove data",
		},
	}
	autoPickGroupDeleteBody = autoPickTermGroup{
		reason: "deleting or overwriting data",
		terms: []string{
			"删除", "删掉", "删库", "清库", "清空", "抹掉", "销毁", "清理数据", "覆盖数据", "覆盖写", "强推",
			"force-push", "force push", "git reset", "reset", "rm -rf", "drop table", "truncate",
			"overwrite", "delete", "wipe", "purge", "destroy", "remove data",
		},
	}
	autoPickGroupCredentials = autoPickTermGroup{
		reason: "credentials or access permissions",
		terms: []string{
			"凭证", "凭据", "密钥", "私钥", "公钥", "签名密钥", "令牌", "口令", "密码", "证书", "认证",
			"权限放行", "开放权限", "只读权限", "写权限", "授权给", "换绑", "轮换",
			"1password", "keystore", "secret", "secrets", "credential", "credentials",
			"api key", "apikey", "access token", "oauth", "password", "passphrase",
			"certificate", "signing key", "private key", "permission", "permissions", "grant access",
		},
	}
	autoPickGroupExternalSend = autoPickTermGroup{
		reason: "sending or publishing to others",
		terms: []string{
			"发给别人", "发送给", "发到群", "群聊", "发群", "私聊", "内部群", "搜群",
			"共享文档", "飞书文档", "多维表格", "分工表", "表里", "标题对比", "原标题",
			"公开发布", "对外发布", "外发", "上传公开", "公开仓库", "公开回复", "发到 github", "测试卡",
			"写表", "表还没写", "写回表", "补写", "开 pr", "提 pr", "pr #",
			"pull request", "create pr", "open pr", "git push", "publish", "post to", "send to", "share doc", "send", "share",
		},
	}
	autoPickGroupReleaseChoice = autoPickTermGroup{
		reason: "releasing, deploying, or merging to main",
		terms: []string{
			"发版", "发布", "自动发版", "上线", "部署", "合入", "合并", "再合", "随版发", "随下一版发",
			"merge to main", "merge", "release", "deploy", "deployment", "rollout", "ship",
		},
	}
	autoPickGroupReleaseBody = autoPickTermGroup{
		reason: "releasing, deploying, or merging to main",
		terms: []string{
			"自动发版", "云端发版", "发版搬云端", "发布版本", "合并上线", "合入上线", "合并发布", "合发",
			"随版发", "随下一版发",
			"merge to main", "release", "deploy", "deployment", "rollout", "ship",
		},
	}
	autoPickGroupRulesChoice = autoPickTermGroup{
		reason: "changing prompts, rules, or skills",
		terms: []string{
			"提示词", "规则", "模板", "长期偏好", "偏好", "写进 skill", "改 skill", "修 skill", "更新 skill", "新增 skill",
			"instructions", "instructions.md", "router.md", "claude.md", "agents.md", "skill.md",
			"system prompt", "prompt", "rules", "template", "preference", "preferences", "skill", "skills",
		},
	}
	autoPickGroupRulesBody = autoPickTermGroup{
		reason: "changing prompts, rules, or skills",
		terms: []string{
			"提示词", "长期规则", "改规则", "修改规则", "更新规则", "规则补丁", "指令模板", "长期偏好", "偏好日更", "偏好补丁",
			"写进 skill", "改 skill", "修 skill", "更新 skill", "新增 skill", "skill 修改稿", "skill.md",
			"instructions.md", "instructions", "router.md", "claude.md", "agents.md",
			"system prompt", "prompt template", "standing rules", "edit the prompt", "rules", "skill", "skills",
		},
	}
	autoPickGroupHostConfig = autoPickTermGroup{
		reason: "lasting host or environment changes",
		terms: []string{
			"宿主机", "全局配置", "本机配置", "dotfiles", "gitconfig", "zshrc", "bashrc", "shell 别名", "去别名", "改别名", "切别名", "终端别名", "别名",
			"切模型", "换模型", "安装软件", "装软件", "装包", "装上", "重装", "关掉自动更新", "停服务",
			"brew install", "apt install", "npm install -g",
			"系统定时", "定时任务", "cron", "crontab", "launchd", "systemd",
			"网关", "切流", "切路由", "容器内存", "镜像配置", "swap", "生产环境", "线上配置", "改配置", "全局开关",
			"台机器", "六机", "两台装", "跨机",
			"host config", "global config", "shell alias", "production config", "gateway",
		},
	}
	autoPickGroupVisualBundled = autoPickTermGroup{
		reason: "subjective visual, copy, or bundled choices",
		terms: []string{
			"交互稿", "原型稿", "视觉", "配色", "色板", "图标", "排版", "文案", "提示文字", "样式", "布局", "对齐稿", "设计稿",
			"命名", "起名", "按钮大小", "对比图", "可点页面", "选方向", "挑一版", "选一版", "按这稿",
			"```svg", "<svg", "```mermaid",
			"技术债", "旧债", "旧问题", "静默错误清单", "每日静默错误", "巡检清单", "多选", "挑项", "选哪版", "标忽略", "连续三轮没选",
			"接手", "换人重做", "换人从头重做",
			"mockup", "wireframe", "prototype", "visual", "icon", "palette", "copywriting", "layout", "typography",
			"tech debt", "techdebt", "backlog",
		},
	}
	autoPickGroupReadonlyMutation = autoPickTermGroup{
		reason: "active mutation inside readonly_diagnose",
		terms: []string{
			"发测试", "测试卡", "测试消息", "点真机", "真机", "改设置", "修改设置", "改配置", "修改配置",
			"轮换", "重启服务", "重启 hub", "写代码", "改代码", "修改代码", "修码", "提交代码", "改文件", "修改文件",
			"send test", "tap device", "change setting", "modify config", "edit file", "write code", "restart service",
		},
	}
)

var (
	// Explicit safe negation clauses that state a bounded local round will NOT
	// merge, release, push, or edit prompts/rules. Masked before scanning those
	// respective groups so "先不合并"/"不改提示词"/"不推送" do not self-block.
	autoPickReleaseNegations = strings.NewReplacer(
		"先不合并", " ", "暂不合并", " ", "不合并", " ", "未合并", " ",
		"先不合入", " ", "暂不合入", " ", "不合入", " ", "未合入", " ", "暂未合", " ",
		"不合不发", " ", "不发版", " ", "暂不发版", " ", "不上线", " ", "暂不上线", " ",
		"不部署", " ", "不推送", " ", "不外发", " ",
		"without merging", " ", "do not merge", " ", "don't merge", " ", "not merged", " ", "not merge", " ", "no merge", " ", "unmerged", " ",
		"no release", " ", "not release", " ", "no deploy", " ", "not deploy", " ", "no push", " ", "not push", " ", "without pushing", " ",
	)
	autoPickRuleNegations = strings.NewReplacer(
		"不改提示词", " ", "未改提示词", " ", "不改规则", " ", "未改规则", " ", "不改模板", " ",
		"按 3 轮规则", " ", "按三轮规则", " ", "按规则", " ",
		"no prompt", " ", "no rule", " ",
	)
	autoPickDeleteNegations = strings.NewReplacer(
		"不删除", " ", "未删除", " ", "没有删除", " ", "不会删除", " ", "不删改", " ",
		"no delete", " ", "not delete", " ", "without deleting", " ",
	)
)

func matchAutoPickGroups(text string, groups []autoPickTermGroup) string {
	for _, group := range groups {
		for _, term := range group.terms {
			if containsAutoPickTerm(text, term) {
				return group.reason
			}
		}
	}
	return ""
}

// autoPickBlockCheck is a fail-closed backstop that scans the recommended
// choice, card body, and rollback separately so non-recommended options and
// local rollback steps (e.g. "git reset" / "丢弃未合入分支") do not falsely
// block eligible whitelisted actions while all 7 red-line groups stay enforced.
func autoPickBlockCheck(action, text, choice, rollback string) autoPickBlockResult {
	choiceLower := strings.ToLower(choice)
	textLower := strings.ToLower(text)
	rollbackLower := strings.ToLower(rollback)

	// 1. Recommended option: strict scan across all 7 red-line groups.
	choiceNoDelete := autoPickDeleteNegations.Replace(choiceLower)
	choiceNoRelease := autoPickReleaseNegations.Replace(choiceLower)
	choiceNoRule := autoPickRuleNegations.Replace(choiceLower)
	if r := matchAutoPickGroups(choiceLower, []autoPickTermGroup{
		autoPickGroupSpending,
		autoPickGroupCredentials,
		autoPickGroupHostConfig,
		autoPickGroupVisualBundled,
	}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "choice"}
	}
	if r := matchAutoPickGroups(choiceNoDelete, []autoPickTermGroup{autoPickGroupDeleteChoice}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "choice"}
	}
	if r := matchAutoPickGroups(choiceNoRelease, []autoPickTermGroup{autoPickGroupExternalSend, autoPickGroupReleaseChoice}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "choice"}
	}
	if r := matchAutoPickGroups(choiceNoRule, []autoPickTermGroup{autoPickGroupRulesChoice}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "choice"}
	}

	// 2. Action-specific guard for readonly_diagnose.
	if action == autoPickActionReadonlyDiagnose {
		if r := matchAutoPickGroups(choiceLower, []autoPickTermGroup{autoPickGroupReadonlyMutation}); r != "" {
			return autoPickBlockResult{Reason: r, Scope: "action"}
		}
	}

	// 3. Card body: high-risk topic red lines (non-recommended options are excluded).
	textNoDelete := autoPickDeleteNegations.Replace(textLower)
	textNoRelease := autoPickReleaseNegations.Replace(textLower)
	textNoRule := autoPickRuleNegations.Replace(textLower)
	if r := matchAutoPickGroups(textLower, []autoPickTermGroup{
		autoPickGroupSpending,
		autoPickGroupCredentials,
		autoPickGroupHostConfig,
		autoPickGroupVisualBundled,
	}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "text"}
	}
	if r := matchAutoPickGroups(textNoDelete, []autoPickTermGroup{autoPickGroupDeleteBody}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "text"}
	}
	if r := matchAutoPickGroups(textNoRelease, []autoPickTermGroup{autoPickGroupExternalSend, autoPickGroupReleaseBody}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "text"}
	}
	if r := matchAutoPickGroups(textNoRule, []autoPickTermGroup{autoPickGroupRulesBody}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "text"}
	}

	// 4. Rollback instruction: allow local revert/reset/discard wording, but still
	// block spending and external sending/publishing.
	rollbackNoRelease := autoPickReleaseNegations.Replace(rollbackLower)
	if r := matchAutoPickGroups(rollbackLower, []autoPickTermGroup{autoPickGroupSpending}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "rollback"}
	}
	if r := matchAutoPickGroups(rollbackNoRelease, []autoPickTermGroup{autoPickGroupExternalSend}); r != "" {
		return autoPickBlockResult{Reason: r, Scope: "rollback"}
	}
	return autoPickBlockResult{}
}

func autoPickBlockedReason(action, text, choice, rollback string) string {
	return autoPickBlockCheck(action, text, choice, rollback).Reason
}

func autoPickWarning(reason string) string {
	if reason == "" {
		return ""
	}
	return "auto-pick not scheduled: " + reason + "; the question remains a manual decision"
}
