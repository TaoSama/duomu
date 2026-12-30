import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";
import { tabShellStub } from "./tab-shell-stub.mjs";

const web = (file) => readFileSync(new URL(`../../web/${file}.js`, import.meta.url), "utf8");
const app = readAppSource();
function section(start, end) {
  const first = app.indexOf(start), last = app.indexOf(end, first);
  assert.ok(first >= 0 && last > first, start);
  return app.slice(first, last);
}

test("inbox shortcuts use the same send preference and touch rules as the conversation composer", () => {
  let preference = "enter", pressed, submits = 0, prevented = 0;
  const touchMQ = { matches: false, addEventListener() {} };
  const button = { click: () => { submits++; } };
  const sendButton = { dataset: {}, removeAttribute() {} };
  const input = { matches: () => true, closest: () => ({ button }) };
  const ctx = vm.createContext({
    touchMQ, navigator: { platform: "Linux" },
    prefs: { sendKey: () => preference },
    composing: (e) => e.isComposing || e.keyCode === 229,
    $$: () => [sendButton],
    $: (selector, box) => box ? box.button : { addEventListener: (_, handler) => { pressed = handler; } },
  });
  vm.runInContext(section("  const modEnterLabel", "  const darkMQ") +
    section('  $("#auto-body").addEventListener("keydown"', '  $("#auto-body").addEventListener("change", async'), ctx);
  function press(fields, expected) {
    submits = prevented = 0;
    const event = { key: "Enter", ctrlKey: false, metaKey: false, target: input, preventDefault: () => { prevented++; }, ...fields };
    assert.equal(vm.runInContext("isSendKey", ctx)(event), expected);
    pressed(event);
    assert.equal(submits, Number(expected));
    assert.equal(prevented, Number(expected));
  }
  vm.runInContext("applySendShortcut()", ctx);
  assert.equal(sendButton.dataset.tip, "发送 (Enter)");
  press({}, true);
  press({ ctrlKey: true }, false);
  preference = "mod";
  vm.runInContext("applySendShortcut()", ctx);
  assert.equal(sendButton.dataset.tip, "发送 (Ctrl Enter)");
  press({}, false);
  press({ ctrlKey: true }, true);
  press({ metaKey: true }, true);
  press({ ctrlKey: true, shiftKey: true }, false);
  press({ ctrlKey: true, isComposing: true }, false);
  press({ ctrlKey: true, keyCode: 229 }, false);
  touchMQ.matches = true;
  vm.runInContext("applySendShortcut()", ctx);
  assert.equal(sendButton.dataset.tip, "发送");
  press({}, false);
  press({ ctrlKey: true }, false);
  preference = "enter";
  press({}, false);
});

const paneSource = section("  const store =", "  const DRAFT_CHANGE") +
  section("  const defaultMode", "  let stream") +
  section("  const isShell =", '  $$("#mode-seg button").forEach((b) => b.addEventListener');
const noop = () => {};
function paneContext(initial = {}, extra = {}) {
  const localStorage = {
    ...Object.fromEntries(Object.entries(initial).map(([key, value]) => ["duomu." + key, JSON.stringify(value)])),
    getItem(key) { return this[key] ?? null; },
    setItem(key, value) { this[key] = value; },
    removeItem(key) { delete this[key]; },
  };
  const nodes = new Map();
  const $ = (selector) => {
    if (!nodes.has(selector)) nodes.set(selector, { dataset: {}, classList: { toggle: noop, contains: () => false }, _selectDraft: noop });
    return nodes.get(selector);
  };
  const ctx = vm.createContext({
    localStorage, view: "pane", current: "A", find: () => ({ is_agent: true }), workerAtPane: () => null, $, $$: () => [],
    hideJump: noop, closeStream: noop, resetChat: noop, resetScreen: noop, openStream: noop, leaderPinViewChange: noop, tabShell: tabShellStub(), ...extra,
  });
  vm.runInContext(paneSource, ctx);
  return ctx;
}

test("pane modes survive reopening and the global default applies only to panes without a choice", () => {
  const ctx = paneContext();
  const run = (js) => vm.runInContext(js, ctx);
  assert.equal(run('setMode("screen"); defaultMode()'), "chat");
  assert.equal(run('current = "B"; curMode()'), "chat");
  assert.equal(run('store.set("mode2", "log"); curMode()'), "log");
  assert.equal(run('current = "A"; curMode()'), "screen");
  assert.equal(run('view = "auto"; current = null; setMode("chat"); curMode()'), "log");
  assert.deepEqual(JSON.parse(ctx.localStorage["duomu.paneModes"]), [["A", "screen"]]);
});

