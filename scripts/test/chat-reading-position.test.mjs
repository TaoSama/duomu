// Reading position state machine: long-reply reveal, progressive read cursor,
// send-preserved unread with the unread-return stage, and async anchor guard.
// node --test scripts/test/chat-reading-position.test.mjs
import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();
const unreadSource = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
const scrollSource = readFileSync(new URL("../../web/app-main-chat-scroll.js", import.meta.url), "utf8");

function section(first, last) {
  const start = app.indexOf(first);
  const end = app.indexOf(last, start + first.length);
  assert.ok(start >= 0 && end > start, `missing section: ${first}`);
  return app.slice(start, end);
}
function baseCtx(values = {}) {
  return vm.createContext({ window: {}, crypto: globalThis.crypto, AbortSignal, ...values });
}
// VM objects carry a different realm prototype; compare by plain structure.
const plain = (v) => JSON.parse(JSON.stringify(v));
function runUnread(ctx, code) {
  vm.runInContext(unreadSource, ctx);
  return vm.runInContext(code, ctx);
}
const talk = (id, role = "collie") => ({ id, role, text: id });
const i18nStub = {
  t(key, vars = {}) {
    const zh = {
      "collie.jumpUnreadReturn": "回到未读（{n} 条）",
      "collie.jumpUnread": "跳到未读起点",
      "collie.jumpReturn": "返回上次阅读位置",
      "collie.jumpLatest": "跳到最新消息",
      "collie.jumpUnreadAria": "{label}，{n} 条未读",
    };
    return (zh[key] || key).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "");
  },
};

test("waterline counts remaining unread from the local cursor and advances one row at a time", () => {
  const ctx = baseCtx();
  const r = runUnread(ctx, `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e14", unread: 4 });
    r;
  `);
  const entries = [talk("e11", "user"), talk("e12"), talk("e13", "user"), talk("e14")];
  assert.deepEqual(plain(r.waterline(entries)), { firstUnread: "e11", unread: 4 });
  assert.equal(r.advanceTo("e12"), true);
  assert.deepEqual(plain(r.waterline(entries)), { firstUnread: "e13", unread: 2 });
  assert.equal(r.pending, "e12");
  // The cursor only moves forward, never past the latest entry.
  assert.equal(r.advanceTo("e11"), false);
  assert.equal(r.advanceTo("e99"), false);
  assert.equal(r.advanceTo("e14"), true);
  assert.equal(r.unread, 0);
  assert.deepEqual(plain(r.waterline(entries)), { firstUnread: "", unread: 0 });
});

