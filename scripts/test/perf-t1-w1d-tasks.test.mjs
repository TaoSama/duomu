// Regression tests for Wave 1 Group D:
// - #19 (s09#2): single task-panel render per main-chat update, collapsed dock
//   short-circuit + expand recovery, lazy tab HTML & folded groups, O(W+T) worker
//   indexing, and single-pass bookmark panel patching without detached DOM.
// - #20 (s09#7): no background task/completion fetches when panel is closed or
//   collapsed in main chat, immediate refresh on open/expand, version-burst
//   single-flight coalescing, and explicit forced-load cancellation.
// node --test scripts/test/perf-t1-w1d-tasks.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[c]));
const app = readAppSource();

const flush = () => new Promise((r) => setTimeout(r, 0));

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function makeEl(extra = {}) {
  const attrs = new Map();
  const events = new Map();
  const style = new Map();
  style.setProperty = (k, v) => style.set(k, v);
  style.removeProperty = (k) => style.delete(k);
  return {
    hidden: false,
    inert: false,
    scrollTop: 0,
    scrollLeft: 0,
    scrollWidth: 0,
    clientWidth: 0,
    offsetTop: 40,
    innerHTML: "",
    _html: "",
    textContent: "",
    className: "",
    children: [],
    attrs,
    events,
    style,
    dataset: {},
    classList: {
      set: new Set(),
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
      toggle(c, on) { if (on === undefined) { if (this.set.has(c)) this.set.delete(c); else this.set.add(c); } else if (on) this.set.add(c); else this.set.delete(c); },
      contains(c) { return this.set.has(c); },
    },
    getBoundingClientRect: () => ({ top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 }),
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    toggleAttribute(k, on) { if (on) attrs.set(k, ""); else attrs.delete(k); },
    addEventListener(type, fn) {
      if (!events.has(type)) events.set(type, []);
      events.get(type).push(fn);
    },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    contains() { return false; },
    focus() {},
    before() {},
    insertBefore() {},
    append() {},
    ...extra,
  };
}

function loadDuomuModules(files, shared, extraGlobals = {}) {
  const modules = [];
  const sandbox = {
    console,
    Date,
    Intl,
    Map,
    Set,
    WeakMap,
    URLSearchParams,
    AbortController,
    AbortSignal,
    TextEncoder,
    CSS: { escape: (s) => String(s) },
    setTimeout,
    clearTimeout,
    setInterval: () => 1,
    clearInterval: () => {},
    requestAnimationFrame: (fn) => { fn(); return 1; },
    cancelAnimationFrame() {},
    innerWidth: 1440,
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {},
    removeEventListener() {},
    history: { state: null, replaceState(s) { this.state = s; }, pushState(s) { this.state = s; }, go() {} },
    location: { hash: "#/duomu" },
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    MutationObserver: class { observe() {} disconnect() {} },
    getComputedStyle: () => ({ paddingLeft: "0", paddingRight: "0" }),
    ...extraGlobals,
    duomuApp: {
      register(gen) { modules.push(gen(shared)); },
    },
  };
  sandbox.window = sandbox.window || sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  for (const file of files) {
    vm.runInContext(readWeb(file), sandbox, { filename: file });
  }
  for (const m of modules) {
    const exportsObj = m.next().value;
    if (exportsObj) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
  }
  for (const m of modules) m.next();
  return { sandbox, shared };
}

