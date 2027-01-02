// web/app-resource-alerts.js regression: unified top alert & failover bar,
// 4-tier sorting without text severity pills, per-row mute, inline snooze
// duration capsule, 0px full-snooze recall, dismiss, and SSE disconnect sync.
// node --test scripts/test/resource-alerts-unit.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { alert, loadAlerts, makeStorage } from "./resource-alerts-harness.mjs";

test("no alerts hides and empties the bar and syncs the dock once", () => {
  const h = loadAlerts({ alerts: [] });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
  assert.equal(h.bar.children, 1);
  assert.equal(h.dockSyncs.length, 1);
});

test("renders 4-tier sorted rows without text severity pills, placing backup info below alerts", () => {
  const h = loadAlerts({
    alerts: [
      alert({ id: "cache-1", dismiss_id: "cache-1", kind: "cache_low", severity: "warn", summary: "缓存偏低" }),
      alert({ id: "sm-1", dismiss_id: "sm-1", kind: "small_model_fail", severity: "danger", summary: "小模型调用失败" }),
      alert({ id: "crit-1", dismiss_id: "crit-1", kind: "resource_critical", severity: "danger", summary: "hub 资源危险（已暂停新派活）" }),
    ],
    router: {
      alive: true,
      fallback: { phase: "active", current: { kind: "codex", alias: "codex-pool" }, current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    },
  });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  const sevs = [...h.bar.innerHTML.matchAll(/data-sev="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(sevs, ["fatal", "error", "warn", "info"]);
  const icons = [...h.bar.innerHTML.matchAll(/data-ico="(shield-alert|circle-x|triangle-alert|info)"/g)].map((m) => m[1]);
  assert.deepEqual(icons, ["shield-alert", "circle-x", "triangle-alert", "info"]);
  // Strictly no 4-level text pills
  assert.doesNotMatch(h.bar.innerHTML, /ta-sev-tag/);
  assert.doesNotMatch(h.bar.innerHTML, />(?:严重|错误|警告|信息)</);
  // Fatal CTA uses solid primary danger; backup info uses calm ghost actions
  assert.match(h.bar.innerHTML, /data-sev="fatal"[\s\S]*?btn small primary danger/);
  assert.doesNotMatch(h.bar.innerHTML, /data-sev="info"[\s\S]*?btn small primary/);
});

test("single alert shows summary, reason, log deep link, per-row mute, snooze and dismiss", () => {
  const h = loadAlerts({ alerts: [alert()] });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /hub 资源危险/);
  assert.match(h.bar.innerHTML, /内存 6%/);
  assert.match(h.bar.innerHTML, /href="#\/auto\/events\/logs\?cat=alert"/);
  assert.match(h.bar.innerHTML, /data-resource-mute="ra-1"/);
  assert.match(h.bar.innerHTML, /data-ta-snooze-open="ra-1"/);
  assert.match(h.bar.innerHTML, /data-resource-dismiss="ra-1"/);
  assert.equal(h.dockSyncs.length, 1);
});

test("inline snooze capsule expands in-place, persists snooze, hides top bar to 0px and surfaces header recall badge", async () => {
  const h = loadAlerts({
    alerts: [alert({ id: "crit-1", dismiss_id: "crit-1" })],
    router: {
      alive: true,
      fallback: { phase: "active", current: { kind: "codex", alias: "codex-pool" }, current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    },
  });
  h.exported.renderResourceAlerts();
  assert.equal(h.recallBtn.hidden, true);
  await h.clickSnoozeOpen("router:failover");
  assert.match(h.bar.innerHTML, /class="ta-inline-snooze"/);
  assert.match(h.bar.innerHTML, /data-ta-pick="15m"/);
  assert.match(h.bar.innerHTML, /data-ta-pick="1h"/);
  assert.match(h.bar.innerHTML, /data-ta-pick="today"/);
  assert.match(h.bar.innerHTML, /data-ta-pick="change"/);

  // Cancel collapses capsule without snoozing
  await h.clickSnoozeCancel();
  assert.doesNotMatch(h.bar.innerHTML, /class="ta-inline-snooze"/);
  assert.equal(h.recallBtn.hidden, true);

  // Pick 1h -> hides failover row, saves to localStorage, shows header recall icon with count 1 (no 29px strip)
  await h.clickSnoozeOpen("router:failover");
  await h.clickSnoozePick("router:failover", "1h");
  assert.doesNotMatch(h.bar.innerHTML, /data-alert-id="router:failover"/);
  assert.doesNotMatch(h.bar.innerHTML, /ta-snoozed-strip/);
  assert.equal(h.recallBtn.hidden, false);
  assert.match(h.recallBtn.innerHTML, /ta-recall-badge">1</);
  assert.ok(h.storage.getItem("duomu.topAlerts.snoozed.v1"));

  // Snooze remaining alert -> top bar is completely hidden (0px) and header recall icon shows count 2 + has-fatal
  await h.clickSnoozeOpen("crit-1");
  await h.clickSnoozePick("crit-1", "today");
  assert.equal(h.bar.hidden, true);
  assert.equal(h.bar.innerHTML, "");
  assert.equal(h.recallBtn.hidden, false);
  assert.match(h.recallBtn.innerHTML, /ta-recall-badge">2</);
  assert.equal(h.recallBtn.classes.has("has-fatal"), true);
});

test("failover escalation from active info to exhausted fatal auto-restores a snoozed banner", async () => {
  const h = loadAlerts({
    router: {
      alive: true,
      fallback: { phase: "active", current: { kind: "codex", alias: "codex-pool" }, current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1 },
    },
  });
  h.exported.renderResourceAlerts();
  await h.clickSnoozeOpen("router:failover");
  await h.clickSnoozePick("router:failover", "change");
  assert.equal(h.bar.hidden, true);
  assert.equal(h.recallBtn.hidden, false);

  h.shared.sup.router.fallback = { phase: "exhausted", switch_gen: 2 };
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /data-sev="fatal"[^>]*data-alert-id="router:failover"/);
  assert.equal(h.recallBtn.hidden, true);
});

test("dismiss posts only the selected incident and applies visibility from the next snapshot", async () => {
  const first = alert({ id: "first", dismiss_id: "first" });
  const second = alert({ id: "second", dismiss_id: "second", kind: "small_model_fail", summary: "小模型调用失败" });
  const h = loadAlerts({ alerts: [first, second] });
  h.exported.renderResourceAlerts();
  await h.clickDismiss("first");
  assert.equal(h.apiCalls.length, 1);
  assert.equal(h.apiCalls[0].url, "/api/super/resource-alert/dismiss");
  assert.deepEqual({ ...h.apiCalls[0].opts.body }, { id: "first" });
  h.shared.sup.resource_alerts = [{ ...first, dismissed: true }, second];
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-dismiss="first"/);
  assert.match(h.bar.innerHTML, /data-resource-dismiss="second"/);
  h.shared.sup.resource_alerts[1] = { ...second, dismissed: true };
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
});

test("a failed dismiss leaves the row visible and enables retry", async () => {
  const h = loadAlerts({ alerts: [alert({ id: "first", dismiss_id: "first" })], apiError: new Error("dismiss failed") });
  h.exported.renderResourceAlerts();
  const button = await h.clickDismiss("first");
  assert.match(h.bar.innerHTML, /data-resource-dismiss="first"/);
  assert.deepEqual(h.toasts, ["dismiss failed"]);
  assert.equal(button.getAttribute("aria-busy"), null);
});

test("per-row mute POSTs for that alert, applies muted_until, disables icon and renders muted badge", async () => {
  const mutedUntil = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString();
  const h = loadAlerts({
    mutedUntil,
    alerts: [
      alert({ id: "ra-1", machine_id: "hub", kind: "resource_critical" }),
      alert({ id: "sm-1", machine_id: "hub", kind: "small_model_fail", summary: "小模型调用失败" }),
    ],
  });
  h.exported.renderResourceAlerts();
  const button = await h.clickMute("sm-1");
  assert.equal(h.apiCalls.length, 1);
  assert.equal(h.apiCalls[0].url, "/api/super/resource-alert/mute");
  assert.deepEqual({ ...h.apiCalls[0].opts.body }, { machine_id: "hub", kind: "small_model_fail" });
  assert.equal(h.busyCalls[0].on, true);
  assert.equal(h.busyCalls.at(-1).on, false);
  assert.equal(button.getAttribute("aria-busy"), null);
  assert.match(h.bar.innerHTML, /data-resource-mute="sm-1" disabled/);
  assert.match(h.bar.innerHTML, /ta-muted-badge/);
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-mute="ra-1" disabled/);
});

test("mute API failure toasts, clears busy, and keeps the mute icon usable", async () => {
  const h = loadAlerts({ alerts: [alert()], apiError: new Error("mute boom") });
  h.exported.renderResourceAlerts();
  await h.clickMute("ra-1");
  assert.deepEqual(h.toasts, ["mute boom"]);
  assert.equal(h.busyCalls.at(-1).on, false);
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-mute="ra-1" disabled/);
});

test("identical snapshots do not rewrite the bar, and recovery clears it cleanly", () => {
  const h = loadAlerts({ alerts: [alert()] });
  h.exported.renderResourceAlerts();
  const setsAfterFirst = h.bar.htmlSets;
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.htmlSets, setsAfterFirst, "signature cache skips identical render");
  assert.equal(h.dockSyncs.length, 1);

  h.shared.sup.resource_alerts = [];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
  assert.equal(h.bar.children, 1);
  assert.equal(h.dockSyncs.length, 2);
});

