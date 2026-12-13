// Execution timer (Proposal B inline tabular readout + Proposal C coarse "已等 Xm")
// unit & DOM regression tests for time.js, topics.js, app-task-panel.js, and CSS.
// node --test scripts/test/exec-timer.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function loadEnv({ lang = "zh" } = {}) {
  const ctx = {
    window: {},
    TextEncoder,
    AbortController,
    AbortSignal,
    URLSearchParams,
    Date,
    Intl,
    console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  ctx.document = {
    documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: { lang } },
    addEventListener() {},
  };
  for (const file of ["i18n.js", "i18n-chat.js", "icons.js", "time.js", "tasks.js", "topics.js", "task-delivery.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  ctx.CollieI18n.setLang(lang);
  return ctx;
}

const NOW_MS = Date.parse("2026-12-08T14:45:26Z");
const agoSec = (sec) => new Date(NOW_MS - sec * 1000).toISOString();

test("formatStopwatch and formatCoarse handle seconds, minutes, hours, days, and clock skew", () => {
  const { collieTime: tm } = loadEnv();
  assert.equal(tm.formatStopwatch(-5), "00:00");
  assert.equal(tm.formatStopwatch(0), "00:00");
  assert.equal(tm.formatStopwatch(3 * 60 + 18), "03:18");
  assert.equal(tm.formatStopwatch(68 * 60 + 22), "1:08:22");
  assert.equal(tm.formatStopwatch(25 * 3600 + 120), "1d 01h");

  assert.equal(tm.formatCoarse(-10), "1m");
  assert.equal(tm.formatCoarse(0), "1m");
  assert.equal(tm.formatCoarse(45), "1m");
  assert.equal(tm.formatCoarse(8 * 60 + 14), "8m");
  assert.equal(tm.formatCoarse(60 * 60), "1h");
  assert.equal(tm.formatCoarse(2 * 3600 + 15 * 60), "2h 15m");
  assert.equal(tm.formatCoarse(26 * 3600), "1d 2h");

  assert.equal(tm.elapsedSec(new Date(NOW_MS + 15000).toISOString(), NOW_MS), 0, "future timestamp clamps to 0");
});

test("earliestBusySince aggregates earliest active worker, ignores idle/waiting/ended, and guards live status race", () => {
  const { collieTime: tm } = loadEnv();
  const tIdle = agoSec(55 * 60);
  const tEarly = agoSec(14 * 60 + 28);
  const tLater = agoSec(3 * 60 + 18);
  const tLegacy = agoSec(20 * 60);

  const workers = [
    { name: "sort-notes", status: "idle", created_at: tIdle, busy_since: tIdle },
    { name: "bg-wait", status: "waiting", created_at: tIdle, busy_since: tIdle },
    { name: "done-w", status: "working", ended: true, created_at: tIdle, busy_since: tIdle },
    { name: "w-later", status: "working", created_at: tIdle, busy_since: tLater },
    { name: "w-early", status: "working", created_at: tIdle, busy_since: tEarly },
  ];
  assert.equal(tm.earliestBusySince(workers), tEarly);
  assert.equal(tm.hasActiveBusyWorker(workers), true);

  assert.equal(tm.earliestBusySince([{ name: "idle-only", status: "idle", created_at: tIdle }]), "");
  assert.equal(tm.hasActiveBusyWorker([{ name: "idle-only", status: "idle", created_at: tIdle }]), false);

  // quiet_ask blocked worker counts as active working
  assert.equal(tm.earliestBusySince([{ name: "qa", status: "blocked", quiet_ask: true, busy_since: tLater }]), tLater);
  assert.equal(tm.earliestBusySince([{ name: "real-block", status: "blocked", quiet_ask: false, busy_since: tLater }]), "");

  // Legacy active worker without busy_since falls back to created_at with fallback=true
  assert.deepEqual({ ...tm.earliestBusyInfo([{ name: "legacy", status: "working", created_at: tLegacy }]) }, { since: tLegacy, fallback: true });
  // Exact busy_since wins tie over fallback created_at
  assert.deepEqual(
    {
      ...tm.earliestBusyInfo([
        { name: "legacy", status: "working", created_at: tEarly },
        { name: "exact", status: "working", created_at: tIdle, busy_since: tEarly },
      ]),
    },
    { since: tEarly, fallback: false },
  );

  // Live pane just flipped to working while server status is still idle: do not flash old created_at
  const racing = [{ name: "racer", status: "idle", created_at: tIdle }];
  assert.equal(tm.hasActiveBusyWorker(racing, () => "working"), true);
  assert.equal(tm.earliestBusySince(racing, () => "working"), "");
});

test("topics barHTML renders Proposal B stopwatch for doing and coarse 已等 for pending without busy worker", () => {
  const env = loadEnv();
  const T = env.collieTopics;
  const views = [
    { name: "等待拍板", color: 1, state: "pending", count: 2, latest: agoSec(480), pending_id: "e-p1", pending_ids: ["e-p1"] },
    { name: "等待且有工", color: 2, state: "pending", count: 2, latest: agoSec(400), pending_id: "e-p2", pending_ids: ["e-p2"], busy_since: agoSec(180) },
    { name: "无时间待拍板", color: 3, state: "pending", count: 1, latest: agoSec(300) },
    { name: "执行中话题", color: 4, state: "doing", count: 3, latest: agoSec(60), busy_since: agoSec(3 * 60 + 18) },
    { name: "长跑话题", color: 5, state: "doing", count: 1, latest: agoSec(120), busy_since: agoSec(38 * 60 + 15) },
    { name: "仅空闲工人", color: 6, state: "doing", count: 1, latest: agoSec(180) },
    { name: "降级存续话题", color: 2, state: "doing", count: 1, latest: agoSec(180), busy_since: agoSec(20 * 60), busy_since_fallback: true },
    { name: "已完成话题", color: 1, state: "done", count: 1, latest: agoSec(600), done_at: agoSec(600) },
  ];
  const pending = [
    { id: "e-p1", at: agoSec(8 * 60 + 14) },
    { id: "e-p2", at: agoSec(6 * 60) },
  ];
  const workers = [
    { name: "w-active", topic: "执行中话题", status: "working", busy_since: agoSec(3 * 60 + 18), created_at: agoSec(11 * 60) },
    { name: "w-idle", topic: "执行中话题", status: "idle", created_at: agoSec(55 * 60) },
    { name: "w-mixed", topic: "等待且有工", status: "working", busy_since: agoSec(180), created_at: agoSec(600) },
    { name: "w-idle-only", topic: "仅空闲工人", status: "idle", created_at: agoSec(40 * 60) },
  ];
  const topics = T.buildTopics(views, [], { pending, activePending: pending, workers });
  const html = T.barHTML(topics, { open: true, nowMs: NOW_MS }, esc);

  const rowOf = (name) => html.match(new RegExp(`<button type="button" class="pt-row[^"]*"[^>]*="${name}"[\\s\\S]*?</button>`))?.[0] || "";

  // Pending without busy worker: coarse "已等 8m" with is-wait class left of 等你 pill
  const waitRow = rowOf("等待拍板");
  assert.match(waitRow, /<span class="tm-b-group" title="等待始于 \d{2}:\d{2}"><time class="tm-num tm-b-readout is-wait" datetime="[^"]+" data-timer-since="[^"]+" data-timer-kind="wait">已等 8m<\/time><span class="tp-st wait"><span class="dot blocked"><\/span>等你<\/span><\/span>/);

  // Pending WITH active busy worker: no "已等" readout
  const mixedRow = rowOf("等待且有工");
  assert.doesNotMatch(mixedRow, /tm-b-readout/);
  assert.match(mixedRow, /<span class="tp-st wait">/);

  // Pending without PendingItem.at: no fabricated readout
  const noAtRow = rowOf("无时间待拍板");
  assert.doesNotMatch(noAtRow, /tm-b-readout/);

  // Doing with active + idle worker: shows active worker's 03:18, ignores idle
  const doingRow = rowOf("执行中话题");
  assert.match(doingRow, /<span class="tm-b-group" title="开始于 \d{2}:\d{2}:\d{2}"><time class="tm-num tm-b-readout" datetime="[^"]+" data-timer-since="[^"]+" data-timer-kind="stopwatch">03:18<\/time><span class="tp-st work"><span class="dot working"><\/span>在做<\/span><\/span>/);

  // Long running (>= 30m) gets is-long class
  const longRow = rowOf("长跑话题");
  assert.match(longRow, /class="tm-num tm-b-readout is-long"[^>]*>38:15<\/time>/);

  // Doing with only idle worker: no stopwatch
  const idleRow = rowOf("仅空闲工人");
  assert.doesNotMatch(idleRow, /tm-b-readout/);
  assert.match(idleRow, /<span class="tp-st work">/);

  // Legacy fallback topic distinguishes tooltip as 存续始于
  const fallbackRow = rowOf("降级存续话题");
  assert.match(fallbackRow, /title="存续始于 \d{2}:\d{2}:\d{2}（Worker 建于此时）"/);
  assert.match(fallbackRow, />20:00<\/time>/);

  // Done topic keeps pt-row-time
  const doneRow = rowOf("已完成话题");
  assert.match(doneRow, /pt-row-time/);
  assert.doesNotMatch(doneRow, /tm-b-readout/);
});

test("English i18n renders Waited Xm and English exact/fallback tooltips", () => {
  const env = loadEnv({ lang: "en" });
  const T = env.collieTopics;
  const pending = [{ id: "e1", at: agoSec(8 * 60 + 14) }];
  const topics = T.buildTopics(
    [
      { name: "Wait topic", color: 1, state: "pending", count: 1, latest: agoSec(480), pending_id: "e1", pending_ids: ["e1"] },
      { name: "Legacy topic", color: 2, state: "doing", count: 1, latest: agoSec(120), busy_since: agoSec(600), busy_since_fallback: true },
    ],
    [],
    { pending, activePending: pending },
  );
  const html = T.barHTML(topics, { open: true, nowMs: NOW_MS }, esc);
  assert.match(html, /title="Waiting since \d{2}:\d{2}"/);
  assert.match(html, />Waited 8m<\/time>/);
  assert.match(html, /title="Alive since \d{2}:\d{2}:\d{2} \(worker created\)"/);
});

test("taskPanelHTML renders Proposal B stopwatch, coarse 已等 Xm, idle exclusion, and stable template HTML", () => {
  const env = loadEnv();
  const app = readAppSource();
  const start = app.indexOf("  const TASK_STATE =");
  const end = app.indexOf("  // A worker on a task", start);
  assert.ok(start >= 0 && end > start);

  const tEarly = agoSec(68 * 60 + 22);
  const tLater = agoSec(9 * 60 + 41);
  const tIdle = agoSec(120 * 60);
  const tPend = agoSec(8 * 60 + 14);

  const files = [
    { name: "tasks/parallel.md", text: "# parallel · 并行任务\n- 下一步：收尾" },
    { name: "tasks/wait-real.md", text: "# wait-real · 待拍板任务\n- 下一步：等你确认" },
    { name: "tasks/wait-md.md", text: "# wait-md · 仅词法问人\n- 14:20 已问人" },
    { name: "tasks/wait-busy.md", text: "# wait-busy · 待拍板且在跑\n- 下一步：并行中" },
    { name: "tasks/wait-bound-busy.md", text: "# wait-bound-busy · 仅绑定在跑无正文提及\n- 下一步：等待窗口" },
    { name: "tasks/wait-bound-idle.md", text: "# wait-bound-idle · 仅绑定空闲无正文提及\n- 下一步：等待窗口" },
    { name: "tasks/legacy-work.md", text: "# legacy-work · 升级前在跑任务\n- 下一步：继续" },
    { name: "tasks/ship.md", text: "# ship · 待上线任务\n- 14:30 合 main 排队发版" },
  ];
  const boundCreated = agoSec(40 * 60);
  const workersByTask = {
    "tasks/parallel.md": [
      { name: "w-idle", status: "idle", created_at: tIdle, busy_since: tIdle },
      { name: "w-b", status: "working", created_at: tIdle, busy_since: tLater },
      { name: "w-a", status: "working", created_at: tIdle, busy_since: tEarly },
    ],
    "tasks/wait-real.md": [],
    "tasks/wait-md.md": [],
    "tasks/wait-busy.md": [{ name: "w-run", status: "working", created_at: tLater, busy_since: tLater }],
    "tasks/wait-bound-busy.md": [],
    "tasks/wait-bound-idle.md": [],
    "tasks/legacy-work.md": [{ name: "w-legacy", status: "working", created_at: boundCreated }],
    "tasks/ship.md": [],
  };
  const allWorkers = [
    ...Object.values(workersByTask).flat(),
    { name: "bound-running", status: "working", created_at: boundCreated, busy_since: tLater },
    { name: "bound-idle", status: "idle", created_at: boundCreated },
  ];
  const panel = vm.createContext({
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    taskGoals: () => null,
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} },
    window: env,
    sup: { workers: allWorkers },
    collieTaskDelivery: env.collieTaskDelivery,
    taskFiles: files,
    taskParseCache: env.collieTasks.parseCache(),
    taskFollowup: {
      "tasks/wait-real.md": { status: "waiting", decision: "e-p1", created_at: agoSec(36 * 60) },
      "tasks/wait-busy.md": { status: "waiting", decision: "e-p2", created_at: agoSec(30 * 60) },
      "tasks/wait-bound-busy.md": { status: "waiting", decision: "e-p3", worker: "bound-running", worker_created: boundCreated, created_at: agoSec(28 * 60) },
      "tasks/wait-bound-idle.md": { status: "waiting", decision: "e-p4", worker: "bound-idle", worker_created: boundCreated, created_at: agoSec(26 * 60) },
    },
    taskFollowupDeliveries: {},
    taskTab: "active",
    foldedTaskGroups: new Set(),
    taskCompletions: { snapshot: () => null },
    activePending: () => [
      { id: "e-p1", at: tPend },
      { id: "e-p2", at: tPend },
      { id: "e-p3", at: tPend },
      { id: "e-p4", at: tPend },
    ],
    isOpenTask: () => true,
    taskWorkers: (text) => {
      const f = files.find((x) => x.text === text);
      return workersByTask[f.name] || [];
    },
    workerStatus: (w) => (w.status === "blocked" && w.quiet_ask ? "working" : w.status),
    workerBusy: (w) => ["working", "compacting", "starting", "waiting"].includes(w.status),
    taskChipHTML: () => "",
    esc,
  });
  vm.runInContext(app.slice(start, end), panel);

  const html1 = panel.taskPanelHTML();
  const html2 = panel.taskPanelHTML();
  assert.equal(html1, html2, "template HTML stays time-invariant across redraws so 10s check avoids DOM churn");

  const itemOf = (path) => html1.match(new RegExp(`<div class="tp-item" data-task="${path}">[\\s\\S]*?</div>\\s*</div>`))?.[0] || "";

  // Parallel working task: earliest active worker's busy_since (tEarly), idle ignored
  const parallel = itemOf("tasks/parallel.md");
  assert.match(parallel, new RegExp(`data-timer-since="${tEarly.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}" data-timer-kind="stopwatch"`));

  // Wait task with PendingItem.at and no busy worker: wait readout
  const waitReal = itemOf("tasks/wait-real.md");
  assert.match(waitReal, new RegExp(`class="tm-num tm-b-readout is-wait" datetime="${tPend.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}" data-timer-since="${tPend.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}" data-timer-kind="wait"`));

  // Wait task from Markdown ask only (no PendingItem): no readout
  const waitMd = itemOf("tasks/wait-md.md");
  assert.match(waitMd, /tp-st wait/);
  assert.doesNotMatch(waitMd, /tm-b-readout/);

  // Wait task WITH active busy worker: no "已等" readout
  const waitBusy = itemOf("tasks/wait-busy.md");
  assert.match(waitBusy, /tp-st wait/);
  assert.doesNotMatch(waitBusy, /tm-b-readout/);

  // Wait task with generation-bound working worker (omitted in Markdown): no "已等" readout
  const waitBoundBusy = itemOf("tasks/wait-bound-busy.md");
  assert.match(waitBoundBusy, /tp-st wait/);
  assert.doesNotMatch(waitBoundBusy, /tm-b-readout/);

  // Wait task with generation-bound idle worker: DOES show "已等" readout
  const waitBoundIdle = itemOf("tasks/wait-bound-idle.md");
  assert.match(waitBoundIdle, /class="tm-num tm-b-readout is-wait"/);

  // Legacy working task without busy_since uses fallback tooltip
  const legacyWork = itemOf("tasks/legacy-work.md");
  assert.match(legacyWork, /title="存续始于 \d{2}:\d{2}:\d{2}（Worker 建于此时）"/);

  // Ship task: no readout
  const ship = itemOf("tasks/ship.md");
  assert.match(ship, /tp-st ship/);
  assert.doesNotMatch(ship, /tm-b-readout/);
});

