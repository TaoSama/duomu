import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-chat-quotes.js", import.meta.url), "utf8");

function makeEl({ id = "", hidden = false, parent = null } = {}) {
  const el = {
    id, hidden, parentElement: parent, isConnected: true, nodeType: 1,
    children: [],
    style: {},
    dataset: {},
    _cls: new Set(),
    _html: "",
    _listeners: new Map(),
  };
  el.classList = {
    contains: (c) => el._cls.has(c),
    toggle(c, on) { if (on === undefined) on = !el._cls.has(c); on ? el._cls.add(c) : el._cls.delete(c); },
    add: (c) => el._cls.add(c),
    remove: (c) => el._cls.delete(c),
  };
  el.contains = (node) => node === el || el._allDescendants.has(node);
  el._allDescendants = new Set();
  el.closest = (sel) => (sel === ".msg" ? el._msgParent : el.closestSelf?.(sel) ? el : null);
  el.querySelector = (s) => el._queries?.[s] ?? null;
  el.querySelectorAll = (s) => el._queryAll?.[s] ?? [];
  el.getBoundingClientRect = () => el._rect || { top: 100, bottom: 700, left: 300, right: 1400, width: 1100, height: 600, x: 300, y: 100, toJSON() { return this; } };
  el.addEventListener = (type, cb) => el._listeners.set(type, [...(el._listeners.get(type) || []), cb]);
  el.emit = (type, ev) => (el._listeners.get(type) || []).forEach((cb) => cb(ev));
  el.setAttribute = () => {};
  el.append = (c) => { el.children.push(c); };
  Object.defineProperty(el, "innerHTML", { get: () => el._html, set: (v) => { el._html = v; } });
  return el;
}

// A node representing a text node's element wrapper inside a selectable message.
function makeMessage(thread, { selectableClass = ".msg" } = {}) {
  const msg = makeEl({});
  msg.className = "msg assistant";
  msg.matches = () => false;
  const body = makeEl({ parent: msg });
  body.className = "chat-quote-body";
  body._msgParent = msg;
  msg.closest = (sel) => (sel === ".msg" ? msg : null);
  body.closest = (sel) => (sel === selectableClass || sel === ".msg" ? (sel === ".msg" ? msg : body) : null);
  thread._allDescendants.add(msg);
  thread._allDescendants.add(body);
  msg._allDescendants.add(body);
  return { msg, body };
}