test("waterline only counts locally when the window covers the full unread range", () => {
  const ctx = baseCtx();
  const r = runUnread(ctx, `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e40", unread: 12 });
    r.advanceTo("e12"); r;
  `);
  // A complete window spanning the cursor and the latest entry counts precisely.
  assert.deepEqual(plain(r.waterline([talk("e12"), talk("e13"), talk("e38"), talk("e39"), talk("e40")])),
    { firstUnread: "e13", unread: 4 });
  // A truncated tail window (no row at/below the cursor) must not undercount.
  assert.deepEqual(plain(r.waterline([talk("e38"), talk("e39"), talk("e40")])),
    { firstUnread: "e11", unread: 12 });
  // A history slice that never reaches the latest entry also falls back.
  assert.deepEqual(plain(r.waterline([talk("e12"), talk("e13"), talk("e14")])),
    { firstUnread: "e11", unread: 12 });
  // An empty window cannot recompute, so the server snapshot stays authoritative.
  assert.deepEqual(plain(r.waterline([])), { firstUnread: "e11", unread: 12 });

  // r1 regression: a truncated live window holding only the newest 80 of 120
  // unread rows must not undercount to 80 or move the first unread to e51.
  const truncated = runUnread(baseCtx(), `
    const t = window.duomuChatUnread.create();
    t.receive({ id: "e10", first_unread: "e11", latest: "e130", unread: 120 });
    t.advanceTo("e10"); t;
  `);
  const tail80 = Array.from({ length: 80 }, (_, i) => talk("e" + (51 + i)));
  assert.deepEqual(plain(truncated.waterline(tail80)), { firstUnread: "e11", unread: 120 });
  // A history slice (e1..e20) while latest is e100 also keeps the snapshot.
  const historySlice = Array.from({ length: 20 }, (_, i) => talk("e" + (1 + i)));
  const sliced = runUnread(baseCtx(), `
    const h = window.duomuChatUnread.create();
    h.receive({ id: "e10", first_unread: "e11", latest: "e100", unread: 90 });
    h.advanceTo("e12"); h;
  `);
  assert.deepEqual(plain(sliced.waterline(historySlice)), { firstUnread: "e11", unread: 90 });

  // Before any local advance past the server cursor, scrolling over an
  // already-read row is rejected and the snapshot stays authoritative.
  const fresh = runUnread(baseCtx(), `
    const q = window.duomuChatUnread.create();
    q.receive({ id: "e20", first_unread: "e21", latest: "e40", unread: 20 });
    q;
  `);
  assert.equal(fresh.advanceTo("e19"), false);
  assert.deepEqual(plain(fresh.waterline([talk("e19"), talk("e20"), talk("e21"), talk("e40")])),
    { firstUnread: "e21", unread: 20 });

  // A fresh snapshot with zero unread must never count the whole rendered
  // window as unread just because the local cursor has not advanced yet.
  const caught = runUnread(baseCtx(), `
    const c = window.duomuChatUnread.create();
    c.receive({ id: "e40", first_unread: "", latest: "e40", unread: 0 });
    c;
  `);
  assert.deepEqual(plain(caught.waterline([talk("e38"), talk("e39", "user"), talk("e40")])),
    { firstUnread: "", unread: 0 });
});

test("a server cursor advanced in another tab lifts the local cursor floor", () => {
  const ctx = baseCtx();
  const r = runUnread(ctx, `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e20", unread: 10 });
    r.advanceTo("e12");
    r;
  `);
  // Another tab persists e15; the stale local cursor e12 must be lifted.
  r.receive({ id: "e15", first_unread: "e16", latest: "e20", unread: 5 });
  // The window now covers e15..e20, so five unread rows remain.
  assert.deepEqual(plain(r.waterline([talk("e15"), talk("e16"), talk("e17"), talk("e18"), talk("e19"), talk("e20")])),
    { firstUnread: "e16", unread: 5 });
  // Advancing to a row at or below the new server cursor is rejected.
  assert.equal(r.advanceTo("e14"), false);
  assert.equal(r.advanceTo("e15"), false);
});

test("held skipped unread blocks seeLatest, drives unread-return, and releases on reach or zero unread", () => {
  const ctx = baseCtx();
  const r = runUnread(ctx, `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e14", unread: 4 });
    r;
  `);
  r.holdSkipped("e11", "e11");
  assert.equal(r.stage(), "unread-return");
  assert.deepEqual(plain(r.skippedUnread), { anchorId: "e11", unreadFirstId: "e11" });
  // A send scrolls to the bottom, but the protected watermark must not clear.
  assert.equal(r.seeLatest(), false);
  assert.equal(r.unread, 4);
  assert.equal(r.follow({ id: "e14", latest: "e14" }, true), false);
  r.clearSkipped();
  assert.equal(r.stage(), "unread");
  assert.equal(r.seeLatest(), true);
  assert.equal(r.unread, 0);

  // A fresh server snapshot with no unread releases the hold by itself.
  const r2 = runUnread(ctx, `
    const q = window.duomuChatUnread.create();
    q.receive({ id: "e10", first_unread: "e11", latest: "e14", unread: 4 });
    q;
  `);
  r2.holdSkipped("e11");
  r2.receive({ id: "e14", first_unread: "", latest: "e14", unread: 0 });
  assert.equal(r2.skippedUnread, null);
});

