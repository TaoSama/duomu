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
  assert.equal(M.normalizeSeverity("critical"), "fatal");
  assert.equal(M.normalizeSeverity("CRITICAL"), "fatal");
  assert.equal(M.isErrorOrAbove("fatal"), true);
  assert.equal(M.isErrorOrAbove("critical"), true);
  assert.equal(M.isErrorOrAbove("error"), true);
  assert.equal(M.isErrorOrAbove("danger"), true);
  assert.equal(M.isErrorOrAbove("warn"), false);
  assert.equal(M.isErrorOrAbove("warning"), false);
  assert.equal(M.isErrorOrAbove("info"), false);
  assert.equal(M.resourceSeverity({ kind: "resource_critical", severity: "danger" }), "fatal");
  assert.equal(M.resourceSeverity({ kind: "custom", severity: "critical" }), "fatal");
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

test("until-status-changes snooze auto-restores when only reason or failover reset_hint changes", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;

  const r1 = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", reason: "HTTP 502" }],
    nowMs: now,
  })[0];
  const r2 = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", reason: "HTTP 429 rate limited" }],
    nowMs: now,
  })[0];
  assert.notEqual(r1.signature, r2.signature, "reason must be included in resourceSignature");

  // Mode "change" immediately restores on reason change
  const changeMap = M.snoozeItem({}, r1, "change", now);
  const afterReasonChange = M.reconcileSnoozed([r2], changeMap, now + 5000);
  assert.equal(afterReasonChange.visible.length, 1);
  assert.equal(afterReasonChange.snoozed.length, 0);
  assert.equal(afterReasonChange.changed, true);

  // Timed snooze (1h) stays quiet across minor reason ticks while keeping escalation auto-restore
  const timedMap = M.snoozeItem({}, r1, "1h", now);
  const afterTimedTick = M.reconcileSnoozed([r2], timedMap, now + 60_000);
  assert.equal(afterTimedTick.visible.length, 0);
  assert.equal(afterTimedTick.snoozed.length, 1);

  // Failover reset_hint change also restores "change" snooze
  const fb1 = M.buildItems({
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1, reset_hint: "18:00" },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
  })[0];
  const fb2 = M.buildItems({
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1, reset_hint: "20:00" },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
  })[0];
  const fbChangeMap = M.snoozeItem({}, fb1, "change", now);
  const fbRestored = M.reconcileSnoozed([fb2], fbChangeMap, now + 5000);
  assert.equal(fbRestored.visible.length, 1);
  assert.equal(fbRestored.snoozed.length, 0);
});

test("main SSE disconnect enters unified sorted stack at error severity", () => {
  const M = loadModel();
  const items = M.buildItems({
    resourceAlerts: [
      { id: "c1", kind: "cache_low", severity: "warn", summary: "cache low" },
      { id: "r1", kind: "resource_critical", severity: "danger", summary: "resource critical" },
    ],
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
    sseDisconnected: true,
    sseView: { sev: "error", title: "Real-time connection lost", actions: ["<button>Reconnect</button>"] },
  });
  assert.deepEqual(Array.from(items, (i) => [i.id, i.sev, i.source]), [
    ["r1", "fatal", "resource"],
    ["sse:disconnected", "error", "sse"],
    ["c1", "warn", "resource"],
    ["router:failover", "info", "failover"],
  ]);
});

test("readSnoozed and writeSnoozed degrade safely when localStorage getter throws SecurityError", () => {
  const ctx = { window: {}, console, Date, JSON, Math, Number, String, Object, Array, Set };
  Object.defineProperty(ctx, "localStorage", {
    get() { throw new Error("SecurityError: storage blocked"); },
    configurable: true,
  });
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(source, ctx);
  const M = ctx.window.duomuTopAlerts;
  assert.deepEqual({ ...M.readSnoozed() }, {});
  assert.doesNotThrow(() => M.writeSnoozed({ a: { mode: "1h", until: Date.now() + 3600000, sevRank: 1, signature: "s", snoozedAt: 1 } }));
});

