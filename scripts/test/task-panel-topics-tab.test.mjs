// Task panel 「话题」 tab between 「目标」 and 「进行中」, defaulting to 「话题」
// with graceful fallback to 「进行中」 when topics_goals is off.
// node --test scripts/test/task-panel-topics-tab.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
const app = readAppSource();

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function makePanelEnv({ topicsGoals = true, pinned = false, topicViews = null, topicEntries = null, filter = "" } = {}) {
  const libCtx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
  for (const file of ["icons.js", "tasks.js", "task-delivery.js", "topics.js"]) {
    vm.runInNewContext(readWeb(file), libCtx);
  }
  const T = libCtx.window.duomuTopics;
  let currentFilter = filter;
  const views = topicViews ?? [
    { name: "发布验收", color: 2, state: "pending", count: 3, latest: "2026-12-09T07:00:00Z" },
    { name: "性能优化", color: 5, state: "doing", count: 2, latest: "2026-12-09T06:00:00Z" },
    { name: "旧需求归档", color: 8, state: "done", count: 4, latest: "2026-12-08T10:00:00Z", done_at: "2026-12-08T10:00:00Z" },
  ];
  const entries = topicEntries ?? [
    { id: "e1", role: "collie", topic: "发布验收", text: "待你拍板是否合入", at: "2026-12-09T07:00:00Z" },
    { id: "e2", role: "collie", topic: "性能优化", text: "正在跑压测基线", at: "2026-12-09T06:00:00Z" },
  ];
  const listeners = new Map();
  const focused = [];
  const filterCalls = [];
  const taskPanel = {
    hidden: true,
    scrollTop: 0,
    innerHTML: "",
    _html: "",
    addEventListener(type, fn) { listeners.set(type, fn); },
    querySelectorAll(sel) {
      if (sel !== "[data-task-tab]") return [];
      return [...taskPanel.innerHTML.matchAll(/data-task-tab="(\w+)"/g)].map((m) => ({
        dataset: { taskTab: m[1] },
      }));
    },
    querySelector() { return null; },
  };
  const sup = {
    topics_goals: topicsGoals,
    topics: views,
    entries,
    workers: [],
    workbench: false,
  };
  const panel = vm.createContext({
    window: libCtx.window,
    duomuTaskDelivery: libCtx.window.duomuTaskDelivery,
    CSS: { escape: (s) => s },
    document: { activeElement: null },
    history: { state: null, replaceState(s) { this.state = s; }, go() {} },
    location: { hash: "#/duomu" },
    URLSearchParams,
    Date,
    sup,
    view: "collie",
    navCur: 0,
    narrow: () => false,
    layerStep() {},
    $: (sel) => ({
      focus() { focused.push(sel); },
    }),
    esc,
    ico: libCtx.window.duomuIcons.svg,
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    taskDock: {
      get pinned() { return pinned; },
      controlsHTML: () => "",
      pinHTML: "",
      pinHintHTML: "",
      canRestore: () => false,
      syncControls() {},
      syncPanel() {},
    },
    taskGoals: () => ({ count: 2, html: '<div class="ptg">目标内容</div>' }),
    taskTopics: () => {
      if (sup.topics_goals === false) return null;
      const built = T.buildTopics(sup.topics, sup.entries);
      return {
        count: built.size,
        html: T.topicsTabHTML(built, { filter: currentFilter }, esc),
      };
    },
    selectTopicFilter: (name, fromPanel) => {
      filterCalls.push({ name, fromPanel });
      currentFilter = currentFilter === name ? "" : name;
      if (!taskPanel.hidden) panel.renderTaskPanel();
    },
    taskFiles: [{ name: "tasks/demo.md", text: "# demo · 进行中的任务\n目标：验证切换", projects: [] }],
    taskParseCache: libCtx.window.duomuTasks.parseCache(),
    taskFollowup: {},
    taskFollowupDeliveries: {},
    taskTimezone: "",
    taskAt: Date.now(),
    taskFreshness: 0,
    taskErr: "",
    taskLoad: null,
    taskAuthenticated: false,
    TASK_REFRESH_MS: 10000,
    taskTab: "topics",
    taskScrollRestore: 0,
    taskPanelLayer: 0,
    foldedTaskGroups: new Set(),
    taskCompletions: {
      snapshot: () => ({ tasks: [{ title: "今日已完成任务", path: "tasks/done/a.md", at: "2026-12-09T04:00:00Z", projects: [] }] }),
      refresh() {},
      clear() {},
    },
    activePending: () => [],
    isOpenTask: () => true,
    taskWorkers: () => [],
    workerStatus: (w) => w.status,
    workerBusy: () => false,
    taskChipHTML: () => "",
    taskPanel,
    taskBtn: { addEventListener() {} },
    loadTasks() {},
  });
  vm.runInContext(
    appSection("  const TASK_STATE =", "  // A worker on a task") +
    appSection("  function taskPanelSnapshot(", "  // The archive may") +
    appSection("  function renderTaskPanel(", "  setInterval(renderTaskPanel") +
    appSection("  function syncTaskPanel(", "  taskBtn.addEventListener(") +
    appSection("  function selectTaskTab(", "  function closeTaskOnOutsideClick("),
    panel,
  );
  return { panel, taskPanel, listeners, focused, filterCalls, sup, setPinned: (v) => { pinned = v; } };
}