test("#19 s09#2: renderSuper invokes renderTaskPanel at most once per main-chat update (normal and quote-held)", () => {
  const thread = makeEl({
    parentElement: { scrollHeight: 400, scrollTop: 300, clientHeight: 100 },
    children: [],
  });
  const nodes = {
    "#super-thread": thread,
    "#super-working": makeEl({ hidden: true }),
    "#crew": makeEl(),
    "#router-kind": makeEl(),
    "#router-where": makeEl(),
    "#router-status": makeEl(),
    "#router-queue": makeEl(),
    "#router-ctx": makeEl(),
    "#receipt-banner": makeEl(),
    "#pending-wrap": makeEl({ parentElement: { insertBefore() {} } }),
    "#v-duomu": makeEl(),
    "#super-jump": makeEl(),
    "#task-panel": makeEl({ hidden: false }),
    "#task-delivery": makeEl({ querySelector: () => makeEl() }),
  };
  let taskPanelRenders = 0;
  let holdQuote = false;
  const doc = {
    hidden: false,
    body: makeEl(),
    documentElement: { dataset: { theme: "light" }, style: makeEl().style },
    activeElement: null,
    createElement: () => makeEl(),
    querySelector: (s) => nodes[s] || null,
    querySelectorAll: () => [],
    getElementById: (id) => nodes["#" + id] || null,
    addEventListener() {},
    fonts: { ready: Promise.resolve() },
  };
  const shared = {
    $: (s) => nodes[s] || makeEl(),
    $$: () => [],
    esc,
    ico: () => "",
    store: { get: (_, fallback) => fallback, set() {} },
    view: "collie",
    taskPanel: nodes["#task-panel"],
    supFreshness: 1,
    sup: {
      router: { status: "idle", kind: "claude", alive: true },
      entries: [],
      topics: [{ name: "发布", color: 2, state: "doing", count: 1, latest: "2026-12-21T08:00:00Z" }],
      workers: [],
      pending: [],
    },
    state: { machines: [{ id: "local", name: "Hub", local: true, online: true }], agents: [] },
    drawn: { allEntries: [] },
    superSig: "",
    flashEntry: { id: "", until: 0 },
    readingHistory: false,
    superJumping: null,
    olderFailedBefore: false,
    AT_BOTTOM_PX: 32,
    KIND_LABEL: { claude: "Claude" },
    ROUTER: "collie",
    chatRowKeys: { hello: "hello", needs: "needs", pagerOlder: "po", pagerNewer: "pn" },
    superRead: { read: null, waterline: () => ({ unread: 0 }), skippedUnread: null },
    mainChatScroll: {
      jumpPinned: false,
      navigating: false,
      start() {},
      addFrameListener() {},
      handleRender() {},
      restoreSnapshot() {},
    },
    holdChatQuoteRender: () => holdQuote,
    discardCoveredDraw() {},
    renderRouterFailover() {},
    renderRun() {},
    renderResourceAlerts() {},
    chatEntries: () => shared.sup.entries,
    leaveHistory() {},
    quietRouterBackground: () => false,
    duomuDot: () => "idle",
    duomuStatus: () => "空闲",
    routerQueueSummary: () => "",
    renderRouterModel() {},
    renderTarget() {},
    crewStripHTML: () => "",
    refreshReceiptDetail() {},
    talkKey: (e) => e.id,
    chatWorkerLinks: () => () => [],
    renderMsgHTML: () => '<div class="msg">ok</div>',
    renderPendingBar() {},
    olderPagerHTML: () => "",
    newerPagerHTML: () => "",
    patchThreadRows: () => false,
    updateSuperJump() {},
    isMobileDevice: () => false,
    activePending: () => [],
    activePinned: () => [],
    workerStatus: () => "idle",
    sepTime: () => "08:00",
    api: async () => ({ files: [] }),
    renderTaskPanel() { taskPanelRenders++; },
    panePrompts: () => [],
    mutedPanePrompts: () => [],
    renderNotifyStash() {},
    computeTopicDecorations: () => ({ effective: new Map(), startAt: new Map(), endAt: new Map() }),
    superChatDay: () => "2026-12-21",
    chatDaySepHTML: () => "",
    msgBubbleHTML: () => '<div class="msg">ok</div>',
    renderSuperEntry: () => '<div class="msg">ok</div>',
  };
  const win = {
    duomuDeliveryReceipts: { banner: () => "" },
    duomuThreads: { group: () => ({ folded: new Set(), threads: new Map() }) },
  };
  loadDuomuModules(
    ["icons.js", "topics.js", "app-topics.js", "app-main-chat-render.js"],
    shared,
    {
      document: doc,
      window: win,
      duomuDeliveryReceipts: win.duomuDeliveryReceipts,
      duomuThreads: win.duomuThreads,
    },
  );

  // Normal super render must invoke renderTaskPanel exactly once (not twice via renderSuperMain + syncTopicDecor).
  taskPanelRenders = 0;
  shared.renderSuper({ force: true });
  assert.equal(taskPanelRenders, 1, "normal renderSuper must invoke renderTaskPanel exactly once");

  // Quote-held super render must also invoke renderTaskPanel at most once.
  taskPanelRenders = 0;
  holdQuote = true;
  shared.renderSuper({ force: true });
  assert.equal(taskPanelRenders, 1, "quote-held renderSuper must invoke renderTaskPanel at most once");
});

