import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import test from "node:test";
import vm from "node:vm";

const ROOT = join(import.meta.dirname, "../..");
const shellSrc = readFileSync(join(ROOT, "web/shell-views.js"), "utf8");
const layoutCss = readFileSync(join(ROOT, "web/app-layout.css"), "utf8");
const devicesCss = readFileSync(join(ROOT, "web/app-devices.css"), "utf8");
const appSrc = readAppSource();

const routerQueuedSlice = (() => {
  const start = appSrc.indexOf("  const routerQueued =");
  const end = appSrc.indexOf("  let freshnessSeq =", start);
  assert.ok(start >= 0 && end > start, "expected routerQueued helper");
  return appSrc.slice(start, end);
})();

const sidebarBadgeSlice = (() => {
  const start = appSrc.indexOf("  const NAV_BADGE_CAP = ");
  const end = appSrc.indexOf("  // A column edge dragged", start);
  assert.ok(start >= 0 && end > start, "expected sidebar badge + renderSide block");
  return appSrc.slice(start, end);
})();

function makeClassList() {
  const set = new Set();
  return {
    add: (...xs) => xs.forEach((x) => set.add(x)),
    remove: (...xs) => xs.forEach((x) => set.delete(x)),
    toggle: (x, force) => {
      const next = force === undefined ? !set.has(x) : !!force;
      if (next) set.add(x); else set.delete(x);
      return next;
    },
    contains: (x) => set.has(x),
  };
}

