// Regression tests for OKR goals page faults (F1–F6, F8–F10, F11b).
// node --test scripts/test/okr-goals-fixes.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { createTopicReplyHarness } from "./topic-reply-harness.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function loadPureTopics(lang = "zh") {
  const ctx = {
    window: {},
    TextEncoder,
    AbortController,
    AbortSignal,
    URLSearchParams,
    DuomuI18n: {
      isEn: () => lang === "en",
      t: (k, v, zh) => {
        const dict = lang === "en" ? {
          "topic.sourceNote": "memory/{name} · Maintained by Duomu, editable directly{extra}",
          "topic.sourceNoteOkr": " · Items done for 3+ days are archived by Dream",
          "topic.archived": "Archived",
          "topic.cue.done": "Done",
          "topic.cue.doing": "In progress",
          "topic.cue.ready": "Ready",
          "topic.cue.confirm": "Needs decision",
        } : {};
        const tpl = dict[k] ?? zh ?? k;
        return v ? tpl.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : tpl;
      },
    },
  };
  for (const file of ["icons.js", "topics.js"]) vm.runInNewContext(readWeb(file), ctx);
  return ctx.window.duomuTopics;
}

const T = loadPureTopics("zh");

// F1: CRLF line endings must not drop key results or leave trailing \r in sourceHTML.
test("F1: parseOKR and sourceHTML handle Windows CRLF line endings", () => {
  const crlf = "## O1 跨平台目标\r\n- [~] **核心任务**：50%（话题：开发）\r\n- [x] **已完成**：100%\r\n";
  const okr = T.parseOKR(crlf);
  assert.equal(okr.objs.length, 1);
  assert.equal(okr.objs[0].items.length, 2);
  assert.equal(okr.open, 1);
  assert.equal(okr.objs[0].items[0].title, "核心任务");
  assert.equal(okr.objs[0].items[0].topic, "开发");
  assert.equal(okr.objs[0].items[0].progress, 0.5);
  const src = T.sourceHTML("okr.md", crlf, 2, esc);
  assert.doesNotMatch(src, /\r/, "sourceHTML must not leave raw CR characters");
  assert.match(src, /class="pt-src-l on" data-n="2"/);
});

// F5: okr-done.md archive link stays visible even when okr.md does not exist.
test("F5: goalsHTML shows okr-done.md footer link when okr.md is absent", () => {
  const html = T.goalsHTML({ loaded: true, exists: false, doneExists: true, objs: [], open: 0 }, new Map(), esc);
  assert.match(html, /还没有目标/);
  assert.match(html, /class="ptg-foot"/);
  assert.match(html, /data-pt-okr-done/);
  assert.doesNotMatch(html, /data-pt-okr="1"/, "missing okr.md should not render okr.md button");
  assert.doesNotMatch(html, /aria-hidden="true">·</, "no dangling separator when only okr-done.md exists");
});

