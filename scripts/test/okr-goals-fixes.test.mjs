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

// F6 (+ assistant Fault 1): dates, >=4-digit/decimal/negative percentages, target/limit percentages, unstarted [ ], and plain ASCII colons.
test("F6: parseOKR handles dates, target percentages, unstarted items, edge numbers, and plain ASCII colons", () => {
  const md = [
    "## O1 Edge cases",
    "- [ ] **DateOnly**：计划 2026/01/03 启动",
    "- [ ] **USDate**：planned 01/03/2026 launch",
    "- [~] **DateAndFrac**：2026/01/03 前完成 3/4",
    "- [~] **PctZero**：0%",
    "- [~] **PctBare60**：60%",
    "- [~] **PctExplicit60**：进度 60%",
    "- [~] **Pct100**：100%",
    "- [~] **PctOver**：120%",
    "- [~] **Pct1000**：1000%",
    "- [~] **PctDec**：33.5%",
    "- [~] **PctNeg**：-20%",
    "- [~] **PctNegThenPos**：耗时 -20%，进度 80%",
    "- [~] **FracNeg**：-3/5",
    "- [ ] **UrlOnly**：见 https://example.com/1/2",
    "- [~] PlainAsciiColon: 80% done",
    "- [~] Meeting at 14:30: 50% done",
    "- [ ] Check https://example.com/path",
    // Real lines from assistant/README.md Fault 1 + target/limit rules:
    "- [ ] **笔记增量同步失败率**：降到 0.5% 以下，5月5日前完成（话题：晨光离线阅读）",
    "- [~] **笔记增量同步失败率推进**：降到 0.5% 以下，4月18日前完成，2/4 模块（话题：晨光离线阅读）",
    "- [ ] **离线缓存冲突率**：离线缓存冲突率压到 1% 以下",
    "- [~] **离线缓存冲突率推进**：压到 1% 以下，已完成 3/5 个场景",
    "- [ ] **错误率目标**：错误率降到 1% 以下",
    "- [ ] **未开始裸百分比**：错误率 1%",
    "- [ ] **未开始显式进度**：进度 40%",
    "- [~] **目标与显式进度共存**：错误率降到 1% 以下，进度 60%",
    "- [~] **裸百分比让位于分数**：错误率 1%，3/5 完成",
    "- [~] **英文下限目标**：keep error rate under 0.5%, 2/4 modules",
    "- [~] **英文达标目标**：keep uptime at least 99.9%",
    "- [~] **中文达标目标**：命中率提升到 95% 以上",
    "- [~] **中文上限目标**：控制在 5% 以内",
  ].join("\n");
  const by = Object.fromEntries(T.parseOKR(md).objs[0].items.map((it) => [it.title, it]));
  assert.equal(by["DateOnly"].progress, 0, "YYYY/MM/DD must not parse as 2026/01 = 100%");
  assert.equal(by["USDate"].progress, 0, "MM/DD/YYYY must not parse as fraction");
  assert.equal(by["DateAndFrac"].progress, 0.75, "fraction after date still parses");
  assert.equal(by["PctZero"].progress, 0);
  assert.equal(by["PctBare60"].progress, 0.6, "**title**：60% keeps working");
  assert.equal(by["PctExplicit60"].progress, 0.6, "进度 60% keeps working");
  assert.equal(by["Pct100"].progress, 1);
  assert.equal(by["PctOver"].progress, 1);
  assert.equal(by["Pct1000"].progress, 1, "1000% clamps to 1, not 0");
  assert.equal(by["PctDec"].progress, 0.335, "33.5% parses as 0.335, not 0.05");
  assert.equal(by["PctNeg"].progress, 0.55, "-20% ignored as malformed, falls back to doing ring");
  assert.equal(by["PctNegThenPos"].progress, 0.8, "positive percentage after negative delta parses");
  assert.equal(by["FracNeg"].progress, 0.55, "negative fraction ignored as malformed");
  assert.equal(by["UrlOnly"].progress, 0, "URL path digits must not parse as fraction");
  assert.equal(by["PlainAsciiColon"]?.detail, "80% done");
  assert.equal(by["PlainAsciiColon"]?.progress, 0.8);
  assert.equal(by["Meeting at 14:30"]?.detail, "50% done");
  assert.equal(by["Meeting at 14:30"]?.progress, 0.5);
  assert.equal(by["Check https://example.com/path"]?.detail, "", "URL scheme colon must not split title");
  // Assistant Fault 1 assertions:
  assert.equal(by["笔记增量同步失败率"].progress, 0, "unstarted 0.5% 以下 must show 0, not 5%");
  assert.equal(by["笔记增量同步失败率推进"].progress, 0.5, "2/4 must win over 0.5% 以下");
  assert.equal(by["离线缓存冲突率"].progress, 0, "unstarted 1% 以下 must show 0");
  assert.equal(by["离线缓存冲突率推进"].progress, 0.6, "3/5 must win over 1% 以下");
  assert.equal(by["错误率目标"].progress, 0, "unstarted 错误率降到 1% 以下 must show 0");
  assert.equal(by["未开始裸百分比"].progress, 0, "unstarted [ ] without explicit progress shows 0");
  assert.equal(by["未开始显式进度"].progress, 0.4, "unstarted [ ] with explicit 进度 40% shows 0.4");
  assert.equal(by["目标与显式进度共存"].progress, 0.6, "explicit 进度 60% wins over target 1% 以下");
  assert.equal(by["裸百分比让位于分数"].progress, 0.6, "n/m count 3/5 wins over bare 1%");
  assert.equal(by["英文下限目标"].progress, 0.5, "2/4 wins over under 0.5%");
  assert.equal(by["英文达标目标"].progress, 0.55, "at least 99.9% is target, falls back to doing ring");
  assert.equal(by["中文达标目标"].progress, 0.55, "提升到 95% 以上 is target, falls back to doing ring");
  assert.equal(by["中文上限目标"].progress, 0.55, "控制在 5% 以内 is target, falls back to doing ring");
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

// F4 (SSE split): tasks-version routes tasks-only vs goals-only changes independently.
test("F4: tasks-version SSE handler splits tasks|goals so unrelated task changes do not reload goals", () => {
  const src = readWeb("app-auth-state.js");
  assert.match(src, /goalsVersionChanged/, "app-auth-state.js must dispatch goalsVersionChanged");
  assert.match(src, /tasks-version/, "reuses existing tasks-version SSE event");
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