function makeNode(id = "") {
  const listeners = new Map();
  const attrs = new Map();
  return {
    id,
    hidden: true,
    textContent: "",
    innerHTML: "",
    title: "",
    className: "",
    classList: makeClassList(),
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    emit(type, ev = {}) {
      for (const fn of listeners.get(type) || []) fn(ev);
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    removeAttribute(k) { attrs.delete(k); },
    getAttribute(k) { return attrs.get(k) ?? null; },
  };
}

function createFixture({ touch = false, pending = [], queued = 0, queuedRouter, status = "working" } = {}) {
  const nodes = new Map();
  const $ = (sel) => {
    if (!nodes.has(sel)) nodes.set(sel, makeNode(sel.startsWith("#") ? sel.slice(1) : ""));
    return nodes.get(sel);
  };
  const doc = makeNode("document");
  doc.title = "Duomu";
  const timers = new Map();
  let nextTimerId = 1;
  const discardedDraws = [];
  let pendingItems = pending;
  const sup = {
    router: { status },
    workers: [],
    queued,
    ...(queuedRouter !== undefined ? { queued_router: queuedRouter } : {}),
    follow: null,
  };
  const ctx = {
    $,
    document: doc,
    touchMQ: { matches: touch },
    esc: (v) => String(v ?? ""),
    state: { agents: [], machines: [{ id: "", name: "hub", local: true, online: true }], ok: true },
    localState: { ready: true },
    initialPaneState: { ready: false },
    view: "collie",
    hostedPage: null,
    sup,
    mutedAsksLocal: new Set(),
    localMachineLabel: () => "本机",
    duomuStatus: (s) => (s === "working" ? "在想…" : "空闲"),
    quietRouterBackground: () => false,
    activeWorkerSummary: () => "",
    duomuDot: (s) => s || "asleep",
    activePending: () => pendingItems,
    renderSessions() {},
    discardCoveredDraw(draw) { discardedDraws.push(draw); },
    whenShort: () => "09:00",
    setTimeout(fn, ms) {
      const id = nextTimerId++;
      timers.set(id, { fn, ms });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    Math,
    Number,
    String,
    globalThis: {},
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(routerQueuedSlice + "\n" + sidebarBadgeSlice, ctx);
  return {
    ctx,
    doc,
    sup,
    setPending: (items) => { pendingItems = items; },
    node: $,
    pendingEl: $("#nav-pending"),
    queueEl: $("#nav-queue"),
    dotEl: $("#nav-duomu-dot"),
    rowEl: $("#nav-duomu"),
    tipEl: $("#nav-duomu-tip"),
    render: () => ctx.renderSide(),
    discardedDraws,
    fireTimers() {
      const list = [...timers.entries()];
      timers.clear();
      for (const [, t] of list) t.fn();
    },
    pendingTimers: () => timers.size,
  };
}

const preventSpy = () => {
  const calls = { count: 0 };
  return { calls, ev: { preventDefault() { calls.count++; } } };
};

test("shell-views places #nav-queue between #nav-pending and #nav-duomu-dot and removes it from #nav-auto", () => {
  const duomuNav = shellSrc.match(/<a class="nav-item" id="nav-duomu"[\s\S]*?<\/a>/)?.[0] || "";
  const autoNav = shellSrc.match(/<a class="nav-item" id="nav-auto"[\s\S]*?<\/a>/)?.[0] || "";
  assert.ok(duomuNav, "expected #nav-duomu markup");
  assert.ok(autoNav, "expected #nav-auto markup");

  const idxPending = duomuNav.indexOf('id="nav-pending"');
  const idxQueue = duomuNav.indexOf('id="nav-queue"');
  const idxDot = duomuNav.indexOf('id="nav-duomu-dot"');
  assert.ok(idxPending > 0 && idxQueue > idxPending && idxDot > idxQueue,
    "order inside #nav-duomu must be #nav-pending -> #nav-queue -> #nav-duomu-dot");
  assert.equal(autoNav.includes('id="nav-queue"'), false, "#nav-auto must no longer render #nav-queue");
  assert.match(shellSrc, /id="nav-duomu-tip" role="tooltip" hidden/);
  assert.match(layoutCss, /\.nav-right > \.dot\s*\{\s*margin-inline:\s*4px;/);
});

test("CSS renders the hover card above the row, aligns long-press margins, and suppresses the touch callout", () => {
  assert.match(layoutCss, /\.nav-badge-tip\s*\{[^}]*bottom:\s*calc\(100% \+ 8px\)/,
    "hover tooltip must anchor above the row");
  assert.match(layoutCss, /\.nav-badge-tip\.longpress\s*\{[^}]*margin:\s*4px 10px 6px/,
    "long-press card uses the mockup 10px side margins");
  assert.match(layoutCss, /@media \(hover: none\) and \(pointer: coarse\)[\s\S]*?\.nav-badge-tip:not\(\.longpress\)\s*\{\s*display:\s*none;/,
    "hover card hidden on touch-only devices");
  assert.match(devicesCss, /#nav-duomu\s*\{[^}]*-webkit-touch-callout:\s*none[^}]*user-select:\s*none/,
    "coarse pointers suppress the system callout and text selection");
});

test("renderSide handles state matrix, aligns with queued_router scope, caps counts above 99 and labels pills for screen readers", () => {
  const f = createFixture({ pending: [{ id: "p1" }, { id: "p2" }], queued: 5, queuedRouter: 2 });
  f.render();
  assert.deepEqual(f.discardedDraws, [f.ctx.renderSide]);
  assert.equal(f.pendingEl.hidden, false);
  assert.equal(f.pendingEl.textContent, "2");
  assert.equal(f.pendingEl.title, "2 条待你确认");
  assert.equal(f.pendingEl.getAttribute("aria-label"), "2 条待你确认");
  assert.equal(f.queueEl.hidden, false);
  // Counts only events waiting for Duomu itself (queued_router = 2), not worker-only queued (5).
  assert.equal(f.queueEl.textContent, "2");
  assert.equal(f.queueEl.title, "2 条事件排队中");
  assert.equal(f.queueEl.getAttribute("aria-label"), "2 条事件排队中");

  // Worker-only queued events (queued_router = 0, queued = 5) -> badge hidden
  f.sup.queued_router = 0;
  f.render();
  assert.equal(f.pendingEl.hidden, false);
  assert.equal(f.queueEl.hidden, true);
  assert.equal(f.queueEl.textContent, "");
  assert.equal(f.queueEl.title, "");
  assert.equal(f.queueEl.getAttribute("aria-label"), null);

  // Older hub fallback (no queued_router field) uses queued
  f.setPending([]);
  delete f.sup.queued_router;
  f.sup.queued = 99;
  f.render();
  assert.equal(f.pendingEl.hidden, true);
  assert.equal(f.pendingEl.title, "");
  assert.equal(f.pendingEl.getAttribute("aria-label"), null);
  assert.equal(f.queueEl.hidden, false);
  assert.equal(f.queueEl.textContent, "99");
  assert.equal(f.queueEl.title, "99 条事件排队中");

  // Both > 99 -> 99+ with exact numbers in title and aria-label
  f.setPending(Array.from({ length: 128 }, (_, i) => ({ id: "p" + i })));
  f.sup.queued = 160;
  f.sup.queued_router = 142;
  f.render();
  assert.equal(f.pendingEl.textContent, "99+");
  assert.equal(f.pendingEl.title, "128 条待你确认");
  assert.equal(f.pendingEl.getAttribute("aria-label"), "128 条待你确认");
  assert.equal(f.queueEl.textContent, "99+");
  assert.equal(f.queueEl.title, "142 条事件排队中");
  assert.equal(f.queueEl.getAttribute("aria-label"), "142 条事件排队中");

  // Neither
  f.setPending([]);
  f.sup.queued = 0;
  f.sup.queued_router = 0;
  f.render();
  assert.equal(f.pendingEl.hidden, true);
  assert.equal(f.queueEl.hidden, true);
});

test("desktop hover shows the mockup-style sentence card (no repeated pill), keyboard focus shows both, and zero counts auto-hide", () => {
  const f = createFixture({
    touch: false,
    pending: Array.from({ length: 128 }, (_, i) => ({ id: "p" + i })),
    queued: 142,
  });
  f.render();

  f.pendingEl.emit("pointerenter", { pointerType: "mouse" });
  assert.equal(f.tipEl.hidden, false);
  assert.equal(f.tipEl.classList.contains("longpress"), false);
  assert.equal(f.tipEl.innerHTML.includes("count-pill"), false,
    "hover card must not repeat the badge pill");
  assert.match(f.tipEl.innerHTML, /<strong>128 条待你确认<\/strong>/);
  assert.match(f.tipEl.innerHTML, /<span class="tip-sub">点行进入对话<\/span>/);
  assert.equal(f.rowEl.getAttribute("aria-describedby"), "nav-duomu-tip");

  f.queueEl.emit("pointerenter", { pointerType: "mouse" });
  assert.equal(f.tipEl.innerHTML.includes("count-pill"), false);
  assert.match(f.tipEl.innerHTML, /<strong>142 条事件排队中<\/strong>/);
  assert.match(f.tipEl.innerHTML, /<span class="tip-sub">等待 Duomu 处理<\/span>/);

  // Keyboard focus on the row exposes both meanings in one card.
  f.rowEl.emit("focus");
  assert.equal(f.tipEl.hidden, false);
  assert.match(f.tipEl.innerHTML, /128 条待你确认/);
  assert.match(f.tipEl.innerHTML, /142 条事件排队中/);
  f.rowEl.emit("blur");
  assert.equal(f.tipEl.hidden, true);
  assert.equal(f.rowEl.getAttribute("aria-describedby"), null);

  // Re-hover queue, then the count drops to zero: card hides itself.
  f.queueEl.emit("pointerenter", { pointerType: "mouse" });
  f.sup.queued = 0;
  f.render();
  assert.equal(f.tipEl.hidden, true);
  assert.equal(f.rowEl.getAttribute("aria-describedby"), null);

  // Touch pointerenter must never open the desktop hover card.
  f.sup.queued = 142;
  f.render();
  f.pendingEl.emit("pointerenter", { pointerType: "touch" });
  assert.equal(f.tipEl.hidden, true);
});

test("long-press timing: 450ms opens, release after 550ms or 1500ms both suppress navigation and keep the card, tap and move-cancel navigate", () => {
  const f = createFixture({ touch: true, pending: [{ id: "p1" }], queued: 32 });
  f.render();
  const row = f.rowEl;

  // ── Move beyond threshold cancels the gesture; the following click navigates.
  row.emit("pointerdown", { pointerType: "touch", clientX: 100, clientY: 100 });
  assert.equal(f.pendingTimers(), 1);
  row.emit("pointermove", { pointerType: "touch", clientX: 120, clientY: 100 });
  assert.equal(f.pendingTimers(), 0);
  row.emit("pointerup", { pointerType: "touch" });
  const tapAfterCancel = preventSpy();
  row.emit("click", tapAfterCancel.ev);
  assert.equal(tapAfterCancel.calls.count, 0);
  assert.equal(f.tipEl.hidden, true);

  // ── Normal tap (released before 450ms) navigates, no tip, no suppression.
  row.emit("pointerdown", { pointerType: "touch", clientX: 10, clientY: 10 });
  assert.equal(f.pendingTimers(), 1);
  row.emit("pointerup", { pointerType: "touch" });
  assert.equal(f.pendingTimers(), 0);
  const quickTap = preventSpy();
  row.emit("click", quickTap.ev);
  assert.equal(quickTap.calls.count, 0);

  // ── Hold 450ms: long-press card opens. No auto-reset timer exists after firing.
  row.emit("pointerdown", { pointerType: "touch", clientX: 100, clientY: 100 });
  f.fireTimers();
  assert.equal(f.tipEl.hidden, false);
  assert.equal(f.tipEl.classList.contains("longpress"), true);
  assert.match(f.tipEl.innerHTML, /1 条待你确认/);
  assert.match(f.tipEl.innerHTML, /32 条事件排队中/);
  assert.equal(f.pendingTimers(), 0, "no 800ms auto-reset may arm while the finger is down");

  // ── Release at ~550ms: the synthesized click is consumed, card stays open.
  const up550 = preventSpy();
  row.emit("pointerup", { pointerType: "touch", ...up550.ev });
  assert.equal(up550.calls.count, 1, "pointerup preventDefault stops compatibility mouse events");
  assert.equal(f.pendingTimers(), 1, "only the fallback safety timer is pending");
  const click550 = preventSpy();
  row.emit("click", click550.ev);
  assert.equal(click550.calls.count, 1);
  assert.equal(f.tipEl.hidden, false, "long-press card remains visible after release");
  assert.equal(f.pendingTimers(), 0, "the real click consumes suppression immediately");

  // Suppression is one-shot: the next click is a normal navigation click.
  const nextClick = preventSpy();
  row.emit("click", nextClick.ev);
  assert.equal(nextClick.calls.count, 0);

  // ── A fresh long hold well beyond 1.25s still suppresses the release click.
  row.emit("pointerdown", { pointerType: "touch", clientX: 100, clientY: 100 });
  f.fireTimers();
  assert.equal(f.tipEl.hidden, false);
  row.emit("pointerup", { pointerType: "touch", ...preventSpy().ev });
  const click1500 = preventSpy();
  row.emit("click", click1500.ev);
  assert.equal(click1500.calls.count, 1, "release after 1500ms must not navigate to #/duomu");
  assert.equal(f.tipEl.hidden, false);

  // ── contextmenu while the card is open is suppressed (Android browsers).
  const menu = preventSpy();
  row.emit("contextmenu", menu.ev);
  assert.equal(menu.calls.count, 1);

  // ── Outside touch dismisses the card; a new long-press works afterwards.
  f.doc.emit("pointerdown", { target: { closest: () => null } });
  assert.equal(f.tipEl.hidden, true);
  row.emit("pointerdown", { pointerType: "touch", clientX: 100, clientY: 100 });
  f.fireTimers();
  assert.equal(f.tipEl.hidden, false);

  // ── Escape always dismisses.
  f.doc.emit("keydown", { key: "Escape" });
  assert.equal(f.tipEl.hidden, true);
});