// F6 (+ assistant Fault 1 + review P1 #3/#4): unified progress/target/date table across Chinese and English lines.
test("F6: parseOKR unified progress, target, date, edge-number, and colon rules", () => {
  const cases = [
    // [line, expectedProgress, note, extraChecks]
    ["- [ ] **DateOnly**：计划 2026/01/03 启动", 0, "YYYY/MM/DD must not parse as fraction"],
    ["- [ ] **USDate**：planned 01/03/2026 launch", 0, "MM/DD/YYYY must not parse as fraction"],
    ["- [~] **DateAndFrac**：2026/01/03 前完成 3/4", 0.75, "fraction after full date parses"],
    ["- [~] **ShortDateAndPct**：3/25 前上线，40%", 0.4, "3/25 前上线 is a date, 40% is progress"],
    ["- [~] **ShortDateEngAndPct**：by 3/25, 40%", 0.4, "by 3/25 is a date, 40% is progress"],
    ["- [~] **ShortDateDueExplicit**：due 4/18, progress 60%", 0.6, "due 4/18 is a date, progress 60% wins"],
    ["- [~] **ShortDateOnly**：on 12/1 launch", 0.55, "short date without progress falls back to doing ring"],
    ["- [~] **ShortDateDeadline**：3/25 截止，进度达到 40%", 0.4, "3/25 截止 ignored, 进度达到 40% parses"],
    ["- [~] **CompletedFracPeriod**：Completed 3/5.", 0.6, "trailing sentence period must not reject 3/5"],
    ["- [~] **DoneFracPeriod**：3/5 done.", 0.6, "English fraction followed by done."],
    ["- [~] **DecimalSlashLeft**：1.5/3", 0.55, "decimal numerator is not a count"],
    ["- [~] **DecimalSlashRight**：3/5.5", 0.55, "decimal denominator is not a count"],
    ["- [~] **CurrentProgressReach**：当前进度达到 40%", 0.4, "当前进度达到 40% is explicit progress"],
    ["- [~] **DoneApproxPct**：已完成 40% 左右", 0.4, "已完成 40% 左右 is explicit progress"],
    ["- [~] **EngProgressReached**：progress reached 40%", 0.4, "English progress reached 40%"],
    ["- [~] **TargetReachNoCue**：覆盖率达到 95%", 0.55, "达到 without progress cue is a target"],
    ["- [~] **GoalColonPct**：错误率目标：1%", 0.55, "错误率目标：1% is a target, not progress"],
    ["- [~] **TargetThenProgressComma**：目标 95%，进度 40%", 0.4, "progress clause wins after target clause"],
    ["- [~] **TargetThenProgressNoComma**：目标 95% 进度 40%", 0.4, "progress cue after target without comma"],
    ["- [~] **CommaThousandsPct**：进度 1,000%", 1, "1,000% clamps to 1 instead of reading 000% as 0"],
    ["- [~] **PctZero**：0%", 0, "0% explicit"],
    ["- [~] **PctBare60**：60%", 0.6, "**title**：60% keeps working"],
    ["- [~] **PctExplicit60**：进度 60%", 0.6, "进度 60% keeps working"],
    ["- [~] **Pct100**：100%", 1, "100%"],
    ["- [~] **PctOver**：120%", 1, "120% clamps to 1"],
    ["- [~] **Pct1000**：1000%", 1, "1000% clamps to 1"],
    ["- [~] **PctDec**：33.5%", 0.335, "33.5% parses as 0.335"],
    ["- [~] **PctNeg**：-20%", 0.55, "negative percentage ignored"],
    ["- [~] **PctNegThenPos**：耗时 -20%，进度 80%", 0.8, "positive percentage after negative delta parses"],
    ["- [~] **FracNeg**：-3/5", 0.55, "negative fraction ignored"],
    ["- [ ] **UrlOnly**：见 https://example.com/1/2", 0, "URL path digits ignored"],
    ["- [~] PlainAsciiColon: 80% done", 0.8, "plain ASCII colon splits title/detail", { title: "PlainAsciiColon", detail: "80% done" }],
    ["- [~] Meeting at 14:30: 50% done", 0.5, "time colon kept in title", { title: "Meeting at 14:30", detail: "50% done" }],
    ["- [ ] Check https://example.com/path", 0, "URL scheme colon kept in title", { title: "Check https://example.com/path", detail: "" }],
    // Real lines from assistant/README.md:
    ["- [ ] **笔记增量同步失败率**：降到 0.5% 以下，5月5日前完成（话题：晨光离线阅读）", 0, "unstarted 0.5% 以下 shows 0", { topic: "晨光离线阅读" }],
    ["- [~] **笔记增量同步失败率推进**：降到 0.5% 以下，4月18日前完成，2/4 模块（话题：晨光离线阅读）", 0.5, "2/4 wins over 0.5% 以下"],
    ["- [ ] **离线缓存冲突率**：离线缓存冲突率压到 1% 以下", 0, "unstarted 1% 以下 shows 0"],
    ["- [~] **离线缓存冲突率推进**：压到 1% 以下，已完成 3/5 个场景", 0.6, "3/5 wins over 1% 以下"],
    ["- [x] **批量上传回归测试**：已完成 1000 张照片的批量上传回归测试（话题：极光相册同步性能）", 1, "done item stays 1"],
    ["- [x] **中文分词查询耗时**：10 万条笔记实测 95ms（≤120ms 目标达成，索引体积缩小 35%，回归全绿），100%（话题：笔记搜索）", 1, "done item with metrics stays 1"],
    // Dated [x] completion lines:
    ["- [x] **标题**：detail 2027-01-03 完成（话题：X）", 1, "dated [x] line keeps detail, topic, and progress 1", { title: "标题", detail: "detail 2027-01-03 完成", topic: "X" }],
    ["- [x] **发布验收**：3/25 前上线，已完成 2027-01-03 完成（话题：发布）", 1, "dated [x] line with short date stays 1", { topic: "发布" }],
    // Target/limit & unstarted rules:
    ["- [ ] **错误率目标**：错误率降到 1% 以下", 0, "unstarted 错误率降到 1% 以下 shows 0"],
    ["- [ ] **未开始裸百分比**：错误率 1%", 0, "unstarted bare % shows 0"],
    ["- [ ] **未开始显式进度**：进度 40%", 0.4, "unstarted explicit 进度 40% shows 0.4"],
    ["- [ ] **未开始预计左右**：预计 50% 左右", 0, "unstarted 50% 左右 without progress cue shows 0"],
    ["- [~] **目标与显式进度共存**：错误率降到 1% 以下，进度 60%", 0.6, "explicit 进度 60% wins over target 1% 以下"],
    ["- [~] **裸百分比让位于分数**：错误率 1%，3/5 完成", 0.01, "under bare-%-before-n/m ranking without target word, bare 1% wins (same as main)"],
    ["- [~] **英文下限目标**：keep error rate under 0.5%, 2/4 modules", 0.5, "2/4 wins over under 0.5%"],
    ["- [~] **英文达标目标**：keep uptime at least 99.9%", 0.55, "at least 99.9% is target"],
    ["- [~] **中文达标目标**：命中率提升到 95% 以上", 0.55, "提升到 95% 以上 is target"],
    ["- [~] **中文上限目标**：控制在 5% 以内", 0.55, "控制在 5% 以内 is target"],
    // Re-review P1 #2 & #3 phrases:
    ["- [~] **WeekGoalDonePct**：本周目标已完成 40%", 0.4, "本周目标已完成 40% is governed by 已完成"],
    ["- [~] **EngGoalProgress**：Goal progress: 40%", 0.4, "Goal progress: 40% is governed by progress"],
    ["- [~] **ReleaseTasksFrac**：完成 3/5 发布任务", 0.6, "完成 3/5 发布任务 is governed by 完成"],
    ["- [~] **StuckModulesFrac**：进度卡在 1/5 个模块", 0.2, "进度卡在 1/5 个模块 is governed by 进度"],
    // 20+ additional realistic Chinese & English OKR lines:
    ["- [~] **GoalColonDoneFrac**：本周目标：3/5 完成", 0.6, "trailing 完成 governs 3/5 after 目标"],
    ["- [~] **GoalColonDonePct**：本周目标：40% 已完成", 0.55, "trailing 已完成 is not explicit; 目标 drops 40% to neutral ring"],
    ["- [~] **CompletionDegree**：完成度 40%", 0.4, "完成度 40% is governed by 完成"],
    ["- [~] **AdvanceFrac**：已推进 3/5 个用例", 0.6, "推进 governs 3/5"],
    ["- [~] **ProgressThenShortDate**：进度 3/25，预计 4/10 上线", 0.12, "explicit 进度 3/25 kept; 4/10 上线 ignored as date"],
    ["- [~] **ShortDateThenExplicit**：4/18 上线，已完成 60%", 0.6, "4/18 上线 ignored; 已完成 60% parses"],
    ["- [~] **ShortDateDayChar**：4/18 号前完成，进度 75%", 0.75, "4/18 号 ignored; 进度 75% parses"],
    ["- [~] **ShortDateDueDate**：3/25 到期，2/5 模块", 0.4, "3/25 到期 ignored; 2/5 parses"],
    ["- [~] **StuckNoCue**：卡在 1/5 个模块", 0.2, "1/5 个模块 without date cue parses"],
    ["- [~] **MetricShrinkThenProgress**：索引体积缩小 35%，进度 80%", 0.8, "explicit 进度 80% beats bare 35%"],
    ["- [~] **DoneThenEstimate**：已完成 3/5，预计还需 20%", 0.6, "explicit 已完成 3/5 beats bare 20%"],
    ["- [~] **ProgressWithParenPct**：进度：2/4（50%）", 0.5, "matching frac and pct give 0.5"],
    ["- [~] **CurrentDoneEng**：Currently 40% done", 0.4, "English trailing done governs 40%"],
    ["- [~] **CurrentProgEng**：Current progress 40%", 0.4, "English progress governs 40%"],
    ["- [~] **DoneOfTasksEng**：3/5 milestones done", 0.6, "bare 3/5 milestones on [~]"],
    ["- [~] **EngDateBeforeFrac**：before 3/25, completed 3/4.", 0.75, "before 3/25 ignored; completed 3/4. parses"],
    ["- [~] **EngTargetAndProgress**：Target <1% failure, progress 70%", 0.7, "Target <1% ignored; progress 70% parses"],
    ["- [~] **EngAboveTargetOnly**：keep coverage above 90%", 0.55, "above 90% is target"],
    ["- [~] **EngLessThanTarget**：latency drop less than 5%", 0.55, "less than 5% is target"],
    ["- [~] **CurrentTargetColon**：当前目标：1%", 0.55, "当前目标：1% is target"],
    ["- [~] **CurrentBoundOnly**：目前错误率降到 1% 以下", 0.55, "目前 + 降到 1% 以下 is target"],
    ["- [ ] **UnstartedDateAndTarget**：3/25 前把崩溃率降到 0.5% 以下", 0, "unstarted date + target shows 0"],
    ["- [ ] **HelpOkrWaiting**：等新集群就绪 触发：新集群就绪后（话题：集群）", 0, "help:okr waiting item stays 0", { topic: "集群" }],
    ["- [~] **HelpOkrDoing**：3/4 完成（话题：任务浮层）", 0.75, "help:okr doing n/m item", { topic: "任务浮层" }],
    ["- [x] **HelpOkrDoneDated**：回归全绿 2027-01-03 完成（话题：发布）", 1, "help:okr done dated item", { topic: "发布" }],
    // All 30 independent review phrases (third review):
    ["- [~] **Rev01**：当前进度达到 40%", 0.4, "rev 1"],
    ["- [~] **Rev02**：Completed 3/5.", 0.6, "rev 2"],
    ["- [~] **Rev03**：3/25 前上线，40%", 0.4, "rev 3"],
    ["- [~] **Rev04**：本周目标已完成 40%", 0.4, "rev 4"],
    ["- [~] **Rev05**：完成 3/5 发布任务", 0.6, "rev 5"],
    ["- [~] **Rev06**：进度卡在 1/5 个模块", 0.2, "rev 6"],
    ["- [~] **Rev07**：预计 6/20 完成，当前进度 70%", 0.7, "rev 7: trailing 完成 not explicit; 当前进度 70% wins"],
    ["- [~] **Rev08**：计划 5/20 发布，现已验收 80%", 0.8, "rev 8: bare 80% beats bare 5/20"],
    ["- [~] **Rev09**：计划在 6/15 交付，已验收 75%", 0.75, "rev 9: bare 75% beats bare 6/15"],
    ["- [~] **Rev10**：目标 95% 完成率，已完成 2/5 项", 0.4, "rev 10: 目标 drops 95%; 已完成 2/5 wins"],
    ["- [~] **Rev11**：目标 90% 完成率，当前进度 35%", 0.35, "rev 11: 目标 drops 90%; 当前进度 35% wins"],
    ["- [~] **Rev12**：本月交付进度已达 68%", 0.68, "rev 12"],
    ["- [~] **Rev13**：压测进展为 7/12 组", 7 / 12, "rev 13"],
    ["- [~] **Rev14**：已完成 11/20 个测试场景", 0.55, "rev 14"],
    ["- [~] **Rev15**：文档翻译已完成 82.5%", 0.825, "rev 15"],
    ["- [~] **Rev16**：告警误报率降至 2% 以下", 0.55, "rev 16"],
    ["- [~] **Rev17**：覆盖率目标 90%，目前 45%", 0.45, "rev 17"],
    ["- [~] **Rev18**：迁移进度 4/9，错误率低于 2%", 4 / 9, "rev 18"],
    ["- [~] **Rev19**：目标延时低于 50ms，进度 25%", 0.25, "rev 19"],
    ["- [~] **Rev20**：Rollout progress is 32%", 0.32, "rev 20"],
    ["- [~] **Rev21**：Completed 8/16 batches.", 0.5, "rev 21"],
    ["- [~] **Rev22**：Due 7/24, progress 63%", 0.63, "rev 22"],
    ["- [~] **Rev23**：计划 2027/8/12 验收，已完成 12/15", 0.8, "rev 23"],
    ["- [~] **Rev24**：回归验收 9/12，剩余三个", 0.75, "rev 24"],
    ["- [~] **Rev25**：目标可用性不低于 99.9%", 0.55, "rev 25"],
    ["- [~] **Rev26**：书稿完成 6/10 章，等待校对", 0.6, "rev 26"],
    ["- [~] **Rev27**：本季目标推进至 72%", 0.72, "rev 27"],
    ["- [~] **Rev28**：缓存命中率提高到 95%，进度 3/8", 0.375, "rev 28"],
    ["- [~] **Rev29**：首批灰度已完成 1,200%", 1, "rev 29"],
    ["- [~] **Rev30**：预计于 5/15 完成，实际进度 80%", 0.8, "rev 30"],
    // Fourth review phrases (rule 1: progress cue before the number always wins over intervening target word):
    ["- [~] **Rev31**：目前已完成目标的 40%，剩余 3/5 待处理", 0.4, "rev 31: 已完成 before 40% wins over 目标 and 3/5"],
    ["- [~] **Rev32**：已完成季度目标的 75%，还差 1/4", 0.75, "rev 32: 已完成 before 75% wins over 季度目标 and 1/4"],
    ["- [~] **Rev33**：已完成年度目标的 60%", 0.6, "rev 33: 已完成 before 60% wins over 年度目标"],
  ];
  const md = ["## O1 Table", ...cases.map(([line]) => line)].join("\n");
  const okr = T.parseOKR(md);
  assert.equal(okr.objs.length, 1);
  const byLine = new Map(okr.objs[0].items.map((it) => [it.line, it]));
  for (let i = 0; i < cases.length; i++) {
    const [line, expected, note, extra] = cases[i];
    const it = byLine.get(i + 2);
    assert.ok(it, `line ${i + 2} parsed: ${line}`);
    assert.equal(it.progress, expected, `${note} (${line})`);
    if (extra?.title !== undefined) assert.equal(it.title, extra.title, `title for ${line}`);
    if (extra?.detail !== undefined) assert.equal(it.detail, extra.detail, `detail for ${line}`);
    if (extra?.topic !== undefined) assert.equal(it.topic, extra.topic, `topic for ${line}`);
  }
});

