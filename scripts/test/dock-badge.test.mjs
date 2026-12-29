// Unit tests for web/dock-badge.js and web/app-dock-badge.js:
// 3-mode normalization (off / pending / pending_alerts), error+ severity filtering
// (excluding warn/info/dismissed and unread), zero-count clearing, unsupported API
// silent degradation, sign-out clearing, and visibility/focus foreground sync.
// node --test scripts/test/dock-badge.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const topAlertSource = readFileSync(new URL("../../web/top-alert-model.js", import.meta.url), "utf8");
const dockBadgeSource = readFileSync(new URL("../../web/dock-badge.js", import.meta.url), "utf8");
const appDockBadgeSource = readFileSync(new URL("../../web/app-dock-badge.js", import.meta.url), "utf8");
const appResourceAlertsSource = readFileSync(new URL("../../web/app-resource-alerts.js", import.meta.url), "utf8");

function loadDockBadge({ navigator = {} } = {}) {
  const ctx = {
    window: null,
    globalThis: null,
    navigator,
    console,
    Date,
    JSON,
    Math,
    Number,
    String,
    Object,
    Array,
    Set,
    Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(topAlertSource, ctx, { filename: "top-alert-model.js" });
  vm.runInContext(dockBadgeSource, ctx, { filename: "dock-badge.js" });
  return { badge: ctx.window.duomuDockBadge, topAlerts: ctx.window.duomuTopAlerts, ctx };
}

test("normalizeMode allows only off, pending, pending_alerts and defaults to pending", () => {
  const { badge } = loadDockBadge();
  assert.deepEqual([...badge.MODES], ["off", "pending", "pending_alerts"]);
  assert.equal(badge.normalizeMode("off"), "off");
  assert.equal(badge.normalizeMode("pending"), "pending");
  assert.equal(badge.normalizeMode("pending_alerts"), "pending_alerts");
  assert.equal(badge.normalizeMode(undefined), "pending");
  assert.equal(badge.normalizeMode(null), "pending");
  assert.equal(badge.normalizeMode("unread"), "pending");
  assert.equal(badge.normalizeMode("all"), "pending");
});

test("countErrorAlerts includes fatal/critical/error/danger and strictly excludes warn/warning/info/dismissed", () => {
  const { badge, topAlerts } = loadDockBadge();
  const built = topAlerts.buildItems({
    resourceAlerts: [
      { id: "r1", kind: "resource_critical", severity: "danger", summary: "mem critical" },
      { id: "n1", kind: "node_offline", severity: "danger", summary: "node offline" },
      { id: "s1", kind: "small_model_fail", severity: "danger", summary: "small model fail" },
      { id: "c1", kind: "cache_low", severity: "warn", summary: "cache low" },
      { id: "t1", kind: "small_model_tunnel", severity: "warn", summary: "tunnel warn" },
      { id: "k1", kind: "custom", severity: "critical", summary: "critical severity" },
      { id: "i1", kind: "notice", severity: "info", summary: "info notice" },
      { id: "d1", kind: "node_offline", severity: "danger", summary: "dismissed err", dismissed: true },
    ],
    failover: { phase: "active", current_slot_id: "s1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup running", actions: [] },
    startupCancelled: true,
    startupCancelledView: { sev: "info", title: "Startup paused", actions: [] },
    sseDisconnected: true,
    sseView: { sev: "error", status: "disconnected", title: "Disconnected" },
  });
  // fatal: r1, k1; error: n1, s1, sse:disconnected => 5 (c1, t1, i1, failover active, startupCancelled, d1 excluded)
  assert.equal(badge.countErrorAlerts(built), 5);

  const exhausted = topAlerts.buildItems({
    failover: { phase: "exhausted", switch_gen: 2 },
    failoverView: { sev: "fatal", text: "All channels exhausted", actions: [] },
  });
  assert.equal(badge.countErrorAlerts(exhausted), 1);

  // Raw alerts with warning/info/dismissed
  assert.equal(badge.countErrorAlerts([
    { kind: "a", severity: "warning" },
    { kind: "b", severity: "warn" },
    { kind: "c", severity: "info" },
    { kind: "d", severity: "error", dismissed: true },
    { kind: "e", severity: "CRITICAL" },
    { kind: "f", severity: "ERROR" },
  ]), 2);
});

test("computeCount follows the 3 modes cleanly without mixing unread", () => {
  const { badge } = loadDockBadge();
  assert.equal(badge.computeCount({ mode: "off", pendingCount: 3, errorAlertCount: 2 }), 0);
  assert.equal(badge.computeCount({ mode: "pending", pendingCount: 3, errorAlertCount: 2 }), 3);
  assert.equal(badge.computeCount({ mode: "pending_alerts", pendingCount: 3, errorAlertCount: 2 }), 5);
  assert.equal(badge.computeCount({ mode: "pending_alerts", pendingCount: 0, errorAlertCount: 2 }), 2);
  assert.equal(badge.computeCount({ mode: "pending_alerts", pendingCount: 0, errorAlertCount: 0 }), 0);
  assert.equal(badge.computeCount({ mode: "pending", pendingCount: -4, errorAlertCount: 9 }), 0);
});

test("controller invokes setAppBadge/clearAppBadge, deduplicates, and degrades silently", async () => {
  const calls = [];
  const nav = {
    setAppBadge(n) { calls.push(["set", n]); return Promise.resolve(); },
    clearAppBadge() { calls.push(["clear"]); return Promise.resolve(); },
  };
  const { badge } = loadDockBadge({ navigator: nav });
  assert.equal(badge.isSupported(nav), true);

  const ctl = badge.createController({ navigator: nav });
  assert.deepEqual({ ...ctl.apply(3) }, { supported: true, applied: true, count: 3 });
  assert.deepEqual({ ...ctl.apply(3) }, { supported: true, applied: false, count: 3 });
  assert.deepEqual({ ...ctl.apply(3, { force: true }) }, { supported: true, applied: true, count: 3 });
  assert.deepEqual({ ...ctl.apply(0) }, { supported: true, applied: true, count: 0 });
  assert.deepEqual({ ...ctl.apply(0) }, { supported: true, applied: false, count: 0 });
  assert.deepEqual(calls, [["set", 3], ["set", 3], ["clear"]]);

  // Unsupported browser degrades silently
  const unsupportedNav = {};
  assert.equal(badge.isSupported(unsupportedNav), false);
  const ctl2 = badge.createController({ navigator: unsupportedNav });
  assert.deepEqual({ ...ctl2.apply(5) }, { supported: false, applied: false, count: 5 });
  assert.deepEqual({ ...ctl2.clear() }, { supported: false, applied: false, count: 0 });

  // Throwing / rejecting Badging API degrades silently and invalidates dedup so retries succeed
  let rejectFirstSet = true;
  const retryCalls = [];
  const flakyNav = {
    setAppBadge(n) {
      retryCalls.push(["set", n]);
      if (rejectFirstSet) {
        rejectFirstSet = false;
        return Promise.reject(new Error("denied"));
      }
      return Promise.resolve();
    },
    clearAppBadge() {
      retryCalls.push(["clear"]);
      throw new Error("not allowed");
    },
  };
  const ctl3 = badge.createController({ navigator: flakyNav });
  assert.doesNotThrow(() => ctl3.apply(3));
  await new Promise((r) => setTimeout(r, 10));
  // After first rejection, retrying the same count (3) MUST NOT be deduplicated
  assert.deepEqual({ ...ctl3.apply(3) }, { supported: true, applied: true, count: 3 });
  // Once succeeded, same count IS deduplicated again
  assert.deepEqual({ ...ctl3.apply(3) }, { supported: true, applied: false, count: 3 });
  // Synchronous throw returns applied: false and does not poison dedup
  assert.deepEqual({ ...ctl3.apply(0) }, { supported: true, applied: false, count: 0 });
  assert.deepEqual({ ...ctl3.apply(0) }, { supported: true, applied: false, count: 0 });
  assert.deepEqual(retryCalls, [["set", 3], ["set", 3], ["clear"], ["clear"]]);

  // Out-of-order stale rejection MUST NOT clobber newer successful write state
  let rejectStale;
  const orderCalls = [];
  const orderedNav = {
    setAppBadge(n) {
      orderCalls.push(n);
      if (n === 3) {
        return new Promise((_, reject) => { rejectStale = reject; });
      }
      return Promise.resolve();
    },
    clearAppBadge() { return Promise.resolve(); },
  };
  const ctl4 = badge.createController({ navigator: orderedNav });
  assert.deepEqual({ ...ctl4.apply(3) }, { supported: true, applied: true, count: 3 });
  assert.deepEqual({ ...ctl4.apply(5) }, { supported: true, applied: true, count: 5 });
  rejectStale(new Error("stale rejection"));
  await new Promise((r) => setTimeout(r, 10));
  // Newer count 5 must still be considered applied (deduplicated)
  assert.deepEqual({ ...ctl4.apply(5) }, { supported: true, applied: false, count: 5 });
  assert.deepEqual(orderCalls, [3, 5]);
});

test("app-dock-badge reconciles cross-tab snooze/unsnooze and foreground refresh without stale overwrite", () => {
  const calls = [];
  const docListeners = new Map();
  const winListeners = new Map();
  const store = new Map();
  const localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => { store.set(k, String(v)); },
    removeItem: (k) => { store.delete(k); },
  };
  const nav = {
    setAppBadge(n) { calls.push(["set", n]); return Promise.resolve(); },
    clearAppBadge() { calls.push(["clear"]); return Promise.resolve(); },
  };
  const doc = {
    hidden: false,
    addEventListener(ev, fn) { docListeners.set(ev, fn); },
  };
  let moduleExports = null;
  let renderCalls = 0;
  const renderArgs = [];
  let allItems = [];
  let staleVisibleItems = [];

  const shared = {
    $: (sel) => (sel === "#login" ? { hidden: true } : sel === "#app" ? { hidden: false } : null),
    prefs: { dockBadge: () => "pending_alerts" },
    activePending: () => [{ id: "p1" }, { id: "p2" }, { id: "p3" }],
    panePrompts: () => [{ pane: "w1:p1" }],
    get hasComputedAlerts() { return true; },
    get allAlertItems() { return allItems; },
    get activeAlertItems() { return staleVisibleItems; },
    renderResourceAlerts(opts) {
      renderCalls++;
      renderArgs.push(opts);
      // Simulate renderResourceAlerts updating visible list and calling syncDockBadge() re-entrantly
      const M = ctx.window.duomuTopAlerts;
      staleVisibleItems = M.reconcileSnoozed(allItems, M.readSnoozed()).visible;
      moduleExports.syncDockBadge();
    },
  };

  const ctx = {
    window: null,
    globalThis: null,
    navigator: nav,
    document: doc,
    localStorage,
    addEventListener(ev, fn) { winListeners.set(ev, fn); },
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        moduleExports = gen.next().value;
        gen.next();
      },
    },
    console,
    Date,
    JSON,
    Math,
    Number,
    String,
    Object,
    Array,
    Set,
    Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(topAlertSource, ctx, { filename: "top-alert-model.js" });
  vm.runInContext(dockBadgeSource, ctx, { filename: "dock-badge.js" });
  vm.runInContext(appDockBadgeSource, ctx, { filename: "app-dock-badge.js" });

  const M = ctx.window.duomuTopAlerts;
  allItems = M.buildItems({
    resourceAlerts: [
      { id: "r1", kind: "resource_critical", severity: "danger", summary: "mem critical" },
      { id: "s1", kind: "small_model_fail", severity: "danger", summary: "small model fail" },
    ],
  });
  staleVisibleItems = [...allItems];

  // Initial: 4 pending + 2 error/fatal = 6
  moduleExports.syncDockBadge();
  assert.deepEqual(calls.at(-1), ["set", 6]);

  // Simulate another tab snoozing r1 in shared localStorage while this tab's staleVisibleItems still has r1
  const snoozed = M.snoozeItem({}, allItems[0], "1h", Date.now());
  M.writeSnoozed(snoozed);

  // Even before renderResourceAlerts runs, snapshot/sync uses fresh snooze state -> 5 (never 6)
  assert.equal(moduleExports.getDockBadgeSnapshot().count, 5);

  // Focus triggers read-only renderResourceAlerts + exactly ONE force badge write with 5 (never writes 6)
  const beforeFocusLen = calls.length;
  winListeners.get("focus")();
  assert.equal(renderCalls, 1);
  assert.deepEqual({ ...renderArgs[0] }, { readOnlySnooze: true });
  assert.equal(calls.length, beforeFocusLen + 1, "focus writes badge exactly once without re-entrant duplicate");
  assert.deepEqual(calls.at(-1), ["set", 5]);

  // Simulate another tab restoring r1 -> visibilitychange visible resyncs back to 6 in read-only mode
  M.writeSnoozed({});
  doc.hidden = false;
  docListeners.get("visibilitychange")();
  assert.equal(renderCalls, 2);
  assert.deepEqual({ ...renderArgs[1] }, { readOnlySnooze: true });
  assert.deepEqual(calls.at(-1), ["set", 6]);
});