function tabList(html) {
  return [...html.matchAll(/data-task-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]);
}

test("task panel source initializes taskTab to topics", () => {
  assert.match(readWeb("app-task-panel.js"), /let\s+taskTab\s*=\s*"topics"/);
});

test("first open and fresh reopen default to 「话题」 with order 目标 → 话题 → 进行中 → 今日完成", () => {
  const { panel, taskPanel } = makePanelEnv();
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "topics");
  assert.deepEqual(tabList(taskPanel.innerHTML), [
    ["goals", "目标 2"],
    ["topics", "话题 3"],
    ["active", "进行中 1"],
    ["done", "今日完成 1"],
  ]);
  assert.match(taskPanel.innerHTML, /id="tp-tab-topics"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /id="tp-content"[^>]*aria-labelledby="tp-tab-topics"/);
  assert.match(taskPanel.innerHTML, /<div class="ptt">/);
  assert.match(taskPanel.innerHTML, /data-ptx-filter="发布验收"/);
  assert.match(taskPanel.innerHTML, /data-ptx-filter="性能优化"/);
  assert.match(taskPanel.innerHTML, /data-pt-open="旧需求归档"/);

  // Switch to another tab, close, and reopen without snapshot -> defaults back to topics.
  panel.selectTaskTab("active");
  assert.equal(panel.taskTab, "active");
  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "topics");
  assert.match(taskPanel.innerHTML, /id="tp-tab-topics"[^>]*aria-selected="true"/);
});

test("switching between 目标, 话题, 进行中, and 今日完成 updates tab selection and content", () => {
  const { panel, taskPanel, listeners } = makePanelEnv();
  panel.toggleTaskPanel(true);

  const clickTab = (name) => {
    const tabEl = { dataset: { taskTab: name } };
    listeners.get("click")({
      stopPropagation() {},
      target: {
        closest: (sel) => (sel === "[data-task-tab]" ? tabEl : null),
      },
    });
  };

  clickTab("goals");
  assert.equal(panel.taskTab, "goals");
  assert.match(taskPanel.innerHTML, /id="tp-tab-goals"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /目标内容/);

  clickTab("active");
  assert.equal(panel.taskTab, "active");
  assert.match(taskPanel.innerHTML, /id="tp-tab-active"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /进行中的任务/);

  clickTab("done");
  assert.equal(panel.taskTab, "done");
  assert.match(taskPanel.innerHTML, /id="tp-tab-done"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /今日已完成任务/);

  clickTab("topics");
  assert.equal(panel.taskTab, "topics");
  assert.match(taskPanel.innerHTML, /id="tp-tab-topics"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /data-ptx-filter="发布验收"/);

  // Keyboard navigation steps across 目标 → 话题 → 进行中 → 今日完成.
  const key = (k) => listeners.get("keydown")({
    key: k,
    preventDefault() {},
    target: { matches: (sel) => sel === "[data-task-tab]" },
  });
  key("Home");
  assert.equal(panel.taskTab, "goals");
  key("ArrowRight");
  assert.equal(panel.taskTab, "topics");
  key("ArrowRight");
  assert.equal(panel.taskTab, "active");
  key("End");
  assert.equal(panel.taskTab, "done");
  key("ArrowLeft");
  assert.equal(panel.taskTab, "active");
  key("ArrowLeft");
  assert.equal(panel.taskTab, "topics");
});

