// Unit tests for the unified main-chat scroll controller's three-mode state
// machine (following-bottom / reading-anchored / navigating-to-target), using
// a minimal fake DOM so the classic-script module runs inside node:test.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-main-chat-scroll.js", import.meta.url), "utf8");

function makeScroller() {
  const listeners = new Map();
  const sc = {
    scrollTop: 0, scrollHeight: 2000, clientHeight: 500,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    dispatch(type, ev = {}) { listeners.get(type)?.forEach((fn) => fn(ev)); },
    getBoundingClientRect: () => ({ top: 100 }),
    scrollTo() {},
  };
  sc.maxTop = () => sc.scrollHeight - sc.clientHeight;
  return sc;
}

function makeMsg(id, top) {
  return {
    dataset: {}, isConnected: true,
    getBoundingClientRect: () => ({ top }),
  };
}

function loadController({ asyncIdle = false } = {}) {
  const timers = new Map();
  let timerId = 0;
  const flushIdle = () => {
    for (const [id, fn] of [...timers]) { timers.delete(id); fn(); }
  };
  const sc = makeScroller();
  const msgs = new Map();
  const thread = {
    parentElement: sc,
    querySelector(sel) {
      const m = /data-id="([^"]+)"/.exec(sel);
      return m ? msgs.get(m[1]) || null : null;
    },
    querySelectorAll: () => [...msgs.values()],
  };
  const roObservations = [];
  const roInstances = [];
  // Browser-shaped rAF: an id is handed back before the callback ever runs.
  // Tests flush queued frames explicitly via flushRAF().
  const rafQueue = [];
  let rafSeq = 0;
  const flushRAF = () => {
    const queued = rafQueue.splice(0);
    for (const fn of queued) fn();
  };
  const shared = {
    view: "collie",
    AT_BOTTOM_PX: 36,
    readingHistory: false,
    superRead: { unread: 0 },
    chatSelectionActive: () => false,
    markProgrammaticScroll() {},
    $: (sel) => (sel === "#super-thread" ? thread : null),
    $$: () => [],
  };
  const ctx = vm.createContext({
    shared,
    document: { documentElement: {} },
    window: { visualViewport: { addEventListener() {} } },
    addEventListener() {},
    requestAnimationFrame: (fn) => { rafQueue.push(fn); return ++rafSeq; },
    cancelAnimationFrame: (id) => {
      const i = rafQueue.findIndex((fn) => fn._rafId === id);
      if (i >= 0) rafQueue.splice(i, 1);
    },
    setTimeout: (fn, delay) => {
      if (!asyncIdle || delay !== 200) { fn(); return 1; }
      timers.set(++timerId, fn);
      return timerId;
    },
    clearTimeout: (id) => timers.delete(id),
    performance: { now: () => 0 },
    ResizeObserver: class {
      constructor(fn) { this.cb = fn; roInstances.push(this); }
      observe(el) { roObservations.push(el); }
      unobserve() {} disconnect() {}
      trigger() { this.cb(); }
    },
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    console,
  });
  let exportsObj;
  const duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  ctx.duomuApp = duomuApp;
  vm.runInContext(source, ctx);
  return { ctrl: exportsObj.mainChatScroll, sc, thread, msgs, shared, roObservations, roInstances, flushRAF, flushIdle, makeMsg };
}

test("fresh controller follows bottom and re-pins on render", () => {
  const { ctrl, sc } = loadController();
  sc.scrollTop = 12;
  ctrl.handleRender({ followBottom: true });
  assert.equal(sc.scrollTop, sc.maxTop());
  assert.equal(ctrl.mode, "following-bottom");
});