test("shared 1s ticker updates textContent in place, toggles is-long, and stops when hidden or panels closed", () => {
  let intervals = 0, cleared = 0, tickCb = null, visibilityCb = null;
  const makeNode = (since, kind) => {
    const cls = new Set(kind === "wait" ? ["is-wait"] : []);
    return {
      dataset: { timerSince: since, timerKind: kind },
      textContent: "",
      classList: {
        toggle(c, on) { on ? cls.add(c) : cls.delete(c); },
        contains(c) { return cls.has(c); },
      },
    };
  };
  const swNode = makeNode(agoSec(3 * 60 + 18), "stopwatch");
  const longNode = makeNode(agoSec(30 * 60 - 1), "stopwatch");
  const waitNode = makeNode(agoSec(8 * 60 + 59), "wait");
  let taskHidden = false, barOpen = true, docHidden = false;

  let taskScans = 0, barScans = 0;
  const taskPanel = {
    get hidden() { return taskHidden; },
    querySelectorAll: () => { taskScans++; return [swNode, longNode]; },
  };
  const barPanel = {
    querySelectorAll: () => { barScans++; return [waitNode]; },
  };
  class FakeDate extends Date {
    static now() { return curNow; }
  }
  const ctx = {
    window: {},
    Date: FakeDate,
    setInterval(fn) { tickCb = fn; intervals++; return intervals; },
    clearInterval() { cleared++; tickCb = null; },
    document: {
      get hidden() { return docHidden; },
      getElementById: (id) => (id === "task-panel" ? taskPanel : null),
      querySelector: (sel) => (sel.includes(".ptx-bar-panel") && barOpen ? barPanel : null),
      addEventListener(ev, fn) { if (ev === "visibilitychange") visibilityCb = fn; },
    },
  };
  let curNow = NOW_MS;
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb("time.js"), ctx);
  const tm = ctx.collieTime;

  tm.syncTimers(taskPanel);
  assert.equal(intervals, 1);
  assert.equal(taskScans, 1, "syncTimers(taskPanel) scans taskPanel once without duplicate root traversal");
  assert.equal(barScans, 1, "syncTimers scans open topic panel once");
  assert.equal(swNode.textContent, "03:18");
  assert.equal(longNode.textContent, "29:59");
  assert.equal(longNode.classList.contains("is-long"), false);
  assert.equal(waitNode.textContent, "已等 8m");

  // Parent/child root overlap: passing parent #ptx-bar or child .ptx-bar-panel scans barPanel once, never parent
  let barWrapScans = 0;
  const barWrap = {
    contains: (el) => el === barPanel,
    querySelectorAll: () => { barWrapScans++; return [waitNode]; },
  };
  barScans = 0;
  tm.syncTimers(barPanel);
  assert.equal(barScans, 1, "syncTimers(barPanel) scans open topic panel once");
  barScans = 0;
  tm.syncTimers(barWrap);
  assert.equal(barScans, 1, "syncTimers(barWrap) scans open topic panel once");
  assert.equal(barWrapScans, 0, "syncTimers(barWrap) skips parent container when child root is already visible");

  // Advance 1 second: stopwatch ticks, longNode crosses 30:00, waitNode crosses 9m
  curNow += 1000;
  tickCb();
  assert.equal(swNode.textContent, "03:19");
  assert.equal(longNode.textContent, "30:00");
  assert.equal(longNode.classList.contains("is-long"), true);
  assert.equal(waitNode.textContent, "已等 9m");

  // Page hidden stops interval; visibility restore restarts and updates immediately
  docHidden = true;
  visibilityCb();
  assert.equal(cleared, 1);
  assert.equal(tickCb, null);

  curNow += 5000;
  docHidden = false;
  visibilityCb();
  assert.equal(intervals, 2);
  assert.equal(swNode.textContent, "03:24");

  // Closing both panels stops interval
  taskHidden = true;
  barOpen = false;
  tm.syncTimers();
  assert.equal(cleared, 2);
  assert.equal(tickCb, null);
});

