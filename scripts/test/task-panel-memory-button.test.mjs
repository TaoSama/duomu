// Explicit memory jump button in the task panel (active & completed today).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const app = readAppSource();

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function loadTasksEnv(lang) {
  const ctx = { window: {}, globalThis: null, AbortController, AbortSignal, URLSearchParams };
  ctx.globalThis = ctx;
  if (lang) {
    const store = new Map([["collie.lang", lang]]);
    Object.assign(ctx, {
      document: { documentElement: { lang: "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
      navigator: { language: lang, languages: [lang] },
      localStorage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, String(v)) },
      Intl,
    });
    for (const file of ["i18n.js", "i18n-core.js", "i18n-chat.js"]) {
      vm.runInNewContext(readWeb(file), ctx);
    }
  }
  for (const file of ["icons.js", "tasks.js", "task-delivery.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  return ctx;
}

function makePanelRenderCtx(ctx, overrides = {}) {
  const panel = vm.createContext({
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    taskGoals: () => ({ count: null, html: "" }),
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} },
    window: { ...ctx.window, duomuWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    globalThis: ctx,
    duomuTaskDelivery: ctx.window.duomuTaskDelivery,
    ico: ctx.window.duomuIcons.svg,
    sup: { workbench: true },
    taskFiles: [],
    taskParseCache: ctx.window.duomuTasks.parseCache(),
    taskFollowup: {},
    taskFollowupDeliveries: {},
    taskTab: "active",
    foldedTaskGroups: new Set(),
    taskCompletions: { snapshot: () => ({ tasks: [] }) },
    activePending: () => [],
    isOpenTask: () => true,
    taskWorkers: () => [],
    workerStatus: (w) => w.status,
    workerBusy: () => false,
    taskChipHTML: () => '<a class="chip tp-chip" href="#/p/w1">worker-1</a>',
    esc: String,
    ...overrides,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  return panel;
}

test("active and completed task rows render plain-text titles and explicit memory action capsules (zh & en)", () => {
  for (const [lang, expectedLabel, expectedDelivery] of [
    ["zh", "查看记忆", "查看交付"],
    ["en", "View memory", "Delivery"],
  ]) {
    const ctx = loadTasksEnv(lang);
    const activeFile = { name: "tasks/release-notes.md", text: "# release-notes · 发布说明整理\n- 下一步：核对变更列表" };
    const bareFile = { name: "tasks/cache-cleanup.md", text: "# cache-cleanup\n- 下一步：清理过期缓存" };
    const doneItem = { title: "查询索引优化", path: "tasks/done/index-tuning.md", at: "2026-12-01T09:15:00Z", projects: [] };
    const panel = makePanelRenderCtx(ctx, {
      taskFiles: [activeFile, bareFile],
      taskFollowup: { "tasks/release-notes.md": { status: "waiting", decision: "e42", next_at: "2026-12-01T10:00:00+08:00" } },
      taskCompletions: { snapshot: () => ({ tasks: [doneItem] }) },
    });

    const activeHTML = panel.taskPanelHTML();
    assert.doesNotMatch(activeHTML, /<button[^>]*class="tp-name"/, "active title must not be a button");
    assert.match(activeHTML, /<div class="tp-name">发布说明整理<\/div>/);
    assert.match(activeHTML, new RegExp(`data-task-delivery[^>]*>${expectedDelivery}<\\/button><button type="button" class="tp-mem" data-task-memory="tasks/release-notes\\.md"[^>]*><svg[\\s\\S]*?<span>${expectedLabel}<\\/span><\\/button>`));
    assert.match(activeHTML, new RegExp(`data-task-delivery[^>]*>${expectedDelivery}<\\/button><button type="button" class="tp-mem" data-task-memory="tasks/cache-cleanup\\.md"[^>]*><svg[\\s\\S]*?<span>${expectedLabel}<\\/span><\\/button>`));
    assert.match(activeHTML, /<button type="button" class="tp-more" data-task-memory="">/);
    assert.doesNotMatch(activeHTML, /class="tp-more"[^>]*data-task="/);

    panel.taskTab = "done";
    const doneHTML = panel.taskPanelHTML();
    assert.doesNotMatch(doneHTML, /<button[^>]*class="tp-name"/, "done title must not be a button");
    assert.match(doneHTML, /<div class="tp-name">查询索引优化<\/div>/);
    assert.match(doneHTML, new RegExp(`data-task-delivery[^>]*>${expectedDelivery}<\\/button><button type="button" class="tp-mem" data-task-memory="tasks/done/index-tuning\\.md"[^>]*><svg[\\s\\S]*?<span>${expectedLabel}<\\/span><\\/button>`));
    assert.match(doneHTML, /class="tp-workbench"/);
  }
});

test("clicking task title or blank row area no longer jumps; explicit memory button and existing actions work", () => {
  const listeners = new Map();
  const openedMemory = [];
  const openedDelivery = [];
  const editedReminders = [];
  const followedDecisions = [];
  const snapshot = { tab: "active", folded: [], scrollTop: 42, layer: 0 };

  const taskPanel = {
    addEventListener(type, fn) { listeners.set(type, fn); },
    querySelectorAll: () => [],
    querySelector: () => null,
    scrollTop: 42,
  };
  const ctx = vm.createContext({
    taskPanel,
    taskDock: { pinned: true, activate() {} },
    foldedTaskGroups: new Set(),
    taskFollowup: {},
    taskTab: "active",
    CSS: { escape: String },
    renderTaskPanel() {},
    selectTaskTab() {},
    dismissTaskPanel(fn) { fn?.(); },
    taskPanelSnapshot: () => snapshot,
    followDecision: (id) => followedDecisions.push(id),
    openTaskDelivery: (path, title, snap) => openedDelivery.push({ path, title, snap }),
    editTaskReminder: (path) => editedReminders.push(path),
    openTaskFile: (path, fromPanel) => openedMemory.push({ path, fromPanel }),
  });
  vm.runInContext(appSection('  taskPanel.addEventListener("keydown",', "  function closeTaskOnOutsideClick("), ctx);
  const onClick = listeners.get("click");
  assert.equal(typeof onClick, "function");

  const makeTarget = (matches) => ({
    closest(selector) { return matches[selector] ?? null; },
  });
  const activeItem = { dataset: { task: "tasks/release-notes.md" }, querySelector: () => ({ textContent: "发布说明整理" }) };
  const doneItem = { dataset: { task: "tasks/done/index-tuning.md" }, querySelector: () => ({ textContent: "查询索引优化" }) };

  // Clicking title text or blank space inside active or done rows must NOT jump to memory.
  onClick({ target: makeTarget({ "[data-task]": activeItem }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": doneItem }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": activeItem, ".tp-actions": {} }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": activeItem, a: {} }), stopPropagation() {} });
  assert.deepEqual(openedMemory, []);

  // Clicking explicit memory button on active row, done row, and bottom tp-more calls openTaskFile(path, true).
  onClick({ target: makeTarget({ "[data-task]": activeItem, "[data-task-memory]": { dataset: { taskMemory: "tasks/release-notes.md" } } }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": doneItem, "[data-task-memory]": { dataset: { taskMemory: "tasks/done/index-tuning.md" } } }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task-memory]": { dataset: { taskMemory: "" } } }), stopPropagation() {} });
  assert.deepEqual(openedMemory, [
    { path: "tasks/release-notes.md", fromPanel: true },
    { path: "tasks/done/index-tuning.md", fromPanel: true },
    { path: "", fromPanel: true },
  ]);

  // Existing delivery, reminder, and decision buttons remain unaffected and do not trigger openTaskFile.
  onClick({ target: makeTarget({ "[data-task]": activeItem, "[data-task-delivery]": {} }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": doneItem, "[data-task-delivery]": {} }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task]": activeItem, "[data-task-remind]": {} }), stopPropagation() {} });
  onClick({ target: makeTarget({ "[data-task-decision]": { dataset: { taskDecision: "e42" } } }), stopPropagation() {} });
  assert.equal(openedMemory.length, 3);
  assert.deepEqual(openedDelivery, [
    { path: "tasks/release-notes.md", title: "发布说明整理", snap: snapshot },
    { path: "tasks/done/index-tuning.md", title: "查询索引优化", snap: snapshot },
  ]);
  assert.deepEqual(editedReminders, ["tasks/release-notes.md"]);
  assert.deepEqual(followedDecisions, ["e42"]);
});

test("task panel CSS keeps rows selectable, omits extra action divider, aligns desktop capsule line-height, and provides 44px mobile touch targets", () => {
  const css = readWeb("app-task-panel.css");
  assert.match(css, /\.tp-item\[data-task\]\s*\{[^}]*cursor:\s*default[^}]*user-select:\s*text/);
  assert.doesNotMatch(css, /\.tp-item\[data-task\]\s+\.tp-actions\s*\{/);
  assert.doesNotMatch(css, /\.tp-actions\s*\{[^}]*border-top:/);
  assert.match(css, /\.tp-item\[data-task\]\s+\.tp-actions\s+:is\(\.tp-mem,\s*\.tp-chip\)\s*\{[^}]*line-height:\s*1\.45/);
  assert.match(css, /\.tp-mem\s*\{[^}]*border-radius:\s*999px[^}]*background:\s*var\(--bg-2\)/);
  assert.match(css, /@media\s*\(max-width:\s*599\.98px\),\s*\(max-height:\s*500px\)\s*and\s*\(pointer:\s*coarse\)[\s\S]*?\.tp-mem\s*\{[^}]*min-height:\s*var\(--chip-h\)/);
  assert.match(css, /\.tp-mem::after\s*\{[^}]*inset:\s*calc\(\(var\(--chip-h\) - var\(--hit-min\)\) \/ 2 - var\(--bw\)\) 0/);
});

test("revealMem with an empty pending path is a no-op instead of throwing", () => {
  const ctx = vm.createContext({
    memReveal: "",
    CSS: { escape: String },
    window: { duomuTasks: { donePath: (p) => /^tasks\/done\/[^/]+\.md$/.test(p) } },
    markProgrammaticScroll() {},
    ensureMemPath() { throw new Error("empty reveal must not trigger a path load"); },
  });
  vm.runInContext(appSection("  function revealMem(fresh = false) {", "  function renderTaskPanel() {"), ctx);
  assert.doesNotThrow(() => ctx.revealMem());
  assert.doesNotThrow(() => ctx.revealMem(true));

  const src = readWeb("app-task-panel.js");
  assert.match(src, /const d = path \? \(0, shared\.\$\)\("#auto-body"\)\.querySelector/);
  assert.doesNotMatch(src, /const d = path && /);
});

test("strict scope guard: Goals tab, Workbench Today, and Sidebar Automation subtitle remain untouched", () => {
  const topics = readWeb("topics.js");
  assert.match(topics, /<button type="button" class="ptg-t" data-pt-okr=/);
  assert.doesNotMatch(topics, /tp-mem|data-task-memory/);

  const wbToday = readWeb("workbench-today.js");
  assert.match(wbToday, /class="wb-agenda-row-link"/);
  assert.doesNotMatch(wbToday, /tp-mem|data-task-memory/);

  const wbStatus = readWeb("workbench-today-status.js");
  assert.match(wbStatus, /<li class="wb-today-item"[\s\S]*?<a href=/);
  assert.doesNotMatch(wbStatus, /tp-mem|data-task-memory/);

  const inboxConv = readWeb("app-inbox-conversation.js");
  assert.match(inboxConv, /#nav-auto-sub"\)\.addEventListener\("click", \(\) => \{ if \(shared\.sup\.follow\?\.next\) \(0, shared\.openTaskFile\)\(""\); \}\)/);
});
