import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeHarness({ leaders = [], pinned = [], apiHandler, omitLeaders = false } = {}) {
  const pendingTimers = [];
  let timerSeq = 0;
  let nowMs = 1_000_000;
  const apiCalls = [];
  const toggleCalls = [];
  const toasts = [];
  const store = new Map();
  const listeners = new Map();
  const sup = { pinned: clone(pinned) };
  if (!omitLeaders) sup.leaders = clone(leaders);
  const shared = {
    store: { get: (k, dflt) => (store.has(k) ? store.get(k) : dflt), set: (k, v) => store.set(k, v) },
    view: "collie",
    sup,
    api: async (url, opts) => {
      apiCalls.push({ url, body: opts?.body });
      if (apiHandler) return apiHandler(url, opts?.body);
      return { ok: true };
    },
    togglePin: (id, next) => { toggleCalls.push([id, next]); return Promise.resolve(); },
    activePinned: () => shared.sup.pinned,
    toast: (msg) => toasts.push(msg),
  };
  const ctx = {
    console,
    collieApp: {
      register(genFn) {
        const it = genFn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value));
        it.next();
      },
    },
    setTimeout: (fn) => { const id = ++timerSeq; pendingTimers.push({ id, fn }); return id; },
    clearTimeout: (id) => {
      const i = pendingTimers.findIndex((t) => t.id === id);
      if (i >= 0) pendingTimers.splice(i, 1);
    },
    document: {
      visibilityState: "visible",
      addEventListener: (ev, fn) => { listeners.set(ev, fn); },
    },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  class FakeDate extends Date {
    static now() { return nowMs; }
  }
  ctx.Date = FakeDate;
  const mod = { shared, ctx, apiCalls, toggleCalls, toasts, listeners,
    timerCount: () => pendingTimers.length,
    flushTimers: () => pendingTimers.splice(0).forEach((t) => t.fn()),
    advance: (ms) => { nowMs += ms; },
    setLeaders: (rows) => { shared.sup.leaders = clone(rows); },
    setPinned: (rows) => { shared.sup.pinned = clone(rows); },
  };
  vm.runInNewContext(readWeb("app-leader-pin.js"), ctx);
  return mod;
}

// vm-context objects live on another realm's Object.prototype, so normalize
// through JSON before structural comparison in the test realm.
const bodyOf = (call) => JSON.parse(JSON.stringify(call.body));

function clone(v) {
  return JSON.parse(JSON.stringify(v));
}

const run = (id, state, extra = {}) => ({ id, state, card: `card-${id}`, ...extra });
const autoPin = (id) => ({ id: `card-${id}`, auto: true });

