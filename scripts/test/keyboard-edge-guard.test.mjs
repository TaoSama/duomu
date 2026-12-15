import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const src = readFileSync(new URL("../../web/app.js", import.meta.url), "utf8");
const startMarker = "  const KB_EDGE_LOCK_PX = 8;";
const callMarker = "  installKeyboardEdgeGuard();";
const start = src.indexOf(startMarker);
const call = src.indexOf(callMarker, start);
assert.ok(start >= 0 && call > start, "keyboard edge guard section must exist");
const guardSlice = src.slice(start, call + callMarker.length);

function makeEl({
  overflowY = "auto", scrollTop = 0, scrollHeight = 1000, clientHeight = 400,
  inDuomu = false, parentElement = null,
} = {}) {
  const listeners = {};
  return {
    scrollTop, scrollHeight, clientHeight, parentElement,
    _overflowY: overflowY,
    closest: (selector) => (selector === "#v-duomu" && inDuomu ? {} : null),
    addEventListener(type, fn, options) { listeners[type] = { fn, options }; },
    listeners,
  };
}

function loadGuard(roots, { kbOpen = false, styles = {} } = {}) {
  let open = kbOpen;
  const selectors = [];
  const documentEl = { classList: { contains: (cls) => cls === "kb-open" && open } };
  const sandbox = {
    console,
    document: { documentElement: documentEl },
    shared: { $$: (selector) => { selectors.push(selector); return roots; } },
    getComputedStyle: (el) => ({ overflowY: styles[el] ?? el._overflowY }),
  };
  vm.runInNewContext(guardSlice, sandbox);
  return {
    selectors,
    setKbOpen(value) { open = value; },
    touch(root, points, { cancelable = true } = {}) {
      const startPoint = points[0];
      root.listeners.touchstart.fn({ touches: [{ clientX: startPoint.x, clientY: startPoint.y }] });
      let prevented = false;
      for (const p of points.slice(1)) {
        root.listeners.touchmove.fn({
          touches: [{ clientX: p.x, clientY: p.y }],
          cancelable,
          preventDefault() { prevented = true; },
        });
      }
      return prevented;
    },
  };
}

const topDrag = [{ x: 100, y: 500 }, { x: 100, y: 524 }];   // finger down -> toward top
const bottomDrag = [{ x: 100, y: 500 }, { x: 100, y: 476 }]; // finger up -> toward bottom

test("guard registers non-passive touchmove and passive touchstart", () => {
  const el = makeEl();
  loadGuard([el]);
  assert.equal(el.listeners.touchstart.options.passive, true);
  assert.equal(el.listeners.touchmove.options.passive, false);
});

test("does not block over-edge drag while the keyboard is closed", () => {
  const el = makeEl({ scrollTop: 0 });
  const guard = loadGuard([el], { kbOpen: false });
  assert.equal(guard.touch(el, topDrag), false);
});

test("blocks a top-edge drag outward while the keyboard is open", () => {
  const el = makeEl({ scrollTop: 0 });
  const guard = loadGuard([el], { kbOpen: true });
  assert.equal(guard.touch(el, topDrag), true);
});

test("blocks a bottom-edge drag outward while the keyboard is open", () => {
  const el = makeEl({ scrollTop: 600 }); // scrollHeight - clientHeight = 600
  const guard = loadGuard([el], { kbOpen: true });
  assert.equal(guard.touch(el, bottomDrag), true);
});

test("leaves scrolling alone inside the range", () => {
  const atTop = makeEl({ scrollTop: 120 });
  const guardTop = loadGuard([atTop], { kbOpen: true });
  assert.equal(guardTop.touch(atTop, topDrag), false);

  const atBottom = makeEl({ scrollTop: 300 });
  const guardBottom = loadGuard([atBottom], { kbOpen: true });
  assert.equal(guardBottom.touch(atBottom, bottomDrag), false);
});

test("re-checks the keyboard class on every gesture", () => {
  const el = makeEl({ scrollTop: 0 });
  const guard = loadGuard([el], { kbOpen: false });
  assert.equal(guard.touch(el, topDrag), false);
  guard.setKbOpen(true);
  assert.equal(guard.touch(el, topDrag), true);
});

test("horizontal and sub-threshold gestures are not blocked", () => {
  const el = makeEl({ scrollTop: 0 });
  const guard = loadGuard([el], { kbOpen: true });
  assert.equal(guard.touch(el, [{ x: 100, y: 500 }, { x: 132, y: 502 }]), false);
  assert.equal(guard.touch(el, [{ x: 100, y: 500 }, { x: 100, y: 505 }]), false);
});

test("multi-touch and non-cancelable moves are safe", () => {
  const el = makeEl({ scrollTop: 0 });
  const guard = loadGuard([el], { kbOpen: true });
  el.listeners.touchstart.fn({ touches: [{}, {}] });
  let prevented = false;
  el.listeners.touchmove.fn({ touches: [{ clientX: 100, clientY: 520 }], cancelable: true, preventDefault() { prevented = true; } });
  assert.equal(prevented, false);

  const single = makeEl({ scrollTop: 0 });
  const g2 = loadGuard([single], { kbOpen: true });
  assert.equal(g2.touch(single, topDrag, { cancelable: false }), false);
});