test("R2 P1#1: new incident generation (new since) and genuine live recovery clear old unexpired 1h snooze, while non-live/empty frames preserve all snoozes", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const seen = new Set();

  const gen1 = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", since: "2026-12-23T07:00:00.000Z" }],
    nowMs: now,
  });
  let map = M.snoozeItem({}, gen1[0], "1h", now);
  const r1 = M.reconcileLiveState({ items: gen1, snoozedMap: map, seenActiveIds: seen, isLiveSnapshot: true, hasLiveRouter: true, hasFailover: false, sseDown: false, nowMs: now + 1000 });
  assert.equal(r1.visible.length, 0);
  assert.equal(r1.snoozed.length, 1);

  // Empty / non-live frame (isLiveSnapshot=false) preserves both timed and change snoozes
  const changeItem = M.buildItems({
    resourceAlerts: [{ id: "c-1", kind: "cache_low", severity: "warn", summary: "Cache low", since: "2026-12-23T07:00:00.000Z" }],
    nowMs: now,
  })[0];
  map = M.snoozeItem(r1.nextMap, changeItem, "change", now);
  seen.add("c-1");
  const rEmpty = M.reconcileLiveState({ items: [], snoozedMap: map, seenActiveIds: seen, isLiveSnapshot: false, hasLiveRouter: false, hasFailover: false, sseDown: false, nowMs: now + 2000 });
  assert.equal(Object.keys(rEmpty.nextMap).length, 2, "empty/non-live frame must not clear 1h or change snoozes");

  // Authoritative live snapshot observing genuine recovery clears old snooze
  const rRecovered = M.reconcileLiveState({ items: [], snoozedMap: rEmpty.nextMap, seenActiveIds: seen, isLiveSnapshot: true, hasLiveRouter: true, hasFailover: false, sseDown: false, nowMs: now + 3000 });
  assert.equal(Object.keys(rRecovered.nextMap).length, 0, "genuine live recovery clears snooze records");

  // Even without seeing the intermediate recovery frame (e.g. across reload), a new `since` generation immediately un-masks an old 1h snooze
  const gen2 = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", since: "2026-12-23T07:20:00.000Z" }],
    nowMs: now + 10_000,
  });
  const rNewGen = M.reconcileSnoozed(gen2, r1.nextMap, now + 10_000);
  assert.equal(rNewGen.visible.length, 1, "new since generation must not be masked by old 1h snooze");
  assert.equal(rNewGen.snoozed.length, 0);
});

test("R3 P1#1: per-domain isLiveAlerts and isLiveFallback reconcile independently without wiping omitted domain", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const seen = new Set();
  const items = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", since: "2026-12-23T07:00:00.000Z" }],
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
    nowMs: now,
  });
  let map = M.snoozeItem({}, items[0], "1h", now);
  map = M.snoozeItem(map, items[1], "change", now);
  const initial = M.reconcileLiveState({
    items, snoozedMap: map, seenActiveIds: seen, isLiveAlerts: true, isLiveFallback: true, hasFailover: true, sseDown: false, nowMs: now + 1000,
  });
  assert.equal(initial.snoozed.length, 2);

  // Truncated frame (neither domain authoritative): preserves both snoozes and recall list
  const trunc = M.reconcileLiveState({
    items, snoozedMap: initial.nextMap, seenActiveIds: seen, isLiveAlerts: false, isLiveFallback: false, hasFailover: true, sseDown: false, nowMs: now + 2000,
  });
  assert.equal(Object.keys(trunc.nextMap).length, 2);
  assert.equal(trunc.snoozed.length, 2);

  // Partial authoritative frame (only resource_alerts=[]): clears sm-1, preserves router:failover
  const partialAlerts = M.reconcileLiveState({
    items: [items[1]], snoozedMap: trunc.nextMap, seenActiveIds: seen, isLiveAlerts: true, isLiveFallback: false, hasFailover: true, sseDown: false, nowMs: now + 3000,
  });
  assert.deepEqual(Object.keys(partialAlerts.nextMap), ["router:failover"]);
  assert.equal(partialAlerts.snoozed.length, 1);

  // Authoritative fallback clear: clears router:failover
  const clearedFb = M.reconcileLiveState({
    items: [], snoozedMap: partialAlerts.nextMap, seenActiveIds: seen, isLiveAlerts: false, isLiveFallback: true, hasFailover: false, sseDown: false, nowMs: now + 4000,
  });
  assert.deepEqual(Object.keys(clearedFb.nextMap), []);
});