test("app-resource-alerts storage event and readOnlySnooze re-render never prune snoozes written by another tab", () => {
  const store = new Map();
  let writeCount = 0;
  const localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => { writeCount++; store.set(k, String(v)); },
    removeItem: (k) => { writeCount++; store.delete(k); },
  };
  const winListeners = new Map();
  const bar = {
    hidden: true,
    innerHTML: "",
    replaceChildren() { this.innerHTML = ""; },
    addEventListener() {},
  };
  const recallBtn = {
    hidden: true,
    innerHTML: "",
    replaceChildren() { this.innerHTML = ""; },
    classList: { toggle() {}, remove() {} },
    setAttribute() {},
    addEventListener() {},
  };
  let alertExports = null;
  let badgeSyncs = 0;
  const shared = {
    $: (sel) => (sel === "#resource-alert-bar" ? bar : sel === "#top-alert-recall-btn" ? recallBtn : null),
    tx: (_k, zh) => zh,
    esc: (s) => String(s ?? ""),
    ico: () => "",
    sup: { live: true, liveAlerts: true, resource_alerts: [] },
    syncDockBadge() { badgeSyncs++; },
  };
  const ctx = {
    window: null,
    globalThis: null,
    localStorage,
    addEventListener(ev, fn) { winListeners.set(ev, fn); },
    setTimeout,
    clearTimeout,
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        alertExports = gen.next().value;
        gen.next();
      },
    },
    console,
    Date,
    JSON,
    Math,
    Number,
    String,
    Object,
    Array,
    Set,
    Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(topAlertSource, ctx, { filename: "top-alert-model.js" });
  vm.runInContext(appResourceAlertsSource, ctx, { filename: "app-resource-alerts.js" });

  const M = ctx.window.duomuTopAlerts;
  // Tab B renders initially with liveAlerts=true and empty alerts
  alertExports.renderResourceAlerts();

  // Tab A receives a brand-new fatal alert "new1" and snoozes it for 1h in shared localStorage
  const newFatal = M.buildItems({
    resourceAlerts: [{ id: "new1", dismiss_id: "new1", machine_id: "hub", kind: "resource_critical", severity: "danger", summary: "mem critical" }],
  })[0];
  M.writeSnoozed(M.snoozeItem({}, newFatal, "1h", Date.now()));
  const writesAfterTabA = writeCount;

  // Tab B still has stale resource_alerts=[] with liveAlerts=true when storage event & readOnly foreground render fire
  winListeners.get("storage")({ key: M.STORAGE_KEY });
  alertExports.renderResourceAlerts({ readOnlySnooze: true });

  // Neither storage nor readOnlySnooze may touch localStorage or prune "new1"
  assert.equal(writeCount, writesAfterTabA, "read-only storage/foreground re-render must not write localStorage");
  assert.ok(M.readSnoozed().new1, "new1 snooze from tab A must stay intact");
  assert.ok(badgeSyncs >= 2);

  // When Tab B subsequently receives the same authoritative alert frame, "new1" remains snoozed (hidden)
  shared.sup.resource_alerts = [{ id: "new1", dismiss_id: "new1", machine_id: "hub", kind: "resource_critical", severity: "danger", summary: "mem critical" }];
  alertExports.renderResourceAlerts();
  assert.equal(alertExports.activeAlertItems.length, 0, "new1 stays hidden once Tab B catches up");
  assert.ok(M.readSnoozed().new1, "new1 snooze survives authoritative arrival on Tab B");
});