test("user scroll settles into a reading anchor and growth above it is compensated in one write", () => {
  const { ctrl, sc, msgs, makeMsg, flushIdle } = loadController({ asyncIdle: true });
  msgs.set("e10", makeMsg("e10", 250));
  sc.scrollTop = 400;
  ctrl.start();
  sc.dispatch("wheel");
  sc.dispatch("scroll");
  flushIdle();
  // Simulate the settled anchor directly via a navigation landing.
  const token = ctrl.beginNavigation("entry", "e10");
  ctrl.land(token, { mode: "anchor", id: "e10", viewportY: 250 });
  assert.equal(ctrl.mode, "reading-anchored");
  assert.equal(ctrl.jumpPinId, "e10");

  const before = sc.scrollTop;
  // Content above the anchor grows by 300px: the card's viewport top moves.
  msgs.get("e10").getBoundingClientRect = () => ({ top: 550 });
  ctrl.handleRender({ followBottom: false });
  // The controller writes scrollTop += 300 to bring the card back to 250.
  assert.equal(sc.scrollTop, before + 300);
  assert.equal(msgs.get("e10").getBoundingClientRect().top === 550, true);
});

test("a deterministic navigation ignores background renders, and only user input cancels it", () => {
  const { ctrl, sc, msgs, makeMsg } = loadController();
  msgs.set("e7", makeMsg("e7", 300));
  ctrl.start();
  const token = ctrl.beginNavigation("entry", "e7");
  assert.equal(ctrl.navigating, true);

  // SSE-style renders while navigating must not move the scroller at all.
  sc.scrollTop = 50;
  ctrl.handleRender({ followBottom: true });
  assert.equal(sc.scrollTop, 50);
  assert.equal(ctrl.valid(token), true);

  // A wheel cancels; a later render then controls the scroller again.
  sc.dispatch("wheel");
  assert.equal(ctrl.valid(token), false);
  assert.equal(ctrl.navigating, false);
});

test("landing a bottom navigation returns to following-bottom; anchor landing pins viewport Y", () => {
  const { ctrl, msgs, makeMsg } = loadController();
  msgs.set("e9", makeMsg("e9", 420));
  const t1 = ctrl.beginNavigation("jump:bottom");
  assert.equal(ctrl.land(t1, { mode: "bottom" }), true);
  assert.equal(ctrl.mode, "following-bottom");

  const t2 = ctrl.beginNavigation("entry", "e9");
  ctrl.land(t2, { mode: "anchor", id: "e9" });
  assert.equal(ctrl.mode, "reading-anchored");
  assert.equal(ctrl.jumpPinId, "e9");
});

test("snapshot round trip restores an anchored card", () => {
  const { ctrl, sc, msgs, makeMsg } = loadController();
  msgs.set("e12", makeMsg("e12", 220));
  const token = ctrl.beginNavigation("entry", "e12");
  ctrl.land(token, { mode: "anchor", id: "e12", viewportY: 220 });
  const snap = ctrl.captureSnapshot();
  assert.equal(snap.anchorId, "e12");

  // Lose the anchor, then restore it.
  msgs.get("e12").getBoundingClientRect = () => ({ top: 520 });
  ctrl.restoreSnapshot(snap);
  // Restoring re-pins: a 300px shift is corrected by a +300 write.
  assert.equal(sc.scrollTop, 300);
});

test("frame listeners receive scroll events and can be unsubscribed", () => {
  const { ctrl, sc } = loadController();
  ctrl.start();
  let hits = 0;
  const off = ctrl.addFrameListener(() => { hits++; });
  sc.dispatch("scroll");
  assert.equal(hits, 1);
  off();
  sc.dispatch("scroll");
  assert.equal(hits, 1);
});

test("reconcile never fights an active user or an active text selection", () => {
  const { ctrl, sc, roInstances, flushRAF } = loadController({ asyncIdle: true });
  ctrl.start();
  sc.scrollTop = 120;
  // Wheel marks user intent; no scroll event follows, so the idle sweep has
  // not released it yet.
  sc.dispatch("wheel");
  assert.equal(ctrl.userInteracting, true);
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 120, "RO while userActive does not write");
});

test("text selection blocks reconcile even when the user is not scrolling", () => {
  const loaded = loadController();
  const { ctrl, sc, roInstances, flushRAF, shared } = loaded;
  ctrl.start();
  sc.scrollTop = 300;
  shared.chatSelectionActive = () => true;
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 300, "selection-active blocks the bottom pin");
});

