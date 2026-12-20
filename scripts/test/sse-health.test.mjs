import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();
const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function section(first, last) {
  const start = app.indexOf(first);
  const end = app.indexOf(last, start + first.length);
  assert.ok(start >= 0 && end > start, `markers not found: ${first} / ${last}`);
  return app.slice(start, end);
}

test("isMainSSEHealthy distinguishes live, connecting, closed, and zombie streams", () => {
  const now = Date.now();
  const ctx = vm.createContext({
    EventSource: { OPEN: 1, CONNECTING: 0, CLOSED: 2 },
    Date,
    liveEv: null,
  });
  const helper = section("  const SSE_ZOMBIE_MS = 35000;", "  function connect() {");
  vm.runInContext(helper + "\n//# sourceURL=helper", ctx);

  assert.equal(vm.runInContext("isMainSSEHealthy()", ctx), false, "no stream is unhealthy");

  // A fresh CONNECTING stream inside the handshake grace window is in progress.
  ctx.liveEv = { readyState: 0, _bornAt: now - 1000 };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), true, "fresh connecting stream is within grace");

  // A CONNECTING stream past the grace window never opened and is unhealthy.
  ctx.liveEv = { readyState: 0, _bornAt: now - 11000 };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), false, "stuck connecting stream is unhealthy");

  ctx.liveEv = { readyState: 2, _activityAt: now, _bornAt: now };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), false, "closed stream is unhealthy");

  ctx.liveEv = { readyState: 1, _activityAt: now - 1000, _bornAt: now };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), true, "open stream with recent activity is healthy");

  ctx.liveEv = { readyState: 1, _activityAt: now - 36000, _bornAt: now };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), false, "open stream quiet past the zombie window is unhealthy");

  ctx.liveEv = { readyState: 1, _bornAt: now };
  assert.equal(vm.runInContext(`isMainSSEHealthy(${now})`, ctx), true, "stream without activity data is assumed healthy");
});

test("page resume probes reuse a healthy SSE and only reconnect a stale one", () => {
  const docListeners = new Map();
  const winListeners = new Map();
  let connects = 0;
  let healthy = true;
  const ctx = vm.createContext({
    EventSource: { OPEN: 1, CLOSED: 2 },
    Date,
    SSE_FOCUS_THROTTLE_MS: 3000,
    lastFocusProbeAt: 0,
    document: { hidden: false, addEventListener: (n, fn) => docListeners.set(n, fn) },
    addEventListener: (n, fn) => winListeners.set(n, fn),
    connect: () => { connects++; },
    isMainSSEHealthy: () => healthy,
  });
  const lineEnd = app.indexOf("\n", app.indexOf('globalThis.addEventListener?.("pageshow"')) + 1;
  const fullBlock = app.slice(app.indexOf("  let liveEv = null;"), lineEnd);
  // globalThis inside the vm points at the contextified sandbox, where the
  // test registered its top-level addEventListener stub.
  vm.runInContext(fullBlock + "\n//# sourceURL=listeners", ctx);

  // Visible again while healthy: the stream is reused.
  healthy = true;
  docListeners.get("visibilitychange")();
  assert.equal(connects, 0, "healthy stream must not be reconnected on visibilitychange");

  // Visible again while stale: reconnect.
  healthy = false;
  docListeners.get("visibilitychange")();
  assert.equal(connects, 1, "stale stream reconnects on visibilitychange");

  // Focus probes are throttled to one check per 3s even when stale.
  winListeners.get("focus")();
  winListeners.get("focus")();
  assert.equal(connects, 2, "throttled focus probe reconnects at most once");

  // online and persisted pageshow always force a reconnect.
  winListeners.get("online")();
  assert.equal(connects, 3, "online forces reconnect");
  winListeners.get("pageshow")({ persisted: true });
  assert.equal(connects, 4, "persisted pageshow forces reconnect");
  winListeners.get("pageshow")({ persisted: false });
  assert.equal(connects, 4, "non-persisted pageshow does not reconnect");
});

