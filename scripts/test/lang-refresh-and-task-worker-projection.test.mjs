// Regressions for C-N12 (refreshAllForLang hooks/#ptx-bar + prefs focus) and
// C-N04 (done task cards omit live crew, workerHref/paneOf reuse liveWorkerPane,
// and taskPanelHTML uses generation-bound workers for badge/tally/chips).
// node --test scripts/test/lang-refresh-and-task-worker-projection.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (value) => String(value ?? "").replace(/[&<>"']/g, (c) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[c]));

function makeMedia(matches = false) {
  return { matches, addEventListener() {} };
}

function loadAppCore(sharedOverrides = {}, elements = new Map()) {
  const listeners = [];
  const doc = {
    hidden: false,
    documentElement: { dataset: { theme: "light" } },
    body: { classList: { add() {} }, append() {} },
    querySelector: (sel) => elements.get(sel) || null,
    querySelectorAll: () => [],
    getElementById: (id) => elements.get("#" + id) || null,
    addEventListener() {},
  };
  let langListener = null;
  const i18n = {
    applyDOMCalls: 0,
    applyDOM() { this.applyDOMCalls++; },
    t: (k, vars, zh) => zh || k,
    onChange(fn) { langListener = fn; },
  };
  const shared = {
    view: "collie",
    sup: {},
    autoData: {},
    ...sharedOverrides,
  };
  const modules = [];
  const sandbox = {
    console,
    Date,
    Intl,
    URLSearchParams,
    document: doc,
    window: {
      duomuMarkdown: {
        createRenderer: () => () => "",
        esc,
        unesc: String,
        inboxLink: () => "",
        replaceBareLinks: String,
        replaceBareURLs: String,
      },
      duomuFileQuotes: {},
    },
    duomuIcons: { svg: () => "", title: (_, t) => t },
    duomuExt: { logo: () => "" },
    DuomuI18n: i18n,
    navigator: { userAgent: "" },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    matchMedia: () => makeMedia(false),
    addEventListener: (ev, fn) => listeners.push([ev, fn]),
    setTimeout,
    clearTimeout,
    duomuApp: { register(gen) { modules.push(gen(shared)); } },
  };
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-core.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();
  return { shared, i18n, triggerLangChange: () => langListener?.() };
}

test("C-N12: refreshAllForLang clears #ptx-bar and calls real collie/pane/ext redraw hooks", () => {
  const calls = [];
  const ptxBar = { _html: "cached-topics" };
  const threadEl = { _sig: "s1", _html: "h1", _redraw() { calls.push("thread._redraw"); } };
  const xThreadEl = { _sig: "xs1", _html: "xh1", _redraw() { calls.push("x-thread._redraw"); } };
  const appEl = { hidden: false, classList: { contains: () => false } };
  const elements = new Map([
    ["#app", appEl],
    ["#ptx-bar", ptxBar],
    ["#thread", threadEl],
    ["#x-thread", xThreadEl],
  ]);
  const { shared } = loadAppCore({
    view: "collie",
    renderSide() { calls.push("renderSide"); },
    renderTaskPanel() { calls.push("renderTaskPanel"); },
    renderHeaderStatus() { calls.push("renderHeaderStatus"); },
    renderSuper(opts) { calls.push(["renderSuper", opts?.force]); },
    renderTarget(force) { calls.push(["renderTarget", force]); },
    syncTopicDecor() { calls.push("syncTopicDecor"); },
    renderHead() { calls.push("renderHead"); },
    renderExtHead() { calls.push("renderExtHead"); },
  }, elements);

  // Duomu view: clears #ptx-bar._html and calls syncTopicDecor (not nonexistent renderTopicBar).
  shared.refreshAllForLang();
  assert.equal(ptxBar._html, "");
  assert.ok(calls.includes("syncTopicDecor"));

  // Pane view: calls renderHead and #thread._redraw (not nonexistent renderChat).
  calls.length = 0;
  shared.view = "pane";
  shared.refreshAllForLang();
  assert.equal(threadEl._sig, "");
  assert.equal(threadEl._html, "");
  assert.ok(calls.includes("renderHead"));
  assert.ok(calls.includes("thread._redraw"));

  // External / history view: calls renderExtHead and #x-thread._redraw (not nonexistent refreshExtView).
  calls.length = 0;
  shared.view = "ext";
  shared.refreshAllForLang();
  assert.equal(xThreadEl._sig, "");
  assert.equal(xThreadEl._html, "");
  assert.ok(calls.includes("renderExtHead"));
  assert.ok(calls.includes("x-thread._redraw"));
});