// F11b: parenthesized triggers and indented standalone 触发： sub-lines.
test("F11b: parseOKR keeps parenthesized trigger cue and attaches indented 触发： sub-lines", () => {
  const md = [
    "## O1 Triggers",
    "- [ ] **ParenTrig**：触发：（下周再看）",
    "- [ ] **SubLineTrig**：等待新集群",
    "  触发：新集群就绪后启动",
    "- [ ] **ReadySubLine**：等待接口",
    "  - 触发：已就绪，可启动",
    "- [ ] **NormalParen**：触发：开关合入后（预计周五）",
  ].join("\n");
  const by = Object.fromEntries(T.parseOKR(md).objs[0].items.map((it) => [it.title, it]));
  assert.equal(by["ParenTrig"].cue, "下周再看");
  assert.equal(by["SubLineTrig"].cue, "新集群就绪后启动");
  assert.equal(by["SubLineTrig"].line, 3, "line remains the KR's line");
  assert.equal(by["ReadySubLine"].state, "ready");
  assert.equal(by["ReadySubLine"].cue, "条件已就绪");
  assert.equal(by["NormalParen"].cue, "开关合入后");
});

// F8 (frontend): goalsHTML and topicMetaHTML follow topicRenames without modifying okr.md.
test("F8: goalsHTML and topicMetaHTML follow topicRenames and prefer exact live topic match", () => {
  const okr = { ...T.parseOKR("## O1\n- [~] **目标甲**：推进中（话题：旧话题）\n"), loaded: true, exists: true };
  const topics = T.buildTopics([{ name: "新话题", color: 3, state: "doing", count: 2, latest: "2026-12-06T10:00:00Z" }], []);
  const renames = { "旧话题": "新话题" };

  const html = T.goalsHTML(okr, topics, esc, renames);
  assert.match(html, /data-pt-open="新话题"/, "renamed topic opens the new topic name");
  assert.match(html, /class="pt-dot"/, "renamed topic keeps its colored topic dot");

  const meta = T.topicMetaHTML(topics.get("新话题"), 2, okr, esc, renames, topics);
  assert.match(meta, /data-pt-okr="2"[^>]*>O1 · 目标甲/, "renamed topic reader shows reverse OKR link");

  // If a new topic with the old name is later created, direct match wins over rename map.
  const both = T.buildTopics([
    { name: "旧话题", color: 1, state: "doing", count: 1, latest: "2026-12-07T10:00:00Z" },
    { name: "新话题", color: 3, state: "doing", count: 2, latest: "2026-12-06T10:00:00Z" },
  ], []);
  const htmlBoth = T.goalsHTML(okr, both, esc, renames);
  assert.match(htmlBoth, /data-pt-open="旧话题"/, "exact live topic name wins over rename entry");
  const metaNew = T.topicMetaHTML(both.get("新话题"), 2, okr, esc, renames, both);
  assert.doesNotMatch(metaNew, /data-pt-okr="2"/, "reverse link belongs to exact live topic when it exists");
});

