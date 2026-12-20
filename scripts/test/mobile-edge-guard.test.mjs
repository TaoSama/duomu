import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const guardSource = readFileSync(new URL("../../web/app-mobile-edge-guard.js", import.meta.url), "utf8");

function createTarget(opts = {}) {
  const listeners = new Map();
  return {
    parentElement: opts.parent || null,
    scrollWidth: opts.scrollWidth ?? 100,
    clientWidth: opts.clientWidth ?? 100,
    scrollHeight: opts.scrollHeight ?? 100,
    clientHeight: opts.clientHeight ?? 100,
    scrollTop: opts.scrollTop ?? 0,
    overflowX: opts.overflowX ?? "visible",
    overflowY: opts.overflowY ?? "visible",
    matchesSet: new Set(opts.matches || []),
    closest(selector) {
      for (const token of selector.split(",").map((s) => s.trim())) {
        if (this.matchesSet.has(token)) return this;
      }
      return this.parentElement?.closest?.(selector) || null;
    },
    addEventListener(type, fn, options) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
      options?.signal?.addEventListener("abort", () => {
        const list = listeners.get(type) || [];
        const idx = list.indexOf(fn);
        if (idx >= 0) list.splice(idx, 1);
      });
    },
    dispatch(type, event) {
      const payload = { type, ...event };
      for (const fn of [...(listeners.get(type) || [])]) fn(payload);
    },
  };
}

function createHarness({ narrow = true, navCur = 1, canGoForward = true, hasForwardTrail = true, selectionCollapsed = true } = {}) {
  let now = 1000;
  const docListeners = new Map();
  const appListeners = new Map();
  const historyCalls = [];
  const app = {
    hidden: false,
    classList: { contains: () => false },
    contains: () => true,
    addEventListener(type, fn) {
      if (!appListeners.has(type)) appListeners.set(type, []);
      appListeners.get(type).push(fn);
    },
    dispatch(type, event) {
      for (const fn of [...(appListeners.get(type) || [])]) fn(event);
    },
  };
  const shared = {
    $: (sel) => (sel === "#app" ? app : null),
    narrow: () => narrow,
    navCur,
    navTrail: new Map(hasForwardTrail ? [[navCur, "#/auto"], [navCur + 1, "#/p/old"]] : [[navCur, "#/auto"]]),
    overlayHistory: () => [],
  };
  let exports = {};
  const context = {
    innerWidth: 390,
    AbortController,
    performance: { now: () => now },
    history: { go: (delta) => historyCalls.push(delta) },
    getComputedStyle: (el) => ({ overflowX: el.overflowX || "visible", overflowY: el.overflowY || "visible" }),
    document: {
      querySelector: () => null,
      addEventListener(type, fn) {
        if (!docListeners.has(type)) docListeners.set(type, []);
        docListeners.get(type).push(fn);
      },
      dispatch(type, event) {
        for (const fn of [...(docListeners.get(type) || [])]) fn(event);
      },
    },
    window: {
      navigation: canGoForward == null ? undefined : { canGoForward },
      getSelection: () => ({ isCollapsed: selectionCollapsed }),
    },
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        const first = gen.next();
        exports = first.value || {};
        gen.next();
      },
    },
  };
  vm.createContext(context);
  vm.runInContext(guardSource, context, { filename: "app-mobile-edge-guard.js" });
  return {
    app,
    shared,
    exports,
    historyCalls,
    document: context.document,
    advance(ms) { now += ms; },
    touchStart(target, clientX, clientY = 300, extra = {}) {
      let prevented = false;
      const ev = {
        target,
        cancelable: true,
        defaultPrevented: false,
        touches: [{ clientX, clientY }],
        preventDefault() { prevented = true; this.defaultPrevented = true; },
        ...extra,
      };
      context.document.dispatch("touchstart", ev);
      app.dispatch("touchstart", ev);
      return { ev, get prevented() { return prevented; } };
    },
  };
}

test("index.html and app-navigation.js wire the mobile edge guardrail", () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  assert.match(html, /<script src="\/app-mobile-edge-guard\.js"><\/script>/);
  const nav = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");
  assert.match(nav, /shared\.restoreEdgeSwipe\(targetIdx\)/);
});

test("right-edge left swipe claims plain margin and undoes unintended forward navigation", () => {
  const h = createHarness({ navCur: 1, canGoForward: true });
  const target = createTarget();
  const { prevented } = h.touchStart(target, 385, 320);
  assert.equal(prevented, true);
  target.dispatch("touchmove", { touches: [{ clientX: 340, clientY: 322 }] });
  target.dispatch("touchend", { changedTouches: [{ clientX: 310, clientY: 322 }] });

  assert.equal(h.exports.restoreEdgeSwipe(2), true);
  assert.deepEqual(h.historyCalls, [-1]);
  // Returning to the original index releases the guard.
  assert.equal(h.exports.restoreEdgeSwipe(1), false);
  assert.equal(h.exports.restoreEdgeSwipe(2), false);
});

test("right-edge vertical scroll scrolls container and does not swallow deliberate forward navigation", () => {
  const h = createHarness({ navCur: 1, canGoForward: true });
  const scroller = createTarget({ scrollHeight: 900, clientHeight: 400, overflowY: "auto" });
  const target = createTarget({ parent: scroller });
  const { prevented } = h.touchStart(target, 384, 400);
  assert.equal(prevented, true);
  target.dispatch("touchmove", { touches: [{ clientX: 382, clientY: 340 }] });
  target.dispatch("touchend", { changedTouches: [{ clientX: 382, clientY: 340 }] });
  assert.ok(scroller.scrollTop > 0);
  assert.equal(h.exports.restoreEdgeSwipe(2), false);
  assert.deepEqual(h.historyCalls, []);
});

test("horizontal scrollers and native controls are exempted from right-edge touchstart preventDefault", () => {
  const h = createHarness({ navCur: 1, canGoForward: true });
  const strip = createTarget({ scrollWidth: 800, clientWidth: 260, overflowX: "auto" });
  const insideStrip = createTarget({ parent: strip });
  assert.equal(h.touchStart(insideStrip, 385, 190).prevented, false);

  const btn = createTarget({ matches: ["button"] });
  assert.equal(h.touchStart(btn, 385, 190).prevented, false);
});

test("left-edge composer right swipe guards against unintended Back while keeping input editable", () => {
  const h = createHarness({ navCur: 2, canGoForward: false, hasForwardTrail: false });
  const composer = createTarget({ matches: [".composer"] });
  const textarea = createTarget({ parent: composer, matches: ["textarea"] });
  // Inside textarea, touchstart is not cancelled so caret placement works,
  // but a rightward swipe still arms the Back history guard.
  assert.equal(h.touchStart(textarea, 12, 600).prevented, false);
  textarea.dispatch("touchmove", { touches: [{ clientX: 40, clientY: 602 }], cancelable: true, preventDefault() {} });
  textarea.dispatch("touchend", { changedTouches: [{ clientX: 60, clientY: 602 }] });

  assert.equal(h.exports.restoreEdgeSwipe(1), true);
  assert.deepEqual(h.historyCalls, [1]);
  assert.equal(h.exports.restoreEdgeSwipe(2), false);

  // Plain composer gutter within 20px cancels touchstart before Safari starts Back.
  assert.equal(h.touchStart(composer, 8, 600).prevented, true);
  composer.dispatch("touchcancel", { changedTouches: [] });
  assert.equal(h.exports.restoreEdgeSwipe(1), true);
  assert.deepEqual(h.historyCalls, [1, 1]);
});
