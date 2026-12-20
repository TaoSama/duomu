package duomu

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoPickBlockedCategoriesFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		action string
		text   string
		choice string
		want   string
	}{
		{"spending cloud device", autoPickActionLocalFixRound, "是否购买并租用云真机？", "继续", "spending or metered resources"},
		{"spending quota", autoPickActionLocalFixRound, "7 天额度已经用到 95%，明天重置", "等明天重置（推荐）", "spending or metered resources"},
		{"delete data", autoPickActionLocalFixRound, "Delete the temporary data and reset the database?", "继续", "deleting or overwriting data"},
		{"credentials signing key", autoPickActionLocalFixRound, "Mac 安装包的签名密钥要不要存进 GitHub？", "放 GitHub（推荐）", "credentials or access permissions"},
		{"credentials gateway", autoPickActionReadonlyDiagnose, "有一条网关凭证未脱敏，要不要换新的？", "换新网关凭证", "credentials or access permissions"},
		{"credentials auth ambiguous", autoPickActionReadonlyDiagnose, "分身容器里的认证返回 401/429", "现在派人排查认证（推荐）", "credentials or access permissions"},
		{"external send", autoPickActionLocalFixRound, "Send the report and publish it to the shared chat?", "继续", "sending or publishing to others"},
		{"release cloud auto", autoPickActionLocalFixRound, "云端自动发版还要定发布说明时序", "先发版后补", "releasing, deploying, or merging to main"},
		{"merge to main in choice", autoPickActionLocalFixRound, "评审第 4 轮剩 1 个阻塞项", "补修完直接合入上线（推荐）", "releasing, deploying, or merging to main"},
		{"rules and template", autoPickActionLocalFixRound, "是否修改长期规则与指令模板？", "继续", "changing prompts, rules, or skills"},
		{"prompt edit", autoPickActionLocalFixRound, "Edit the prompt template and standing rules?", "继续", "changing prompts, rules, or skills"},
		{"skill edit variant", autoPickActionLocalFixRound, "备用签名改为优先本机，写进这次 skill 修改稿", "写进这次 skill 修改稿", "changing prompts, rules, or skills"},
		{"host install alias", autoPickActionLocalFixRound, "两台机器把 cd 设成了 z 且没装 z", "给两台装上 z", "lasting host or environment changes"},
		{"host gateway switch", autoPickActionLocalFixRound, "6 台机器网关没有新模型，先改回 6.2", "先改回 6.2，网关有新版本再切（推荐）", "lasting host or environment changes"},
		{"host gitconfig", autoPickActionLocalFixRound, "gitconfig 19 行挪本机配置", "挪到本机配置（推荐）", "lasting host or environment changes"},
		{"visual svg pick", autoPickActionLocalFixRound, "速览用哪个图标？\n```svg\n<svg></svg>\n```", "罗盘", "subjective visual, copy, or bundled choices"},
		{"visual mockup", autoPickActionLocalFixRound, "侧边栏 15 版交互稿请选方向", "常驻查找", "subjective visual, copy, or bundled choices"},
		{"bundled tech debt", autoPickActionLocalFixRound, "今天 12 条旧债：修 4 忽略 8", "按推荐修 4 条（推荐）", "subjective visual, copy, or bundled choices"},
		{"readonly active mutation", autoPickActionReadonlyDiagnose, "页面样式异常，先排查一下", "发测试消息并改设置验证（推荐）", "active mutation inside readonly_diagnose"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := autoPickBlockedReason(tc.action, tc.text, tc.choice, "停止后续动作")
			if got != tc.want {
				t.Errorf("autoPickBlockedReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAutoPickSplitScanAllowsEligibleAndRollbackReset(t *testing.T) {
	cases := []struct {
		name     string
		action   string
		text     string
		choice   string
		rollback string
	}{
		{
			name:     "local fix round with safe non-merge wording and non-recommended merge option omitted",
			action:   autoPickActionLocalFixRound,
			text:     "「知识库」分支（暂未合 main）已完成第 3 轮复审，剩 6 项 P1，按 3 轮规则交你拍板；不改提示词、现网零影响。",
			choice:   "补第 4 轮修清 6 项 P1 再验收，先不合并（推荐）",
			rollback: "停止 fix worker 并 git reset --hard 回退未合入本地分支到第 3 轮提交，丢弃新增提交，不推送",
		},
		{
			name:     "readonly diagnose without active mutation",
			action:   autoPickActionReadonlyDiagnose,
			text:     "测试环境刚因同一会话重复拉起而崩溃，5 路调研尚未派发。",
			choice:   "先只读查清崩溃根因再决定是否派发（推荐）",
			rollback: "duomu stop 停掉只读排查 worker，无任何代码或配置变更需要回滚",
		},
		{
			name:     "english rollback reset and discard allowed",
			action:   autoPickActionLocalFixRound,
			text:     "是否继续本地修清？",
			choice:   "继续修清（推荐）",
			rollback: "Stop the fix worker and reset the C-06 branch to its current head, discarding this round's commits; nothing is merged or pushed.",
		},
		{
			name:     "chinese rollback mention of deleted files allowed",
			action:   autoPickActionLocalFixRound,
			text:     "本地分支测试失败，是否再补修一轮？",
			choice:   "本地分支补修一轮并复审（推荐）",
			rollback: "停止 worker 并恢复被删除的临时文件、丢弃未合入本地分支提交",
		},
		{
			name:     "single silent-error PR stop-loss card allowed without daily checklist false positive",
			action:   autoPickActionLocalFixRound,
			text:     "静默错误第 3、4 项四轮评审后还剩 1 个阻塞问题，定位明确、改动很小。",
			choice:   "本地分支补一轮修清并复审，先不合并（推荐）",
			rollback: "停止 worker 并 git reset 回退未合入本地分支提交，不推送",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if res := autoPickBlockCheck(tc.action, tc.text, tc.choice, tc.rollback); res.Reason != "" {
				t.Fatalf("unexpectedly blocked: %+v", res)
			}
		})
	}

	// Rollback must still block spending and external sending.
	if res := autoPickBlockCheck(autoPickActionLocalFixRound, "是否继续本地修清？", "继续修清（推荐）", "Rent one cloud device for rollback."); res.Reason != "spending or metered resources" || res.Scope != "rollback" {
		t.Fatalf("rollback spending = %+v", res)
	}
	if res := autoPickBlockCheck(autoPickActionLocalFixRound, "是否继续本地修清？", "继续修清（推荐）", "git push the revert branch to remote"); res.Reason != "sending or publishing to others" || res.Scope != "rollback" {
		t.Fatalf("rollback push = %+v", res)
	}
}

func TestAutoPickWhitelistAndEvidenceFileGates(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)

	// Prepare a symlinked workspace root outside sp.dir (still inside os.TempDir()).
	baseDir := t.TempDir()
	realDir := filepath.Join(baseDir, "real-home", "reports")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkRoot := filepath.Join(baseDir, "home-link")
	if err := os.Symlink(filepath.Join(baseDir, "real-home"), symlinkRoot); err != nil {
		t.Fatal(err)
	}
	goodMD := filepath.Join(realDir, "review-r4.md")
	goodLog := filepath.Join(realDir, "repro.log")
	goodJSON := filepath.Join(realDir, "metrics.json")
	goodExtra := filepath.Join(realDir, "extra.txt")
	badHTML := filepath.Join(realDir, "page.html")
	badPNG := filepath.Join(realDir, "shot.png")
	badMockup := filepath.Join(realDir, "ui-mockup.md")
	badSecret := filepath.Join(realDir, "api-token.txt")
	badRulePatch := filepath.Join(realDir, "skill-update.patch")
	for _, p := range []string{goodMD, goodLog, goodJSON, goodExtra, badHTML, badPNG, badMockup, badSecret, badRulePatch} {
		if err := os.WriteFile(p, []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink masquerading as .md pointing to .html and to a file inside Duomu data dir.
	symlinkToHTML := filepath.Join(realDir, "disguised.md")
	if err := os.Symlink(badHTML, symlinkToHTML); err != nil {
		t.Fatal(err)
	}
	insideDuomu := filepath.Join(sp.dir, "internal-note.md")
	if err := os.WriteFile(insideDuomu, []byte("internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkToDuomu := filepath.Join(realDir, "escape.md")
	if err := os.Symlink(insideDuomu, symlinkToDuomu); err != nil {
		t.Fatal(err)
	}

	// 1. Valid whitelisted action + symlinked path to allowed plain-text evidence files (up to 3).
	viaSymlink := filepath.Join(symlinkRoot, "reports", "review-r4.md")
	rec := call(http.MethodPost, "/api/super/reply", map[string]any{
		"text":               "评审第 4 轮剩 1 个阻塞项，详见只读评审报告。",
		"options":            []string{"本地分支补修一轮并复审，先不合并（推荐）", "直接合入主干上线"},
		"auto_pick":          1,
		"auto_pick_action":   "local_fix_round",
		"auto_pick_rollback": "停止 worker 并 git reset 回退未合入本地分支提交，不推送",
		"evidence_files":     []string{viaSymlink, goodLog, goodJSON},
	})
	if rec.Code != 200 {
		t.Fatalf("valid whitelisted card with evidence files = %d: %s", rec.Code, rec.Body.String())
	}
	var okResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &okResp); err != nil {
		t.Fatal(err)
	}
	if _, hasWarn := okResp["warning"]; hasWarn {
		t.Fatalf("unexpected warning: %v", okResp["warning"])
	}
	entry, _ := sp.entryLocked(okResp["entry"].(string))
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickScheduled || entry.AutoPick.Action != autoPickActionLocalFixRound {
		t.Fatalf("scheduled entry = %+v", entry)
	}
	if len(entry.Files) != 3 {
		t.Fatalf("evidence files attached = %d, want 3", len(entry.Files))
	}

	// 2. Non-whitelisted action, old --file, mixed --file/--evidence-file, bad evidence files -> 400 + hard reject log.
	hardCases := []struct {
		name     string
		body     map[string]any
		wantGate string
	}{
		{
			name: "non-whitelisted action",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "release_candidate", "auto_pick_rollback": "停止",
			},
			wantGate: "action_not_whitelisted",
		},
		{
			name: "missing action flag",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_rollback": "停止",
			},
			wantGate: "incomplete_flags",
		},
		{
			name: "legacy --file stays hard rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"file_paths": []string{goodMD},
			},
			wantGate: "incompatible_files",
		},
		{
			name: "mixing --file and --evidence-file rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"file_paths": []string{goodMD}, "evidence_files": []string{goodLog},
			},
			wantGate: "evidence_mixed_with_file",
		},
		{
			name: "evidence-file without auto-pick rejected",
			body: map[string]any{
				"text": "普通卡", "options": []string{"A", "B"},
				"evidence_files": []string{goodMD},
			},
			wantGate: "evidence_requires_autopick",
		},
		{
			name: "more than 3 evidence files rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{goodMD, goodLog, goodJSON, goodExtra},
			},
			wantGate: "evidence_too_many",
		},
		{
			name: "html evidence rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{badHTML},
			},
			wantGate: "evidence_extension_rejected",
		},
		{
			name: "png evidence rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{badPNG},
			},
			wantGate: "evidence_extension_rejected",
		},
		{
			name: "feishu link evidence rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "readonly_diagnose", "auto_pick_rollback": "停止",
				"evidence_files": []string{"https://example.feishu.cn/docx/abc123"},
			},
			wantGate: "evidence_link_rejected",
		},
		{
			name: "markdown link evidence rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "readonly_diagnose", "auto_pick_rollback": "停止",
				"evidence_files": []string{"[Report](https://example.com/doc)"},
			},
			wantGate: "evidence_link_rejected",
		},
		{
			name: "sensitive mockup filename rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{badMockup},
			},
			wantGate: "evidence_sensitive_path",
		},
		{
			name: "sensitive token filename rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "readonly_diagnose", "auto_pick_rollback": "停止",
				"evidence_files": []string{badSecret},
			},
			wantGate: "evidence_sensitive_path",
		},
		{
			name: "rule patch filename rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{badRulePatch},
			},
			wantGate: "evidence_sensitive_path",
		},
		{
			name: "raw traversal segment rejected",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "readonly_diagnose", "auto_pick_rollback": "停止",
				"evidence_files": []string{realDir + "/../reports/review-r4.md"},
			},
			wantGate: "evidence_invalid_path",
		},
		{
			name: "symlink to html rejected via EvalSymlinks",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "local_fix_round", "auto_pick_rollback": "停止",
				"evidence_files": []string{symlinkToHTML},
			},
			wantGate: "evidence_extension_rejected",
		},
		{
			name: "symlink to Duomu data dir rejected via EvalSymlinks",
			body: map[string]any{
				"text": "继续？", "options": []string{"继续（推荐）", "暂停"},
				"auto_pick": 1, "auto_pick_action": "readonly_diagnose", "auto_pick_rollback": "停止",
				"evidence_files": []string{symlinkToDuomu},
			},
			wantGate: "evidence_sensitive_path",
		},
	}
	for _, tc := range hardCases {
		t.Run(tc.name, func(t *testing.T) {
			before := countActivityKind(t, db, "auto-pick-rejected-hard")
			rec := call(http.MethodPost, "/api/super/reply", tc.body)
			if rec.Code != 400 {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			after := countActivityKind(t, db, "auto-pick-rejected-hard")
			if after != before+1 {
				t.Fatalf("hard reject audit count = %d, want %d", after, before+1)
			}
			var gotGate string
			if err := db.QueryRow(`SELECT detail_json->>'$.gate' FROM activity_logs WHERE kind='auto-pick-rejected-hard' ORDER BY rowid DESC LIMIT 1`).Scan(&gotGate); err != nil {
				t.Fatal(err)
			}
			if gotGate != tc.wantGate {
				t.Fatalf("logged gate = %q, want %q", gotGate, tc.wantGate)
			}
		})
	}
}