// F3 (frontend): Memory page renders okr.md / okr-done.md using existing group+card style; delete calls goalsChanged.
test("F3: Memory page renders okr.md and okr-done.md in existing group/card markup and delete notifies goalsChanged", () => {
  const memSrc = readWeb("app-memory-events-timers.js");
  assert.match(memSrc, /f\.name === "okr\.md"/, "memory page filters okr.md");
  assert.match(memSrc, /f\.name === "okr-done\.md"/, "memory page filters okr-done.md");

  let memMod;
  vm.runInNewContext(memSrc, {
    duomuApp: { register: (fn) => { memMod = fn; } },
    document: { addEventListener() {} },
    DuomuI18n: { t: (k) => ({ "mem.grpGoals": "目标", "mem.grpGoalsNote": "需要时读" }[k] ?? k) },
  });
  const fakeEl = { addEventListener() {}, querySelector: () => null, querySelectorAll: () => [], closest: () => null };
  const shared = {
    esc,
    md: (s) => `<p>${esc(s)}</p>`,
    ico: () => "",
    $: () => fakeEl,
    $$: () => [],
    sup: { workers: [] },
    autoData: {},
    SOURCE_LABEL: {},
    sourceMark: () => "",
    wechatThreadName: (s) => s,
    sepTime: () => "",
    fullTime: () => "",
    isOpenTask: (f) => f.name.startsWith("tasks/") && !f.name.startsWith("tasks/done/"),
    memSearchActive: () => false,
    memSearchBodyHTML: () => "",
    taskWorkers: () => [],
    taskCrewHTML: () => "",
  };
  const g = memMod(shared);
  const exports = g.next().value;
  g.next();

  const withGoals = exports.memHTML({
    dir: "/tmp/router",
    files: [
      { name: "okr.md", text: "## O1\n- [ ] KR1\n", size: 20, mod: "2027-01-02T00:00:00Z" },
      { name: "okr-done.md", text: "## O0\n- [x] Done\n", size: 20, mod: "2027-01-01T00:00:00Z" },
    ],
  });
  assert.match(withGoals, /<h4 class="mem-h">目标<span class="muted">需要时读<\/span><\/h4>/);
  assert.match(withGoals, /data-path="okr\.md"[\s\S]*data-act="mem-edit"[\s\S]*data-act="mem-del"/);
  assert.match(withGoals, /data-path="okr-done\.md"/);
  // Order: okr.md before okr-done.md.
  assert.ok(withGoals.indexOf('data-path="okr.md"') < withGoals.indexOf('data-path="okr-done.md"'));

  const withoutGoals = exports.memHTML({ dir: "/tmp/router", files: [] });
  assert.doesNotMatch(withoutGoals, /<h4 class="mem-h">目标</, "omit goals group when no goal files exist");

  // Delete handler in app-inbox-search-settings.js must call goalsChanged(path).
  const delSrc = readWeb("app-inbox-search-settings.js");
  assert.match(delSrc, /\/api\/super\/memory\/delete[\s\S]{0,400}goalsChanged/, "mem-del must call goalsChanged(path)");
});