function surfacesHarness({ coarse = null, hoverNone = null, promptButtonsOn = false } = {}) {
  const listeners = {};
  const timers = new Map();
  const noop = () => {};
  const on = (type, handler) => { (listeners[type] ||= []).push(handler); };
  const emit = (type, event = {}) => { for (const handler of listeners[type] || []) handler(event); };
  // Backwards-compatible callable: events.pointerdown(ev) emits to every listener.
  const events = new Proxy({}, { get: (t, type) => (event = {}) => emit(type, event) });
  let clock = 1000;
  const i18nListeners = [];
  const scroller = makeEl({ id: "scroller" });
  scroller.getBoundingClientRect = () => ({ top: 67, bottom: 852, left: 300, right: 1440, width: 1140, height: 785, x: 300, y: 67, toJSON() { return this; } });
  scroller.addEventListener = noop;
  const superThread = makeEl({ id: "super-thread", parent: scroller });
  const xThread = makeEl({ id: "x-thread", parent: scroller });
  const topicThread = makeEl({ id: "run-thread", parent: scroller });
  const paneThread = makeEl({ id: "thread", parent: scroller });
  // Hidden-ancestor checks: only the active view reports no hidden ancestor.
  let active = "super";
  const activeThreadId = { super: "super-thread", x: "x-thread", pane: "thread" };
  for (const t of [superThread, xThread, paneThread]) {
    t.closestSelf = (sel) => sel === "[hidden]" && t.id !== activeThreadId[active] && !(active === "topic" && t === superThread);
  }
  let cboxHidden = false;
  const cbox = makeEl({ id: "cbox" });
  const zeroRect = () => ({ height: 0, left: 0, right: 0, width: 0, top: 0, bottom: 0, x: 0, y: 0, toJSON() { return this; } });
  const liveRect = () => ({ height: 120, left: 300, right: 1400, width: 1100, top: 760, bottom: 880, toJSON() { return this; } });
  cbox.getBoundingClientRect = () => (cboxHidden ? zeroRect() : liveRect());
  const forms = {};
  for (const id of ["super-composer", "run-composer", "x-composer", "composer"]) {
    const form = makeEl({ id });
    form.style = {
      _props: new Map(),
      setProperty(k, v) { this._props.set(k, v); },
      removeProperty(k) { this._props.delete(k); },
      getPropertyValue(k) { return this._props.get(k) || ""; },
    };
    form.querySelector = (s) => (s === ".cbox" ? cbox : form._qs?.[s] ?? null);
    forms[id] = form;
  }
  const nodes = {
    "#run-thread": topicThread, "#run-composer": forms["run-composer"],
    "#super-thread": superThread, "#x-thread": xThread, "#thread": paneThread,
    "#super-composer": forms["super-composer"], "#x-composer": forms["x-composer"], "#composer": forms["composer"],
    "#app": makeEl({ id: "app" }),
  };
  const bar = makeEl({ id: "bar" });
  bar.offsetWidth = 200;
  const copyButton = { hasAttribute: (a) => a === "data-copy-fragment", contains: () => true };
  const mainButton = { hasAttribute: () => false, contains: () => true };
  const toDuomuButton = { hasAttribute: (a) => a === "data-quote-to-collie", contains: () => true };
  let pressedButton = mainButton;
  bar.closest = (sel) => (sel === ".chat-quote-bar button" ? pressedButton : null);
  bar.getBoundingClientRect = () => ({ height: 36, width: 200, left: 500, right: 700, top: 0, bottom: 36, toJSON() { return this; } });
  const selection = {
    isCollapsed: true, rangeCount: 0, anchorNode: null, _range: null,
    removeAllRanges() { this.isCollapsed = true; this.rangeCount = 0; this.anchorNode = null; },
    getRangeAt() { return this._range; },
    toString() { return this._range?.text || ""; },
  };
  const calls = { toDuomu: [], threadQuote: [], threadApply: [], copy: [], toast: [] };
  const shared = {
    ico: (name) => `<svg data-icon="${name}"></svg>`, narrow: () => false, view: "collie",
    promptButtonsOn: () => promptButtonsOn,
    renderSuper: noop,
    get topicReaderName() { return active === "topic" ? "Release" : ""; },
    scroller: (el) => el,
    chatEntries: () => [{ id: "e1", role: "collie", at: "2026-12-11T00:00:00Z" }],
    copyText: async (t) => { calls.copy.push(t); return true; },
    toast: (...a) => calls.toast.push(a),
    // Returns a reply closure for writable surfaces, null for read-only ones.
    threadQuoteInfo: (msgEl, text) => {
      calls.threadQuote.push(text);
      if (active === "pane" || active === "topic") return { apply: () => calls.threadApply.push(text) };
      if (active === "x") return forms["x-composer"].hidden ? null : { apply: () => calls.threadApply.push(text) };
      return null;
    },
    quoteSelectionToDuomu: (text) => calls.toDuomu.push(text),
  };
  let bindings;
  const resizeCallbacks = [];
  const context = {
    duomuApp: { register(init) { const module = init(shared); bindings = module.next().value; module.next(); } },
    DuomuI18n: {
      t: () => undefined,
      onChange: (fn) => { i18nListeners.push(fn); },
    },
    document: {
      addEventListener: on,
      body: { append: noop },
      createElement: () => bar,
      querySelector: (sel) => nodes[sel] || null,
      elementFromPoint: () => ({}),
    },
    getSelection: () => selection,
    window: { addEventListener: noop, visualViewport: undefined },
    MutationObserver: class { observe() {} },
    ResizeObserver: class {
      constructor(cb) { this._cb = cb; }
      observe(el) { resizeCallbacks.push({ el, cb: this._cb }); }
    },
    addEventListener: on,
    requestAnimationFrame: (h) => h(),
    setTimeout: (h) => { const id = Symbol(); timers.set(id, h); return id; },
    clearTimeout: (id) => timers.delete(id),
    performance: { now: () => clock },
    innerHeight: 900,
    duomuShareStorage: { newID: () => "q1" },
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    ...(coarse !== null || hoverNone !== null ? {
      matchMedia: (q) => ({
        matches: q === "(pointer: coarse)" ? !!coarse : q === "(hover: none)" ? !!hoverNone : false,
      }),
    } : {}),
  };
  vm.runInNewContext(source, context);

  const threadByKey = { super: superThread, topic: topicThread, x: xThread, pane: paneThread };
  function selectIn(key, body, text, getRect) {
    active = key;
    const thread = threadByKey[key];
    const range = {
      startContainer: body, endContainer: body, text,
      cloneRange() { return this; },
      getBoundingClientRect: getRect || (() => ({ top: 200, bottom: 220, left: 400, right: 600, height: 20, width: 200, toJSON() { return this; } })),
      intersectsNode: () => false,
    };
    selection.isCollapsed = false;
    selection.rangeCount = 1;
    selection.anchorNode = selection.focusNode = body;
    selection._range = range;
    events.selectionchange();
    for (const fn of [...timers.values()]) fn();
    timers.clear();
    return range;
  }
  async function clickButton(button, { touch = false, x = 10, y = 10 } = {}) {
    pressedButton = button;
    events.pointerdown({ target: bar, isPrimary: true, button: 0, pointerType: touch ? "touch" : "mouse", pointerId: 1, preventDefault: noop });
    events.pointerup({ pointerId: 1, pointerType: touch ? "touch" : "mouse", clientX: x, clientY: y, preventDefault: noop });
    pressedButton = mainButton;
  }
  const clickMain = () => clickButton(mainButton);
  const clickEvent = (x = 10, y = 10) => {
    const calls = { prevented: false, stopped: false };
    return {
      event: {
        clientX: x, clientY: y, target: { closest: () => null },
        preventDefault() { calls.prevented = true; },
        stopImmediatePropagation() { calls.stopped = true; },
      },
      calls,
    };
  };
  const emitLangChange = (detail = { pref: "en", lang: "en" }) => { for (const fn of i18nListeners) fn(detail); };
  const setClock = (value) => { clock = value; };
  const superMsg = makeMessage(superThread, { selectableClass: ".chat-quote-body" });
  superMsg.msg.dataset.id = "e1";
  return {
    bindings, events, emit, selection, bar, cbox, forms, nodes, calls, shared, scroller, superThread,
    triggerResize(el) { for (const r of resizeCallbacks) if (!el || r.el === el) r.cb(); },
    buttons: { copy: copyButton, main: mainButton, toDuomu: toDuomuButton },
    superMsg,
    topicThread, topicMsg: makeMessage(topicThread, { selectableClass: ".chat-quote-body" }),
    xMsg: makeMessage(xThread),
    paneMsg: makeMessage(paneThread),
    selectIn, clickMain, clickButton, clickEvent, emitLangChange, setClock,
    setExtWritable(writable) { forms["x-composer"].hidden = !writable; cboxHidden = !writable; },
    setCboxHidden(hidden) { cboxHidden = hidden; },
  };
}


