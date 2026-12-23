// Unit tests for web/top-alert-model.js: 4-tier severity normalization,
// fatal > error > warn > info sorting, snooze persistence, expiry, and
// auto-restore on severity escalation or status change.
// node --test scripts/test/top-alert-model.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/top-alert-model.js", import.meta.url), "utf8");

function loadModel() {
  const ctx = { window: {}, console, Date, JSON, Math, Number, String, Object, Array, Set };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(source, ctx);
  return ctx.window.duomuTopAlerts;
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

test("maps resource alerts and failover phases into 4 distinct severity tiers", () => {
  const M = loadModel();
  assert.equal(M.resourceSeverity({ kind: "resource_critical", severity: "danger" }), "fatal");
  assert.equal(M.resourceSeverity({ kind: "small_model_fail", severity: "danger" }), "error");
  assert.equal(M.resourceSeverity({ kind: "node_offline", severity: "danger" }), "error");
  assert.equal(M.resourceSeverity({ kind: "cache_low", severity: "warn" }), "warn");
  assert.equal(M.resourceSeverity({ kind: "notice", severity: "info" }), "info");

  assert.equal(M.failoverSeverity({ phase: "exhausted" }), "fatal");
  for (const phase of ["active", "primary_ready", "rotating_same_alias", "same_alias_active", "switching"]) {
    assert.equal(M.failoverSeverity({ phase }), "info", `phase ${phase} should be info`);
  }
});

test("sorts items strictly by fatal > error > warn > info so backup info sits below alerts", () => {
  const M = loadModel();
  const items = M.buildItems({
    resourceAlerts: [
      { id: "c1", kind: "cache_low", severity: "warn", summary: "cache low" },
      { id: "s1", kind: "small_model_fail", severity: "danger", summary: "small model fail" },
      { id: "r1", kind: "resource_critical", severity: "danger", summary: "resource critical" },
      { id: "d1", kind: "node_offline", severity: "danger", summary: "dismissed", dismissed: true },
    ],
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
  });
  assert.deepEqual(Array.from(items, (i) => [i.id, i.sev, i.icon]), [
    ["r1", "fatal", "shield-alert"],
    ["s1", "error", "circle-x"],
    ["c1", "warn", "triangle-alert"],
    ["router:failover", "info", "info"],
  ]);
});

test("computes snooze expiry timestamps for 15m, 1h, today, and change", () => {
  const M = loadModel();
  const base = new Date(2026, 11, 23, 15, 30, 0, 0).getTime();
  assert.equal(M.computeSnoozeUntil("15m", base), base + 15 * 60 * 1000);
  assert.equal(M.computeSnoozeUntil("1h", base), base + 60 * 60 * 1000);
  const endOfDay = new Date(M.computeSnoozeUntil("today", base));
  assert.equal(endOfDay.getFullYear(), 2026);
  assert.equal(endOfDay.getMonth(), 11);
  assert.equal(endOfDay.getDate(), 23);
  assert.equal(endOfDay.getHours(), 23);
  assert.equal(endOfDay.getMinutes(), 59);
  assert.equal(endOfDay.getSeconds(), 59);
  assert.equal(M.computeSnoozeUntil("change", base), null);
});

test("snooze persists cleanly, expires on time, and auto-restores on escalation or status change", () => {
  const M = loadModel();
  const storage = makeStorage();
  const now = 1_766_500_000_000;

  const backupInfo = M.buildItems({
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
  })[0];

  const saved = M.snoozeItem({}, backupInfo, "15m", now);
  M.writeSnoozed(saved, storage);
  const reloaded = M.readSnoozed(storage);

  // Within 15m and unchanged -> remains snoozed
  const stillHidden = M.reconcileSnoozed([backupInfo], reloaded, now + 5 * 60 * 1000);
  assert.equal(stillHidden.visible.length, 0);
  assert.equal(stillHidden.snoozed.length, 1);
  assert.equal(stillHidden.nextExpiryMs, now + 15 * 60 * 1000);

  // After 15m -> auto-restores and prunes expired record
  const expired = M.reconcileSnoozed([backupInfo], reloaded, now + 15 * 60 * 1000);
  assert.equal(expired.visible.length, 1);
  assert.equal(expired.snoozed.length, 0);
  assert.equal(expired.changed, true);

  // Severity escalation (active info -> exhausted fatal) -> auto-restores immediately even before expiry
  const exhausted = M.buildItems({
    failover: { phase: "exhausted", switch_gen: 2 },
    failoverView: { sev: "fatal", text: "All quotas exhausted", actions: [] },
  })[0];
  const escalated = M.reconcileSnoozed([exhausted], reloaded, now + 60 * 1000);
  assert.equal(escalated.visible.length, 1);
  assert.equal(escalated.visible[0].sev, "fatal");
  assert.equal(escalated.snoozed.length, 0);
  assert.equal(escalated.changed, true);

  // Status change on same severity (backup #1 -> backup #2) -> auto-restores immediately
  const backup2 = M.buildItems({
    failover: { phase: "active", current_slot_id: "fb_2", current_slot_number: 2, switch_gen: 2 },
    failoverView: { sev: "info", text: "Backup #2 running", actions: [] },
  })[0];
  const switched = M.reconcileSnoozed([backup2], reloaded, now + 60 * 1000);
  assert.equal(switched.visible.length, 1);
  assert.equal(switched.snoozed.length, 0);
});

test("muting a resource alert does not break its snooze signature", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const unmuted = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed" }],
    nowMs: now,
  })[0];
  const muted = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", muted_until: new Date(now + 7200000).toISOString() }],
    nowMs: now,
  })[0];
  assert.equal(unmuted.signature, muted.signature);
});