// F4 (frontend): goals only re-read when changed; zero load when closed; live update when open (panel + reader) and on reopen.
test("F4: goalsVersionChanged avoids closed-panel fetches, updates open panel & reader, and reloads on reopen", async () => {
  const h = createTopicReplyHarness();
  let apiCalls = 0;
  let diskText = "## O1\n- [~] **Alpha**：25%\n";
  let taskRenders = 0;
  h.shared.renderTaskPanel = () => { taskRenders++; };
  h.shared.api = async (url) => {
    if (url === "/api/super/memory?area=goals") {
      apiCalls++;
      return { files: [{ name: "okr.md", text: diskText }] };
    }
    return { entries: [] };
  };
  const flush = () => new Promise((r) => setTimeout(r, 0));

  // Initial state: task panel closed -> 0 goal fetches even after paintTopics() and goalsVersionChanged().
  h.ids["#task-panel"].hidden = true;
  h.shared.paintTopics();
  await flush();
  assert.equal(apiCalls, 0, "closed panel on boot should not fetch goals");

  h.shared.goalsVersionChanged();
  await flush();
  assert.equal(apiCalls, 0, "closed panel must make 0 fetches on goalsVersionChanged");

  // Reopen task panel -> taskGoals() fetches once immediately.
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 1, "opening panel fetches goals once");
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].progress, 0.25);

  // Calling taskGoals() again with no change -> 0 extra fetches!
  h.shared.taskGoals();
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 1, "unchanged goals must not be re-read on redraw or reopen");

  // Close panel, edit disk, receive goalsVersionChanged -> 0 fetches while closed.
  h.ids["#task-panel"].hidden = true;
  diskText = "## O1\n- [~] **Alpha**：60%\n";
  h.shared.goalsVersionChanged();
  await flush();
  assert.equal(apiCalls, 1, "closed panel defers fetch until reopened");

  // Reopen panel -> fetches immediately!
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 2, "reopening panel after change fetches immediately");
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].progress, 0.6);

  // Open okr.md in reader, close task panel, edit disk, fire goalsVersionChanged -> fetches & updates open reader live!
  h.openGoalBtn();
  h.ids["#task-panel"].hidden = true;
  h.ids["#run-body"].scrollTop = 42;
  diskText = "## O1\n- [x] **Alpha**：100% live updated\n";
  h.shared.goalsVersionChanged();
  await flush();
  assert.equal(apiCalls, 3, "open okr.md reader triggers immediate live reload");
  assert.match(h.ids["#run-thread"].innerHTML, /100% live updated/);
  assert.equal(h.ids["#run-body"].scrollTop, 42, "live reader refresh preserves scrollTop");
});