test("a selection in an external read-only session routes the quote to the Duomu composer", async () => {
  const h = surfacesHarness();
  h.setExtWritable(false);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  assert.equal(h.bar.hidden, false);
  await h.clickMain();
  // The writability probe reports null; the quote falls back to the Duomu composer.
  assert.deepEqual(h.calls.threadQuote, ["连接池片段"]);
  assert.equal(h.calls.threadApply.length, 0);
  assert.deepEqual(h.calls.toDuomu, ["连接池片段"]);
});

test("a selection in a writable external session lands in its own reply composer", async () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "无障碍片段");
  assert.equal(h.bar.hidden, false);
  await h.clickMain();
  assert.deepEqual(h.calls.threadApply, ["无障碍片段"]);
  assert.equal(h.calls.toDuomu.length, 0);
  // clear() must strip the mobile dock/above classes even though pending is gone.
  assert.equal(h.forms["x-composer"]._cls.has("chat-quote-dock"), false);
  assert.equal(h.forms["x-composer"]._cls.has("chat-quote-above"), false);
});

test("a managed pane selection routes to the pane reply composer", async () => {
  const h = surfacesHarness();
  h.selectIn("pane", h.paneMsg.body, "pane 片段");
  assert.equal(h.bar.hidden, false);
  await h.clickMain();
  assert.deepEqual(h.calls.threadApply, ["pane 片段"]);
  assert.equal(h.calls.toDuomu.length, 0);
});

