import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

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
  for (const file of ["i18n.js", "i18n-ext.js", "i18n-triggers.js", "icons.js", "ext-small-model.js", "ext-msg-triggers-chats.js", "ext-msg-triggers-view.js", "ext-msg-triggers.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  return { ctx, doc };
}

function makeInteractiveSheet(doc) {
  let html = "";
  let body = { scrollTop: 0 };
  let chips = { scrollTop: 0 };
  let list = { scrollTop: 0 };
  let controls = new Map();
  const focusCalls = [];

  const registerControl = (sel, dataset = {}, attrs = []) => {
    const el = {
      dataset,
      isConnected: true,
      hasAttribute: (a) => attrs.includes(a),
      closest: () => null,
      focus(opts) {
        focusCalls.push({ sel, opts });
        doc.activeElement = el;
      },
    };
    controls.set(sel, el);
    return el;
  };

  const rebuild = () => {
    // Setting innerHTML in a real browser replaces child nodes and resets scrollTop to 0.
    for (const el of controls.values()) el.isConnected = false;
    body = { scrollTop: 0 };
    chips = { scrollTop: 0 };
    list = { scrollTop: 0 };
    controls = new Map();
    if (html.includes('data-mt-batch-mode="off"')) {
      registerControl('[data-mt-batch-mode="off"]', { mtBatchMode: "off" });
      registerControl('[data-mt-batch-mode="quiet"]', { mtBatchMode: "quiet" });
    }
    if (html.includes('data-mt-quota-mode="off"')) {
      registerControl('[data-mt-quota-mode="off"]', { mtQuotaMode: "off" });
      registerControl('[data-mt-quota-mode="limit"]', { mtQuotaMode: "limit" });
    }
    if (html.includes('data-mt-tab="config"')) {
      registerControl('[data-mt-tab="config"]', { mtTab: "config" });
      registerControl('[data-mt-tab="logs"]', { mtTab: "logs" });
    }
    if (html.includes('data-mt-filter-mode="exact"')) {
      registerControl('[data-mt-filter-mode="llm"]', { mtFilterMode: "llm" });
      registerControl('[data-mt-filter-mode="exact"]', { mtFilterMode: "exact" });
      registerControl('[data-mt-filter-mode="regex"]', { mtFilterMode: "regex" });
    }
  };

  const sheet = {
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
  return sheet;
}

test("message trigger sheet preserves scrollTop and focus when switching batch, quota, and filter segmented tabs", async () => {
  const { ctx, doc } = loadTriggerEnv();
  const sheet = makeInteractiveSheet(doc);
  const card = {
    _html: "",
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = v; },
    contains: () => false,
    querySelector: () => null,
  };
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

  const openerFocus = [];
  const opener = {
    isConnected: true,
    focus(opts) { openerFocus.push(opts); doc.activeElement = opener; },
  };
  doc.activeElement = opener;

  const ctrl = ctx.collieMsgTriggers.createController({
    api: async (url) => {
      if (url.startsWith("/api/super/watches?")) {
        return {
          watches: [{
            id: "w_1",
            name: "测试规则",
            enabled: true,
            filter: { channel: "larkx", scopes: ["dm"] },
            semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "test", llm_prompt: "reply", reply_mode: "approval" },
          }],
          stats: {},
          total_stats: {},
          semantic_readiness: {},
        };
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

  // Open rule sheet; simulate user scrolling down to the "命中后如何处理" section.
  ctrl.openRule("w_1", "config");
  sheet.getBody().scrollTop = 640;
  sheet.getChips().scrollTop = 48;

  // Click "等安静后合并" segmented button.
  const quietBtn = sheet.querySelector('[data-mt-batch-mode="quiet"]');
  doc.activeElement = quietBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtBatchMode: "quiet" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching batch mode to quiet must keep sheet scrollTop");
  assert.equal(sheet.getChips().scrollTop, 48, "switching batch mode must keep chat chips scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-batch-mode="quiet"]');
  assert.equal(sheet.focusCalls.at(-1)?.opts?.preventScroll, true);

  // Switch back to "逐条（默认）" — scroll position stays at 640.
  const offBtn = sheet.querySelector('[data-mt-batch-mode="off"]');
  doc.activeElement = offBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtBatchMode: "off" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching batch mode back to off must keep sheet scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-batch-mode="off"]');
  assert.equal(sheet.focusCalls.at(-1)?.opts?.preventScroll, true);

  // Switch reply quota mode — scroll position stays at 640.
  const limitBtn = sheet.querySelector('[data-mt-quota-mode="limit"]');
  doc.activeElement = limitBtn;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtQuotaMode: "limit" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 640, "switching quota mode must keep sheet scrollTop");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-quota-mode="limit"]');
  assert.equal(sheet.focusCalls.at(-1)?.opts?.preventScroll, true);

  // Switch top-level tab to "logs": scrollTop resets to 0 for the new pane, focus stays on the tab.
  const logsTab = sheet.querySelector('[data-mt-tab="logs"]');
  doc.activeElement = logsTab;
  for (const fn of listeners.click) {
    await fn({ target: { closest: (s) => (s === "button" ? { dataset: { mtTab: "logs" }, hasAttribute: () => false } : null) } });
  }
  assert.equal(sheet.getBody().scrollTop, 0, "switching top-level config->logs tab resets scrollTop to 0");
  assert.equal(sheet.focusCalls.at(-1)?.sel, '[data-mt-tab="logs"]');
  assert.equal(sheet.focusCalls.at(-1)?.opts?.preventScroll, true);

  // Closing the sheet restores focus to the opener button without scrolling.
  ctrl.closeSheet();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(openerFocus.at(-1)?.preventScroll, true);
});

test("small-model panel preserves model dropdown scrollTop and option focus on toggle", async () => {
  const { ctx, doc } = loadTriggerEnv();
  let html = "";
  let list = { scrollTop: 0 };
  let optEl = null;
  const focusCalls = [];
  const listeners = {};
  const host = {
    isConnected: true,
    get innerHTML() { return html; },
    set innerHTML(v) {
      html = v;
      list = { scrollTop: 0 };
      optEl = {
        dataset: { smModelOpt: "m2" },
        hasAttribute: () => false,
        focus(opts) { focusCalls.push(opts); doc.activeElement = optEl; },
      };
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

test("app-automation-hooks skips replacing body.innerHTML while rule sheet modal dialog is open", () => {
  const src = readWeb("app-automation-hooks.js");
  assert.match(src, /body\.querySelector\("#mt-panel-mount dialog\[open\]"\)/);
  assert.match(src, /prevWizardScroll/);
  assert.match(src, /prevLogsScroll/);
});

test("app-preferences preserves #prefs-body scrollTop across segmented control and switch redraws", () => {
  const src = readWeb("app-preferences.js");
  assert.match(src, /const prevScroll = !restore \? body\.scrollTop : 0;/);
  assert.match(src, /else if \(prevScroll\) \{ \(0, shared\.markProgrammaticScroll\)\(\); body\.scrollTop = prevScroll; \}/);
});

test("audited views preserve scroll position and preventScroll focus across tab, filter, and poll redraws", () => {
  assert.match(readWeb("app-machine-metrics.js"), /captureDevicesFocus/);
  assert.match(readWeb("app-machine-metrics.js"), /document\.getElementById\(`mx-tab-\$\{tab\}`\)\?\.focus\?\.\(\{ preventScroll: true \}\)/);
  assert.match(readWeb("machine-monitor.js"), /pendingScrollTop/);
  assert.match(readWeb("app-stats.js"), /keepScroll > 0 && shared\.view === "devices"/);
  assert.match(readWeb("app-memory-events-timers.js"), /openPaths\.has\(d\.dataset\.path\)/);
  assert.doesNotMatch(readWeb("app-memory-events-timers.js"), /reopened\.scrollIntoView\(/);
  assert.match(readWeb("app-activity-logs.js"), /const prevScroll = !restore \? body\.scrollTop : 0;/);
  assert.match(readWeb("app-kb-detail.js"), /const sameId = col\._kbId === id;/);
  assert.match(readWeb("app-kb-library.js"), /nextChips\.scrollLeft = chipsScroll/);
  assert.match(readWeb("app-kb-map.js"), /prevCanvasScroll/);
  assert.match(readWeb("app-main-chat-history.js"), /#clear-pending-body/);
  assert.match(readWeb("share-card.js"), /if \(prevScroll\) list\.scrollTop = prevScroll;/);
  assert.match(readWeb("share.js"), /if \(prevScroll\) list\.scrollTop = prevScroll;/);
  assert.match(readWeb("app-external-session-tail.js"), /modeScroll\[tailMode\] = viewer\.scrollTop/);
  assert.match(readWeb("inbox-docs.js"), /data-doc-value="\$\{CSS\.escape\(button\.dataset\.docValue\)\}"/);
  assert.match(readWeb("inbox-history.js"), /filter\(\(attr\) => attr\.name\.startsWith\("data-doc-"\)\)/);
  assert.match(readWeb("workbench-views.js"), /findAction\(entry, focus\.dataset\.wbAction\)\?\.focus\(\{ preventScroll: true \}\)/);
  assert.match(readWeb("app-task-panel.js"), /if \(!taskPanel\.hidden && taskPanel\.scrollTop > 0\) taskScrollRestore = taskPanel\.scrollTop;/);
  assert.match(readWeb("app-model-pickers.js"), /if \(prevScroll\) slashPop\.scrollTop = prevScroll;/);
});