// F4 (SSE split + first-frame invalidation + error storm guard):
test("F4/P1-1: goals fetch failure sends one request without retry loop, then recovers on next version", async () => {
  const h = createTopicReplyHarness();
  const flush = () => new Promise((r) => setTimeout(r, 0));
  let apiCalls = 0;
  let shouldFail = true;
  let diskText = "## O1\n- [~] **Recovered**：50%\n";
  h.shared.api = (path) => {
    if (path === "/api/super/memory?area=goals") {
      apiCalls++;
      if (apiCalls > 25) return new Promise(() => {});
      if (shouldFail) return Promise.reject(new Error("502 Bad Gateway"));
      return Promise.resolve({ files: [{ name: "okr.md", text: diskText }] });
    }
    return Promise.resolve({});
  };
  // Mirror real app-task-panel.js: renderTaskPanel() calls taskGoals({ countOnly: true }) even on Topics tab.
  h.shared.renderTaskPanel = () => { h.shared.taskGoals({ countOnly: true }); };
  h.ids["#task-panel"].hidden = false;
  h.shared.resetGoals();
  h.shared.goalsVersionChanged("0:g1");

  h.shared.taskGoals({ countOnly: true });
  for (let i = 0; i < 6; i++) await flush();
  assert.equal(apiCalls, 1, "a 502 failure must send exactly one request, never trigger a retry loop");
  assert.match(h.shared.topicRuntime.okr.error, /502/);

  // Same version arrives again -> still no retry storm.
  h.shared.goalsVersionChanged("0:g1");
  await flush();
  assert.equal(apiCalls, 1, "unchanged goals version must not re-fetch after failure");

  // Normal refresh path: new version arrives after recovery -> loads cleanly and clears error.
  shouldFail = false;
  h.shared.goalsVersionChanged("1:g2");
  await flush();
  assert.equal(apiCalls, 2, "new goals version recovers cleanly");
  assert.equal(h.shared.topicRuntime.okr.error, undefined);
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].title, "Recovered");

  // Re-review P1 #1: after a transient 503, reopening the panel (same version, no file edit)
  // loads ONCE more and recovers; if still failing, sends at most ONE request per opening (no storm).
  shouldFail = true;
  h.shared.goalsVersionChanged("2:g3");
  await flush();
  assert.equal(apiCalls, 3, "single failed refresh for g3");
  assert.match(h.shared.topicRuntime.okr.error, /502/);

  // Close & reopen while still failing -> exactly 1 more request, no retry loop.
  h.ids["#task-panel"].hidden = true;
  assert.equal(typeof h.shared.retryFailedGoals, "function", "exposes retryFailedGoals for panel open/return");
  assert.equal(h.shared.retryFailedGoals(), true, "marks failed goals dirty once on reopen");
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals({ countOnly: true });
  for (let i = 0; i < 6; i++) await flush();
  assert.equal(apiCalls, 4, "reopening while still failing sends exactly one request, no storm");

  // Now API is back (same version 2:g3, no file change). Close & reopen -> recovers cleanly!
  shouldFail = false;
  diskText = "## O1\n- [~] **BackOnline**：75%\n";
  h.ids["#task-panel"].hidden = true;
  assert.equal(h.shared.retryFailedGoals(), true);
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 5, "reopening after transient 503 retries once and recovers without file change");
  assert.equal(h.shared.topicRuntime.okr.error, undefined);
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].title, "BackOnline");

  // Subsequent reopen when healthy -> retryFailedGoals is a no-op (0 extra requests).
  assert.equal(h.shared.retryFailedGoals(), false);
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 5, "reopening healthy goals panel makes zero extra requests");
});