test("clicking an active topic row filters chat (closes unpinned popover; keeps pinned dock synced)", () => {
  const { panel, taskPanel, listeners, filterCalls, setPinned } = makePanelEnv({ pinned: false });
  panel.toggleTaskPanel(true);

  const clickTopic = (name) => {
    const btn = { dataset: { ptxFilter: name } };
    listeners.get("click")({
      stopPropagation() {},
      target: {
        closest: (sel) => (sel === "[data-ptx-filter]" ? btn : null),
      },
    });
  };

  clickTopic("发布验收");
  assert.equal(taskPanel.hidden, true, "unpinned popover closes after selecting a topic");
  assert.deepEqual(filterCalls, [{ name: "发布验收", fromPanel: true }]);

  // Pinned dock stays open and immediately shows active state + 全部对话 row.
  setPinned(true);
  panel.toggleTaskPanel(true);
  assert.equal(taskPanel.hidden, false);
  assert.match(taskPanel.innerHTML, /class="pt-row is-active" data-ptx-filter="发布验收"/);
  assert.match(taskPanel.innerHTML, /全部对话/);

  clickTopic("");
  assert.equal(taskPanel.hidden, false, "pinned dock stays open when clearing filter");
  assert.deepEqual(filterCalls.at(-1), { name: "", fromPanel: true });
  assert.doesNotMatch(taskPanel.innerHTML, /全部对话/);
});

test("topics_goals=false hides 「话题」 tab and gracefully falls back to 「进行中」", () => {
  const { panel, taskPanel, sup } = makePanelEnv({ topicsGoals: false });
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "active");
  assert.deepEqual(tabList(taskPanel.innerHTML), [
    ["goals", "目标 2"],
    ["active", "进行中 1"],
    ["done", "今日完成 1"],
  ]);
  assert.match(taskPanel.innerHTML, /id="tp-tab-active"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /进行中的任务/);

  // Restoring a snapshot that previously held tab="topics" also falls back to active.
  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true, { tab: "topics", folded: [], scrollTop: 0 });
  assert.equal(panel.taskTab, "active");
  assert.match(taskPanel.innerHTML, /id="tp-tab-active"[^>]*aria-selected="true"/);

  // Turning topics_goals off mid-session while on "topics" recovers without empty screen.
  sup.topics_goals = true;
  panel.selectTaskTab("topics");
  assert.equal(panel.taskTab, "topics");
  sup.topics_goals = false;
  panel.renderTaskPanel();
  assert.equal(panel.taskTab, "active");
  assert.match(taskPanel.innerHTML, /id="tp-tab-active"[^>]*aria-selected="true"/);
  assert.match(taskPanel.innerHTML, /进行中的任务/);
});

test("empty topic list renders restrained empty state in 「话题」 tab", () => {
  const { panel, taskPanel } = makePanelEnv({ topicViews: [], topicEntries: [] });
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "topics");
  assert.deepEqual(tabList(taskPanel.innerHTML), [
    ["goals", "目标 2"],
    ["topics", "话题 0"],
    ["active", "进行中 1"],
    ["done", "今日完成 1"],
  ]);
  assert.match(taskPanel.innerHTML, /tp-empty[^>]*>还没有话题/);
});

test("pinned CSS tightens tab spacing so four tabs fit the 314px dock without new touch sizes", () => {
  const css = readWeb("app-task-panel.css");
  assert.match(css, /\.task-panel\[data-pinned\] \.tp-tabs\s*\{[^}]*padding-inline:\s*10px/);
  assert.match(css, /\.task-panel\[data-pinned\] \.tp-tabs \.seg button\s*\{[^}]*padding-inline:\s*5px/);
  // The desktop 32px segmented-control token stays untouched.
  assert.doesNotMatch(css, /--seg-h\s*:\s*44px/);
});