test("alert strings are escaped, small_model_fail keeps switch-model link, and small_model_tunnel omits it", () => {
  const h = loadAlerts({
    alerts: [
      alert({ id: "xss", dismiss_id: "xss", summary: "<b>x</b>", reason: 'a"b' }),
      alert({ id: "sm-1", dismiss_id: "sm-1", kind: "small_model_fail", summary: "小模型调用失败：gw / mini" }),
      alert({
        id: "small-model-tunnel:node-1",
        dismiss_id: "smt-1",
        machine_id: "node-1",
        machine: "node-1",
        kind: "small_model_tunnel",
        severity: "warn",
        summary: "节点隧道异常（小模型调用受影响）：node-1",
        reason: "连续失败 3 次（17:00–17:02）；使用方：飞书规则「告警」；最近报错：节点隧道断连；建议：检查节点 node-1 的网络连接与运行状态，无需更换模型",
      }),
    ],
  });
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /<b>x<\/b>/);
  assert.match(h.bar.innerHTML, /&lt;b&gt;x&lt;\/b&gt;/);
  assert.match(h.bar.innerHTML, /a&quot;b/);
  const switchMatches = [...h.bar.innerHTML.matchAll(/href="#\/auto\/hooks\/ext\/small-model"/g)];
  assert.equal(switchMatches.length, 1, "only small_model_fail should render switch-model link");
  assert.match(h.bar.innerHTML, /data-sev="warn"[^>]*data-alert-id="small-model-tunnel:node-1"/);
  assert.doesNotMatch(h.bar.innerHTML, /data-alert-id="small-model-tunnel:node-1"[\s\S]*?去换模型/);
});