test("a hidden composer with zero box geometry pins the bar to the top instead of (0,0)", () => {
  const h = surfacesHarness();
  h.setExtWritable(false); // cbox reports a zero rect, like a hidden read-only composer
  h.shared.narrow = () => true; // force the mobile placement branch during selectIn
  h.selectIn("x", h.xMsg.body, "连接池片段");
  assert.equal(h.bar.hidden, false);
  assert.notEqual(h.bar.style.width, "0px");
  assert.equal(h.bar.style.left, "308px"); // clip.left(300) + gap(8)
});

test("navigation away clears a selection left in a now-hidden surface", () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  assert.equal(h.selection.isCollapsed, false);
  h.events.blur();
  assert.equal(h.selection.isCollapsed, true);
});

test("the main chat still builds a chat quote chip and never uses thread routing", async () => {
  const h = surfacesHarness();
  h.selectIn("super", h.superMsg.body, "并行");
  assert.equal(h.bar.hidden, false);
  // The main chat cannot quote to itself.
  assert.doesNotMatch(h.bar._html, /data-quote-to-collie/);
  // The main path needs a draft; provide the minimal composer contract.
  const form = h.forms["super-composer"];
  const draft = { quotes: [], loading: null };
  form._optDraft = null;
  form._selectDraft = () => draft;
  form._refreshQuotes = () => {};
  form._revealQuote = () => {};
  form.closest = () => null;
  form.querySelector = () => ({ focus: () => {} });
  await h.clickMain();
  assert.equal(h.calls.threadQuote.length, 0);
  assert.equal(h.calls.toDuomu.length, 0);
  assert.equal(draft.quotes.length, 1);
  assert.equal(draft.quotes[0].kind, "chat");
  assert.equal(draft.quotes[0].entry, "e1");
  assert.equal(draft.quotes[0].text, "并行");
});

test("external and managed surfaces show the quote-to-Duomu button beside the local quote", () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  assert.match(h.bar._html, /data-quote-to-collie/);
  assert.match(h.bar._html, /q-main/);
  h.selectIn("pane", h.paneMsg.body, "pane 片段");
  assert.match(h.bar._html, /data-quote-to-collie/);
});

test("the quote-to-Duomu button routes an external fragment straight to the main composer", async () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  await h.clickButton(h.buttons.toDuomu);
  assert.deepEqual(h.calls.toDuomu, ["连接池片段"]);
  // The local reply composer must not be touched.
  assert.equal(h.calls.threadQuote.length, 0);
  assert.equal(h.calls.threadApply.length, 0);
  assert.equal(h.bar.hidden, true);
  assert.equal(h.selection.isCollapsed, true);
});

test("a managed pane can quote to Duomu even when its own reply composer is writable", async () => {
  const h = surfacesHarness();
  h.selectIn("pane", h.paneMsg.body, "pane 片段");
  await h.clickButton(h.buttons.toDuomu);
  assert.deepEqual(h.calls.toDuomu, ["pane 片段"]);
  assert.equal(h.calls.threadApply.length, 0);
});


test("a touch activation swallows the compatibility click that would land after navigation", async () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  await h.clickButton(h.buttons.toDuomu, { touch: true, x: 120, y: 240 });
  assert.deepEqual(h.calls.toDuomu, ["连接池片段"]);
  // The browser now fires the synthesized click at the same point, but the
  // view has switched: it must be stopped before reaching another control.
  const same = h.clickEvent(120, 240);
  h.emit("click", same.event);
  assert.equal(same.calls.stopped, true);
  assert.equal(same.calls.prevented, true);
  // The swallow is one-shot; a later click at another point propagates normally.
  const later = h.clickEvent(400, 600);
  h.emit("click", later.event);
  assert.equal(later.calls.stopped, false);
});

test("a touch release far outside the armed point does not swallow an unrelated click", async () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  await h.clickButton(h.buttons.toDuomu, { touch: true, x: 120, y: 240 });
  const offPoint = h.clickEvent(300, 500);
  h.emit("click", offPoint.event);
  assert.equal(offPoint.calls.stopped, false);
});