test("redraw keeps focus on the pinned topic row activated by Enter and preserves tab scrollLeft", () => {
  const { panel, taskPanel } = makePanelEnv({ pinned: true });
  panel.toggleTaskPanel(true);

  const seg = { scrollLeft: 14, scrollToCalls: [], scrollTo(opts) { this.scrollToCalls.push(opts); } };
  const redrawnRow = { dataset: { ptxFilter: "发布验收" }, focusCalls: [], focus(opts) { this.focusCalls.push(opts); } };
  const baseQuery = taskPanel.querySelector.bind(taskPanel);
  taskPanel.querySelector = (sel) => {
    if (sel === ".tp-tabs .seg") return seg;
    if (sel === '[data-ptx-filter="发布验收"]') return redrawnRow;
    return baseQuery(sel);
  };
  // Enter on the row changes the filter, which changes the panel HTML and forces a redraw.
  panel.document.activeElement = { dataset: { ptxFilter: "发布验收" } };
  panel.selectTopicFilter("发布验收", true);

  assert.equal(seg.scrollToCalls.length, 1, "seg horizontal scroll survives the redraw");
  assert.equal(seg.scrollToCalls[0].left, 14);
  assert.equal(redrawnRow.focusCalls.length, 1, "focus returns to the same topic row");
  assert.equal(redrawnRow.focusCalls[0].preventScroll, true);
});

test("when the 全部对话 row disappears on redraw, focus falls back to a topic row instead of body", () => {
  const { panel, taskPanel } = makePanelEnv({ pinned: true, filter: "发布验收" });
  panel.toggleTaskPanel(true);

  const fallbackRow = { dataset: { ptxFilter: "发布验收" }, focusCalls: [], focus(opts) { this.focusCalls.push(opts); } };
  taskPanel.querySelector = (sel) => {
    if (sel === ".pt-row") return fallbackRow;
    return null;
  };
  // Activating 全部对话 clears the filter; that row no longer exists in the redrawn HTML.
  panel.document.activeElement = { dataset: { ptxFilter: "" } };
  panel.selectTopicFilter("发布验收", true);

  assert.equal(fallbackRow.focusCalls.length, 1);
  assert.equal(fallbackRow.focusCalls[0].preventScroll, true);
});

test("selectTaskTab scrolls the chosen tab back into view alongside focusing it", () => {
  const { panel } = makePanelEnv();
  panel.toggleTaskPanel(true);

  let intoView = null;
  panel.$ = (sel) => ({ id: sel, focus() {}, scrollIntoView(opts) { intoView = opts; } });
  panel.selectTaskTab("done");
  assert.equal(intoView?.block, "nearest");
  assert.equal(intoView?.inline, "nearest");
});

test("header tally shows today's completed count next to the open-task counts", () => {
  const { panel, taskPanel } = makePanelEnv();
  panel.taskFiles = [
    { name: "tasks/wait.md", text: "# wait · 等待的任务\n目标：验证等待", projects: [] },
    { name: "tasks/work.md", text: "# work · 在做的任务\n目标：验证在做", projects: [] },
  ];
  panel.taskWorkers = (text) => (text.includes("wait")
    ? [{ name: "w-blocked", status: "blocked" }]
    : [{ name: "w-working", status: "working" }]);
  panel.workerBusy = (w) => w.status === "working";
  panel.toggleTaskPanel(true);

  const tallyStart = taskPanel.innerHTML.indexOf('class="tp-tally"');
  assert.ok(tallyStart >= 0, "tally row renders with counts");
  const tallyBox = taskPanel.innerHTML.slice(tallyStart, taskPanel.innerHTML.indexOf("</div>", tallyStart));
  const items = [...tallyBox.matchAll(/<span class="(\w+)">(\d+) ([^<]+)<\/span>/g)]
    .map((m) => [m[1], Number(m[2]), m[3]]);
  assert.deepEqual(items, [
    ["wait", 1, "等你"],
    ["work", 1, "在做"],
    ["done", 1, "已完成"],
  ]);
});

test("header tally omits the completed item without today's completions", () => {
  const { panel, taskPanel } = makePanelEnv();
  panel.taskFiles = [];
  for (const snapshot of [{ tasks: [] }, null]) {
    panel.taskCompletions.snapshot = () => snapshot;
    panel.toggleTaskPanel(true);
    assert.equal(taskPanel.innerHTML.includes("tp-tally"), false,
      "no tally row without open-state counts or completed tasks");
    assert.equal(taskPanel.innerHTML.includes('class="done"'), false);
  }
});
