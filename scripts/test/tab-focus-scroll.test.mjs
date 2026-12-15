import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function makeAttrEl(attrs = {}, { id = "", classes = [], focusLog = null, sel = null, doc = null } = {}) {
  const map = new Map(Object.entries(attrs));
  const el = {
    id,
    isConnected: true,
    dataset: {},
    classList: { contains: (c) => classes.includes(c) },
    hasAttribute: (k) => map.has(k),
    getAttribute: (k) => (map.has(k) ? map.get(k) : null),
    closest: () => null,
    focus(opts) {
      if (focusLog) focusLog.push({ el, opts });
      if (doc) doc.activeElement = el;
    },
  };
  if (sel) {
    el.selectionStart = sel[0];
    el.selectionEnd = sel[1];
    el.selectionDirection = sel[2] || "forward";
    el.selectionApplied = null;
    el.setSelectionRange = (s, e, d) => { el.selectionApplied = [s, e, d]; };
  }
  return el;
}

function loadTriggerEnv() {
  const doc = {
    documentElement: { lang: "zh-CN", dataset: { lang: "zh" } },
    activeElement: null,
    querySelectorAll: () => [],
  };
  const ctx = {
    window: {},
    document: doc,
    CSS: { escape: (s) => String(s).replace(/["\\]/g, "\\$&") },
    localStorage: { getItem: () => JSON.stringify("zh"), setItem() {} },
    navigator: { language: "zh-CN", languages: ["zh-CN"] },
    Intl,
    console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-ext.js", "i18n-triggers.js", "icons.js", "view-state.js", "ext-small-model.js", "ext-msg-triggers-chats.js", "ext-msg-triggers-view.js", "ext-msg-triggers.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  return { ctx, doc };
}

function makeInteractiveSheet(doc) {
  let html = "";
  let body = { scrollTop: 0, scrollLeft: 0 };
  let chips = { scrollTop: 0, scrollLeft: 0 };
  let list = { scrollTop: 0, scrollLeft: 0 };
  let controls = new Map();
  const focusCalls = [];

  const registerControl = (sel, attrs = {}, classes = []) => {
    const el = makeAttrEl(attrs, { classes, doc });
    el.focus = (opts) => {
      focusCalls.push({ sel, opts });
      doc.activeElement = el;
    };
    controls.set(sel, el);
    return el;
  };

  const rebuild = () => {
    // Setting innerHTML in a real browser replaces child nodes and resets scrollTop to 0.
    for (const el of controls.values()) el.isConnected = false;
    body = { scrollTop: 0, scrollLeft: 0 };
    chips = { scrollTop: 0, scrollLeft: 0 };
    list = { scrollTop: 0, scrollLeft: 0 };
    controls = new Map();
    if (html.includes('data-mt-batch-mode="off"')) {
      registerControl('[data-mt-batch-mode="off"]', { "data-mt-batch-mode": "off" });
      registerControl('[data-mt-batch-mode="quiet"]', { "data-mt-batch-mode": "quiet" });
    }
    if (html.includes('data-mt-quota-mode="off"')) {
      registerControl('[data-mt-quota-mode="off"]', { "data-mt-quota-mode": "off" });
      registerControl('[data-mt-quota-mode="limit"]', { "data-mt-quota-mode": "limit" });
    }
    if (html.includes('data-mt-tab="config"')) {
      registerControl('[data-mt-tab="config"]', { "data-mt-tab": "config" });
      registerControl('[data-mt-tab="logs"]', { "data-mt-tab": "logs" });
    }
    if (html.includes('data-mt-filter-mode="exact"')) {
      registerControl('[data-mt-filter-mode="llm"]', { "data-mt-filter-mode": "llm" });
      registerControl('[data-mt-filter-mode="exact"]', { "data-mt-filter-mode": "exact" });
      registerControl('[data-mt-filter-mode="regex"]', { "data-mt-filter-mode": "regex" });
    }
  };

  return {
    open: false,
    isConnected: true,
    get innerHTML() { return html; },
    set innerHTML(v) { html = v; rebuild(); },
    showModal() { this.open = true; },
    close() { this.open = false; },
    addEventListener() {},
    contains(el) { return [...controls.values()].includes(el); },
    querySelector(sel) {
      if (sel === ".mt-sheet-body") return body;
      if (sel === ".mt-chat-chips") return chips;
      if (sel === ".mt-msel-list") return list;
      return controls.get(sel) || null;
    },
    getBody: () => body,
    getChips: () => chips,
    focusCalls,
  };
}

function makeInteractiveCard(doc) {
  let html = "";
  let controls = new Map();
  const focusCalls = [];

  const registerControl = (sel, attrs = {}, classes = []) => {
    const el = makeAttrEl(attrs, { classes, doc });
    el.focus = (opts) => {
      focusCalls.push({ sel, opts });
      doc.activeElement = el;
    };
    controls.set(sel, el);
    return el;
  };

  const rebuild = () => {
    for (const el of controls.values()) el.isConnected = false;
    controls = new Map();
    for (const match of html.matchAll(/class="mt-rule-row-main" data-mt-open="([^"]+)" data-mt-tab="([^"]+)"/g)) {
      const [, id, tab] = match;
      registerControl(`.mt-rule-row-main[data-mt-open="${id}"][data-mt-tab="${tab}"]`, { "data-mt-open": id, "data-mt-tab": tab }, ["mt-rule-row-main"]);
    }
    for (const match of html.matchAll(/class="btn small" data-mt-open="([^"]+)" data-mt-tab="([^"]+)"/g)) {
      const [, id, tab] = match;
      registerControl(`.mt-row-ops [data-mt-open="${id}"][data-mt-tab="${tab}"]`, { "data-mt-open": id, "data-mt-tab": tab }, ["btn", "small"]);
    }
    for (const win of ["today", "7d", "all"]) {
      if (html.includes(`data-mt-win="${win}"`)) {
        registerControl(`[data-mt-win="${win}"]`, { "data-mt-win": win });
      }
    }
  };

  return {
    get innerHTML() { return html; },
    set innerHTML(v) { html = v; rebuild(); },
    contains(el) { return [...controls.values()].includes(el); },
    querySelector(sel) { return controls.get(sel) || null; },
    focusCalls,
  };
}

test("view-state helper preserves child scroll offsets, focus selectors, and selection across redraws and replaced roots", () => {
  const doc = { activeElement: null };
  const ctx = {
    document: doc,
    CSS: { escape: (s) => String(s).replace(/["\\]/g, "\\$&") },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb("view-state.js"), ctx, { filename: "view-state.js" });

  const focusLog = [];
  const oldScroller = { scrollTop: 320, scrollLeft: 44 };
  const oldInput = makeAttrEl({ "data-search": "" }, { focusLog, sel: [2, 5, "forward"], doc });
  const oldRoot = {
    contains: (el) => el === oldInput,
    querySelector: (sel) => (sel === ".list" ? oldScroller : sel === '[data-search=""]' ? oldInput : null),
  };
  doc.activeElement = oldInput;

  const restore = ctx.collieViewState.captureViewState(oldRoot, {
    scroll: [".list"],
    focusAttrs: ["data-search"],
    preserveSelection: true,
  });

  const newScroller = { scrollTop: 0, scrollLeft: 0 };
  const newInput = makeAttrEl({ "data-search": "" }, { focusLog, sel: [0, 0, "none"], doc });
  const newRoot = {
    querySelector: (sel) => (sel === ".list" ? newScroller : sel === '[data-search=""]' ? newInput : null),
  };
  restore(newRoot);

  assert.equal(newScroller.scrollTop, 320);
  assert.equal(newScroller.scrollLeft, 44);
  assert.equal(focusLog.at(-1)?.el, newInput);
  assert.equal(focusLog.at(-1)?.opts?.preventScroll, true);
  assert.deepEqual(newInput.selectionApplied, [2, 5, "forward"]);

  // Compound attribute selector matches only when all attributes exist.
  const compoundEl = makeAttrEl({ "data-layer": "l1", "data-dir": "up" }, { doc });
  doc.activeElement = compoundEl;
  const compoundRoot = { contains: (el) => el === compoundEl };
  assert.equal(
    ctx.collieViewState.captureFocus(compoundRoot, [["data-layer", "data-dir"]]),
    '[data-layer="l1"][data-dir="up"]',
  );
});

test("message trigger sheet preserves scrollTop and focus across segmented tabs, distinguishes card row buttons, and restores opener after save redraw", async () => {
  const { ctx, doc } = loadTriggerEnv();
  const sheet = makeInteractiveSheet(doc);
  const card = makeInteractiveCard(doc);
  const listeners = {};
  const host = {
    isConnected: true,
    innerHTML: "",
    appendChild() {},
    addEventListener(type, fn) { (listeners[type] ??= []).push(fn); },
    querySelector(sel) {
      if (sel === '[data-mt-slot="card"]') return card;
      if (sel === "[data-mt-sheet]") return sheet;
      return null;
    },
  };

  let rules = [
    {
      id: "w_1",
      name: "规则一",
      enabled: true,
      filter: { channel: "larkx", scopes: ["dm"] },
      semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "a", llm_prompt: "reply", reply_mode: "approval" },
    },
    {
      id: "w_2",
      name: "规则二",
      enabled: true,
      filter: { channel: "larkx", scopes: ["dm"] },
      semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "b", llm_prompt: "reply", reply_mode: "approval" },
    },
  ];
  let statCount = 1;

  const ctrl = ctx.collieMsgTriggers.createController({
    api: async (url, init) => {
      if (url.startsWith("/api/super/watches?")) {
        return {
          watches: rules,
          stats: { w_1: { matched: statCount }, w_2: { matched: statCount } },
          total_stats: { matched: statCount * 2 },
          semantic_readiness: {},
        };
      }
      if (url === "/api/super/watches/w_2" && init?.method === "PUT") {
        statCount += 1;
        return { watch: rules[1] };
      }
      if (url.includes("/hits?")) return { hits: [] };
      return { providers: [{ id: "sm_1", name: "P1", protocol: "openai_chat", models: ["m1"], default_model: "m1", has_api_key: true }], enabled: true };
    },
    ask: async () => true,
    toast() {},
    busy() {},
    setNoWrites: async () => true,
    setRuleReaction: async () => true,
  });

  ctrl.bind(host, { noWrites: false, groups: [] });
  await new Promise((r) => setTimeout(r, 10));

  // P1.1: focusing rule 2's Edit button survives a card redraw without jumping to rule 1's main button.
  const r2Edit = card.querySelector('.mt-row-ops [data-mt-open="w_2"][data-mt-tab="config"]');
  assert.ok(r2Edit, "rule 2 edit button should be rendered");
  doc.activeElement = r2Edit;
  statCount += 1;
  await ctrl.refresh(true);
  assert.equal(card.focusCalls.at(-1)?.sel, '.mt-row-ops [data-mt-open="w_2"][data-mt-tab="config"]');
  assert.equal(card.focusCalls.at(-1)?.opts?.preventScroll, true);

  // Also verify rule 2's main button is distinguished from its Edit button.
  const r2Main = card.querySelector('.mt-rule-row-main[data-mt-open="w_2"][data-mt-tab="config"]');
  assert.ok(r2Main, "rule 2 main button should be rendered");
  doc.activeElement = r2Main;
  statCount += 1;
  await ctrl.refresh(true);
  assert.equal(card.focusCalls.at(-1)?.sel, '.mt-rule-row-main[data-mt-open="w_2"][data-mt-tab="config"]');

  // Open rule 2 from its Edit button, scroll down, and switch segmented controls.
  const openerBefore = card.querySelector('.mt-row-ops [data-mt-open="w_2"][data-mt-tab="config"]');
  doc.activeElement = openerBefore;
  ctrl.openRule("w_2", "config");
  sheet.getBody().scrollTop = 640;
  sheet.getChips().scrollTop = 48;

  const quietBtn = sheet.querySelector('[data-mt-batch-mode="quiet"]');
  doc.activeElement = quietBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtBatchMode: "quiet" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching batch mode to quiet must keep sheet scrollTop");
  assert.equal(sheet.getChips().scrollTop, 48, "switching batch mode must keep chat chips scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-batch-mode="quiet"]');
  assert.equal(sheet.focusCalls.at(-1)?.opts?.preventScroll, true);

  const offBtn = sheet.querySelector('[data-mt-batch-mode="off"]');
  doc.activeElement = offBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtBatchMode: "off" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching batch mode back to off must keep sheet scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-batch-mode="off"]');

  const limitBtn = sheet.querySelector('[data-mt-quota-mode="limit"]');
  doc.activeElement = limitBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtQuotaMode: "limit" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching quota mode must keep sheet scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-quota-mode="limit"]');

  // Top-level config -> logs tab resets scrollTop to 0 and keeps focus on the tab.
  const logsTab = sheet.querySelector('[data-mt-tab="logs"]');
  doc.activeElement = logsTab;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtTab: "logs" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 0, "switching top-level config->logs tab resets scrollTop to 0");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-tab="logs"]');

  // P2.5: force a card redraw while sheet is open so openerBefore is detached; closing sheet still restores focus to rebuilt rule 2 Edit button.
  statCount += 1;
  await ctrl.refresh(true);
  assert.equal(openerBefore.isConnected, false, "card redraw detaches original opener element");
  ctrl.closeSheet();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(card.focusCalls.at(-1)?.sel, '.mt-row-ops [data-mt-open="w_2"][data-mt-tab="config"]');
  assert.equal(card.focusCalls.at(-1)?.opts?.preventScroll, true);
});

test("small-model panel preserves model dropdown scrollTop and option focus on toggle", async () => {
  const { ctx, doc } = loadTriggerEnv();
  let html = "";
  let list = { scrollTop: 0, scrollLeft: 0 };
  let optEl = null;
  const focusCalls = [];
  const listeners = {};
  const host = {
    isConnected: true,
    get innerHTML() { return html; },
    set innerHTML(v) {
      html = v;
      list = { scrollTop: 0, scrollLeft: 0 };
      optEl = makeAttrEl({ "data-sm-model-opt": "m2" }, { doc });
      optEl.focus = (opts) => { focusCalls.push(opts); doc.activeElement = optEl; };
    },
    addEventListener(type, fn) { listeners[type] = fn; },
    contains: (el) => el === optEl,
    querySelector(sel) {
      if (sel === ".mt-msel-list") return list;
      if (sel === '[data-sm-model-opt="m2"]') return optEl;
      return null;
    },
  };

  const ctrl = ctx.collieSmallModel.createController({
    api: async () => ({
      providers: [{ id: "sm_1", name: "P1", protocol: "openai_chat", models: ["m1", "m2"], default_model: "m1", has_api_key: true }],
      ref_counts: {},
      machines: [],
      default_machine: "",
    }),
    toast() {},
    busy() {},
    ask: async () => true,
  });
  ctrl.bind(host);
  await new Promise((r) => setTimeout(r, 10));

  list.scrollTop = 180;
  doc.activeElement = optEl;
  await listeners.click({
    target: { closest: (s) => (s === "button" ? { dataset: { smModelOpt: "m2" }, hasAttribute: () => false } : null) },
  });
  assert.equal(list.scrollTop, 180, "toggling a model option must keep .mt-msel-list.scrollTop");
  assert.equal(focusCalls.at(-1)?.preventScroll, true);
});

test("lazy memory cards scrollIntoView on deep-link reveal (ensureMemPath) but stay in place on manual toggle", async () => {
  const modules = [];
  const captureListeners = new Map();
  let lazyCard = null;
  let scrollCalls = [];
  let progScrollCount = 0;

  const makeCard = (path, lazy) => ({
    open: false,
    dataset: lazy ? { path, lazy: "1" } : { path },
    querySelector: () => null,
    closest: (sel) => (sel === "details[data-lazy]" && lazy ? lazyCard : null),
    scrollIntoView(opts) { scrollCalls.push({ path, opts }); },
  });

  lazyCard = makeCard("notes/a.md", true);
  let loadedCard = null;

  let bodyHtml = "";
  const autoBody = {
    get innerHTML() { return bodyHtml; },
    set innerHTML(v) {
      bodyHtml = v;
      loadedCard = makeCard("notes/a.md", false);
    },
    _memSig: "",
    addEventListener(type, fn, opts) {
      if (opts === true || opts?.capture === true) captureListeners.set(type, fn);
    },
    querySelector(sel) {
      if (sel === '.mem-fold[data-path="notes/a.md"]') return loadedCard || lazyCard;
      return null;
    },
    querySelectorAll() { return []; },
  };

  const shared = {
    ROUTER: "collie",
    KIND_LABEL: {},
    STATUS_LABEL: {},
    esc: (s) => String(s ?? ""),
    md: (s) => s,
    ico: () => "",
    cardTitle: (_, t) => t,
    sepTime: () => "10:00",
    wechatThreadName: (s) => s,
    $: (sel) => {
      if (sel === "#auto-body") return autoBody;
      if (sel === '#auto-body .mem-fold[data-path="notes/a.md"]') return loadedCard;
      return null;
    },
    $$: () => [],
    prefs: { notify: () => false },
    store: { get: (_, d) => d, set() {} },
    state: { agents: [], shells: [] },
    sup: { workers: [], entries: [], pending: [] },
    hist: [],
    workerHist: () => null,
    liveWorkerPane: () => null,
    workerStatus: (w) => w.status,
    workerLabel: (w) => w.name,
    view: "auto",
    shownAutoTab: () => "memory",
    autoData: { memory: { dir: "/router", files: [{ name: "notes/a.md", title: "A", preview: "p", summary_only: true, size: 42, mod: "2026-12-10T00:00:00Z" }] } },
    markProgrammaticScroll() { progScrollCount += 1; },
    async api() { return { file: { name: "notes/a.md", text: "hello", size: 42, mod: "2026-12-10T00:00:00Z" } }; },
    toast(msg) { throw new Error("unexpected toast: " + msg); },
  };

  const sandbox = {
    console, Date, Set, Map, WeakMap, URLSearchParams,
    CSS: { escape: (s) => s },
    document: { hidden: false, hasFocus: () => true, addEventListener() {} },
    window: {},
    location: { origin: "http://127.0.0.1:7788", hash: "#/auto" },
    navigator: {},
    addEventListener() {},
    setInterval: () => 0,
    setTimeout, clearTimeout, requestAnimationFrame: (fn) => setTimeout(fn, 0),
    collieApp: { register(gen) { modules.push(gen(shared)); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-memory-events-timers.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();

  // 1. Manual user toggle on a lazy card must reopen without scrollIntoView.
  lazyCard.open = true;
  captureListeners.get("toggle")({ target: lazyCard });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(loadedCard?.open, true, "manual toggle should reopen the fetched card");
  assert.equal(scrollCalls.length, 0, "manual toggle must not jump scroll position via scrollIntoView");

  // 2. Deep-link reveal (ensureMemPath) on a lazy card must reopen AND scrollIntoView.
  lazyCard = makeCard("notes/a.md", true);
  loadedCard = null;
  scrollCalls = [];
  progScrollCount = 0;
  await shared.ensureMemPath("notes/a.md");
  assert.equal(loadedCard?.open, true, "deep-link ensureMemPath should reopen the fetched card");
  assert.equal(scrollCalls.length, 1, "deep-link ensureMemPath must scrollIntoView");
  assert.equal(scrollCalls[0].path, "notes/a.md");
  assert.equal(progScrollCount, 1, "deep-link scrollIntoView must mark programmatic scroll");
});