test("the ghost-click guard expires after its time window", async () => {
  const h = surfacesHarness();
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "连接池片段");
  await h.clickButton(h.buttons.toDuomu, { touch: true, x: 120, y: 240 });
  h.setClock(2000); // armed at 1000 with a 500ms window
  const stale = h.clickEvent(120, 240);
  h.emit("click", stale.event);
  assert.equal(stale.calls.stopped, false);
});

test("a language change in the main chat never reveals the quote-to-Duomu button", () => {
  const h = surfacesHarness();
  h.selectIn("super", h.superMsg.body, "并行");
  assert.doesNotMatch(h.bar._html, /data-quote-to-collie/);
  // onChange delivers a {pref, lang} object; it must not be read as a kind.
  h.emitLangChange();
  assert.doesNotMatch(h.bar._html, /data-quote-to-collie/);
  // Same surface kind means no rebuild on the next selection either.
  h.selectIn("super", h.superMsg.body, "并行二");
  assert.doesNotMatch(h.bar._html, /data-quote-to-collie/);
  // The button still appears where it belongs once a non-main surface opens.
  h.setExtWritable(true);
  h.selectIn("x", h.xMsg.body, "外部片段");
  assert.match(h.bar._html, /data-quote-to-collie/);
});

test("a topic selection wins over the visible main chat and flushes after the selection ends", async () => {
  const h = surfacesHarness();
  // On desktop the topic reader and its source conversation are both visible.
  h.selectIn("topic", h.topicMsg.body, "Topic fragment");
  assert.equal(h.bindings.selectionWithin(h.topicThread), true);
  assert.equal(h.bar.hidden, false);
  let redraws = 0;
  h.topicThread._deferredThreadDraw = true;
  h.topicThread._redraw = () => redraws++;
  await h.clickMain();
  assert.deepEqual(h.calls.threadApply, ["Topic fragment"]);
  assert.equal(redraws, 1);
  assert.equal(h.bar.hidden, true);
});

test("topic toolbar renders the shared icons and full labels in action order", () => {
  const h = surfacesHarness();
  h.selectIn("topic", h.topicMsg.body, "Topic fragment");
  const buttons = [...h.bar.innerHTML.matchAll(/<button type="button" ([^>]+)><svg data-icon="([^"]+)"><\/svg>(.*?)<\/button>/g)];
  assert.deepEqual(buttons.map(([, attrs, icon, labels]) => [
    attrs.split(/ (?:title|aria-label)=/)[0],
    icon,
    [...labels.matchAll(/<span[^>]*>([^<]+)<\/span>/g)].map(([, label]) => label),
  ]), [
    ["data-copy-fragment", "copy", ["复制"]],
    ['class="q-main"', "quote", ["引用到输入框"]],
    ["data-quote-to-collie", "arrow-up-right", ["引用到 Duomu 主会话"]],
    ["data-bm-selection", "bookmark-plus", ["存为书签", "书签"]],
    ["data-aside", "message-circle", ["侧边聊天"]],
  ]);
});

test("a docked mobile toolbar sits above the composer without hiding it and clears on desktop", () => {
  const h = surfacesHarness();
  h.shared.narrow = () => true;
  h.cbox.getBoundingClientRect = () => ({
    left: 12, right: 378, width: 366, top: 730, bottom: 832, height: 102,
  });
  let contentHeight = 42;
  h.bar.getBoundingClientRect = () => ({ height: contentHeight, width: 366 });
  h.selectIn("topic", h.topicMsg.body, "One row");
  assert.equal(h.forms["run-composer"].classList.contains("chat-quote-above"), true);
  assert.equal(h.forms["run-composer"].classList.contains("chat-quote-dock"), false);
  assert.equal(h.bar.style.left, "12px");
  assert.equal(h.bar.style.width, "366px");
  assert.equal(h.bar.style.top, "682px"); // 730 - 42 - 6
  assert.equal(h.forms["run-composer"].style.getPropertyValue("--prompt-quote-space"), "54px");
  contentHeight = 80;
  h.selectIn("topic", h.topicMsg.body, "Two rows");
  assert.equal(h.bar.style.top, "644px"); // 730 - 80 - 6
  assert.equal(h.forms["run-composer"].style.getPropertyValue("--prompt-quote-space"), "92px");

  h.shared.narrow = () => false;
  h.selectIn("topic", h.topicMsg.body, "Desktop");
  assert.equal(h.bar.style.minHeight, "");
  assert.equal(h.forms["run-composer"].classList.contains("chat-quote-above"), false);
});

