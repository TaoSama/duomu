// When a parked phone tab catches up with its data, on a clock the test owns.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-tab-shell.js", import.meta.url), "utf8");

function fixture({ cost = 0 } = {}) {
  let now = 0, serial = 0;
  const timers = new Map(), listeners = new Map(), rounds = [];
  const view = () => ({ hidden: true, dataset: {}, querySelector: () => null });
  const nodes = { "#v-duomu": view(), "#v-more": view() };
  const later = (fn, ms = 0) => { timers.set(++serial, { fn, at: now + ms }); return serial; };
  const shared = { $: (selector) => nodes[selector], isMobile5Tab: () => true, taskAuthenticated: true, autoTab: "" };
  vm.runInNewContext(source, {
    duomuApp: { register(init) { const module = init(shared); const api = module.next().value; Object.defineProperty(shared, "tabShell", { get: () => api.tabShell }); module.next(); } },
    CSS: { supports: () => true }, performance: { now: () => now }, console,
    document: { hidden: false, addEventListener() {} },
    addEventListener: (type, fn) => listeners.set(type, fn),
    setTimeout: later, clearTimeout: (id) => timers.delete(id),
    requestAnimationFrame: (fn) => later(fn, 16),
    requestIdleCallback: (fn) => later(fn, 1), cancelIdleCallback: (id) => timers.delete(id),
  });
  const shell = shared.tabShell;
  shell.register("chat", { refresh({ parked }) { if (parked) { rounds.push(now); now += cost; } } });
  shell.register("more", {});
  async function advance(ms, input) {
    for (const end = now + ms; now < end;) {
      if (input) listeners.get("scroll")();
      const step = Math.min(end, now + 50);
      for (;;) {
        const [id, next] = [...timers].filter(([, t]) => t.at <= step).sort((a, b) => a[1].at - b[1].at)[0] || [];
        if (!id) break;
        timers.delete(id);
        now = Math.max(now, next.at);
        next.fn();
        for (let i = 0; i < 5; i++) await null;
      }
      now = Math.max(now, step);
    }
  }
  shell.enter("collie", "");
  shell.leave("collie", "");
  shell.enter("more", "");
  return { shell, rounds, advance, now: () => now };
}

test("a parked tab catches up after a quiet spell, longer when its last round was slow", async () => {
  for (const [cost, quiet] of [[0, 1000], [300, 6000]]) {
    const f = fixture({ cost });
    await f.advance(3000);
    f.shell.markStale("chat");
    await f.advance(5000);
    assert.equal(f.rounds.length, 1);
    await f.advance(10_000);
    await f.advance(100, true);
    f.shell.markStale("chat");
    await f.advance(quiet - 200);
    assert.equal(f.rounds.length, 1, `cost ${cost}: still waiting`);
    await f.advance(400);
    assert.equal(f.rounds.length, 2, `cost ${cost}: caught up`);
  }
});

test("constant scrolling or typing holds a parked tab back for 30 seconds at most", async () => {
  const f = fixture();
  await f.advance(3000, true);
  const changed = f.now();
  f.shell.markStale("chat");
  await f.advance(15_000, true);
  f.shell.markStale("chat");
  await f.advance(14_000, true);
  assert.equal(f.rounds.length, 0);
  await f.advance(1500, true);
  assert.equal(f.rounds.length, 1);
  assert.ok(f.rounds[0] - changed <= 30_100, `${f.rounds[0] - changed} ms`);
});

test("a change waiting to be drawn is handed to show() when the tab opens", () => {
  const f = fixture(), shown = [];
  f.shell.register("chat", { show: ({ stale }) => { shown.push(stale); } });
  f.shell.markStale("chat");
  f.shell.leave("more", "");
  assert.equal(f.shell.enter("collie", ""), true);
  f.shell.leave("collie", "");
  assert.equal(f.shell.enter("collie", ""), true);
  assert.deepEqual(shown, [true, false]);
});

test("a parked chat draws what it missed: in an older part too, and when no redraw was asked for", () => {
  const tabs = new Map(), calls = [];
  const shared = {
    $: () => null, esc: String, tabShell: { register: (id, methods) => tabs.set(id, methods) },
    superRead: { read: { latest: "e1" }, unread: 0 }, readingHistory: false, sup: {}, drawnSup: null,
    openSuperRead() { calls.push("open at the first unread"); }, renderSuper(opts) { calls.push(opts.preserve ? "redraw in place" : "redraw"); shared.drawnSup = shared.sup; },
  };
  vm.runInNewContext(readFileSync(new URL("../../web/app-mobile-5tab-views.js", import.meta.url), "utf8"), {
    duomuApp: { register(init) { const module = init(shared); module.next(); module.next(); } },
    document: { addEventListener() {} }, addEventListener() {}, globalThis: {}, window: {}, console,
  });
  const chat = tabs.get("chat"), back = (stale) => { calls.length = 0; chat.show({ stale }); return [...calls]; };
  shared.drawnSup = shared.sup;
  chat.hide();
  assert.deepEqual(back(false), [], "nothing changed, nothing drawn");
  assert.deepEqual(back(true), ["redraw in place"]);
  shared.sup = {};
  assert.deepEqual(back(false), ["redraw in place"], "drawn from an older snapshot, though never marked stale");
  shared.superRead = { read: { latest: "e2" }, unread: 1 };
  assert.deepEqual(back(true), ["open at the first unread"]);
  chat.hide();
  shared.superRead = { read: { latest: "e3" }, unread: 2 };
  shared.readingHistory = true;
  assert.deepEqual(back(true), ["redraw in place"], "the reader stays in the older part, with its cards up to date");
});

test("failed parked chat unread placement does not retry every 2 seconds in background, and retries once when entered", async () => {
  const f = fixture();
  let openCalls = 0, shouldFail = true;
  const viewsTabs = new Map();
  const viewShared = {
    $: () => null,
    esc: String,
    tabShell: {
      register: (id, methods) => { viewsTabs.set(id, methods); f.shell.register(id, methods); },
      isParked: (id) => f.shell.isParked(id),
      parkedStale: (...ids) => f.shell.parkedStale(...ids),
    },
    superRead: { read: { id: "e600", first_unread: "e601", latest: "e880", unread: 280 }, unread: 280, reopen() {} },
    readingHistory: false,
    sup: { id: "snap1" },
    drawnSup: null,
    openSuperRead: async () => { openCalls++; return shouldFail ? false : true; },
    renderSuper() { viewShared.drawnSup = viewShared.sup; },
    markSuperRead() {},
    prefetchTasks() {},
    syncRun() {},
    renderTarget() {},
  };
  viewShared.drawnSup = viewShared.sup;
  vm.runInNewContext(readFileSync(new URL("../../web/app-mobile-5tab-views.js", import.meta.url), "utf8"), {
    duomuApp: { register(init) { const module = init(viewShared); module.next(); module.next(); } },
    document: { addEventListener() {} }, addEventListener() {}, globalThis: {}, window: {}, console,
  });

  // Trigger one parked refresh while on "more" tab; openSuperRead fails.
  f.shell.markStale("chat");
  await f.advance(10_000);
  assert.equal(openCalls, 1, "parked chat must NOT keep retrying every 2s after unread load fails");

  // Entering chat tab retries once cleanly.
  shouldFail = false;
  f.shell.leave("more", "");
  f.shell.enter("collie", "");
  await f.advance(100);
  assert.equal(openCalls, 2, "switching to chat tab must retry unread placement once");
});