test("C-N12: renderPrefs and language activation preserve keyboard focus instead of dropping to body", async () => {
  let langPref = "zh";
  const listeners = {};
  const doc = {
    documentElement: { dataset: { theme: "light" } },
    body: { id: "body" },
    activeElement: null,
  };
  let buttons = new Map();
  const makeButton = (pref, val, isSwitch = false) => {
    const btn = {
      dataset: isSwitch ? { pref } : { v: val },
      classList: { contains: (c) => isSwitch && c === "switch" },
      getAttribute: (k) => (k === "aria-checked" ? "false" : null),
      closest: (sel) => {
        if (sel === "[data-pref]") return { dataset: { pref } };
        if (sel === ".seg[data-pref] button, button.switch[data-pref]") return btn;
        return null;
      },
      focus() { doc.activeElement = btn; },
    };
    return btn;
  };
  const bodyEl = {
    _html: "",
    get innerHTML() { return this._html; },
    set innerHTML(html) {
      this._html = html;
      // Rebuild detached DOM controls; any previously focused control loses focus to body.
      buttons = new Map([
        ['[data-pref="lang"] button[data-v="auto"]', makeButton("lang", "auto")],
        ['[data-pref="lang"] button[data-v="zh"]', makeButton("lang", "zh")],
        ['[data-pref="lang"] button[data-v="en"]', makeButton("lang", "en")],
        ['[data-pref="theme"] button[data-v="dark"]', makeButton("theme", "dark")],
        ['button.switch[data-pref="fold"]', makeButton("fold", undefined, true)],
      ]);
      doc.activeElement = doc.body;
    },
    contains: (el) => [...buttons.values()].includes(el),
    querySelector: (sel) => buttons.get(sel) || null,
    addEventListener(type, fn) { listeners[type] = fn; },
  };
  const storeMap = new Map();
  const shared = {
    view: "prefs",
    $: (sel) => {
      if (sel === "#prefs-body") return bodyEl;
      if (sel === '.seg[data-pref="lang"] button[data-v="en"]') return buttons.get('[data-pref="lang"] button[data-v="en"]') || null;
      return null;
    },
    $$: () => [],
    esc,
    cardTitle: (_, t) => t,
    composing: () => false,
    touchMQ: makeMedia(false),
    defaultMode: () => "chat",
    pushSub: null,
    pushWhy: "",
    pushLastLine: () => "",
    store: {
      get: (k, d) => (storeMap.has(k) ? storeMap.get(k) : d),
      set: (k, v) => { storeMap.set(k, v); return true; },
    },
  };
  const i18n = {
    getPref: () => langPref,
    t: (k) => k,
    setLang(v) {
      langPref = v;
      // Simulate DuomuI18n.onChange -> refreshAllForLang -> renderPrefs()
      shared.renderPrefs();
    },
  };
  const modules = [];
  const sandbox = {
    console,
    CSS: { escape: (s) => s },
    document: doc,
    window: {},
    navigator: { platform: "Linux" },
    Event: class Event { constructor(t) { this.type = t; } },
    matchMedia: () => makeMedia(false),
    getComputedStyle: () => ({ getPropertyValue: () => "#ffffff" }),
    dispatchEvent() {},
    addEventListener() {},
    DuomuI18n: i18n,
    duomuApp: { register(gen) { modules.push(gen(shared)); } },
  };
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-preferences.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();

  shared.renderPrefs();
  const enBtnBefore = buttons.get('[data-pref="lang"] button[data-v="en"]');
  enBtnBefore.focus();
  assert.equal(doc.activeElement, enBtnBefore);

  // Keyboard Enter/Space fires click on the focused language button.
  await listeners.click({ target: enBtnBefore });
  const enBtnAfter = buttons.get('[data-pref="lang"] button[data-v="en"]');
  assert.notEqual(enBtnAfter, enBtnBefore, "DOM was rebuilt");
  assert.equal(doc.activeElement, enBtnAfter, "focus must stay on the rebuilt lang radio button, not fall to body");

  // Other preference controls (e.g. switch) also keep focus across renderPrefs rebuilds.
  const foldBefore = buttons.get('button.switch[data-pref="fold"]');
  foldBefore.focus();
  await listeners.click({ target: foldBefore });
  const foldAfter = buttons.get('button.switch[data-pref="fold"]');
  assert.equal(doc.activeElement, foldAfter, "focus must stay on rebuilt switch control");
});