test("wide touch screen (unfolded foldable) docks above composer even when narrow() is false", () => {
  const h = surfacesHarness({ coarse: true, hoverNone: true, promptButtonsOn: true });
  h.shared.narrow = () => false;
  h.cbox.getBoundingClientRect = () => ({
    left: 12, right: 698, width: 686, top: 720, bottom: 828, height: 108,
  });
  h.bar.getBoundingClientRect = () => ({ height: 42, width: 686 });
  h.selectIn("super", h.superMsg.body, "Foldable unfolded selection");
  assert.equal(h.bar.hidden, false);
  assert.equal(h.bar.classList.contains("is-docked"), true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  assert.equal(h.bar.style.left, "12px");
  assert.equal(h.bar.style.width, "686px");
});

test("hybrid device follows input pointerType: mouse floats and touch docks regardless of width", () => {
  const h = surfacesHarness({ coarse: true, hoverNone: false, promptButtonsOn: true });
  h.shared.narrow = () => false;
  h.cbox.getBoundingClientRect = () => ({
    left: 12, right: 698, width: 686, top: 720, bottom: 828, height: 108,
  });
  // Mouse selection on a coarse-capable hybrid device keeps the floating bar.
  h.events.pointerdown({
    target: h.superMsg.body, isPrimary: true, button: 0, pointerType: "mouse", pointerId: 2, preventDefault: () => {},
  });
  h.selectIn("super", h.superMsg.body, "Mouse selection on hybrid");
  assert.equal(h.bar.classList.contains("is-docked"), false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), false);
  assert.equal(h.bar.style.width, "");

  // Touch selection on a fine-primary hybrid laptop docks the bar.
  const laptop = surfacesHarness({ coarse: false, hoverNone: false, promptButtonsOn: true });
  laptop.shared.narrow = () => false;
  laptop.cbox.getBoundingClientRect = () => ({
    left: 330, right: 1110, width: 780, top: 760, bottom: 868, height: 108,
  });
  laptop.bar.getBoundingClientRect = () => ({ height: 42, width: 780 });
  laptop.events.pointerdown({
    target: laptop.superMsg.body, isPrimary: true, button: 0, pointerType: "touch", pointerId: 3, preventDefault: () => {},
  });
  laptop.selectIn("super", laptop.superMsg.body, "Touch selection on hybrid laptop");
  assert.equal(laptop.bar.classList.contains("is-docked"), true);
  assert.equal(laptop.forms["super-composer"].classList.contains("chat-quote-above"), true);
  assert.equal(laptop.bar.style.left, "330px");
  assert.equal(laptop.bar.style.width, "780px");
});