test("first frame baselines existing runs without pinning anything", () => {
  const h = makeHarness({ leaders: [run("r1", "running")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.equal(h.apiCalls.length, 0);
  // A later identical frame still treats r1 as already seen.
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.length, 0);
});

test("new active run auto-pins; a run first seen terminal is never pinned", () => {
  const h = makeHarness({ leaders: [run("r1", "running")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });

  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.deepEqual(bodyOf(h.apiCalls[0]), { id: "card-r2", pinned: true, source: "auto" });

  h.setLeaders([run("r1", "running"), run("r2", "running"), run("r3", "completed")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.some((c) => c.body.id === "card-r3"), false);
});

test("completed auto card gets a gated grace timer that unpins on flush", () => {
  const h = makeHarness({ leaders: [run("r1", "completed")], pinned: [autoPin("r1")] });
  // First-frame reconciliation adopts the backend auto pin and arms immediately.
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.equal(h.timerCount(), 1);
  h.flushTimers();
  assert.deepEqual(h.toggleCalls, [["card-r1", false]]);
});

test("leaving the collie view pauses the grace timer; returning rearms it", () => {
  const h = makeHarness({ leaders: [run("r1", "completed")], pinned: [autoPin("r1")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.equal(h.timerCount(), 1);

  h.shared.leaderPinViewChange("auto");
  assert.equal(h.timerCount(), 0);
  h.flushTimers();
  assert.deepEqual(h.toggleCalls, []);

  h.shared.leaderPinViewChange("collie");
  assert.equal(h.timerCount(), 1);
  h.flushTimers();
  assert.deepEqual(h.toggleCalls, [["card-r1", false]]);
});

test("hidden page never arms the grace timer until visible again", () => {
  const h = makeHarness({ leaders: [run("r1", "completed")], pinned: [autoPin("r1")] });
  h.ctx.document.visibilityState = "hidden";
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.equal(h.timerCount(), 0);

  h.ctx.document.visibilityState = "visible";
  h.listeners.get("visibilitychange")();
  assert.equal(h.timerCount(), 1);
});

test("failed auto pins are never auto-unpinned by the grace flow", () => {
  const h = makeHarness({ leaders: [run("r1", "failed")], pinned: [autoPin("r1")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.shared.leaderPinViewChange("collie");
  assert.equal(h.timerCount(), 0);
  h.flushTimers();
  assert.deepEqual(h.toggleCalls, []);
});

test("failed auto pin request retries after the throttle, not on the next frame", async () => {
  let attempts = 0;
  const h = makeHarness({
    leaders: [run("r1", "running")],
    apiHandler: () => {
      attempts += 1;
      if (attempts === 1) return Promise.reject(new Error("network down"));
      return { ok: true };
    },
  });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  await h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(attempts, 1);

  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(attempts, 1); // throttled: less than 2s since the failure

  h.advance(2100);
  await h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(attempts, 2);
});

test("skipped auto pin does not enter local ownership or arm a timer", () => {
  const h = makeHarness({
    leaders: [run("r1", "running")],
    apiHandler: () => ({ ok: true, pinned: false, skipped: true }),
  });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  h.setLeaders([run("r1", "completed"), run("r2", "completed")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.timerCount(), 0);
  assert.deepEqual(h.toggleCalls, []);
});

test("reconcile unpins an auto card whose run data is truly gone", () => {
  const h = makeHarness({ leaders: [run("r1", "running")], pinned: [autoPin("r1"), autoPin("ghost")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.deepEqual(h.toggleCalls, [["card-ghost", false]]);
});

test("manual unpin suppresses re-pinning and routes through the intent wrapper", async () => {
  const h = makeHarness({ leaders: [run("r1", "running")], pinned: [autoPin("r1")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  await h.shared.leaderPinIntent("card-r1", false);
  assert.deepEqual(h.toggleCalls, [["card-r1", false]]);
  h.setLeaders([run("r1", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.length, 0);
});

test("manual takeover on a pinned card flips source without changing membership", async () => {
  const h = makeHarness({ leaders: [run("r1", "running")], pinned: [autoPin("r1")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  await h.shared.leaderPinIntent("card-r1", true);
  assert.deepEqual(bodyOf(h.apiCalls[0]), { id: "card-r1", pinned: true, source: "manual" });
  assert.deepEqual(h.toggleCalls, []);
});

test("turning the preference off flips every auto pin to manual and stops new pins", () => {
  const h = makeHarness({ leaders: [run("r1", "running")], pinned: [autoPin("r1")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.shared.setLeaderPinPref(false);
  assert.deepEqual(bodyOf(h.apiCalls[0]), { id: "card-r1", pinned: true, source: "manual" });

  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.some((c) => c.body.id === "card-r2"), false);
});

test("a first frame with no leaders field still baselines, so the first new run auto-pins", () => {
  const h = makeHarness({ omitLeaders: true });
  // The hub omits leaders on a fresh hub; the sync must not early-return.
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.setLeaders([run("r1", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.deepEqual(bodyOf(h.apiCalls[0]), { id: "card-r1", pinned: true, source: "auto" });
});

test("an SSE frame after a sign-out reset re-baselines instead of pinning existing runs", () => {
  const h = makeHarness({ leaders: [run("r1", "running")] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.shared.resetLeaderPins();
  // First post-reset frame carries r1 as an "existing" run: it is seeded, not pinned.
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.length, 0);
  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.deepEqual(bodyOf(h.apiCalls[0]), { id: "card-r2", pinned: true, source: "auto" });
});

test("an auto request is never sent for a card that is already pinned", () => {
  const h = makeHarness({ leaders: [run("r1", "running")], pinned: [{ id: "card-r2" }] });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.some((c) => c.body?.id === "card-r2"), false,
    "a delayed auto run whose card is manually pinned must not flip its ownership");
});

test("the local 200-pin precheck skips the request and drops the retry", () => {
  const pinned = Array.from({ length: 200 }, (_, i) => ({ id: `old-${i}` }));
  const h = makeHarness({ leaders: [run("r1", "running")], pinned });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  h.setLeaders([run("r1", "running"), run("r2", "running")]);
  h.shared.syncLeaderPins(h.shared.sup);
  h.advance(5000);
  h.shared.syncLeaderPins(h.shared.sup);
  assert.equal(h.apiCalls.length, 0, "a saturated pin set must not hit the network, even on later frames");
});

test("a failed manual-source flip rolls local ownership back and re-arms the grace timer", async () => {
  const h = makeHarness({
    leaders: [run("r1", "completed")],
    pinned: [autoPin("r1")],
    apiHandler: (url, body) => body.source === "manual"
      ? Promise.reject(new Error("network down"))
      : Promise.resolve({ ok: true }),
  });
  h.shared.syncLeaderPins(h.shared.sup, { firstFrame: true });
  assert.equal(h.timerCount(), 1);
  await h.shared.leaderPinIntent("card-r1", true);
  assert.equal(h.toasts.length, 1);
  // Backend still owns the card as auto: ownership is re-adopted and the timer returns.
  assert.equal(h.timerCount(), 1);
});