test("a tab prunes only snoozes of alerts it has seen active itself, for resource alerts and failover alike", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const items = M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", since: "2026-12-23T07:00:00.000Z" }],
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
    nowMs: now,
  });
  const map = items.reduce((acc, item) => M.snoozeItem(acc, item, "1h", now), {});
  const live = { snoozedMap: map, isLiveAlerts: true, isLiveFallback: true, sseDown: false };

  // The lagging tab's frames predate both alerts.
  const seen = new Set();
  const lagging = M.reconcileLiveState({ ...live, items: [], seenActiveIds: seen, hasFailover: false, nowMs: now + 1000 });
  assert.deepEqual(Object.keys(lagging.nextMap).sort(), ["router:failover", "sm-1"]);
  assert.equal(lagging.changed, false, "a lagging tab must not write the shared records");

  // Once it has seen them, their recovery clears both.
  const caughtUp = M.reconcileLiveState({ ...live, items, seenActiveIds: seen, hasFailover: true, nowMs: now + 2000 });
  assert.equal(caughtUp.snoozed.length, 2);
  const recovered = M.reconcileLiveState({ ...live, items: [], seenActiveIds: seen, hasFailover: false, nowMs: now + 3000 });
  assert.deepEqual(Object.keys(recovered.nextMap), []);
  assert.equal(recovered.changed, true);
});

test("an alert that recovered while no tab was open shows again when it recurs", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const build = (since) => M.buildItems({
    resourceAlerts: [{ id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "Small model failed", since }],
    nowMs: now,
  });
  for (const mode of ["1h", "change"]) {
    const map = M.snoozeItem({}, build("2026-12-23T07:00:00.000Z")[0], mode, now);
    const live = { seenActiveIds: new Set(), isLiveAlerts: true, sseDown: false };
    const reopened = M.reconcileLiveState({ ...live, items: [], snoozedMap: map, nowMs: now + 1000 });
    assert.deepEqual(Object.keys(reopened.nextMap), ["sm-1"]);
    const recurred = M.reconcileLiveState({ ...live, items: build("2026-12-23T07:20:00.000Z"), snoozedMap: reopened.nextMap, nowMs: now + 2000 });
    assert.deepEqual(Array.from(recurred.visible, (item) => item.id), ["sm-1"], mode);
    assert.deepEqual(Object.keys(recurred.nextMap), [], mode);
  }
});

test("a failover that recovered while no tab was open shows again on the next switch", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const build = (switch_gen) => M.buildItems({
    failover: { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen },
    failoverView: { sev: "info", text: "Backup #1 running", actions: [] },
    nowMs: now,
  });
  for (const mode of ["1h", "change"]) {
    const map = M.snoozeItem({}, build(1)[0], mode, now);
    const live = { seenActiveIds: new Set(), isLiveFallback: true, sseDown: false };
    const reopened = M.reconcileLiveState({ ...live, items: [], snoozedMap: map, hasFailover: false, nowMs: now + 1000 });
    assert.deepEqual(Object.keys(reopened.nextMap), ["router:failover"]);
    const recurred = M.reconcileLiveState({ ...live, items: build(2), snoozedMap: reopened.nextMap, hasFailover: true, nowMs: now + 2000 });
    assert.deepEqual(Array.from(recurred.visible, (item) => item.id), ["router:failover"], mode);
    assert.deepEqual(Object.keys(recurred.nextMap), [], mode);
  }
});