test("legacy pane overrides migrate to a bounded least-recently-used list", () => {
  const ctx = paneContext({
    "paneMode:A": "screen", "paneMode:null": "chat", "paneMode:B": "log",
    paneModes: [["A", "chat"]], mode2: "screen",
  });
  const run = (js) => vm.runInContext(js, ctx);
  assert.equal(run("curMode()"), "chat");
  assert.equal(run('current = "B"; curMode()'), "log");
  assert.equal(Object.keys(ctx.localStorage).filter((key) => key.startsWith("duomu.paneMode:")).length, 0);
  run('for (let i = 0; i < 198; i++) rememberPaneMode("pane" + i, "chat"); rememberPaneMode("B"); rememberPaneMode("new", "log");');
  const entries = JSON.parse(ctx.localStorage["duomu.paneModes"]);
  assert.equal(entries.length, 200);
  assert.equal(entries.some(([pane]) => pane === "A"), false);
  assert.deepEqual(entries.slice(-2), [["B", "log"], ["new", "log"]]);
});

test("Feishu thread link opens only its target pane in chat", async () => {
  let click;
  const ctx = paneContext({ mode2: "screen", paneModes: [["other", "log"]] }, {
    view: "auto", current: null, $: () => ({ addEventListener: (_, handler) => { click = handler; } }),
  });
  vm.runInContext(section(`  $("#auto-body").addEventListener("click", async (e) => {
    if (e.target.closest("[data-sub-back]"))`,
    '  $("#auto-body").addEventListener("click", (e) => {'), ctx);
  const link = { hash: "#/p/one%3Apane%40node" };
  const target = { closest: (selector) => selector === "a" ? link : selector === "[data-lark-thread]" ? {} : null };
  const modes = () => JSON.parse(ctx.localStorage["duomu.paneModes"]);
  await click({ target, ctrlKey: true });
  assert.deepEqual(modes(), [["other", "log"]]);
  await click({ target });
  assert.deepEqual(modes(), [["other", "log"], ["one:pane@node", "chat"]]);
  assert.equal(JSON.parse(ctx.localStorage["duomu.mode2"]), "screen");
});