test("text-only focus-read mode on touch docks at bottom clear of the round exit button and lifts #super-jump", () => {
  const h = surfacesHarness({ coarse: true, hoverNone: true, promptButtonsOn: true });
  h.shared.narrow = () => false;
  h.setCboxHidden(true);
  const view = makeEl({ id: "v-duomu" });
  view.getBoundingClientRect = () => ({ top: 0, bottom: 840, left: 0, right: 710, width: 710, height: 840 });
  h.nodes["#super-thread"]._rect = { top: 0, bottom: 840, left: 0, right: 710, width: 710, height: 840 };
  h.forms["super-composer"].parentElement = view;
  const restoreBtn = makeEl({ id: "focus-restore-btn" });
  restoreBtn.getBoundingClientRect = () => ({ top: 798, bottom: 830, left: 666, right: 698, width: 32, height: 32 });
  h.nodes["#v-duomu.is-focus-read #focus-restore-btn:not([hidden])"] = restoreBtn;
  h.bar.getBoundingClientRect = () => ({ height: 42, width: 642 });
  h.selectIn("super", h.superMsg.body, "Focus-read touch selection");
  assert.equal(h.bar.hidden, false);
  assert.equal(h.bar.classList.contains("is-docked"), true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-focus-dock"), true);
  const left = parseFloat(h.bar.style.left);
  const width = parseFloat(h.bar.style.width);
  const top = parseFloat(h.bar.style.top);
  assert.ok(left + width <= 666 - 12, `bar right (${left + width}) must stay clear of exit button (666)`);
  assert.ok(top > 700, `bar must dock near the bottom, got top=${top}`);
  assert.ok(parseFloat(h.forms["super-composer"].style.getPropertyValue("--focus-quote-lift")) >= 40);
});

test("docking space shrinking the reading area bottom does not hide a near-bottom selection on ResizeObserver", () => {
  const h = surfacesHarness({ coarse: true, hoverNone: true, promptButtonsOn: true });
  h.shared.narrow = () => false;
  h.cbox.getBoundingClientRect = () => ({
    left: 16, right: 694, width: 678, top: 710, bottom: 828, height: 118,
  });
  h.bar.getBoundingClientRect = () => ({ height: 42, width: 678 });
  // Reading area bottom starts at 614 and shrinks by 48px to 566 once chat-quote-above is applied.
  h.superThread.getBoundingClientRect = () => {
    const docked = h.forms["super-composer"].classList.contains("chat-quote-above");
    const bottom = docked ? 566 : 614;
    return { top: 102, bottom, left: 0, right: 710, width: 710, height: bottom - 102 };
  };
  let selTop = 589;
  h.selectIn("super", h.superMsg.body, "找到根因", () => ({
    top: selTop, bottom: selTop + 18, left: 54, right: 120, height: 18, width: 66,
  }));
  assert.equal(h.bar.hidden, false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  // ResizeObserver fires after layout shrinks clip.bottom to 566; bar must stay visible.
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, false);
  // Genuine user scroll past pre-dock bottom (614) hides the bar AND removes
  // chat-quote-above / --prompt-quote-space without oscillating; scrolling back restores it.
  selTop = 620;
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), false);
  assert.equal(h.forms["super-composer"].style.getPropertyValue("--prompt-quote-space"), "");
  // Re-running after clip.bottom expands back to 614 must stay hidden (no flicker).
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), false);
  // Scrolling back into view restores the docked toolbar.
  selTop = 589;
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  assert.notEqual(h.forms["super-composer"].style.getPropertyValue("--prompt-quote-space"), "");

  // When scrolled to the very bottom while docked, removing chat-quote-above
  // clamps scrollTop down by bottomSlack (shifting content down by 48px).
  // A selection 10px above clip.top would jump back into view (+38px) if hidden,
  // so it stays docked instead of bouncing; once far enough off top (<= clip.top - 48)
  // it hides cleanly with zero gap and never toggles back.
  h.superThread.scrollHeight = 2000;
  Object.defineProperty(h.superThread, "clientHeight", {
    get: () => (h.forms["super-composer"].classList.contains("chat-quote-above") ? 464 : 512),
    configurable: true,
  });
  h.superThread.scrollTop = 1536; // maxDocked = 2000 - 464
  selTop = 102 - 28; // r.bottom = 102 - 10 (within 48px clamp window of visibleTop=102)
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  selTop = 102 - 70; // r.bottom = 102 - 52 (past 48px clamp window: stays off top even after clamp)
  h.triggerResize(h.forms["super-composer"]);
  assert.equal(h.bar.hidden, true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), false);
});

test("touch selection with quick buttons off docks above visible composer (never chat-quote-dock or top)", () => {
  const h = surfacesHarness({ coarse: true, hoverNone: true, promptButtonsOn: false });
  h.shared.narrow = () => false;
  h.cbox.getBoundingClientRect = () => ({
    left: 16, right: 694, width: 678, top: 724, bottom: 828, height: 104,
  });
  h.bar.getBoundingClientRect = () => ({ height: 42, width: 678 });
  // Middle selection
  h.selectIn("super", h.superMsg.body, "中间文字");
  assert.equal(h.bar.hidden, false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-dock"), false);
  assert.ok(parseFloat(h.bar.style.top) + 42 <= 724);
  // Near-bottom selection with quick buttons off must still dock above cbox, not jump to top.
  h.selectIn("super", h.superMsg.body, "底部文字", () => ({
    top: 660, bottom: 680, left: 54, right: 120, height: 20, width: 66,
  }));
  assert.equal(h.bar.hidden, false);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-above"), true);
  assert.equal(h.forms["super-composer"].classList.contains("chat-quote-dock"), false);
  assert.ok(parseFloat(h.bar.style.top) > 600, `must dock above composer, not jump to top (${h.bar.style.top})`);
});