test("jump button caps the unread-return count at 99+ and shows the pill stage", () => {
  let stage = "unread-return";
  let unreadCount = 142;
  const labels = {};
  const button = { dataset: {}, hidden: false,
    classList: { toggle() {}, add() {}, remove() {} },
    setAttribute(k, v) { labels[k] = v; }, getAttribute: (k) => labels[k], title: "" };
  const badge = { hidden: false, textContent: "" };
  const text = { hidden: true, textContent: "" };
  const sc = { scrollHeight: 3000, clientHeight: 500, scrollTop: 2400,
    getBoundingClientRect: () => ({ top: 0 }) };
  const ctx = baseCtx({
    $: (sel) => ({ "#super-jump": button, "#super-thread": { parentElement: sc },
      "#super-unread-count": badge, "#super-jump-label": text })[sel],
    view: "collie", pendingOpen: false, SUPER_JUMP_DIST: 160,
    superRead: {
      stage: () => stage,
      get unread() { return unreadCount; },
      waterline: () => ({ firstUnread: "e11", unread: unreadCount }),
      get skippedUnread() { return stage === "unread-return" ? { unreadFirstId: "e11" } : null; },
    },
    chatEntries: () => [],
    superJumpBack: null, superJumping: null, optCompose: undefined,
    superJumpBackTop: () => null,
    duomuAnchorElement: () => null, duomuAnchorTop: () => null, readingHistory: false,
    superAtBottom: () => false, DuomuI18n: i18nStub, performance,
  });
  vm.runInContext(`
    ${section("  function superJumpStage(", "  function superAtBottom(")}
    ${section("  function updateSuperJump() {", "  function superAtBottom(")}
    updateSuperJump();
  `, ctx);
  assert.equal(button.dataset.stage, "unread-return");
  assert.equal(text.hidden, false);
  assert.equal(text.textContent, "回到未读（99+ 条）");
  assert.equal(badge.hidden, true);
  assert.match(labels["aria-label"], /142 条未读/);

  stage = "unread"; unreadCount = 3;
  vm.runInContext("updateSuperJump();", ctx);
  assert.equal(button.dataset.stage, "unread");
  assert.equal(text.hidden, true);
  assert.equal(badge.hidden, false);
  assert.equal(badge.textContent, "3");
});

test("sending while off-bottom with unread holds the waterline instead of clearing it", async () => {
  const held = [];
  const sc = { clientHeight: 600, scrollHeight: 2000, scrollTop: 400,
    getBoundingClientRect: () => ({ top: 0 }) };
  const superRead = runUnread(baseCtx(), `
    const r = window.duomuChatUnread.create();
    r.receive({ id: "e10", first_unread: "e11", latest: "e14", unread: 4 });
    r;
  `);
  const realHold = superRead.holdSkipped.bind(superRead);
  superRead.holdSkipped = (a, b) => { held.push([a, b]); realHold(a, b); };
  const locals = {
    view: "collie",
    viewScroller: () => sc,
    superAtBottom: () => false,
    rememberSuperJumpBack() {},
    jumpSeq: 0, readPlacement: 0, flashEntry: { id: "", until: 0 },
    pendingSays: [], activeDuomuRestore: null,
    duomuAnchorGuard: { arm() {}, disarm() {} },
    superRead,
    chatEntries: () => [talk("e11", "user"), talk("e12"), talk("e13", "user"), talk("e14")],
    renderSide() {}, renderSuper() {},
    // Mirrors the production guard: seeLatest() is blocked while unread is held.
    markSuperRead() { if (superRead.seeLatest()) throw new Error("unread must survive the send"); },
    targetNow: () => ({}), target: {}, modelNow: () => ({}),
    superTyping: null, AbortSignal, crypto: globalThis.crypto,
    api: async () => ({ entry: "e15" }),
    performance,
  };
  const ctx = baseCtx(locals);
  const sendSuper = vm.runInContext(`
    ${section("  async function submitSuperSay(", "  let optWrite = null;")}
    sendSuper;
  `, ctx);
  const mine = await sendSuper("先记一下这个", null, "先记一下这个");
  assert.deepEqual(plain(held), [["e11", "e11"]]);
  assert.equal(superRead.unread, 4);
  assert.equal(superRead.stage(), "unread-return");
  assert.equal(mine.receipt.state, "queued");
});