test("F4/P1-2: first tasks-version SSE frame invalidates pre-SSE goals fetch (and defers if panel closed)", async () => {
  const flush = () => new Promise((r) => setTimeout(r, 0));

  // Verify app-auth-state.js invokes goalsVersionChanged(goals) on the very first tasks-version frame
  // and splits subsequent tasks|goals updates independently.
  const src = readWeb("app-auth-state.js");
  const m = src.match(/const splitTasksVersion[\s\S]*?ev\.addEventListener\("tasks-version",\s*\(e\)\s*=>\s*\{[\s\S]*?lastTasksVersion = e\.data;\s*\}\);/);
  assert.ok(m, "locate tasks-version handler in app-auth-state.js");
  const listeners = {};
  const dispatched = { tasks: 0, goals: [] };
  const fn = new Function("shared", "ev", "current", "markSSEConnected", `
    let lastTasksVersion;
    ${m[0]}
  `);
  fn(
    {
      $: () => ({ className: "" }),
      tasksVersionChanged: () => { dispatched.tasks++; },
      goalsVersionChanged: (v) => { dispatched.goals.push(v); },
    },
    { addEventListener: (name, cb) => { listeners[name] = cb; } },
    () => true,
    () => false,
  );
  // First SSE event must forward the initial goals version.
  listeners["tasks-version"]({ data: JSON.stringify("0:t1|0:g1") });
  assert.equal(dispatched.tasks, 0, "first frame does not spuriously reload tasks");
  assert.deepEqual(dispatched.goals, ["0:g1"], "first frame must report initial goals version");
  // Tasks-only change does not fire goalsVersionChanged.
  listeners["tasks-version"]({ data: JSON.stringify("1:t2|0:g1") });
  assert.equal(dispatched.tasks, 1);
  assert.deepEqual(dispatched.goals, ["0:g1"]);
  // Goals-only change fires goalsVersionChanged with new version.
  listeners["tasks-version"]({ data: JSON.stringify("1:t2|1:g2") });
  assert.equal(dispatched.tasks, 1);
  assert.deepEqual(dispatched.goals, ["0:g1", "1:g2"]);

  // Now test app-topics.js end-to-end with pre-SSE load -> disk edit -> first SSE frame.
  const h = createTopicReplyHarness();
  let apiCalls = 0;
  let diskText = "## O1\n- [ ] **Alpha**\n";
  h.shared.api = (path) => {
    if (path === "/api/super/memory?area=goals") {
      apiCalls++;
      return Promise.resolve({ files: [{ name: "okr.md", text: diskText }] });
    }
    return Promise.resolve({});
  };
  h.shared.resetGoals();

  // Case A: Panel closed before first SSE -> zero fetches.
  h.ids["#task-panel"].hidden = true;
  h.shared.goalsVersionChanged("0:g0");
  await flush();
  assert.equal(apiCalls, 0, "first SSE frame with closed panel makes zero fetches");

  // Case B: Reset, open panel BEFORE first SSE (loads Alpha with version=null), edit disk, then first SSE arrives.
  h.shared.resetGoals();
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 1);
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].title, "Alpha");

  diskText = "## O1\n- [~] **Changed**：50%\n";
  h.shared.goalsVersionChanged("0:g1");
  await flush();
  assert.equal(apiCalls, 2, "first SSE frame must invalidate pre-SSE goals load while panel is open");
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].title, "Changed");

  // Case C: Pre-SSE load, panel closed before first SSE -> defers until reopen.
  h.shared.resetGoals();
  diskText = "## O1\n- [ ] **BeforeClose**\n";
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 3);
  h.ids["#task-panel"].hidden = true;
  diskText = "## O1\n- [ ] **ChangedWhileClosed**\n";
  h.shared.goalsVersionChanged("0:g2");
  await flush();
  assert.equal(apiCalls, 3, "first SSE frame while panel closed must not fetch immediately");
  h.ids["#task-panel"].hidden = false;
  h.shared.taskGoals();
  await flush();
  assert.equal(apiCalls, 4, "reopening panel fetches the changed goals");
  assert.equal(h.shared.topicRuntime.okr.objs[0].items[0].title, "ChangedWhileClosed");
});

// F9: Live language switch while okr.md reader is open updates reader metadata.
test("F9: renderTopicReader refreshes open okr.md file reader when language changes", () => {
  const h = createTopicReplyHarness();
  let lang = "zh";
  // topics.js reads globalThis.DuomuI18n inside its own vm context; verify via sourceHTML swap on win.duomuTopics.
  const zhT = loadPureTopics("zh");
  const enT = loadPureTopics("en");
  const origSource = h.win.duomuTopics.sourceHTML;
  h.win.duomuTopics.sourceHTML = (...args) => (lang === "en" ? enT : zhT).sourceHTML(...args);
  try {
    h.openGoalBtn();
    assert.match(h.ids["#run-thread"].innerHTML, /Duomu 维护，人可以直接改/);
    lang = "en";
    h.shared.renderTopicReader();
    assert.match(h.ids["#run-thread"].innerHTML, /Maintained by Duomu, editable directly/);
  } finally {
    h.win.duomuTopics.sourceHTML = origSource;
  }
});