test("#19 s09#2: collapsed pinned dock skips HTML/projection and immediately updates on expand", async () => {
  const settings = new Map([["taskDockWidth", 340]]);
  const viewEl = makeEl({ getBoundingClientRect: () => ({ width: 1200, right: 1440, bottom: 960 }) });
  const chatEl = makeEl({ getBoundingClientRect: () => ({ top: 100 }) });
  const panelEl = makeEl({ hidden: false, offsetParent: { clientTop: 0, getBoundingClientRect: () => ({ top: 40 }) } });
  const handleEl = makeEl({ hidden: true });
  const restoreEl = makeEl({ hidden: true });
  const btnEl = makeEl();
  const reminderEl = makeEl({ open: false, querySelector: () => makeEl() });
  const composerEl = makeEl({ getBoundingClientRect: () => ({ top: 780 }) });
  const cboxEl = makeEl({ getBoundingClientRect: () => ({ top: 820 }) });
  const appEl = makeEl();
  const nodes = {
    "#app": appEl,
    "#v-duomu": viewEl,
    "#v-duomu > .chatbg": chatEl,
    "#task-panel": panelEl,
    "#task-dock-handle": handleEl,
    "#task-dock-restore": restoreEl,
    "#task-btn": btnEl,
    "#task-reminder": reminderEl,
    "#task-delivery": makeEl({ querySelector: () => makeEl() }),
    "#super-composer": composerEl,
    ".cbox": cboxEl,
  };
  const requests = [];
  let goalsCalls = 0, topicsCalls = 0, bookmarksCalls = 0;
  const doc = {
    hidden: false,
    activeElement: null,
    body: makeEl(),
    documentElement: { style: makeEl().style },
    getElementById: (id) => nodes["#" + id] || null,
    querySelector: (s) => nodes[s] || null,
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const shared = {
    $: (s) => nodes[s] || makeEl(),
    $$: () => [],
    esc,
    ico: () => "",
    narrow: () => false,
    narrowMQ: { addEventListener() {} },
    store: { get: (k, f) => settings.get(k) ?? f, set: (k, v) => settings.set(k, v) },
    view: "collie",
    navCur: 0,
    supFreshness: 1,
    sup: { workers: [], workbench: false, topics_goals: true },
    activePending: () => [],
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: () => [],
    workerStatus: (w) => w.status || "idle",
    workerBusy: (w) => w.status === "working",
    workerLabel: (w) => w.name,
    workerLinkHTML: (w) => `<span>${w.name}</span>`,
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    clearDeliveryLink() {},
    taskGoals(opts) { goalsCalls++; return { count: 1, html: opts?.countOnly ? "" : "<div>goals</div>" }; },
    taskTopics(opts) { topicsCalls++; return { count: 2, html: opts?.countOnly ? "" : "<div>topics</div>" }; },
    taskBookmarks(opts) { bookmarksCalls++; return { count: 3, html: opts?.countOnly ? "" : "<div>bm</div>" }; },
    api: (path, opts = {}) => new Promise((resolve, reject) => {
      opts.signal?.addEventListener("abort", () => reject(opts.signal.reason || new Error("aborted")), { once: true });
      requests.push({ path, signal: opts.signal, resolve, reject });
    }),
  };
  loadDuomuModules(
    ["icons.js", "tasks.js", "task-delivery.js", "app-task-dock.js", "app-task-panel.js"],
    shared,
    { document: doc },
  );

  shared.taskAuthenticated = true;
  shared.toggleTaskPanel(true);
  // Resolve initial tasks + completions fetches.
  assert.equal(requests.length, 2);
  requests[0].resolve({ files: [{ name: "tasks/t1.md", text: "# t1 · Alpha" }] });
  requests[1].resolve({ tasks: [] });
  await flush();

  // Pin then collapse the dock.
  shared.taskDock.activate("pin");
  assert.equal(shared.taskDock.pinned, true);
  shared.taskDock.activate("collapse");
  assert.equal(shared.taskDock.collapsed, true, "taskDock must expose collapsed=true");
  assert.equal(panelEl.hasAttribute("data-collapsed"), true);

  // While collapsed: renderTaskPanel and tasksVersionChanged must do ZERO HTML projection and ZERO fetches.
  goalsCalls = topicsCalls = bookmarksCalls = 0;
  const reqsBeforeCollapse = requests.length;
  const htmlBeforeCollapse = panelEl.innerHTML;
  shared.renderTaskPanel();
  shared.tasksVersionChanged();
  shared.renderTaskPanel();
  assert.equal(goalsCalls, 0, "collapsed dock must not invoke taskGoals");
  assert.equal(topicsCalls, 0, "collapsed dock must not invoke taskTopics");
  assert.equal(bookmarksCalls, 0, "collapsed dock must not invoke taskBookmarks");
  assert.equal(requests.length, reqsBeforeCollapse, "collapsed dock must not fire task requests on tasks-version");
  assert.equal(panelEl.innerHTML, htmlBeforeCollapse);

  // Expand the collapsed dock: must immediately render AND trigger fresh fetch because version changed while collapsed.
  shared.taskDock.focusPinned();
  assert.equal(shared.taskDock.collapsed, false);
  assert.ok(requests.length > reqsBeforeCollapse, "expanding collapsed dock after stale version must fetch fresh data");
  // Resolve the fresh fetches with updated counts and verify header tally + tab badges update immediately.
  const newTaskReq = requests.findLast((r) => r.path.includes("area=tasks"));
  const newDoneReq = requests.findLast((r) => r.path.includes("/completed"));
  newTaskReq.resolve({
    files: [
      { name: "tasks/t1.md", text: "# t1 · Alpha" },
      { name: "tasks/t2.md", text: "# t2 · Beta" },
    ],
  });
  newDoneReq.resolve({ tasks: [{ path: "tasks/done/d1.md", title: "Done 1", at: "2026-12-21T08:00:00Z" }] });
  await flush();
  assert.match(panelEl.innerHTML, /进行中 2/, "active tab badge reflects latest count after expand");
  assert.match(panelEl.innerHTML, /今日完成 1/, "done tab badge reflects latest count after expand");
  assert.match(panelEl.innerHTML, /1 已完成/, "header tally reflects latest completed count after expand");
});

test("#19 s09#2: lazy tab HTML, lazy folded groups, O(W+T) worker index, and single-pass bookmark patch", () => {
  const libCtx = { window: {}, globalThis: null, TextEncoder, AbortController, AbortSignal, URLSearchParams };
  libCtx.globalThis = libCtx;
  for (const file of ["icons.js", "tasks.js", "task-delivery.js", "bookmarks.js"]) {
    vm.runInNewContext(readWeb(file), libCtx);
  }

  // 1. O(W+T) worker index in activeTaskRows: 40 tasks × 80 workers must not scan 40×80×2=6400 times.
  let nameReads = 0;
  const workers = Array.from({ length: 80 }, (_, i) => {
    const raw = `worker-${i}`;
    return {
      get name() { nameReads++; return raw; },
      created_at: `2026-12-21T08:${String(i % 60).padStart(2, "0")}:00Z`,
      ended: false,
      status: i % 3 === 0 ? "working" : "idle",
    };
  });
  const taskFiles = Array.from({ length: 40 }, (_, i) => ({
    name: `tasks/t-${i}.md`,
    text: `# t-${i} · Task ${i}\n- worker-${i}`,
    projects: [{ id: i < 20 ? "p1" : "p2", name: i < 20 ? "alpha" : "beta" }],
  }));
  const taskFollowup = {};
  for (let i = 0; i < 40; i++) {
    taskFollowup[`tasks/t-${i}.md`] = {
      worker: `worker-${i}`,
      worker_created: workers[i].created_at,
      created_at: workers[i].created_at,
      status: "active",
    };
  }

  let goalsHtmlBuilds = 0, topicsHtmlBuilds = 0, bmHtmlBuilds = 0;
  let taskWorkersFallbackCalls = 0;
  const panel = vm.createContext({
    window: libCtx.window,
    duomuTaskDelivery: libCtx.window.duomuTaskDelivery,
    esc,
    ico: () => "",
    sup: { workers, workbench: false, topics_goals: true },
    supFreshness: 1,
    taskFreshness: 1,
    taskFiles,
    taskParseCache: libCtx.window.duomuTasks.parseCache(),
    taskFollowup,
    taskFollowupDeliveries: {},
    taskTab: "active",
    foldedTaskGroups: new Set(["active:project:p2"]),
    taskCompletions: { snapshot: () => ({ tasks: [] }) },
    activePending: () => [],
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: () => { taskWorkersFallbackCalls++; return []; },
    workerStatus: (w) => w.status,
    workerBusy: (w) => w.status === "working",
    taskChipHTML: () => "",
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "" },
    taskGoals: (opts) => {
      if (!opts?.countOnly) goalsHtmlBuilds++;
      return { count: 4, html: opts?.countOnly ? "" : "<div>GOALS_BODY</div>" };
    },
    taskTopics: (opts) => {
      if (!opts?.countOnly) topicsHtmlBuilds++;
      return { count: 5, html: opts?.countOnly ? "" : "<div>TOPICS_BODY</div>" };
    },
    taskBookmarks: (opts) => {
      if (!opts?.countOnly) bmHtmlBuilds++;
      return { count: 6, html: opts?.countOnly ? "" : "<div>BM_BODY</div>" };
    },
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);

  nameReads = 0;
  const html = panel.taskPanelHTML();
  assert.equal(taskWorkersFallbackCalls, 0, "bound tasks with followup.worker must skip text tokenization fallback");
  assert.ok(nameReads <= 500, `expected linear worker name reads (<=500), got ${nameReads}`);
  assert.equal(goalsHtmlBuilds, 0, "active tab must not build goals tab HTML");
  assert.equal(topicsHtmlBuilds, 0, "active tab must not build topics tab HTML");
  assert.equal(bmHtmlBuilds, 0, "active tab must not build bookmarks tab HTML");
  // Tab count badges must still be accurate.
  assert.match(html, /目标 4/);
  assert.match(html, /话题 5/);
  assert.match(html, /进行中 40/);
  assert.match(html, /书签 6/);
  // Folded group p2 must show header count 20 but omit its 20 hidden rows from HTML.
  assert.match(html, /data-task-group="active:project:p2" aria-expanded="false"[^>]*>[^<]*<span[^>]*>▸<\/span> beta <small>20<\/small>/);
  assert.doesNotMatch(html, /data-task="tasks\/t-20\.md"/, "folded group must not render hidden task rows");
  assert.match(html, /data-task="tasks\/t-0\.md"/, "open group renders its task rows");

  // Unfolding p2 immediately renders its task rows.
  panel.foldedTaskGroups.delete("active:project:p2");
  const unfoldedHtml = panel.taskPanelHTML();
  assert.match(unfoldedHtml, /data-task="tasks\/t-20\.md"/, "unfolded group renders its task rows");

  // 2. Single-pass bookmark search patch: 0 detached DOM allocations and 1 HTML build.
  let detachedDivs = 0;
  const resultsEl = makeEl();
  const railEl = makeEl();
  const clearBtn = makeEl({ hidden: true });
  const inputEl = makeEl({ id: "bm-panel-q", value: "", selectionStart: 0, selectionEnd: 0 });
  const bmPanelEl = makeEl({
    hidden: false,
    ownerDocument: {
      createElement(tag) {
        detachedDivs++;
        return makeEl({ tagName: tag });
      },
    },
    querySelector(sel) {
      if (sel === "[data-bm-results]") return resultsEl;
      if (sel === "#bm-panel-q") return inputEl;
      if (sel === "[data-bm-q-clear]") return clearBtn;
      if (sel === "[data-inbox-filters='bookmarks']") return railEl;
      return null;
    },
  });
  const doc2 = {
    activeElement: inputEl,
    body: makeEl(),
    documentElement: { style: makeEl().style },
    querySelector: (s) => (s === "#task-panel" ? bmPanelEl : s === "#task-delivery" ? makeEl({ querySelector: () => makeEl() }) : s === "#app" ? makeEl() : null),
    querySelectorAll: () => [],
    getElementById: () => null,
    addEventListener() {},
  };
  const shared2 = {
    $: (s) => (s === "#task-panel" ? bmPanelEl : s === "#task-reminder" ? makeEl({ open: false, querySelector: () => makeEl() }) : makeEl()),
    $$: () => [],
    esc,
    reEsc: (s) => String(s ?? "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    ico: () => "",
    narrow: () => false,
    taskAuthenticated: false,
    view: "collie",
    sup: { workers: [], workbench: false, topics_goals: false },
    activePending: () => [],
    isOpenTask: () => true,
    taskWorkers: () => [],
    workerStatus: () => "idle",
    workerBusy: () => false,
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    clearDeliveryLink() {},
    taskGoals: () => ({ count: 0, html: "" }),
    taskDock: { pinned: false, collapsed: false, controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} },
    chatEntries: () => [],
    toast() {},
    api: async () => ({ items: [] }),
  };
  loadDuomuModules(
    ["icons.js", "tasks.js", "task-delivery.js", "bookmarks.js", "app-bookmarks.js", "app-task-panel.js"],
    shared2,
    { document: doc2 },
  );
  // Seed 20 long bookmarks (12KB each).
  const longText = "正文内容 ".repeat(2400) + "目标关键词";
  for (let i = 0; i < 20; i++) {
    shared2.bookmarks.push({
      id: `bm-${i}`,
      title: `书签 ${i}`,
      content: longText,
      tags: ["perf"],
      source_entry_id: `e-${i}`,
      created_at: 1000 + i,
    });
  }
  shared2.selectTaskTab("bookmarks");
  detachedDivs = 0;
  inputEl.value = "目标关键词";
  for (const fn of bmPanelEl.events.get("input") || []) fn({ target: inputEl, isComposing: false });
  assert.equal(detachedDivs, 0, "patchBookmarkPanel must not parse full HTML into a detached DOM container");
  assert.match(resultsEl.innerHTML, /<mark>目标关键词<\/mark>/, "search highlight still renders matched keyword");
  assert.ok(resultsEl.innerHTML.length < 40_000, `bounded excerpt preview keeps HTML compact (got ${resultsEl.innerHTML.length} chars)`);
});

test("#20 s09#7: closed panel skips background fetches, coalesces bursts when open, and aborts superseded explicit loadTasks", async () => {
  const requests = [];
  const viewEl = makeEl({ getBoundingClientRect: () => ({ width: 1200, right: 1440, bottom: 960 }) });
  const panelEl = makeEl({ hidden: true });
  const reminderEl = makeEl({ open: false, querySelector: () => makeEl() });
  const nodes = {
    "#app": makeEl(),
    "#v-duomu": viewEl,
    "#v-duomu > .chatbg": makeEl(),
    "#task-panel": panelEl,
    "#task-dock-handle": makeEl({ hidden: true }),
    "#task-dock-restore": makeEl({ hidden: true }),
    "#task-btn": makeEl(),
    "#task-reminder": reminderEl,
    "#task-delivery": makeEl({ querySelector: () => makeEl() }),
    "#super-composer": makeEl(),
    ".cbox": makeEl(),
  };
  const doc = {
    hidden: false,
    activeElement: null,
    body: makeEl(),
    documentElement: { style: makeEl().style },
    getElementById: (id) => nodes["#" + id] || null,
    querySelector: (s) => nodes[s] || null,
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const shared = {
    $: (s) => nodes[s] || makeEl(),
    $$: () => [],
    esc,
    ico: () => "",
    narrow: () => false,
    narrowMQ: { addEventListener() {} },
    store: { get: (_, f) => f, set() {} },
    view: "collie",
    navCur: 0,
    supFreshness: 1,
    sup: { workers: [], workbench: false, topics_goals: false },
    activePending: () => [],
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: () => [],
    workerStatus: () => "idle",
    workerBusy: () => false,
    workerLabel: (w) => w.name,
    workerLinkHTML: (w) => w.name,
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    clearDeliveryLink() {},
    taskGoals: () => ({ count: 0, html: "" }),
    api: (path, opts = {}) => new Promise((resolve, reject) => {
      opts.signal?.addEventListener("abort", () => reject(opts.signal.reason || new Error("aborted")), { once: true });
      requests.push({ path, signal: opts.signal, resolve, reject });
    }),
  };
  loadDuomuModules(
    ["icons.js", "tasks.js", "task-delivery.js", "app-task-dock.js", "app-task-panel.js"],
    shared,
    { document: doc },
  );

  shared.taskAuthenticated = true;

  // 1. Staying on main chat with task panel CLOSED: 3 tasks-version changes must fire 0 requests.
  shared.tasksVersionChanged();
  shared.tasksVersionChanged();
  shared.tasksVersionChanged();
  assert.equal(requests.length, 0, "closed task panel in main chat must not fetch tasks or completions on tasks-version");

  // 2. Opening the panel immediately fetches both tasks and completions (1 request each).
  shared.toggleTaskPanel(true);
  assert.equal(requests.length, 2, "opening stale task panel fetches tasks + completions once");
  const firstTasksReq = requests[0];
  const firstDoneReq = requests[1];

  // 3. Three rapid tasks-version bursts while the first requests are still in flight:
  //    must coalesce (NO overlapping 2nd/3rd requests launched mid-flight).
  shared.tasksVersionChanged();
  shared.tasksVersionChanged();
  shared.tasksVersionChanged();
  assert.equal(requests.length, 2, "burst tasks-version updates while in-flight must coalesce instead of stacking overlapping requests");

  // Resolve the in-flight requests -> exactly 1 trailing catch-up fetch per endpoint runs.
  firstTasksReq.resolve({ files: [{ name: "tasks/v1.md", text: "# v1" }] });
  firstDoneReq.resolve({ tasks: [] });
  await flush();
  assert.equal(requests.length, 4, "after in-flight finishes, exactly one trailing refresh runs per endpoint");

  // Resolve trailing requests.
  requests.findLast((r) => r.path.includes("area=tasks")).resolve({ files: [{ name: "tasks/v2.md", text: "# v2" }] });
  requests.findLast((r) => r.path.includes("/completed")).resolve({ tasks: [{ path: "tasks/done/d2.md", title: "D2", at: "2026-12-21T08:00:00Z" }] });
  await flush();
  assert.match(panelEl.innerHTML, /v2/);
  assert.match(panelEl.innerHTML, /今日完成 1/);

  // 4. Explicit loadTasks(true) (e.g. after reminder edit) while a request is in flight aborts the superseded request.
  const first = shared.loadTasks(true);
  const reqA = requests.at(-1);
  assert.equal(reqA.signal.aborted, false);
  const second = shared.loadTasks(true);
  const reqB = requests.at(-1);
  assert.equal(reqA.signal.aborted, true, "explicit forced loadTasks(true) must abort the superseded in-flight request");
  reqB.resolve({ files: [{ name: "tasks/v3.md", text: "# v3" }] });
  await Promise.allSettled([first, second]);
  assert.match(panelEl.innerHTML, /v3/);
});

function createTaskPanelHarness(extraShared = {}) {
  const settings = new Map([["taskDockWidth", 340]]);
  const viewEl = makeEl({ getBoundingClientRect: () => ({ width: 1200, right: 1440, bottom: 960 }) });
  const chatEl = makeEl({ getBoundingClientRect: () => ({ top: 100 }) });
  const panelEl = makeEl({ hidden: true, offsetParent: { clientTop: 0, getBoundingClientRect: () => ({ top: 40 }) } });
  const handleEl = makeEl({ hidden: true });
  const restoreEl = makeEl({ hidden: true });
  const btnEl = makeEl();
  const reminderEl = makeEl({ open: false, querySelector: () => makeEl() });
  const quickviewEl = makeEl({ open: false });
  const nodes = {
    "#app": makeEl(),
    "#v-duomu": viewEl,
    "#v-duomu > .chatbg": chatEl,
    "#task-panel": panelEl,
    "#task-dock-handle": handleEl,
    "#task-dock-restore": restoreEl,
    "#task-btn": btnEl,
    "#task-reminder": reminderEl,
    "#task-delivery": makeEl({ querySelector: () => makeEl() }),
    "#quickview-dialog": quickviewEl,
    "#super-composer": makeEl({ getBoundingClientRect: () => ({ top: 780 }) }),
    ".cbox": makeEl({ getBoundingClientRect: () => ({ top: 820 }) }),
  };
  const requests = [];
  let agendaRefreshes = 0;
  const doc = {
    hidden: false,
    activeElement: null,
    body: makeEl(),
    documentElement: { style: makeEl().style },
    getElementById: (id) => nodes["#" + id] || null,
    querySelector: (s) => nodes[s] || null,
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const shared = {
    $: (s) => nodes[s] || makeEl(),
    $$: () => [],
    esc,
    ico: () => "",
    narrow: () => false,
    narrowMQ: { addEventListener() {} },
    store: { get: (k, f) => settings.get(k) ?? f, set: (k, v) => settings.set(k, v) },
    view: "collie",
    navCur: 0,
    supFreshness: 1,
    sup: { workers: [], workbench: false, topics_goals: false },
    workbench: { refreshAgenda() { agendaRefreshes++; } },
    activePending: () => [],
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: () => [],
    workerStatus: (w) => w.status || "idle",
    workerBusy: (w) => w.status === "working",
    workerLabel: (w) => w.name,
    workerLinkHTML: (w) => w.name,
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    clearDeliveryLink() {},
    taskGoals: () => ({ count: 0, html: "" }),
    api: (path, opts = {}) => new Promise((resolve, reject) => {
      opts.signal?.addEventListener("abort", () => reject(opts.signal.reason || new Error("aborted")), { once: true });
      requests.push({ path, signal: opts.signal, resolve, reject });
    }),
    ...extraShared,
  };
  loadDuomuModules(
    ["icons.js", "tasks.js", "task-delivery.js", "app-task-dock.js", "app-task-panel.js"],
    shared,
    { document: doc },
  );
  return { shared, requests, panelEl, quickviewEl, getAgendaRefreshes: () => agendaRefreshes };
}

test("R1 P1-1: stale in-flight responses finishing after collapse+invalidation must not suppress refetch on expand", async () => {
  const { shared, requests, panelEl } = createTaskPanelHarness();
  shared.taskAuthenticated = true;

  // 1. Open panel and pin it -> starts initial tasks + completions requests (in flight).
  shared.toggleTaskPanel(true);
  assert.equal(requests.length, 2, "opening panel fires tasks + completions");
  const oldTaskReq = requests.find((r) => r.path.includes("area=tasks"));
  const oldDoneReq = requests.find((r) => r.path.includes("/completed"));

  // 2. Collapse dock, then receive a new tasks-version while collapsed.
  shared.taskDock.activate("pin");
  shared.taskDock.activate("collapse");
  assert.equal(shared.taskDock.collapsed, true);
  shared.tasksVersionChanged();
  assert.equal(requests.length, 2, "version change while collapsed must not fire requests");

  // 3. Earlier in-flight responses land AFTER collapse + invalidation.
  oldTaskReq.resolve({ files: [{ name: "tasks/old.md", text: "# old · Old Task" }] });
  oldDoneReq.resolve({ tasks: [] });
  await flush();
  assert.equal(requests.length, 2, "old responses settling while collapsed must not fire extra requests");

  // 4. Restore/expand the dock -> BOTH endpoints must refetch fresh data immediately.
  shared.taskDock.focusPinned();
  assert.equal(shared.taskDock.collapsed, false);
  assert.equal(requests.length, 4, "expanding after collapse+invalidation must refetch both tasks and completions");
  const newTaskReq = requests.slice(2).find((r) => r.path.includes("area=tasks"));
  const newDoneReq = requests.slice(2).find((r) => r.path.includes("/completed"));
  assert.ok(newTaskReq, "tasks endpoint must refetch on expand");
  assert.ok(newDoneReq, "completed endpoint must refetch on expand");

  newTaskReq.resolve({
    files: [
      { name: "tasks/old.md", text: "# old · Old Task" },
      { name: "tasks/new.md", text: "# new · Fresh Task" },
    ],
  });
  newDoneReq.resolve({ tasks: [{ path: "tasks/done/d-new.md", title: "Fresh Done", at: "2026-12-21T09:00:00Z" }] });
  await flush();
  assert.match(panelEl.innerHTML, /Fresh Task/, "expanded panel shows latest tasks");
  assert.match(panelEl.innerHTML, /进行中 2/, "active tab count updates to latest");
  assert.match(panelEl.innerHTML, /今日完成 1/, "done tab count updates to latest");
});

test("R1 P1-2: queued trailing completed/tasks refreshes must not fire after panel collapses, and must refetch on expand", async () => {
  const { shared, requests, panelEl } = createTaskPanelHarness();
  shared.taskAuthenticated = true;

  // 1. Open and pin panel -> 2 initial requests in flight.
  shared.toggleTaskPanel(true);
  shared.taskDock.activate("pin");
  assert.equal(requests.length, 2);
  const reqTask1 = requests.find((r) => r.path.includes("area=tasks"));
  const reqDone1 = requests.find((r) => r.path.includes("/completed"));

  // 2. New tasks-version arrives while panel is STILL visible -> queues trailing refresh on both endpoints.
  shared.tasksVersionChanged();
  assert.equal(requests.length, 2, "coalesced version bump must wait for in-flight requests");

  // 3. User collapses panel (quickview closed, not on workbench) BEFORE in-flight responses return.
  shared.taskDock.activate("collapse");
  assert.equal(shared.taskDock.collapsed, true);

  // 4. Release both in-flight responses -> ZERO trailing requests may fire while collapsed.
  reqTask1.resolve({ files: [{ name: "tasks/v1.md", text: "# v1 · First" }] });
  reqDone1.resolve({ tasks: [] });
  await flush();
  assert.equal(requests.length, 2, "collapsed panel with no visible consumer must suppress both trailing requests");

  // 5. Expanding later must immediately refetch both endpoints because invalidation was preserved.
  shared.taskDock.focusPinned();
  assert.equal(requests.length, 4, "expanding after suppressed trailing refresh must refetch both endpoints");
  const reqTask2 = requests.slice(2).find((r) => r.path.includes("area=tasks"));
  const reqDone2 = requests.slice(2).find((r) => r.path.includes("/completed"));
  assert.ok(reqTask2 && reqDone2, "both tasks and completed endpoints must refetch on expand");
  reqTask2.resolve({ files: [{ name: "tasks/v2.md", text: "# v2 · Second" }] });
  reqDone2.resolve({ tasks: [{ path: "tasks/done/d2.md", title: "Done v2", at: "2026-12-21T09:10:00Z" }] });
  await flush();
  assert.match(panelEl.innerHTML, /Second/);
  assert.match(panelEl.innerHTML, /今日完成 1/);

  // 6. Workbench completed-tasks page remains an active consumer for completed tasks even when task panel is closed.
  const wb = createTaskPanelHarness({
    workbench: { current: () => "_/completed/all", refreshAgenda() {} },
  });
  wb.shared.taskAuthenticated = true;
  wb.shared.toggleTaskPanel(true);
  const wbTask1 = wb.requests.find((r) => r.path.includes("area=tasks"));
  const wbDone1 = wb.requests.find((r) => r.path.includes("/completed"));
  wb.shared.tasksVersionChanged();
  wb.shared.toggleTaskPanel(false);
  wb.shared.view = "wb";
  wb.shared.sup.workbench = true;
  wbTask1.resolve({ files: [] });
  wbDone1.resolve({ tasks: [] });
  await flush();
  const trailingTasks = wb.requests.slice(2).filter((r) => r.path.includes("area=tasks"));
  const trailingDone = wb.requests.slice(2).filter((r) => r.path.includes("/completed"));
  assert.equal(trailingTasks.length, 0, "workbench view must not fire trailing active-tasks fetch");
  assert.equal(trailingDone.length, 1, "workbench completed-tasks page must still run trailing completed-tasks fetch");
});

test("R2 P1-1: leaving workbench completed-tasks page suppresses queued & version completed fetches and refetches on return", async () => {
  let route = "_/completed/all";
  const { shared, requests } = createTaskPanelHarness({
    view: "wb",
    workbench: { current: () => route, refreshAgenda() {} },
  });
  shared.taskAuthenticated = true;
  shared.sup.workbench = true;

  // 1. On workbench completed-tasks page (task panel closed, quickview closed), initial load is in flight.
  const initial = shared.taskCompletions.refresh();
  assert.equal(requests.length, 1, "initial completed fetch starts on workbench completed-tasks page");

  // 2. A tasks-version update queues a trailing refresh while still on completed-tasks page.
  shared.tasksVersionChanged();
  assert.equal(requests.length, 1, "in-flight request coalesces version bump");

  // 3. User switches to another workbench page (_/modules) before the initial response returns.
  route = "_/modules";
  requests[0].resolve({ tasks: [{ path: "tasks/done/d1.md", title: "D1", at: "2026-12-21T08:00:00Z" }] });
  await flush();
  const countAfterLeave = requests.length;
  for (const extra of requests.slice(1)) extra.resolve({ tasks: [] });
  await initial;
  assert.equal(countAfterLeave, 1, "leaving completed-tasks page must suppress the queued trailing completed request");

  // 4. Another tasks-version while on _/modules or plain workbench overview ("") must also fire 0 requests.
  shared.tasksVersionChanged();
  route = "";
  shared.tasksVersionChanged();
  assert.equal(requests.length, 1, "non-completed workbench routes must not fetch completed tasks on tasks-version");

  // 5. Returning to completed-tasks page immediately refetches once because invalidation was preserved.
  route = "_/completed/all";
  const returned = shared.taskCompletions.refresh();
  assert.equal(requests.length, 2, "returning to completed-tasks page must refetch once");
  requests[1].resolve({ tasks: [{ path: "tasks/done/d2.md", title: "D2", at: "2026-12-21T09:00:00Z" }] });
  await returned;
  assert.equal(shared.taskCompletions.snapshot()?.tasks?.[0]?.path, "tasks/done/d2.md");
});