test("C-N04: memory done tasks omit crew links and workerHref/paneOf reuse liveWorkerPane", () => {
  const oldWorker = {
    name: "builder",
    kind: "claude",
    ended: true,
    status: "done",
    pane_id: "w-old:p1",
    session: "sess-old",
    created_at: "2026-12-09T09:00:00Z",
  };
  const staleGenWorker = {
    name: "builder",
    kind: "claude",
    ended: false,
    status: "idle",
    pane_id: "w-old:p1",
    session: "sess-old",
    created_at: "2026-12-09T09:00:00Z",
  };
  const newLiveWorker = {
    name: "builder",
    kind: "claude",
    ended: false,
    status: "blocked",
    pane_id: "w-new:p1",
    session: "sess-new",
    created_at: "2026-12-10T09:00:00Z",
  };
  const remoteHubAgent = {
    name: "remote-only",
    pane_id: "w-hub2:p1@hub2",
    hub: "hub2",
    status: "working",
  };
  const shared = {
    ROUTER: "collie",
    KIND_LABEL: { claude: "claude" },
    STATUS_LABEL: { blocked: "等你确认", idle: "空闲", done: "已完成" },
    isLocalRouter: (a) => !!a.is_router,
    tilde: (p) => p,
    esc,
    md: esc,
    ico: () => "",
    cardTitle: (_, t) => t,
    sepTime: () => "10:00",
    fullTime: () => "2026-12-10 10:00",
    sourceMark: () => "",
    wechatThreadName: (s) => s,
    $: () => ({ addEventListener() {}, querySelector: () => null }),
    $$: () => [],
    prefs: { notify: () => false },
    store: { get: (_, d) => d, set() {} },
    state: {
      agents: [
        { name: "builder", pane_id: "w-new:p1", session: "sess-new", status: "blocked" },
        remoteHubAgent,
      ],
      shells: [],
    },
    sup: {
      workers: [oldWorker, newLiveWorker],
      entries: [],
      pending: [],
    },
    hist: [
      { id: "hist-old", name: "builder", session: "sess-old", ended: "2026-12-09T10:00:00Z" },
    ],
    workerRecord: (w) => shared.workerHist(w.name, w.created_at),
    workerHist: (name, at) => {
      if (name === "builder" && at === "2026-12-09T09:00:00Z") {
        return { id: "hist-old", name: "builder", ended: "2026-12-09T10:00:00Z" };
      }
      return null;
    },
  };
  const modules = [];
  const sandbox = {
    console,
    Date,
    Set,
    Map,
    WeakMap,
    URLSearchParams,
    CSS: { escape: (s) => s },
    document: { hidden: false, hasFocus: () => true, addEventListener() {} },
    window: {},
    location: { origin: "http://127.0.0.1:7788", hash: "#/auto" },
    navigator: {},
    addEventListener() {},
    setInterval: () => 0,
    setTimeout,
    clearTimeout,
    duomuExt: { label: (s) => s },
    duomuApp: { register(gen) { modules.push(gen(shared)); } },
  };
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-notifications-presence.js"), sandbox);
  vm.runInContext(readWeb("app-memory-events-timers.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();

  // workerHref uses liveWorkerPane: ended or mismatched pane_id/session never links to the new live worker.
  assert.equal(shared.workerHref(newLiveWorker), "#/p/w-new%3Ap1");
  assert.equal(shared.workerHref(oldWorker), "#/h/hist-old");
  assert.equal(shared.workerHref(staleGenWorker), "#/h/hist-old");

  // paneOf uses liveWorkerPane and ignores remote-hub agents.
  assert.equal(shared.paneOf("builder"), "w-new:p1");
  assert.equal(shared.paneOf("remote-only"), undefined);
  shared.sup.workers = [staleGenWorker];
  assert.equal(shared.paneOf("builder"), undefined, "paneOf must not match another generation's pane");
  shared.sup.workers = [oldWorker, newLiveWorker];

  // memoryHTML: open tasks show crew, but tasks/done/ must NOT render .mem-crew or link to new same-named worker.
  const html = shared.memHTML({
    dir: "/router",
    dreams: [],
    files: [
      { name: "tasks/active.md", text: "# active\n- builder is working", size: 100, mod: "2026-12-10T09:30:00Z" },
      { name: "tasks/done/finished.md", text: "# finished\n- builder finished yesterday", size: 120, mod: "2026-12-09T10:00:00Z" },
    ],
  });
  const activeCard = html.match(/data-path="tasks\/active\.md"[\s\S]*?<\/details>/)?.[0] || "";
  const doneCard = html.match(/data-path="tasks\/done\/finished\.md"[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(activeCard, /class="mem-crew"/);
  assert.match(activeCard, /href="#\/p\/w-new%3Ap1"/);
  assert.doesNotMatch(doneCard, /class="mem-crew"/, "completed tasks/done/ card must not show live crew badge");
  assert.doesNotMatch(doneCard, /href="#\/p\/w-new%3Ap1"/, "completed tasks/done/ card must not link to new same-named worker");
});

test("C-N04: taskPanelHTML uses generation-bound workers for state badge, tally, and worker chips", () => {
  const ctx = { window: {}, AbortController, AbortSignal, URLSearchParams };
  for (const file of ["icons.js", "time.js", "tasks.js", "task-delivery.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  const appTaskPanel = readWeb("app-task-panel.js");
  const start = appTaskPanel.indexOf("  const TASK_STATE =");
  const end = appTaskPanel.indexOf("  // 自动化 › 记忆");
  assert.ok(start > 0 && end > start);

  const reusedNewBlocked = {
    name: "builder",
    kind: "claude",
    created_at: "2026-12-10T09:00:00Z",
    status: "blocked",
    pane_id: "w-new:p1",
    ended: false,
  };
  const shared = {
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", syncControls() {} },
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    activePending: () => [],
    supFreshness: 2,
    sup: { workbench: false, workers: [reusedNewBlocked], topics_goals: false },
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: (text) => (text.includes("builder") ? [reusedNewBlocked] : []),
    workerStatus: (w) => w.status,
    workerBusy: (w) => w.status === "working",
    workerLabel: (w) => w.name,
    workerLinkHTML: (w, opts) => `<a class="${opts.cls}" href="#/p/${w.pane_id}">${w.name}</a>`,
    taskGoals: () => ({ count: null, html: "" }),
    esc,
    ico: ctx.window.duomuIcons.svg,
  };
  const panel = vm.createContext({
    shared,
    window: { ...ctx.window, duomuWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    duomuTaskDelivery: ctx.window.duomuTaskDelivery,
    taskFiles: [
      { name: "tasks/old-bound.md", text: "# old-bound\n- builder handled it", projects: [] },
      { name: "tasks/unbound.md", text: "# unbound\n- builder handling", projects: [] },
    ],
    taskFollowup: {
      "tasks/old-bound.md": { status: "active", worker: "builder", worker_created: "2026-12-09T09:00:00Z", created_at: "2026-12-09T09:00:00Z" },
      "tasks/unbound.md": { status: "active", created_at: "2026-12-10T09:00:00Z" },
    },
    taskFollowupDeliveries: {},
    taskFreshness: 1,
    taskTab: "active",
    taskErr: "",
    foldedTaskGroups: new Set(),
    taskParseCache: ctx.window.duomuTasks.parseCache(),
    taskCompletions: { snapshot: () => null },
  });
  vm.runInContext(appTaskPanel.slice(start, end), panel);

  const html = panel.taskPanelHTML();
  const oldItem = html.match(/data-task="tasks\/old-bound\.md"[\s\S]*?<\/div>\s*<\/div>/)?.[0] || "";
  const unboundItem = html.match(/data-task="tasks\/unbound\.md"[\s\S]*?<\/div>\s*<\/div>/)?.[0] || "";

  // Stale-generation bound task must NOT show wait badge or chip/link for the new same-named worker.
  assert.doesNotMatch(oldItem, /tp-st wait/, "stale bound task must not show 等你 badge");
  assert.doesNotMatch(oldItem, /href="#\/p\/w-new:p1"/, "stale bound task must not link to new worker");
  // Unbound task falls back to textWorkers and shows wait badge + chip.
  assert.match(unboundItem, /tp-st wait/);
  assert.match(unboundItem, /href="#\/p\/w-new:p1"/);
  // Wait tally counts only the 1 unbound task, not the stale-generation bound task.
  assert.match(html, /<span class="wait">1 等你<\/span>/);
});