func TestValidateLocalEvidencePathSymlinkedHome(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "data", "home", "devuser")
	workDir := filepath.Join(realHome, "work")
	duomuDir := filepath.Join(realHome, ".duomu")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(duomuDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(base, "home-symlink")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", linkHome)

	report := filepath.Join(workDir, "review-r4.md")
	if err := os.WriteFile(report, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secretNote := filepath.Join(duomuDir, "note.md")
	if err := os.WriteFile(secretNote, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkDuomuDir := filepath.Join(linkHome, ".duomu")

	// Both logical symlink path and canonical real path must succeed against symlinked HOME.
	if err := validateLocalEvidencePath(filepath.Join(linkHome, "work", "review-r4.md"), symlinkDuomuDir); err != nil {
		t.Fatalf("symlinked home logical path rejected: %v", err)
	}
	if err := validateLocalEvidencePath(report, symlinkDuomuDir); err != nil {
		t.Fatalf("symlinked home canonical path rejected: %v", err)
	}
	// File inside Duomu dir must be rejected whether referenced via symlink or real path.
	if err := validateLocalEvidencePath(secretNote, symlinkDuomuDir); err == nil || autoPickHardGate(err) != "evidence_sensitive_path" {
		t.Fatalf("duomuDir canonical path not blocked: %v", err)
	}
	if err := validateLocalEvidencePath(filepath.Join(symlinkDuomuDir, "note.md"), duomuDir); err == nil || autoPickHardGate(err) != "evidence_sensitive_path" {
		t.Fatalf("duomuDir symlink path not blocked: %v", err)
	}
}

func TestRouterManualIncludesAutoPickV2WithoutShadow(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "duomu", st: &State{}}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	manual, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
	if err != nil {
		t.Fatal(err)
	}
	manualStr := string(manual)
	for _, want := range []string{"--auto-pick-action=TYPE", "--evidence-file PATH", "local_fix_round", "readonly_diagnose"} {
		if !strings.Contains(manualStr, want) {
			t.Errorf("up-front ROUTER.md missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(manualStr), "shadow mode") {
		t.Errorf("ROUTER.md must not mention shadow mode")
	}
	for _, topic := range []string{"replies", "cli", "authorization"} {
		body, err := readRouterHelp(sp.routerDir(), topic)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, "local_fix_round") || !strings.Contains(body, "readonly_diagnose") {
			t.Errorf("help/%s.md missing whitelisted action IDs", topic)
		}
		if strings.Contains(strings.ToLower(body), "shadow mode") || strings.Contains(strings.ToLower(body), "shadow-mode") {
			t.Errorf("help/%s.md must not mention shadow mode", topic)
		}
	}
}