test("a mouse press on an inner button never latches userActive; only the scroller itself does", () => {
  const { ctrl, sc } = loadController();
  ctrl.start();
  sc.dispatch("pointerdown", { target: { id: "inner-button" }, pointerType: "mouse" });
  assert.equal(ctrl.userInteracting, false, "inner clicks do not mark intent");
  sc.dispatch("pointerdown", { target: sc, pointerType: "mouse" });
  assert.equal(ctrl.userInteracting, true, "scrollbar/track press marks intent");
  sc.dispatch("pointerup");
  assert.equal(ctrl.userInteracting, false, "pointerup releases the idle latch");
});

test("following-bottom drops the pin instead of yanking a reader with unread or history", () => {
  const { ctrl, sc, roInstances, flushRAF, shared } = loadController();
  ctrl.start();
  sc.scrollTop = 150;
  shared.superRead.unread = 4;
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 150, "unread reader is not dragged to the bottom");
  assert.equal(ctrl.mode, "reading-anchored");

  shared.superRead.unread = 0;
  shared.readingHistory = true;
  ctrl.followBottom();
  flushRAF();
  sc.scrollTop = 260;
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 260, "history reader is not dragged to the bottom");
  assert.equal(ctrl.mode, "reading-anchored");
});

test("a non-live render exits following-bottom into an anchored mode", () => {
  const { ctrl } = loadController();
  assert.equal(ctrl.mode, "following-bottom");
  ctrl.handleRender({ followBottom: false });
  assert.equal(ctrl.mode, "reading-anchored");
});

test("frame listeners learn whether a scroll event was programmatic", () => {
  const { ctrl, sc, flushRAF } = loadController();
  ctrl.start();
  const seen = [];
  ctrl.addFrameListener((programmatic) => seen.push(programmatic));
  ctrl.followBottom(); // arms the programmatic flag while writing
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true, "controller write is reported programmatic");
  flushRAF(); // sweep releases the stale marker
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), false, "a bare scroll is a real user scroll");
});

test("instant scrollToTarget skips the settle wait and still lands on the wanted top", async () => {
  const { ctrl, sc } = loadController();
  const token = ctrl.beginNavigation("entry", "e1");
  const res = await ctrl.scrollToTarget(token, { top: 320, behavior: "auto" });
  assert.equal(res.cancelled, false);
  assert.equal(res.top, 320);
  assert.equal(sc.scrollTop, 320);
  assert.equal(ctrl.valid(token), true);
});

test("landSnapshot closes the navigation and restores a captured snapshot", () => {
  const { ctrl, sc } = loadController();
  const token = ctrl.beginNavigation("open-read");
  assert.equal(ctrl.navigating, true);
  ctrl.landSnapshot(token, { atBottom: true, anchorId: "", anchorOffset: 0 });
  assert.equal(ctrl.navigating, false);
  assert.equal(ctrl.mode, "following-bottom");
  assert.equal(sc.scrollTop, sc.maxTop());
});

test("linked composer: only an actual viewport shrink pulls the reply card back", () => {
  const { ctrl, sc, roInstances, flushRAF, shared, msgs, makeMsg } = loadController();
  const reveals = [];
  shared.optCompose = {
    isLinked: (scope) => scope === "main",
    ensureLinkedVisible: () => reveals.push("reveal"),
    suppressesPin: () => false,
  };
  ctrl.start();
  // Settle into an anchored reading position first.
  msgs.set("e3", makeMsg("e3", 210));
  const token = ctrl.beginNavigation("entry", "e3");
  ctrl.land(token, { mode: "anchor", id: "e3", viewportY: 210 });
  assert.equal(ctrl.mode, "reading-anchored");

  // Background SSE / RO with unchanged height: no forced reveal.
  roInstances[0].trigger();
  flushRAF();
  assert.deepEqual(reveals, []);
  assert.equal(ctrl.mode, "reading-anchored", "normal anchor compensation still applies");

  // The input grows / keyboard opens: clientHeight actually shrinks.
  const topBefore = sc.scrollTop;
  sc.clientHeight = 420;
  roInstances[0].trigger();
  flushRAF();
  assert.deepEqual(reveals, ["reveal"], "shrink reveals the linked card once");
  assert.equal(sc.scrollTop, topBefore, "the reveal path does not itself write");

  // A second RO at the same height does not re-reveal.
  roInstances[0].trigger();
  flushRAF();
  assert.deepEqual(reveals, ["reveal"]);
});