// F2: Mobile Back on #/tasks calls syncRun().
test("F2: app-navigation.js calls syncRun() for tasks view as well as collie", () => {
  const navSrc = readWeb("app-navigation.js");
  assert.match(navSrc, /if\s*\(\s*next === "collie" \|\| next === "tasks"\s*\)\s*\(0, shared\.syncRun\)\(\)/);
});

// F10: Pinned panel hides when run pane squeezes it out; Topic->OKR pushes Back step; Escape restores focus to #task-btn.
test("F10: pinned panel collapses cleanly when squeezed, Topic->OKR Back returns to topic, Escape focuses #task-btn", () => {
  const h = createTopicReplyHarness();
  const chat = { duomuIdx: 1 };
  h.shared.navCur = 1;
  h.win.history.state = chat;
  h.win.history.length = 4;
  const stack = [chat];
  let idx = 0;
  const popListeners = new Set();
  h.win.addEventListener = (type, fn) => { if (type === "popstate") popListeners.add(fn); };
  h.win.removeEventListener = (type, fn) => { if (type === "popstate") popListeners.delete(fn); };
  const emitPop = () => { for (const fn of popListeners) fn({ state: h.win.history.state }); };
  h.shared.layerStep = (st) => {
    const next = { ...h.win.history.state, ...st, duomuIdx: ++h.shared.navCur };
    stack.splice(idx + 1);
    stack.push(next);
    idx = stack.length - 1;
    h.win.history.state = next;
  };
  h.win.history.replaceState = (st) => {
    stack[idx] = h.win.history.state = st;
  };
  h.win.history.back = () => {
    if (idx > 0) {
      idx--;
      h.win.history.state = stack[idx];
      h.shared.navCur = stack[idx].duomuIdx;
      h.shared.syncRun();
      emitPop();
    }
  };
  h.win.history.go = (delta) => {
    const target = idx + delta;
    if (target >= 0 && target < stack.length) {
      idx = target;
      h.win.history.state = stack[idx];
      h.shared.navCur = stack[idx].duomuIdx;
      h.shared.syncRun();
      emitPop();
    }
  };

  // F10a: Pinned task panel hides when opening reader leaves canRestore() === false.
  let toggleCalls = [];
  h.ids["#task-panel"].hidden = false;
  h.shared.taskDock = { pinned: true, canRestore: () => !h.ids["#app"].classList.contains("has-run") };
  h.shared.toggleTaskPanel = (on) => { toggleCalls.push(on); h.ids["#task-panel"].hidden = !on; };

  h.openTopicBtn("登录改版");
  assert.deepEqual(toggleCalls, [false], "pinned panel must close when run pane leaves no dock room");
  assert.equal(h.ids["#task-panel"].hidden, true);

  // F10b: Clicking OKR link inside #run-view pushes a step; Back returns to Topic Reader; Escape closes completely.
  const innerOkr = {
    closest: (sel) => {
      if (sel === "[data-pt-okr]") return innerOkr;
      if (sel === "#run-view") return h.ids["#run-view"];
      return null;
    },
    dataset: { ptOkr: "2" },
  };
  h.fireClick(innerOkr, true);
  assert.equal(h.win.history.state.reader?.kind, "file");
  assert.equal(stack.length, 3, "Topic -> OKR link inside #run-view pushes a history step");

  // Back returns to Topic Reader!
  h.win.history.back();
  assert.equal(h.shared.topicReaderName, "登录改版", "Back from OKR returns to Topic Reader");
  assert.equal(h.ids["#app"].classList.contains("has-run"), true);

  // Forward into OKR again, then Escape/close dismisses #run-view all the way back to Chat!
  h.fireClick(innerOkr, true);
  assert.equal(h.win.history.state.reader?.kind, "file");
  h.ids["#run-view"].dispatch("click", { target: { closest: (sel) => sel === "[data-run-close]" } });
  assert.equal(h.ids["#app"].classList.contains("has-run"), false, "Close button dismisses reader chain completely");
  assert.equal(idx, 0, "returns to Chat history entry");

  // F10c: Opening okr.md from floating task popover and closing restores focus to #task-btn.
  let taskBtnFocused = false;
  const taskBtn = { offsetParent: {}, focus() { taskBtnFocused = true; } };
  const origDollar = h.shared.$;
  h.shared.$ = (sel, el) => (sel === "#task-btn" ? taskBtn : origDollar(sel, el));
  const krEl = { isConnected: true, get offsetParent() { return h.ids["#task-panel"].hidden ? null : {}; }, focus() {} };
  h.ids["#task-panel"].hidden = false;
  h.ids["#task-panel"].contains = (el) => el === krEl;
  h.shared.taskDock = { pinned: false };
  h.win.document.activeElement = krEl;

  h.openGoalBtn();
  assert.equal(h.ids["#task-panel"].hidden, true);
  h.ids["#run-view"].dispatch("click", { target: { closest: (sel) => sel === "[data-run-close]" } });
  assert.equal(taskBtnFocused, true, "closing okr.md opened from floating task panel focuses #task-btn");
});