test("page resume probes delegate to resumeBoot while cold start is incomplete", () => {
  const docListeners = new Map();
  const winListeners = new Map();
  let connects = 0;
  let resumes = 0;
  let pendingBoot = true;
  const ctx = vm.createContext({
    EventSource: { OPEN: 1, CLOSED: 2 },
    Date,
    SSE_FOCUS_THROTTLE_MS: 3000,
    lastFocusProbeAt: 0,
    document: { hidden: false, addEventListener: (n, fn) => docListeners.set(n, fn) },
    addEventListener: (n, fn) => winListeners.set(n, fn),
    connect: () => { connects++; },
    resumeBoot: () => { if (!pendingBoot) return false; resumes++; return true; },
    isMainSSEHealthy: () => false,
  });
  const lineEnd = app.indexOf("\n", app.indexOf('globalThis.addEventListener?.("pageshow"')) + 1;
  const fullBlock = app.slice(app.indexOf("  let liveEv = null;"), lineEnd);
  vm.runInContext(fullBlock + "\n//# sourceURL=listeners", ctx);

  winListeners.get("online")();
  docListeners.get("visibilitychange")();
  winListeners.get("pageshow")({ persisted: true });
  assert.equal(resumes, 3, "online, visibilitychange, and persisted pageshow resume incomplete cold boot");
  assert.equal(connects, 0, "must not open SSE into a hidden unbooted app");

  pendingBoot = false;
  winListeners.get("online")();
  assert.equal(connects, 1, "once booted, online reconnects SSE normally");
});

// Full-module integration: connect() must close the previous stream (no
// connection leak), stale-generation callbacks must be ignored, and the named
// ping heartbeat marks an otherwise idle stream as active.
test("connect closes the previous stream, guards stale callbacks, and observes ping", () => {
  const instances = [];
  class FakeEventSource {
    static OPEN = 1; static CONNECTING = 0; static CLOSED = 2;
    constructor() {
      this.readyState = FakeEventSource.OPEN;
      this.listeners = new Map();
      this.closed = 0;
      instances.push(this);
    }
    addEventListener(name, fn) { this.listeners.set(name, fn); }
    close() { this.closed++; this.readyState = FakeEventSource.CLOSED; }
    emit(name, data) { this.listeners.get(name)?.({ data }); }
  }
  const shared = {
    $: () => ({ className: "", hidden: false, addEventListener() {}, focus() {}, querySelectorAll: () => [] }),
    store: { get: () => null, set() {}, del() {} },
    duomuChatUnread: { create: () => ({ receive() {}, follow: () => false, seeLatest() {} }) },
    lifecycleChanged() {}, tasksVersionChanged() {}, resetTaskPanel() {}, dropSnap() {},
    sharePicker: { auth() {} }, remote: new Map(), missingSince: new Map(),
    workbench: { close() {}, clearAnswers() {} },
    jumpPinned: false, superAtBottom: () => true, normSup: (d) => d,
    applyWorkbench() {}, notifyPending() {}, renderSide() {}, renderTaskPanel() {},
    renderSuper() {}, openSuperRead() {}, saveSuperRead() {}, pruneSuperAsks() {},
    checkUpdates() {}, api: async () => ({}),
  };
  let mod;
  const sandbox = {
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuChatUnread: shared.duomuChatUnread,
    EventSource: FakeEventSource,
    document: { addEventListener() {}, hidden: false },
    navigator: { userAgent: "" },
    localStorage: {},
    setTimeout, clearTimeout,
    addEventListener() {},
  };
  vm.runInNewContext(readWeb("app-auth-state.js"), sandbox);
  const g = mod(shared);
  const exports = g.next().value;
  g.next();

  exports.connect();
  assert.equal(instances.length, 1, "first stream opened");
  const first = instances[0];
  assert.equal(first.closed, 0);

  // Reconnecting closes the prior stream instead of leaking it.
  exports.connect();
  assert.equal(instances.length, 2, "second stream opened");
  assert.equal(first.closed, 1, "previous stream was closed");
  const second = instances[1];

  // A callback arriving on the superseded first stream must not touch state.
  let guardHeld = true;
  shared.renderSide = () => { guardHeld = false; };
  first.emit("state", JSON.stringify({ machines: [] }));
  assert.equal(guardHeld, true, "stale-generation state callback is ignored");
  shared.renderSide = () => {};

  // The current stream's callback runs and the named ping refreshes activity.
  second.emit("ping");
  assert.ok(second._activityAt > 0, "ping heartbeat marks the stream active");
  const before = second._activityAt;
  second.emit("ping");
  assert.ok(second._activityAt >= before, "repeated ping keeps refreshing activity");
});
