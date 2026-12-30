// Unit tests for same-frame user scroll vs. programmatic writeTop() and
// programmatic scroll non-misclassification (including 1-2px rounding tolerance).
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-main-chat-scroll.js", import.meta.url), "utf8");

function loadController() {
  const listeners = new Map();
  const winListeners = new Map();
  const timers = new Map();
  let timerId = 0;
  let now = 1000;
  const rafQueue = [];
  let rafSeq = 0;
  const roInstances = [];
  const msgs = new Map();

  const sc = {
    scrollTop: 0,
    scrollHeight: 2000,
    clientHeight: 500,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { listeners.get(type)?.delete(fn); },
    dispatch(type, ev = {}) { listeners.get(type)?.forEach((fn) => fn(ev)); },
    getBoundingClientRect: () => ({ top: 100, bottom: 600 }),
    scrollTo({ top }) { if (typeof top === "number") this.scrollTop = top; },
    maxTop() { return this.scrollHeight - this.clientHeight; },
  };
  const addMsg = (id, docTop, height = 80) => {
    msgs.set(id, {
      dataset: { id },
      isConnected: true,
      getBoundingClientRect: () => {
        const top = 100 + docTop - sc.scrollTop;
        return { top, bottom: top + height, height };
      },
    });
  };
  const thread = {
    parentElement: sc,
    querySelector(sel) {
      const m = /data-id="([^"]+)"/.exec(sel);
      return m ? msgs.get(m[1]) || null : null;
    },
    querySelectorAll: () => [...msgs.values()],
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
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    requestAnimationFrame: (fn) => { const id = ++rafSeq; fn._id = id; rafQueue.push(fn); return id; },
    cancelAnimationFrame: (id) => {
      const i = rafQueue.findIndex((fn) => fn._id === id);
      if (i >= 0) rafQueue.splice(i, 1);
    },
    setTimeout: (fn, delay) => { const id = ++timerId; timers.set(id, { fn, delay }); return id; },
    clearTimeout: (id) => timers.delete(id),
    performance: { now: () => now },
    ResizeObserver: class {
      constructor(fn) { this.cb = fn; roInstances.push(this); }
      observe() {}
      unobserve() {}
      disconnect() {}
      trigger() { this.cb(); }
    },
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    console,
  });
  let exportsObj;
  ctx.duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  vm.runInContext(source, ctx);
  msgs.set("e10", { dataset: { id: "e10" }, isConnected: true, getBoundingClientRect: () => ({ top: 200, bottom: 280 }) });

  return {
    ctrl: exportsObj.mainChatScroll,
    sc,
    shared,
    roInstances,
    addMsg,
    advance(ms) { now += ms; },
    flushRAF() { for (const fn of rafQueue.splice(0)) fn(); },
    flushTimers() { for (const [id, t] of [...timers]) { timers.delete(id); t.fn(); } },
    dispatchWindow(type) { winListeners.get(type)?.forEach((fn) => fn()); },
  };
}

for (const [label, triggerGesture, releaseGesture] of [
  ["wheel", (sc) => sc.dispatch("wheel"), () => {}],
  ["touch", (sc) => { sc.dispatch("touchstart"); sc.dispatch("touchmove"); }, (sc) => sc.dispatch("pointercancel")],
  ["scrollbar drag", (sc) => sc.dispatch("pointerdown", { target: sc }), (sc) => sc.dispatch("pointerup")],
  ["PageUp key", (sc) => sc.dispatch("keydown", { target: sc, key: "PageUp" }), () => {}],
]) {
  test(`same-frame ${label} scroll after followBottom writeTop is not yanked back after idle`, () => {
    const { ctrl, sc, flushTimers } = loadController();
    ctrl.start();
    const seen = [];
    ctrl.addFrameListener((programmatic) => seen.push(programmatic));

    // Program writes scrollTop to bottom; scroll event has not fired yet.
    sc.scrollTop = 1000;
    ctrl.followBottom();
    assert.equal(sc.scrollTop, 1500);

    // User scrolls upward in the same frame before the programmatic scroll event arrives.
    triggerGesture(sc);
    sc.scrollTop = 1100;
    sc.dispatch("scroll");
    releaseGesture(sc);

    assert.equal(seen.at(-1), false, `${label} scroll coalesced with writeTop must count as user scroll`);
    flushTimers();
    assert.equal(sc.scrollTop, 1100, `${label} must stay at user position after 200ms idle`);
    assert.equal(ctrl.mode, "reading-anchored");
  });
}