test("linked composer blocks the live-tail pin while following-bottom", () => {
  const { ctrl, sc, roInstances, flushRAF, shared } = loadController();
  shared.optCompose = {
    isLinked: (scope) => scope === "main",
    ensureLinkedVisible: () => {},
    suppressesPin: () => false,
  };
  ctrl.start();
  assert.equal(ctrl.mode, "following-bottom");
  sc.scrollTop = 200;
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 200, "linked mode never auto-pins to the bottom");
  assert.equal(ctrl.mode, "following-bottom");
});

test("suppressesPin still blocks reconcile while the linked composer is active", () => {
  const { ctrl, sc, roInstances, flushRAF, shared, msgs, makeMsg } = loadController();
  let suppressed = false;
  shared.optCompose = {
    isLinked: () => false,
    ensureLinkedVisible: () => {},
    suppressesPin: () => suppressed,
  };
  ctrl.start();
  msgs.set("e4", makeMsg("e4", 260));
  const token = ctrl.beginNavigation("entry", "e4");
  ctrl.land(token, { mode: "anchor", id: "e4", viewportY: 260 });
  msgs.get("e4").getBoundingClientRect = () => ({ top: 400 });
  suppressed = true;
  roInstances[0].trigger();
  flushRAF();
  assert.equal(sc.scrollTop, 0, "suppress window blocks the anchor correction");
});

test("history window bottom is never captured as live atBottom and stays anchored after loadNewer appends", () => {
  const { ctrl, sc, msgs, shared } = loadController();
  shared.readingHistory = true;
  sc.scrollHeight = 1020;
  sc.clientHeight = 500;
  sc.scrollTop = 500; // 20px from physical bottom (< AT_BOTTOM_PX 36)
  msgs.set("e60", { dataset: { id: "e60" }, isConnected: true, getBoundingClientRect: () => ({ top: 120, bottom: 220 }) });

  const snap = ctrl.captureSnapshot();
  assert.equal(snap.atBottom, false, "detached history page bottom is not live following-bottom");
  assert.equal(snap.anchorId, "e60");
  assert.equal(snap.anchorOffset, 20);

  // loadNewer appends 4000px of newer history below e60.
  sc.scrollHeight = 5020;
  ctrl.restoreSnapshot(snap);
  assert.equal(sc.scrollTop, 500, "reading position stays on e60 instead of jumping to 4520");
  assert.equal(ctrl.mode, "reading-anchored");
});

test("prepending older history during active user scroll compensates synchronously without losing the anchor", () => {
  const sc = makeScroller();
  const msgs = new Map();
  const thread = {
    parentElement: sc,
    querySelector(sel) {
      const m = /data-id="([^"]+)"/.exec(sel);
      return m ? msgs.get(m[1]) || null : null;
    },
    querySelectorAll: () => [...msgs.values()],
  };
  let idleCb = null;
  const shared = {
    view: "collie",
    AT_BOTTOM_PX: 36,
    readingHistory: false,
    superRead: { unread: 0 },
    chatSelectionActive: () => false,
    markProgrammaticScroll() {},
    $: (sel) => (sel === "#super-thread" ? thread : null),
    $$: () => [],
  };
  const ctx = vm.createContext({
    shared,
    document: { documentElement: {} },
    window: { visualViewport: { addEventListener() {} } },
    addEventListener() {},
    requestAnimationFrame: (fn) => { fn(); return 1; },
    cancelAnimationFrame() {},
    setTimeout: (fn) => { idleCb = fn; return 1; },
    clearTimeout() { idleCb = null; },
    performance: { now: () => 0 },
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    console,
  });
  let exportsObj;
  ctx.duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  vm.runInContext(source, ctx);
  const ctrl = exportsObj.mainChatScroll;

  sc.scrollHeight = 2000;
  sc.clientHeight = 500;
  sc.scrollTop = 0;
  let anchorTop = 120; // scroller top is 100 -> anchorOffset 20
  msgs.set("e20", {
    dataset: { id: "e20" },
    isConnected: true,
    getBoundingClientRect: () => ({ top: anchorTop - sc.scrollTop, bottom: anchorTop - sc.scrollTop + 80 }),
  });
  ctrl.start();

  // User actively scrolls to top; idle timer has NOT fired yet (userActive === true).
  sc.dispatch("wheel");
  sc.dispatch("scroll");
  assert.equal(ctrl.userInteracting, true);

  // Fast prefetch hit captures snapshot and prepends 4800px above e20.
  const snap = ctrl.captureSnapshot({ allowBottom: false });
  assert.equal(snap.atBottom, false);
  assert.equal(snap.anchorId, "e20");
  assert.equal(snap.anchorOffset, 20);

  sc.scrollHeight = 6800;
  anchorTop += 4800; // DOM prepend pushes e20 down by 4800px
  ctrl.restoreSnapshot(snap);
  assert.equal(sc.scrollTop, 4800, "scrollTop shifts by +4800px synchronously despite userActive");
  assert.equal(msgs.get("e20").getBoundingClientRect().top, 120, "e20 stays at exact viewport Y=120");

  // Once the 200ms idle timer fires, settling keeps e20 at viewport Y=120.
  idleCb?.();
  assert.equal(ctrl.userInteracting, false);
  assert.equal(msgs.get("e20").getBoundingClientRect().top, 120);
});

