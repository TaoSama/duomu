import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const SRC = fs.readFileSync(path.join(ROOT, "web/list-fold.js"), "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...cls) => cls.forEach((c) => set.add(c)),
    remove: (...cls) => cls.forEach((c) => set.delete(c)),
    contains: (c) => set.has(c),
    toggle: (c, force) => {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c); else set.delete(c);
      return !!force;
    },
  };
}

function loadListFold(env = {}) {
  const winListeners = new Map();
  const vvListeners = new Map();
  const add = (map, k, fn) => {
    if (!map.has(k)) map.set(k, new Set());
    map.get(k).add(fn);
  };
  const remove = (map, k, fn) => {
    map.get(k)?.delete(fn);
  };
  const vv = env.visualViewport ?? {
    height: env.innerHeight ?? 900,
    addEventListener: (k, fn) => add(vvListeners, k, fn),
    removeEventListener: (k, fn) => remove(vvListeners, k, fn),
  };
  const win = {
    innerHeight: env.innerHeight ?? 900,
    visualViewport: vv,
    matchMedia: (q) => ({ matches: !!env.shortMedia && q.includes("max-height: 500px") }),
    addEventListener: (k, fn) => add(winListeners, k, fn),
    removeEventListener: (k, fn) => remove(winListeners, k, fn),
    dispatchResize: () => {
      for (const fn of [...(winListeners.get("resize") || [])]) fn();
    },
    resizeListenerCount: () => (winListeners.get("resize")?.size || 0),
    vvResizeListenerCount: () => (vvListeners.get("resize")?.size || 0),
    requestAnimationFrame: (fn) => { fn(); return 1; },
    cancelAnimationFrame: () => {},
  };
  const doc = {
    documentElement: {},
    addEventListener: () => {},
  };
  const ctx = vm.createContext({
    window: win,
    document: doc,
    globalThis: null,
    CSS: { escape: (s) => String(s).replace(/["\\]/g, "\\$&") },
    getComputedStyle: env.getComputedStyle || (() => ({ overflowY: "visible" })),
  });
  ctx.globalThis = ctx;
  vm.runInContext(SRC, ctx, { filename: "web/list-fold.js" });
  return { api: ctx.duomuListFold, win };
}

function makeNode({ tagName = "DIV", rect, attrs = {}, dataset = {}, parent = null, hidden = false, open = false, children = [], isConnected = true } = {}) {
  const node = {
    tagName,
    hidden,
    open,
    isConnected,
    parentElement: parent,
    dataset,
    classList: makeClassList(),
    scrollTop: 0,
    clientHeight: rect?.height ?? 0,
    focused: false,
    focus() { this.focused = true; },
    addEventListener() {},
    removeEventListener() {},
    getBoundingClientRect: () => rect,
    hasAttribute: (k) => k in attrs,
    getAttribute: (k) => attrs[k] ?? null,
    closest(sel) {
      for (let cur = this; cur; cur = cur.parentElement) {
        if (sel.includes("[data-list-fold-sticky]") && "listFoldSticky" in cur.dataset) return cur;
        if (sel.includes("[data-list-fold-container]") && "listFoldContainer" in cur.dataset) return cur;
        if (sel.includes("[data-list-fold-scope]") && "listFoldScope" in cur.dataset) return cur;
        if (sel === "details" && cur.tagName === "DETAILS") return cur;
      }
      return null;
    },
    querySelector(sel) {
      if (sel === ":scope > summary") return children.find((c) => c.tagName === "SUMMARY") || null;
      return children.find((c) => c._sel === sel) || null;
    },
    querySelectorAll(sel) {
      if (sel.includes(".is-sticky")) {
        return children.filter((c) => c.classList.contains("is-sticky") || c.classList.contains("is-stuck"));
      }
      return children.filter((c) => c._matches?.(sel));
    },
    contains(other) {
      for (let cur = other; cur; cur = cur.parentElement) if (cur === this) return true;
      return false;
    },
  };
  return node;
}

test("pickColumnWinners sticks side-by-side non-overlapping columns simultaneously", () => {
  const { api } = loadListFold();
  const leftCol = { id: "activity", left: 358, right: 686, visibleOverlap: 520 };
  const rightCol = { id: "outcomes", left: 714, right: 1042, visibleOverlap: 540 };
  const winners = api.pickColumnWinners([leftCol, rightCol]);
  assert.equal(winners.size, 2);
  assert.equal(winners.has(leftCol), true);
  assert.equal(winners.has(rightCol), true);
});

test("pickColumnWinners allows at most one stuck bar per column when vertically stacked", () => {
  const { api } = loadListFold();
  const topLeft = { id: "att-left", left: 358, right: 686, visibleOverlap: 200 };
  const botLeft = { id: "act-left", left: 358, right: 686, visibleOverlap: 480 };
  const rightCol = { id: "out-right", left: 714, right: 1042, visibleOverlap: 300 };
  const winners = api.pickColumnWinners([topLeft, botLeft, rightCol]);
  assert.equal(winners.size, 2);
  assert.equal(winners.has(botLeft), true);
  assert.equal(winners.has(topLeft), false);
  assert.equal(winners.has(rightCol), true);
});

test("syncSticky sticks two desktop columns independently and clears on short viewport", () => {
  const { api, win } = loadListFold({ innerHeight: 900 });
  const scrollerRect = { top: 0, bottom: 900, left: 260, right: 1440, width: 1180, height: 900 };

  const leftContainer = makeNode({ rect: { top: -200, bottom: 1300, left: 358, right: 686, width: 328, height: 1500 }, dataset: { listFoldContainer: "" } });
  const leftBtn = makeNode({ tagName: "BUTTON", rect: { top: 866, bottom: 900, left: 358, right: 686, width: 328, height: 34 }, parent: leftContainer });
  leftBtn._matches = () => true;

  const rightContainer = makeNode({ rect: { top: -180, bottom: 1250, left: 714, right: 1042, width: 328, height: 1430 }, dataset: { listFoldContainer: "" } });
  const rightBtn = makeNode({ tagName: "BUTTON", rect: { top: 866, bottom: 900, left: 714, right: 1042, width: 328, height: 34 }, parent: rightContainer });
  rightBtn._matches = () => true;

  const scroller = makeNode({ rect: scrollerRect, children: [leftBtn, rightBtn] });
  leftContainer.parentElement = scroller;
  rightContainer.parentElement = scroller;

  api.syncSticky(scroller);
  assert.equal(leftBtn.classList.contains("is-sticky"), true);
  assert.equal(leftBtn.classList.contains("is-stuck"), true);
  assert.equal(rightBtn.classList.contains("is-sticky"), true);
  assert.equal(rightBtn.classList.contains("is-stuck"), true);

  // Visual viewport shrinks <= 500 (keyboard / landscape phone): sticky turns off.
  win.visualViewport = { height: 420 };
  api.syncSticky(scroller);
  assert.equal(leftBtn.classList.contains("is-sticky"), false);
  assert.equal(leftBtn.classList.contains("is-stuck"), false);
  assert.equal(rightBtn.classList.contains("is-sticky"), false);
  assert.equal(rightBtn.classList.contains("is-stuck"), false);

  // Visual viewport recovers > 500: both columns stick again immediately.
  win.visualViewport = { height: 900 };
  api.syncSticky(scroller);
  assert.equal(leftBtn.classList.contains("is-stuck"), true);
  assert.equal(rightBtn.classList.contains("is-stuck"), true);
});

test("syncSticky targets [data-list-fold-sticky] wrapper and respects custom minScrollerHeight", () => {
  const { api, win } = loadListFold({ innerHeight: 844 });
  const popoverRect = { top: 60, bottom: 400, left: 10, right: 380, width: 370, height: 340 };
  const listWrap = makeNode({ rect: { top: -120, bottom: 780, left: 15, right: 375, width: 360, height: 900 }, dataset: { listFoldContainer: "" } });
  const li = makeNode({ tagName: "LI", rect: { top: 360, bottom: 400, left: 15, right: 375, width: 360, height: 40 }, dataset: { listFoldSticky: "" }, parent: listWrap });
  li._matches = (sel) => sel.includes("data-list-fold-sticky");
  const btn = makeNode({ tagName: "BUTTON", rect: { top: 360, bottom: 400, left: 15, right: 375, width: 360, height: 40 }, parent: li });
  btn._matches = (sel) => sel.includes("data-list-fold-toggle");

  const scroller = makeNode({ rect: popoverRect, children: [li, btn] });
  listWrap.parentElement = scroller;

  // Explicit minScrollerHeight=500 skips 340px popover; default (180) enables sticky on tall screens.
  api.syncSticky(scroller, { minScrollerHeight: 500 });
  assert.equal(li.classList.contains("is-stuck"), false);

  api.syncSticky(scroller);
  assert.equal(li.classList.contains("is-sticky"), true);
  assert.equal(li.classList.contains("is-stuck"), true);
  assert.equal(btn.classList.contains("is-sticky"), false);

  // Landscape phone (innerHeight <= 500) still disables sticky even with default minScrollerHeight.
  win.innerHeight = 390;
  win.visualViewport = { height: 390 };
  api.syncSticky(scroller);
  assert.equal(li.classList.contains("is-sticky"), false);
  assert.equal(li.classList.contains("is-stuck"), false);
});

test("alignCollapsedToggle brings offscreen collapsed toggle back into safe viewport", () => {
  const { api } = loadListFold();
  const scroller = makeNode({ rect: { top: 100, bottom: 800, left: 0, right: 390, width: 390, height: 700 } });
  scroller.scrollTop = 900;
  const toggle = makeNode({ tagName: "BUTTON", rect: { top: -220, bottom: -176, left: 16, right: 374, width: 358, height: 44 }, parent: scroller });

  api.alignCollapsedToggle(scroller, toggle, 720, { topInset: 40, focus: true });
  // safeTop = 100 + 40 + 16 = 156, safeBottom = 784, desiredTop = min(740, 720) = 720
  // delta = -220 - 720 = -940 -> scrollTop clamped to 0
  assert.equal(scroller.scrollTop, 0);
  assert.equal(toggle.focused, true);
});

test("captureScrollAnchor and applyScrollAnchor ignore a single reordered row via median delta", () => {
  const { api } = loadListFold();
  const r1 = makeNode({ rect: { top: 120, bottom: 180, height: 60 }, dataset: { listFoldAnchor: "a" } });
  const r2 = makeNode({ rect: { top: 180, bottom: 240, height: 60 }, dataset: { listFoldAnchor: "b" } });
  const r3 = makeNode({ rect: { top: 240, bottom: 300, height: 60 }, dataset: { listFoldAnchor: "c" } });
  const r4 = makeNode({ rect: { top: 300, bottom: 360, height: 60 }, dataset: { listFoldAnchor: "d" } });
  for (const r of [r1, r2, r3, r4]) {
    r._matches = () => true;
    r._sel = `[data-list-fold-anchor="${r.dataset.listFoldAnchor}"]`;
  }
  const scroller = makeNode({ rect: { top: 0, bottom: 800, height: 800 }, children: [r1, r2, r3, r4] });
  scroller.scrollTop = 500;

  const anchor = api.captureScrollAnchor(scroller);
  assert.equal(anchor.anchors.length, 4);

  // Top row r1 moves far above (-450px); r2, r3, r4 stay in place (delta 0).
  r1.getBoundingClientRect = () => ({ top: -330, bottom: -270, height: 60 });
  api.applyScrollAnchor(scroller, anchor, 500);
  assert.equal(scroller.scrollTop, 500);
});

test("findScroller returns element itself when it is already a scroll container", () => {
  const styles = new Map();
  const { api } = loadListFold({
    getComputedStyle: (node) => styles.get(node) || { overflowY: "visible" },
  });
  const chat = makeNode({ rect: { top: 0, bottom: 800, height: 800 } });
  const thread = makeNode({ rect: { top: 0, bottom: 720, height: 720 }, parent: chat });
  const btn = makeNode({ tagName: "BUTTON", rect: { top: 400, bottom: 435, height: 35 }, parent: thread });
  styles.set(chat, { overflowY: "hidden" });
  styles.set(thread, { overflowY: "auto" });
  styles.set(btn, { overflowY: "visible" });

  assert.equal(api.findScroller(thread), thread, "passing #thread directly must match #thread itself");
  assert.equal(api.findScroller(btn), thread, "passing a child button must walk up to #thread");
});

test("attach shares a single global resize listener and cleans up detached or explicitly detached scrollers", () => {
  const { api, win } = loadListFold({ innerHeight: 900 });
  const host = makeNode({ rect: { top: 0, bottom: 900, height: 900 } });
  const detachedScrollers = [];
  let detachedReads = 0;

  for (let round = 0; round < 5; round++) {
    api.detachInside(host);
    const scroller = makeNode({ rect: { top: 0, bottom: 800, height: 800 }, parent: host });
    const baseRect = scroller.getBoundingClientRect;
    scroller.getBoundingClientRect = () => {
      if (!scroller.isConnected) detachedReads++;
      return baseRect();
    };
    api.attach(scroller);
    assert.equal(win.resizeListenerCount(), 1, `round ${round}: window resize listener count stays 1`);
    assert.equal(win.vvResizeListenerCount(), 1, `round ${round}: visualViewport resize listener count stays 1`);
    if (round < 4) {
      scroller.isConnected = false;
      detachedScrollers.push(scroller);
    }
  }

  // Also test automatic pruning when a scroller is disconnected without explicit detachInside.
  const leaked = makeNode({ rect: { top: 0, bottom: 800, height: 800 } });
  leaked.getBoundingClientRect = () => {
    if (!leaked.isConnected) detachedReads++;
    return { top: 0, bottom: 800, height: 800 };
  };
  api.attach(leaked);
  leaked.isConnected = false;
  win.dispatchResize();
  assert.equal(detachedReads, 0, "global resize must never read detached scrollers");
  assert.equal(win.resizeListenerCount(), 1);

  api.detachInside(host);
  assert.equal(win.resizeListenerCount(), 0, "releasing the last scroller removes the window resize listener");
  assert.equal(win.vvResizeListenerCount(), 0, "releasing the last scroller removes the visualViewport resize listener");
});

test("syncSticky marks data-list-fold-stuck and lifts adjacent session-jump-anchor only while stuck", () => {
  const { api } = loadListFold({ innerHeight: 900 });
  const makeStyle = () => {
    const props = new Map();
    return {
      setProperty: (k, v) => props.set(k, v),
      removeProperty: (k) => props.delete(k),
      getPropertyValue: (k) => props.get(k) || "",
    };
  };
  const anchor = {
    classList: makeClassList(["session-jump-anchor"]),
    style: makeStyle(),
  };
  const container = makeNode({ rect: { top: -300, bottom: 1400, left: 0, right: 390, width: 390, height: 1700 }, dataset: { listFoldContainer: "" } });
  const btn = makeNode({ tagName: "BUTTON", rect: { top: 611, bottom: 646, left: 0, right: 390, width: 390, height: 35 }, parent: container });
  btn._matches = () => true;
  const scroller = makeNode({ rect: { top: 96, bottom: 646, left: 0, right: 390, width: 390, height: 550 }, children: [btn] });
  scroller.style = makeStyle();
  scroller.nextElementSibling = anchor;
  container.parentElement = scroller;

  api.syncSticky(scroller);
  assert.equal(scroller.dataset.listFoldStuck, "1");
  assert.equal(scroller.style.getPropertyValue("--list-fold-stuck-h"), "35px");
  assert.equal(anchor.style.getPropertyValue("--list-fold-stuck-h"), "35px");

  // Scroll to bottom so container bottom fits inside scroller -> no longer stuck.
  container.getBoundingClientRect = () => ({ top: -1054, bottom: 646, left: 0, right: 390, width: 390, height: 1700 });
  api.syncSticky(scroller);
  assert.equal(scroller.dataset.listFoldStuck, undefined);
  assert.equal(scroller.style.getPropertyValue("--list-fold-stuck-h"), "");
  assert.equal(anchor.style.getPropertyValue("--list-fold-stuck-h"), "");
});
