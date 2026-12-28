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

  // Throwing / rejecting Badging API degrades silently
  const brokenNav = {
    setAppBadge() { return Promise.reject(new Error("denied")); },
    clearAppBadge() { throw new Error("not allowed"); },
  };
  const ctl3 = badge.createController({ navigator: brokenNav });
  assert.doesNotThrow(() => ctl3.apply(2));
  assert.doesNotThrow(() => ctl3.clear());
  await new Promise((r) => setTimeout(r, 10));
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