test("CSS defines Proposal B readout tokens, 390px stacking, and responsive icon hit targets", () => {
  const tpCss = readWeb("app-task-panel.css");
  const topicCss = readWeb("app-topics.css");
  const readerCss = readWeb("app-reader.css");
  assert.match(tpCss, /\.tm-num\s*\{[^}]*font-family:\s*var\(--mono\)[^}]*tabular-nums/);
  assert.match(tpCss, /\.tm-b-group\s*\{[^}]*display:\s*inline-flex[^}]*gap:\s*7px/);
  assert.match(tpCss, /\.tm-b-readout\s*\{[^}]*color:\s*var\(--t-meta\)[^}]*text-align:\s*right/);
  assert.match(tpCss, /\.tm-b-readout\.is-long\s*\{[^}]*color:\s*var\(--t-secondary\)/);
  assert.match(tpCss, /\.tm-b-readout\.is-wait\s*\{[^}]*color:\s*color-mix\(in srgb,\s*var\(--attn\)/);
  assert.match(tpCss, /@media \(max-width: 760px\), \(max-height: 500px\) and \(pointer: coarse\)[\s\S]*\.tm-b-group\s*\{[^}]*flex-direction:\s*column-reverse;\s*align-items:\s*flex-end/);
  assert.match(tpCss, /\.tp-controls > \.icon-btn\s*\{[^}]*width:\s*32px;\s*height:\s*32px/);
  assert.match(tpCss, /@media \(max-width: 760px\), \(max-height: 500px\) and \(pointer: coarse\)[\s\S]*\.tp-controls > \.icon-btn\s*\{[^}]*width:\s*44px;\s*height:\s*44px/);
  assert.doesNotMatch(tpCss.slice(0, tpCss.indexOf("@media (max-width: 760px)")), /\.btn\.tp-pin::after/);
  assert.match(tpCss, /@media \(max-width: 760px\), \(max-height: 500px\) and \(pointer: coarse\)[\s\S]*\.btn\.tp-pin::after\s*\{[^}]*height:\s*44px/);
  assert.match(topicCss, /\.ptx-chip, \.ptx-eye, \.ptx-more\s*\{[^}]*min-height:\s*44px;\s*min-width:\s*44px/);
  assert.match(topicCss, /\.ptx-bar-note \.pt-link\s*\{[^}]*min-height:\s*44px;\s*min-width:\s*44px/);
  assert.match(readerCss, /\.runpane \.fv-head\s*\{\s*padding-bottom:\s*10px;\s*border-bottom:/, "base .runpane .fv-head does not override narrow safe-area padding");
  assert.match(readerCss, /@media \(min-width: 1001px\)[\s\S]*\.runpane \.fv-head\s*\{\s*padding:\s*6px 6px 6px 20px;\s*\}/, "compact reader header padding is desktop-only");
  assert.match(readerCss, /\.runpane \.fv-head \[data-run-close\]\s*\{[^}]*width:\s*44px;\s*height:\s*44px/);
  assert.match(readWeb("app-topics.js"), /syncTimers\?\.\(barOpen \? \(bar\.querySelector\?\.\("\.ptx-bar-panel"\)/, "app-topics passes .ptx-bar-panel instead of parent #ptx-bar");
});