test("back and forward restore the scroll snapshot for the destination pane mode", () => {
  const scrollers = {
    "#screen": { clientHeight: 100, scrollHeight: 950, scrollTop: 140 },
    "#thread": { clientHeight: 100, scrollHeight: 950, scrollTop: 290 },
  };
  const history = { state: { duomuIdx: 1 } };
  const location = { hash: "#/p/A" };
  const opened = [];
  const ctx = paneContext({ paneModes: [["A", "screen"]] }, {
    current: "B", history, location, navCur: 0, navTrail: new Map(), normHash: (hash) => hash,
    takeQuickviewScroll: () => null, dropRepeatedOldLink: () => false,
    duomuShare: { request: () => false }, sharePicker: { sync: noop }, decidedAt: null, hostedPage: null, inboxLink: () => false,
    duomuTaskDelivery: { deliveryLink: /^#\/duomu\?delivery=/ },
    keepFeedbackFile: false, activeInboxLink: false, lastSideRow: "", workbenchInbox: () => false,
    taskDelivery: { reset: noop }, readPlacement: 0, readOpenPending: false, pendingOpen: false,
    document: { body: { classList: { toggle: noop } } }, renderSide: noop, narrow: () => true,
    closeRouteOverlays: noop, restoreRouteOverlays: noop, skipClosedPane: () => false, inboxLark: { syncMenu: noop },
    hideSearchPanel: noop, hideSessionCwdTips: noop, closeRun: noop, renderHead: noop, syncFile: noop, syncFileSwipeState: noop, hdrStatus: {},
    fitHeaderStatus: noop, maybeRefreshHeaderStatus: noop, scroller: (el) => el, AT_BOTTOM_PX: 40, performance,
    syncAsideEntries: noop, syncInboxChrome: noop,
  });
  const $ = ctx.$;
  ctx.$ = (selector) => scrollers[selector] || (selector.startsWith(".main") ? null : $(selector));
  ctx.syncHistoryIndex = () => { ctx.navCur = history.state.duomuIdx; };
  ctx.openStream = (saved) => { opened.push(saved); ctx.$("#viewer").dataset.mode = vm.runInContext("curMode()", ctx); };
  ctx.$("#viewer").dataset.mode = "chat";
  const run = (js) => vm.runInContext(js, ctx);
  run(section("  const scrollByIdx", "  function captureDuomuAnchor") +
    section("  function captureViewScroll", "  function restoreSimpleScroll") +
    section("  const settingsAlias", "  let navCur") +
    section("  const duomuEntryLink", '  addEventListener("popstate", route);'));
  run("route()");
  history.state.duomuIdx = 0;
  location.hash = "#/p/B";
  run("route()");
  assert.equal(opened.at(-1).routeKey, "pane:B:chat");
  assert.equal(opened.at(-1).scrollTop, 290);
  history.state.duomuIdx = 1;
  location.hash = "#/p/A";
  run("route()");
  assert.equal(opened.at(-1).routeKey, "pane:A:screen");
  assert.equal(opened.at(-1).scrollTop, 140);
});

for (const locale of ["en-US", "en-GB"]) {
  test(`chat and inbox share the ${locale} clock and include the year across New Year`, () => {
    const now = new Date(2027, 0, 1, 18, 15);
    const lastYear = new Date(2026, 11, 31, 18, 5);
    const ctx = vm.createContext({
      Date: class extends Date { constructor(...args) { super(...(args.length ? args : [now])); } },
      Intl: { DateTimeFormat: class extends Intl.DateTimeFormat { constructor(_, options) { super(locale, options); } } },
      window: { duomuIcons: { svg: () => "" } },
      duomuInboxMessage: { render: (msg) => msg.text, legacyPreview: String, plainText: String },
    });
    vm.runInContext(web("ext-conv"), ctx);
    vm.runInContext(web("ext-inbox"), ctx);
    vm.runInContext(web("ext"), ctx);
    const format = vm.runInContext(section("  const HHMM", "  // ───────────────────────────── icons") + "({ hhmm, calendarDate, sepTime, fullTime });", ctx);
    const ext = ctx.window.duomuExt;
    ext.init({ ...format, esc: String, md: String, workerHref: () => "" });
    const clock = "18:15";
    assert.equal(format.sepTime(now), clock);
    assert.equal(ext.shortTime(now), clock);
    assert.equal(ext.shortTime(lastYear), "2026年12月31日");
    assert.equal(format.sepTime(lastYear), "2026年12月31日 18:05");
    const conv = { id: "wechat:demo", ext: "wechat", chat: "demo", kind: "dm", send_as: "self" };
    const html = ext.convHTML({ conv, msgs: [{ at: lastYear.toISOString(), text: "reply", sender: "Alex" }] }, "/ai", { sendShortcut: "Ctrl Enter" });
    assert.ok(html.includes(`<time title="${format.fullTime(lastYear)}">${format.hhmm(lastYear)}</time>`));
    assert.match(html, /2026年12月31日/);
    assert.match(html, /Ctrl Enter 发送/);
    for (const file of ["time", "workbench-reading", "workbench-messages"]) vm.runInContext(web(file), ctx);
    const header = { querySelector: () => null, contains: () => false };
    const wbMessages = ctx.window.duomuWorkbenchMessages;
    Object.assign(ctx, {
      $: () => header, document: { activeElement: null }, esc: String, wbMessages, wbInboxFilter: "all", wbInboxChannel: wbMessages.channel,
      inboxQuery: "", inboxSearchMatches: new Set(), inboxHelpOpen: false, wbInboxSearchOpen: false,
      wbInboxFilters: { dragging: () => false, capture: noop, mount: noop },
      wbFilterMenu: { compact: () => false },
      data: { convs: [], channel_sync: { larkx: { state: "healthy", checked_at: lastYear.toISOString() } } },
    });
    vm.runInContext(section("  function updateWorkbenchInboxHeader(", "  function selectWorkbenchInboxFirst(") +
      "updateWorkbenchInboxHeader(data);", ctx);
    assert.ok(header.innerHTML.includes(`title="${format.fullTime(lastYear)}"`));
    assert.match(format.fullTime(lastYear), /2026/);
  });
}

test("a worker reported as a shell uses chat unless its own terminal toggle was selected", () => {
  const ctx = paneContext({ mode2: "screen" }, {
    current: "worker@node", workerAtPane: (id) => id === "worker@node" && { status: "starting" },
    find: (id) => id === "missing" ? undefined : { is_agent: false, status: "shell" },
  });
  const run = (code) => vm.runInContext(code, ctx);
  assert.equal(run("curMode()"), "chat");
  assert.equal(run('setMode("screen"); curMode()'), "screen");
  assert.equal(run('setMode("chat"); curMode()'), "chat");
  assert.equal(run('current = "missing"; curMode()'), "chat");
  assert.equal(run('current = "plain-shell"; curMode()'), "screen");
});