test("SSE disconnect shows reconnect banner in unified stack and never prunes timed or change snoozes across disconnect/onopen/reconnect", async () => {
  const a1 = alert({ id: "ra-1", kind: "resource_critical", summary: "hub 资源危险（已暂停新派活）" });
  const a2 = alert({ id: "sm-1", kind: "small_model_fail", summary: "小模型调用失败：gw / mini", reason: "HTTP 502" });
  const h = loadAlerts({ alerts: [a1, a2] });
  h.exported.renderResourceAlerts();

  await h.clickSnoozeOpen("ra-1");
  await h.clickSnoozePick("ra-1", "1h");
  await h.clickSnoozeOpen("sm-1");
  await h.clickSnoozePick("sm-1", "change");
  assert.equal(h.bar.hidden, true);
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 2);

  // Frame 1: SSE disconnect (onerror sets sseDisconnected=true, live=false, resource_alerts=[])
  h.shared.sseDisconnected = true;
  h.shared.sup.live = false;
  h.shared.sup.resource_alerts = [];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /data-alert-id="sse:disconnected"/);
  assert.match(h.bar.innerHTML, /data-ta-reconnect/);
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 2, "disconnect must not prune snoozed records");

  // Reconnect button invokes shared.connect
  await h.clickReconnect();
  assert.equal(h.connectCalls, 1);

  // Frame 2: SSE onopen fires before the fresh live super snapshot arrives
  h.shared.sseDisconnected = false;
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true, "SSE disconnect banner disappears immediately on onopen");
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 2, "onopen before live super must not prune snoozed records");

  // Frame 3: Fresh live super snapshot arrives with both alerts still active -> both remain snoozed!
  h.shared.sup.live = true;
  h.shared.sup.resource_alerts = [a1, a2];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true, "both snoozed alerts stay hidden after SSE reconnect");
  assert.match(h.recallBtn.innerHTML, /<span class="ta-recall-badge">2<\/span>/);
});