function createScrollHarness() {
  let now = 1000;
  const winListeners = new Map();
  const scListeners = new Map();
  const timers = new Map();
  let timerSeq = 0;
  const rafQueue = [];
  let rafSeq = 0;
  const msgs = new Map();

  const sc = {
    scrollTop: 1600,
    scrollHeight: 2400,
    clientHeight: 800,
    addEventListener(type, fn) {
      if (!scListeners.has(type)) scListeners.set(type, new Set());
      scListeners.get(type).add(fn);
    },
    dispatch(type, ev = {}) {
      scListeners.get(type)?.forEach((fn) => fn(ev));
    },
    getBoundingClientRect: () => ({ top: 60, bottom: 60 + sc.clientHeight }),
    scrollTo() {},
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
  let exportsObj;
  const ctx = vm.createContext({
    shared,
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        exportsObj = g.next().value;
        g.next();
      },
    },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    requestAnimationFrame(fn) {
      rafQueue.push(fn);
      return ++rafSeq;
    },
    cancelAnimationFrame() {},
    setTimeout(fn, delay = 0) {
      const id = ++timerSeq;
      timers.set(id, { fn, fireAt: now + delay });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    performance: { now: () => now },
    ResizeObserver: class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    console,
  });
  vm.runInContext(scrollSource, ctx);

  return {
    ctrl: exportsObj.mainChatScroll,
    sc,
    msgs,
    advance(ms) {
      now += ms;
      for (const [id, entry] of [...timers]) {
        if (entry.fireAt <= now) {
          timers.delete(id);
          entry.fn();
        }
      }
    },
    dispatchResize() { winListeners.get("resize")?.forEach((fn) => fn()); },
    flushRAF() {
      for (let i = 0; i < 4 && rafQueue.length; i++) {
        const q = rafQueue.splice(0);
        for (const fn of q) fn();
      }
    },
    flushIdle() {
      for (const [id, entry] of [...timers]) {
        timers.delete(id);
        entry.fn();
      }
    },
    addMsg(id, top, height = 80) {
      const state = { top, height };
      const el = {
        dataset: { id },
        isConnected: true,
        getBoundingClientRect: () => ({ top: state.top, bottom: state.top + state.height, height: state.height }),
        setTop(nextTop) { state.top = nextTop; },
      };
      msgs.set(id, el);
      return el;
    },
  };
}

test("unfolding and folding while at bottom keeps following bottom, while user input during settle resumes normal tracking", () => {
  const h = createScrollHarness();
  const frames = [];
  h.ctrl.start();
  h.ctrl.addFrameListener((programmatic) => frames.push(programmatic));
  h.ctrl.handleRender({ followBottom: true });
  assert.equal(h.ctrl.mode, "following-bottom");
  assert.equal(h.sc.scrollHeight - h.sc.scrollTop - h.sc.clientHeight, 0);

  // Four fold/unfold transitions between 680x800 and 412x960 where the browser
  // moves or clamps scrollTop by ~485–518px and dispatches a layout scroll.
  const transitions = [
    { clientHeight: 960, scrollHeight: 3045, browserTop: 1600 },
    { clientHeight: 800, scrollHeight: 2400, browserTop: 1082 },
    { clientHeight: 960, scrollHeight: 3045, browserTop: 1600 },
    { clientHeight: 800, scrollHeight: 2400, browserTop: 1082 },
  ];
  for (const step of transitions) {
    h.advance(500);
    h.sc.clientHeight = step.clientHeight;
    h.sc.scrollHeight = step.scrollHeight;
    h.sc.scrollTop = step.browserTop;
    h.dispatchResize();
    h.advance(40);
    h.sc.dispatch("scroll");
    assert.equal(frames.at(-1), true, "layout scroll within resize settle window must be programmatic");
    h.flushRAF();
    h.flushIdle();
    assert.equal(h.ctrl.mode, "following-bottom");
    assert.equal(h.sc.scrollHeight - h.sc.scrollTop - h.sc.clientHeight, 0);
  }

  // Real user input inside the 450ms settle window immediately cancels the
  // resize suppression so upward reading is not fought.
  h.advance(500);
  h.dispatchResize();
  h.advance(50);
  h.addMsg("e10", 120);
  h.sc.dispatch("touchstart");
  h.sc.scrollTop = 700;
  h.sc.dispatch("scroll");
  assert.equal(frames.at(-1), false, "user touch must immediately clear resize settle window");
  h.flushIdle();
  assert.equal(h.ctrl.mode, "reading-anchored");
  assert.equal(h.sc.scrollTop, 700);
});