test("cache_low timed snoozes (15m/1h/today) survive live hit-rate fluctuations while change/escalation/new-since still restore", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const since1 = "2026-12-26T02:00:00.000Z";
  const since2 = "2026-12-26T02:30:00.000Z";
  const makeCacheAlert = (pct, since = since1, severity = "warn") => M.buildItems({
    resourceAlerts: [{
      id: "cache:hub:sess-1",
      dismiss_id: "dismiss-1",
      machine_id: "hub",
      kind: "cache_low",
      severity,
      summary: `Router 会话 sess-1 提示词缓存命中率 ${pct}%，连续 20 次低于 80%`,
      reason: "hub；建议手动检查网关或账号",
      since,
    }],
    nowMs: now,
  })[0];

  const initial = makeCacheAlert(10);
  const plusOne = makeCacheAlert(11);
  const minusOne = makeCacheAlert(9);

  assert.equal(initial.baseSignature, plusOne.baseSignature, "timed snooze signature must ignore volatile summary percentage");
  assert.equal(initial.baseSignature, minusOne.baseSignature);
  assert.notEqual(initial.signature, plusOne.signature, "until-change signature still tracks summary updates");

  for (const mode of ["15m", "1h", "today"]) {
    const map = M.snoozeItem({}, initial, mode, now);
    const afterPlusOne = M.reconcileSnoozed([plusOne], map, now + 10_000);
    assert.equal(afterPlusOne.visible.length, 0, `${mode} snooze must not pop back on +1% hit-rate change`);
    assert.equal(afterPlusOne.snoozed.length, 1);

    const afterMinusOne = M.reconcileSnoozed([minusOne], afterPlusOne.nextMap, now + 20_000);
    assert.equal(afterMinusOne.visible.length, 0, `${mode} snooze must not pop back on -1% hit-rate change`);
    assert.equal(afterMinusOne.snoozed.length, 1);

    // New incident generation (new since) restores immediately.
    const newIncident = makeCacheAlert(11, since2);
    const afterNewIncident = M.reconcileSnoozed([newIncident], afterMinusOne.nextMap, now + 30_000);
    assert.equal(afterNewIncident.visible.length, 1, `${mode} snooze must restore on a new incident (new since)`);
    assert.equal(afterNewIncident.snoozed.length, 0);

    // Severity escalation restores immediately.
    const escalated = makeCacheAlert(11, since1, "danger");
    const afterEscalation = M.reconcileSnoozed([escalated], afterMinusOne.nextMap, now + 30_000);
    assert.equal(afterEscalation.visible.length, 1, `${mode} snooze must restore on severity escalation`);
  }

  // "change" mode still restores when summary percentage changes.
  const changeMap = M.snoozeItem({}, initial, "change", now);
  const afterChange = M.reconcileSnoozed([plusOne], changeMap, now + 10_000);
  assert.equal(afterChange.visible.length, 1, "until-status-changes mode must still restore on summary change");
  assert.equal(afterChange.snoozed.length, 0);
});