test("a nested scroller that can still move keeps the gesture unblocked", () => {
  const inner = makeEl({ overflowY: "auto", scrollTop: 50, scrollHeight: 800, clientHeight: 300 });
  const root = makeEl({ overflowY: "auto", scrollTop: 0, parentElement: null });
  inner.parentElement = root;
  const guard = loadGuard([root], { kbOpen: true });
  // Target is the inner scroller; the root handler walks the chain.
  const startPoint = topDrag[0];
  root.listeners.touchstart.fn({ touches: [{ clientX: startPoint.x, clientY: startPoint.y }] });
  let prevented = false;
  root.listeners.touchmove.fn({
    target: inner, touches: [{ clientX: topDrag[1].x, clientY: topDrag[1].y }],
    cancelable: true, preventDefault() { prevented = true; },
  });
  assert.equal(prevented, false);
});

test("chaining to an outer scroller that can still move is preserved", () => {
  const inner = makeEl({ overflowY: "auto", scrollTop: 0, scrollHeight: 800, clientHeight: 300 });
  const root = makeEl({ overflowY: "auto", scrollTop: 200 });
  inner.parentElement = root;
  const guard = loadGuard([root], { kbOpen: true });
  root.listeners.touchstart.fn({ touches: [{ clientX: 100, clientY: 500 }] });
  let prevented = false;
  root.listeners.touchmove.fn({
    target: inner, touches: [{ clientX: 100, clientY: 524 }],
    cancelable: true, preventDefault() { prevented = true; },
  });
  assert.equal(prevented, false);
});

test("blocks only when the whole scroll chain is exhausted", () => {
  const inner = makeEl({ overflowY: "auto", scrollTop: 0 });
  const root = makeEl({ overflowY: "auto", scrollTop: 0 });
  inner.parentElement = root;
  const guard = loadGuard([root], { kbOpen: true });
  root.listeners.touchstart.fn({ touches: [{ clientX: 100, clientY: 500 }] });
  let prevented = false;
  root.listeners.touchmove.fn({
    target: inner, touches: [{ clientX: 100, clientY: 524 }],
    cancelable: true, preventDefault() { prevented = true; },
  });
  assert.equal(prevented, true);
});

test("non-scrollable viewers do not block touches", () => {
  const viewer = makeEl({ overflowY: "visible" });
  const guard = loadGuard([viewer], { kbOpen: true });
  assert.equal(guard.touch(viewer, topDrag), false);
});

test("the main Duomu viewer inside #v-duomu is excluded from the guard", () => {
  const duomuViewer = makeEl({ inDuomu: true });
  const other = makeEl({ scrollTop: 0 });
  loadGuard([duomuViewer, other], { kbOpen: true });
  assert.equal(duomuViewer.listeners.touchmove, undefined);
  assert.ok(other.listeners.touchmove);
});

test("the root selector keeps .viewer, #log and #screen", () => {
  const guard = loadGuard([makeEl()]);
  assert.equal(guard.selectors.length, 1);
  assert.match(guard.selectors[0], /\.viewer/);
  assert.match(guard.selectors[0], /#log/);
  assert.match(guard.selectors[0], /#screen/);
});

test("a Text node target (nodeType 3) is skipped without throwing and the parent chain still blocks", () => {
  const root = makeEl({ scrollTop: 0 });
  const textTarget = { nodeType: 3, parentElement: root };
  const guard = loadGuard([root], { kbOpen: true });
  root.listeners.touchstart.fn({ touches: [{ clientX: 100, clientY: 500 }] });
  let prevented = false;
  assert.doesNotThrow(() => {
    root.listeners.touchmove.fn({
      target: textTarget, touches: [{ clientX: 100, clientY: 524 }],
      cancelable: true, preventDefault() { prevented = true; },
    });
  });
  assert.equal(prevented, true, "the walk continues from the Text node to its exhausted element parent");
});

test("a Text node target does not block when an ancestor scroller can still move", () => {
  const inner = makeEl({ overflowY: "auto", scrollTop: 50, scrollHeight: 800, clientHeight: 300 });
  const root = makeEl({ overflowY: "auto", scrollTop: 0 });
  inner.parentElement = root;
  const textTarget = { nodeType: 3, parentElement: inner };
  const guard = loadGuard([root], { kbOpen: true });
  root.listeners.touchstart.fn({ touches: [{ clientX: 100, clientY: 500 }] });
  let prevented = false;
  assert.doesNotThrow(() => {
    root.listeners.touchmove.fn({
      target: textTarget, touches: [{ clientX: 100, clientY: 524 }],
      cancelable: true, preventDefault() { prevented = true; },
    });
  });
  assert.equal(prevented, false, "the movable element parent keeps the gesture unblocked");
});

test("a non-element target without nodeType does not throw either", () => {
  const root = makeEl({ scrollTop: 0 });
  const guard = loadGuard([root], { kbOpen: true });
  root.listeners.touchstart.fn({ touches: [{ clientX: 100, clientY: 500 }] });
  assert.doesNotThrow(() => {
    root.listeners.touchmove.fn({
      target: null, touches: [{ clientX: 100, clientY: 524 }],
      cancelable: true, preventDefault() {},
    });
  });
});