test("folding after scrolling up preserves the reading anchor instead of pulling back to bottom", () => {
  const h = createScrollHarness();
  const anchorMsg = h.addMsg("e12", 120);
  h.ctrl.start();
  h.ctrl.handleRender({ followBottom: true });
  assert.equal(h.ctrl.mode, "following-bottom");

  // Reader scrolls up 900px and settles on e12.
  h.sc.dispatch("wheel");
  h.sc.scrollTop = 700;
  h.sc.dispatch("scroll");
  h.flushIdle();
  assert.equal(h.ctrl.mode, "reading-anchored");
  assert.equal(h.sc.scrollTop, 700);

  // Folding narrows the viewport and reflows content above e12 by +140px.
  h.advance(500);
  h.sc.clientHeight = 960;
  h.sc.scrollHeight = 3100;
  anchorMsg.setTop(260);
  h.dispatchResize();
  h.flushRAF();
  h.flushIdle();

  assert.equal(h.ctrl.mode, "reading-anchored");
  assert.equal(h.sc.scrollTop, 840);
  assert.equal(h.sc.scrollHeight - h.sc.scrollTop - h.sc.clientHeight, 1300);
});

test("resize during touch momentum scroll does not suppress momentum or pull reading position back on new content", () => {
  const h = createScrollHarness();
  const frames = [];
  const e10 = h.addMsg("e10", -400);
  const e11 = h.addMsg("e11", -150);
  const e12 = h.addMsg("e12", 120);
  h.ctrl.start();
  h.ctrl.addFrameListener((programmatic) => frames.push(programmatic));
  h.ctrl.handleRender({ followBottom: true });
  assert.equal(h.ctrl.mode, "following-bottom");

  // User flicks upward and releases finger while momentum is still running.
  h.sc.dispatch("touchstart");
  h.sc.dispatch("touchmove");
  h.sc.scrollTop = 1200;
  h.sc.dispatch("scroll");
  h.sc.dispatch("pointerup");

  // Viewport resizes (fold or keyboard open) mid-momentum before idle fires.
  h.advance(50);
  h.sc.clientHeight = 520;
  h.dispatchResize();

  // Momentum continues within the 450ms post-resize window: scroll events must
  // still count as user scrolling so the idle settle waits for the real stop.
  h.advance(80);
  h.sc.scrollTop = 900;
  e11.setTop(110);
  e12.setTop(410);
  h.sc.dispatch("scroll");
  assert.equal(frames.at(-1), false, "momentum scroll after mid-gesture resize must stay non-programmatic");

  h.advance(80);
  h.sc.scrollTop = 700;
  e10.setTop(100);
  e11.setTop(310);
  e12.setTop(610);
  h.sc.dispatch("scroll");
  assert.equal(frames.at(-1), false, "continuing momentum scroll must keep refreshing idle settle");

  // Momentum stops and idle fires after 200ms of rest, settling on e10 at 700.
  h.advance(240);
  assert.equal(h.ctrl.mode, "reading-anchored");
  assert.equal(h.sc.scrollTop, 700);

  // A new message appends at the bottom: reading position stays at 700.
  h.sc.scrollHeight += 220;
  h.ctrl.handleRender({ followBottom: false });
  h.flushRAF();
  assert.equal(h.ctrl.mode, "reading-anchored");
  assert.equal(h.sc.scrollTop, 700);
});