test("app-dock-badge wires pending + error alerts, ignores unread, clears on sign-out, and resyncs on foreground", () => {
  const calls = [];
  const docListeners = new Map();
  const winListeners = new Map();
  const nav = {
    setAppBadge(n) { calls.push(["set", n]); return Promise.resolve(); },
    clearAppBadge() { calls.push(["clear"]); return Promise.resolve(); },
  };
  const doc = {
    hidden: false,
    addEventListener(ev, fn) { docListeners.set(ev, fn); },
  };
  let moduleExports = null;
  let mode = "pending";
  let signedOut = false;
  let activePendingItems = [{ id: "e1" }, { id: "e2" }];
  let blockedPanes = [{ pane: "w1:p2" }];
  let visibleAlerts = [
    { id: "r1", sev: "fatal" },
    { id: "s1", sev: "error" },
    { id: "c1", sev: "warn" },
    { id: "f1", sev: "info" },
  ];
  const shared = {
    $: (sel) => (sel === "#login" ? { hidden: !signedOut } : sel === "#app" ? { hidden: signedOut } : null),
    prefs: { dockBadge: () => mode },
    activePending: () => activePendingItems,
    panePrompts: () => blockedPanes,
    get hasComputedAlerts() { return true; },
    get activeAlertItems() { return visibleAlerts; },
    // Unread external chats / chat unread present in sup must never affect badge
    sup: { inbox_pending: [{ id: "larkx:oc_1", unread: 9 }], queued: 5, pinned: [{ id: "p1" }] },
  };

  const ctx = {
    window: null,
    globalThis: null,
    navigator: nav,
    document: doc,
    addEventListener(ev, fn) { winListeners.set(ev, fn); },
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        moduleExports = gen.next().value;
        gen.next();
      },
    },
    console,
    Date,
    JSON,
    Math,
    Number,
    String,
    Object,
    Array,
    Set,
    Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(topAlertSource, ctx, { filename: "top-alert-model.js" });
  vm.runInContext(dockBadgeSource, ctx, { filename: "dock-badge.js" });
  vm.runInContext(appDockBadgeSource, ctx, { filename: "app-dock-badge.js" });

  // Mode = pending -> 2 chat pending + 1 blocked pane = 3 (alerts and unread ignored)
  moduleExports.syncDockBadge();
  assert.deepEqual({ ...moduleExports.getDockBadgeSnapshot() }, {
    mode: "pending",
    pendingCount: 3,
    errorAlertCount: 2,
    count: 3,
    supported: true,
  });
  assert.deepEqual(calls.at(-1), ["set", 3]);

  // Mode = pending_alerts -> 3 pending + 2 error/fatal alerts = 5 (warn/info/unread excluded)
  mode = "pending_alerts";
  moduleExports.syncDockBadge({ force: true });
  assert.deepEqual(calls.at(-1), ["set", 5]);

  // Mode = off -> clearAppBadge()
  mode = "off";
  moduleExports.syncDockBadge({ force: true });
  assert.deepEqual(calls.at(-1), ["clear"]);

  // Back to pending_alerts, resolve everything -> clearAppBadge()
  mode = "pending_alerts";
  activePendingItems = [];
  blockedPanes = [];
  visibleAlerts = [{ id: "c1", sev: "warn" }, { id: "f1", sev: "info" }];
  moduleExports.syncDockBadge({ force: true });
  assert.deepEqual(calls.at(-1), ["clear"]);

  // Restore 1 error alert, test foreground visibilitychange + focus force sync
  visibleAlerts = [{ id: "n1", sev: "error" }];
  const prevLen = calls.length;
  doc.hidden = true;
  docListeners.get("visibilitychange")();
  assert.equal(calls.length, prevLen, "hidden visibilitychange does not force badge update");
  doc.hidden = false;
  docListeners.get("visibilitychange")();
  assert.deepEqual(calls.at(-1), ["set", 1]);
  winListeners.get("focus")();
  assert.equal(calls.length, prevLen + 2, "focus force-syncs badge");

  // Signed out -> clears badge even with alerts present
  signedOut = true;
  moduleExports.syncDockBadge();
  assert.deepEqual(calls.at(-1), ["clear"]);
});

test("web-only extension alerts never change the PWA badge", () => {
  const { badge, topAlerts } = loadDockBadge();
  const resourceAlerts = [{ kind: "extension", extension_id: "example", severity: "error", summary: "Example 启动失败，点击查看设置" }];
  assert.equal(badge.countErrorAlerts(resourceAlerts), 0);
  assert.equal(badge.countErrorAlerts(topAlerts.buildItems({ resourceAlerts })), 0);
});