test("cross-version upgrade preserves legacy main snooze records for resource_critical, small_model_fail, and cache_low", () => {
  const M = loadModel();
  const now = 1_766_500_000_000;
  const since = "2026-12-26T02:00:00.000Z";
  const newSince = "2026-12-26T02:45:00.000Z";

  const alerts = [
    {
      id: "resource:inc-1", dismiss_id: "d-res", machine_id: "hub", kind: "resource_critical", severity: "danger",
      summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 2.0 GiB", since,
    },
    {
      id: "small-model:gw:mini", dismiss_id: "d-sm", machine_id: "hub", kind: "small_model_fail", severity: "danger",
      summary: "小模型调用失败：gw / mini", reason: "连续失败 3 次", since,
    },
    {
      id: "cache:hub:sess-1", dismiss_id: "d-cache", machine_id: "hub", kind: "cache_low", severity: "warn",
      summary: "Router 会话 sess-1 提示词缓存命中率 10%，连续 20 次低于 80%", reason: "hub；建议手动检查网关或账号", since,
    },
  ];
  const items = M.buildItems({ resourceAlerts: alerts, nowMs: now });
  const [resItem, smItem, cacheItem] = items;

  // Non-cache_low kinds keep summary in baseSignature (exact legacy main format).
  assert.equal(
    resItem.baseSignature,
    JSON.stringify(["r", "resource:inc-1", "resource_critical", "hub", "fatal", "hub 资源危险（已暂停新派活）", since]),
  );
  assert.equal(
    smItem.baseSignature,
    JSON.stringify(["r", "small-model:gw:mini", "small_model_fail", "hub", "error", "小模型调用失败：gw / mini", since]),
  );
  // Summary change on non-cache_low kinds still updates baseSignature as before.
  const smSummaryChanged = M.buildItems({
    resourceAlerts: [{ ...alerts[1], summary: "小模型调用失败：gw / mini-v2" }],
    nowMs: now,
  })[0];
  assert.notEqual(smItem.baseSignature, smSummaryChanged.baseSignature);

  // Simulate persisted localStorage records written by previous main (all 3 kinds x 15m/1h/today).
  for (const mode of ["15m", "1h", "today"]) {
    const until = M.computeSnoozeUntil(mode, now);
    const legacyStored = {
      [resItem.id]: {
        mode, until, sevRank: resItem.rank, signature: resItem.signature,
        baseSignature: JSON.stringify(["r", "resource:inc-1", "resource_critical", "hub", "fatal", alerts[0].summary, since]),
        snoozedAt: now,
      },
      [smItem.id]: {
        mode, until, sevRank: smItem.rank, signature: smItem.signature,
        baseSignature: JSON.stringify(["r", "small-model:gw:mini", "small_model_fail", "hub", "error", alerts[1].summary, since]),
        snoozedAt: now,
      },
      [cacheItem.id]: {
        mode, until, sevRank: cacheItem.rank, signature: cacheItem.signature,
        baseSignature: JSON.stringify(["r", "cache:hub:sess-1", "cache_low", "hub", "warn", alerts[2].summary, since]),
        snoozedAt: now,
      },
    };
    const storage = makeStorage();
    M.writeSnoozed(legacyStored, storage);
    const loaded = M.readSnoozed(storage);

    // After upgrade (even with cache_low fluctuating from 10% -> 11%), all 3 stay smoothly snoozed.
    const nextItems = M.buildItems({
      resourceAlerts: [
        alerts[0],
        alerts[1],
        { ...alerts[2], summary: "Router 会话 sess-1 提示词缓存命中率 11%，连续 20 次低于 80%" },
      ],
      nowMs: now + 30_000,
    });
    const afterUpgrade = M.reconcileSnoozed(nextItems, loaded, now + 30_000);
    assert.equal(afterUpgrade.visible.length, 0, `${mode}: all 3 legacy snoozed alerts must stay snoozed after upgrade`);
    assert.equal(afterUpgrade.snoozed.length, 3);
    assert.equal(afterUpgrade.changed, false);

    // Legacy cache_low record still restores when a new incident (new since) starts.
    const newCacheIncident = M.buildItems({
      resourceAlerts: [{ ...alerts[2], summary: "Router 会话 sess-1 提示词缓存命中率 11%，连续 20 次低于 80%", since: newSince }],
      nowMs: now + 60_000,
    })[0];
    const afterNewSince = M.reconcileSnoozed([newCacheIncident], loaded, now + 60_000);
    assert.equal(afterNewSince.visible.length, 1, `${mode}: legacy cache_low snooze must restore on new since`);
    assert.equal(afterNewSince.snoozed.length, 0);
  }

  // Legacy pre-baseSignature cache_low record (empty baseSignature, only signature) also upgrades smoothly.
  const preBaseStorage = makeStorage();
  M.writeSnoozed({
    [cacheItem.id]: {
      mode: "1h", until: M.computeSnoozeUntil("1h", now), sevRank: cacheItem.rank,
      signature: cacheItem.signature, baseSignature: "", snoozedAt: now,
    },
  }, preBaseStorage);
  const fluctuated = M.buildItems({
    resourceAlerts: [{ ...alerts[2], summary: "Router 会话 sess-1 提示词缓存命中率 12%，连续 20 次低于 80%" }],
    nowMs: now + 30_000,
  });
  const afterPreBase = M.reconcileSnoozed(fluctuated, M.readSnoozed(preBaseStorage), now + 30_000);
  assert.equal(afterPreBase.visible.length, 0);
  assert.equal(afterPreBase.snoozed.length, 1);
});