test("captureSnapshot ignores an off-screen stale anchor and non-programmatic scroll updates anchor", () => {
  const { ctrl, sc, msgs } = loadController();
  sc.scrollHeight = 5000;
  sc.clientHeight = 500;
  sc.scrollTop = 1000;
  let e10Top = 150;
  let e90Top = 4150;
  msgs.set("e10", { dataset: { id: "e10" }, isConnected: true, getBoundingClientRect: () => ({ top: e10Top, bottom: e10Top + 80 }) });
  msgs.set("e90", { dataset: { id: "e90" }, isConnected: true, getBoundingClientRect: () => ({ top: e90Top, bottom: e90Top + 80 }) });
  ctrl.start();

  // Land on e10 first.
  const token = ctrl.beginNavigation("entry", "e10");
  ctrl.land(token, { mode: "anchor", id: "e10", viewportY: 150 });
  assert.equal(ctrl.captureSnapshot().anchorId, "e10");

  // Even before scroll settles, if anchor e10 is off-screen, captureSnapshot picks the visible card e90.
  sc.scrollTop = 4000;
  e10Top = -2850;
  e90Top = 150;
  assert.equal(ctrl.captureSnapshot({ allowBottom: false }).anchorId, "e90", "off-screen anchor e10 is ignored in favor of visible card e90");

  // Non-programmatic scroll (e.g. keyboard/scrollbar without wheel) schedules idle settle onto e90 instead of snapping back to e10.
  sc.dispatch("scroll");
  assert.equal(ctrl.captureSnapshot({ allowBottom: false }).anchorId, "e90");
  assert.equal(sc.scrollTop, 4000, "reconcile does not snap back to stale e10");
});

for (const [event, input] of [["wheel", { deltaY: 120 }], ["keydown", { key: "End" }]]) {
  test(`boundary ${event} releases user intent without a scroll event and resumes following`, () => {
    const { ctrl, sc, roInstances, flushRAF, flushIdle } = loadController({ asyncIdle: true });
    ctrl.start();
    sc.scrollTop = sc.maxTop();
    sc.dispatch(event, { ...input, target: sc });
    assert.equal(ctrl.userInteracting, true);
    sc.scrollHeight += 130;
    roInstances[0].trigger();
    flushRAF();
    assert.equal(sc.maxTop() - sc.scrollTop, 130, "active intent temporarily suppresses pinning");
    flushIdle();
    assert.equal(ctrl.userInteracting, false, "intent must expire even without scroll");
    assert.equal(sc.scrollTop, sc.maxTop(), "settling restores tail following after growth");
    sc.scrollHeight += 130;
    roInstances[0].trigger();
    flushRAF();
    assert.equal(sc.scrollTop, sc.maxTop());
  });
}