test("subpixel/rounding drift of 1-2px after writeTop is still treated as programmatic", () => {
  const { ctrl, sc, flushTimers } = loadController();
  ctrl.start();
  const seen = [];
  ctrl.addFrameListener((programmatic) => seen.push(programmatic));

  for (const drift of [-2, -1.5, -1, 0, 1, 1.5, 2]) {
    sc.scrollTop = 1000;
    ctrl.followBottom();
    assert.equal(sc.scrollTop, 1500);
    // Even if user touched or spun wheel at boundary without actually moving away:
    sc.dispatch("wheel");
    sc.scrollTop = 1500 + drift;
    sc.dispatch("scroll");
    assert.equal(seen.at(-1), true, `drift ${drift}px must remain programmatic`);
    flushTimers();
    assert.equal(ctrl.mode, "following-bottom", `drift ${drift}px must keep following-bottom`);
  }
});

test("programmatic scroll paths never misclassify as user scroll", async () => {
  const { ctrl, sc, roInstances, flushRAF, flushTimers, dispatchWindow } = loadController();
  ctrl.start();
  const seen = [];
  ctrl.addFrameListener((programmatic) => seen.push(programmatic));

  // 1. Content / image late growth while user is idle
  ctrl.followBottom();
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true);
  sc.scrollHeight = 2400;
  roInstances[0].trigger();
  flushRAF();
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true);
  assert.equal(sc.scrollTop, 1900);
  assert.equal(ctrl.mode, "following-bottom");

  // 2. Column width / keyboard resize clamp while following bottom
  dispatchWindow("resize");
  sc.scrollHeight = 2200;
  sc.scrollTop = 1700;
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true, "resize clamp must remain programmatic");
  assert.equal(ctrl.mode, "following-bottom");

  // 3. Layout shrink clamp in the same frame as writeTop without user input
  ctrl.followBottom();
  sc.scrollHeight = 1900;
  sc.scrollTop = 1400; // browser clamped -300px without userActive
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true, "unattended layout clamp after writeTop must remain programmatic");
  assert.equal(ctrl.mode, "following-bottom");

  // 4. Smooth navigation mid-flight scroll events
  const token = ctrl.beginNavigation("entry", "e10");
  const navPromise = ctrl.scrollToTarget(token, { top: 600, behavior: "smooth" });
  sc.scrollTop = 1000;
  sc.dispatch("scroll");
  assert.equal(seen.at(-1), true, "mid-flight smooth scroll must be programmatic");
  sc.scrollTop = 600;
  sc.dispatch("scroll");
  sc.dispatch("scrollend");
  const res = await navPromise;
  assert.equal(res.cancelled, false);
  assert.equal(ctrl.valid(token), true);
  ctrl.land(token, { mode: "anchor", id: "e10", viewportY: 200 });
  flushTimers();
  assert.equal(ctrl.mode, "reading-anchored");
});

for (const [label, triggerGesture, releaseGesture] of [
  ["End key at bottom", (sc) => sc.dispatch("keydown", { target: sc, key: "End" }), () => {}],
  ["touch tap without movement", (sc) => sc.dispatch("touchstart"), (sc) => sc.dispatch("touchend")],
]) {
  test(`${label} without scroll restores tall-reply revealTopId after idle`, () => {
    const { ctrl, sc, addMsg, flushTimers } = loadController();
    ctrl.start();
    ctrl.followBottom();
    sc.dispatch("scroll");
    assert.equal(sc.scrollTop, 1500);

    // Non-scrolling user gesture at the bottom.
    triggerGesture(sc);
    // A 1800px tall reply arrives before idle / lift.
    addMsg("e_tall", 2000, 1800);
    sc.scrollHeight = 3800;
    ctrl.handleRender({ followBottom: true, revealTopId: "e_tall", explicit: false });
    // A follow-up status redraw (followBottom: false because height grew) must not drop pending reveal.
    ctrl.handleRender({ followBottom: false, revealTopId: "", explicit: false });
    releaseGesture(sc);

    flushTimers();
    assert.equal(ctrl.mode, "reading-anchored", `${label} must settle anchored to tall reply start`);
    assert.equal(sc.scrollTop, 1980, `${label} must land at tall reply start (2000 - TOP_PAD=20), not bottom (3300)`);
  });
}

test("pending revealTopId is discarded once the user actually scrolls away", () => {
  const { ctrl, sc, addMsg, flushTimers } = loadController();
  ctrl.start();
  ctrl.followBottom();
  sc.dispatch("scroll");

  sc.dispatch("touchstart");
  addMsg("e_tall", 2000, 1800);
  sc.scrollHeight = 3800;
  ctrl.handleRender({ followBottom: true, revealTopId: "e_tall", explicit: false });

  // User decides to scroll upward instead of staying still.
  sc.scrollTop = 1100;
  sc.dispatch("scroll");
  sc.dispatch("touchend");

  flushTimers();
  assert.equal(sc.scrollTop, 1100, "actual user scroll must discard pending revealTopId");
  assert.equal(ctrl.mode, "reading-anchored");
});