test("reloading the only tab after a recovery shows the alert again, even when it recurs with the same start time", async () => {
  // An extension alert keeps its id and start time when it recurs within its cooldown.
  const ext = alert({ id: "ext-1", dismiss_id: "ext-1", kind: "extension", extension_id: "larkx", since: "2026-12-23T07:00:00.000Z" });
  for (const mode of ["1h", "change"]) {
    const before = loadAlerts({ alerts: [ext] });
    before.exported.renderResourceAlerts();
    await before.clickSnoozeOpen("ext-1");
    await before.clickSnoozePick("ext-1", mode);
    assert.equal(before.bar.hidden, true);

    const reloaded = loadAlerts({ storage: before.storage, timeOrigin: Date.now() + 1, alerts: [] });
    reloaded.exported.renderResourceAlerts();
    reloaded.shared.sup.resource_alerts = [ext];
    reloaded.exported.renderResourceAlerts();
    assert.equal(reloaded.bar.hidden, false, mode);
    assert.match(reloaded.bar.innerHTML, /data-alert-id="ext-1"/, mode);
  }
});

test("a tab that is still loading keeps a snooze another tab makes meanwhile, whatever its first frame says", async () => {
  const a1 = alert({ since: "2026-12-23T07:00:00.000Z" });
  for (const when of ["before the scripts start", "after the scripts start"]) {
    const storage = makeStorage();
    const tabA = loadAlerts({ storage, alerts: [a1] });
    tabA.exported.renderResourceAlerts();
    const timeOrigin = Date.now() - 1000;
    const snooze = async () => {
      await tabA.clickSnoozeOpen(a1.id);
      await tabA.clickSnoozePick(a1.id, "1h");
    };
    if (when === "before the scripts start") await snooze();
    const tabB = loadAlerts({ storage, timeOrigin, alerts: [] });
    if (when === "after the scripts start") await snooze();
    tabB.exported.renderResourceAlerts();
    assert.deepEqual(Object.keys(tabA.model.readSnoozed()), [a1.id], when);
  }
});

test("a connected tab keeps the disconnect snooze of a tab that is offline, which clears it on reconnecting", async () => {
  const storage = makeStorage();
  const offline = loadAlerts({ storage, sseDisconnected: true, live: false });
  const connected = loadAlerts({ storage });
  offline.exported.renderResourceAlerts();
  await offline.clickSnoozeOpen("sse:disconnected");
  await offline.clickSnoozePick("sse:disconnected", "1h");
  connected.exported.renderResourceAlerts();
  assert.deepEqual(Object.keys(offline.model.readSnoozed()), ["sse:disconnected"]);
  offline.shared.sseDisconnected = false;
  offline.exported.renderResourceAlerts();
  assert.deepEqual(Object.keys(offline.model.readSnoozed()), []);
});

test("X locally closes alerts without a server dismissal and reappears on a new incident", async () => {
  for (const phase of ["active", "exhausted", "switching", "rotating_same_alias"]) {
    const fallback = { phase, switch_gen: 3 };
    const h = loadAlerts({ router: { fallback }, sseDisconnected: true, alerts: [
      alert({ id: "warn", dismiss_id: "", kind: "cache_low", severity: "warn" }),
      alert({ id: "err", dismiss_id: "", kind: "small_model_fail", severity: "danger" }),
    ] });
    h.exported.renderResourceAlerts();
    for (const id of ["warn", "err", "sse:disconnected", "router:failover"]) {
      assert.ok(h.bar.innerHTML.includes('data-ta-dismiss="' + id + '"'));
      await h.clickDismiss(id);
      h.exported.renderResourceAlerts();
      assert.ok(!h.bar.innerHTML.includes('data-ta-dismiss="' + id + '"'));
    }
    assert.equal(h.bar.hidden, true);
    assert.deepEqual(h.apiCalls, []);
    fallback.switch_gen++;
    h.exported.renderResourceAlerts();
    assert.match(h.bar.innerHTML, /data-ta-dismiss="router:failover"/);
  }
});

test("closing paused startup resets after recovery, rotated aliases keep server dismissal", async () => {
  const router = { startup_cancelled: true, fallback: null };
  const h = loadAlerts({ router });
  h.exported.renderResourceAlerts();
  await h.clickDismiss("router:startup_cancelled");
  assert.equal(h.bar.hidden, true);
  router.startup_cancelled = false;
  h.exported.renderResourceAlerts();
  router.startup_cancelled = true;
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /data-ta-dismiss="router:startup_cancelled"/);
  router.startup_cancelled = false;
  router.fallback = { phase: "same_alias_active" };
  h.exported.renderResourceAlerts();
  await h.clickDismiss("router:failover");
  assert.deepEqual(h.apiCalls.map(({ url }) => url), ["/api/super/router/fallback/dismiss"]);
});
