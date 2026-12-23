// web/app-resource-alerts.js regression: unified top alert & failover bar,
// 4-tier sorting without text severity pills, per-row mute, inline snooze
// duration capsule, 29px top recall strip, dismiss, and recovery sync.
// node --test scripts/test/resource-alerts-unit.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const modelSource = readWeb("top-alert-model.js");
const recoverySource = readWeb("router-recovery.js");
const alertsSource = readWeb("app-resource-alerts.js");
const esc = (value) => String(value ?? "").replace(/[&<>"']/g, (c) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[c]));

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

function loadAlerts(options = {}) {
  const dockSyncs = [];
  const toasts = [];
  const busyCalls = [];
  const apiCalls = [];
  const storage = options.storage ?? makeStorage();
  const bar = {
    hidden: true,
    htmlSets: 0,
    _html: "",
    children: 0,
    listeners: {},
    get innerHTML() { return this._html; },
    set innerHTML(value) { this._html = value; this.htmlSets++; },
    replaceChildren() { this.children++; this._html = ""; },
    addEventListener(type, fn) { this.listeners[type] = fn; },
    querySelector() { return null; },
  };
  const recallBtn = {
    hidden: true,
    innerHTML: "",
    classes: new Set(),
    attrs: new Map(),
    classList: {
      toggle(c, on) { if (on) recallBtn.classes.add(c); else recallBtn.classes.delete(c); },
      remove(...cs) { cs.forEach((c) => recallBtn.classes.delete(c)); },
    },
    setAttribute(k, v) { this.attrs.set(k, v); },
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    replaceChildren() { this.innerHTML = ""; },
    addEventListener() {},
  };
  const shared = {
    $: (selector) => (selector === "#resource-alert-bar" ? bar : selector === "#top-alert-recall-btn" ? recallBtn : null),
    esc,
    ico: (name) => `<svg class="ico" data-ico="${name}"></svg>`,
    tx: (key, zh, vars) => String(zh).replace(/\{(\w+)\}/g, (_, name) => vars?.[name] ?? ""),
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (k) => (k === "agy" ? "antigravity" : k),
    sup: {
      live: true,
      resource_alerts: options.alerts ?? [],
      router: options.router ?? {},
    },
    taskDock: { syncPanel: () => dockSyncs.push(Date.now()) },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      if (options.apiError) throw options.apiError;
      return { ok: true, muted_until: options.mutedUntil ?? new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString() };
    },
    busy: (button, on) => {
      busyCalls.push({ button, on });
      if (on) button.setAttribute?.("aria-busy", "true");
      else button.removeAttribute?.("aria-busy");
    },
    toast: (message) => toasts.push(message),
  };
  let iterator;
  const sandbox = {
    window: {},
    console,
    Date,
    Promise,
    setTimeout,
    clearTimeout,
    localStorage: storage,
    DuomuI18n: {
      getLang: () => options.lang ?? "zh",
      isEn: () => (options.lang ?? "zh") === "en",
      t: (key, vars) => [key, vars && Object.values(vars).join(",")].filter(Boolean).join(" "),
      localizeAlertText: (s) => s,
    },
    duomuApp: { register: (gen) => { iterator = gen(shared); } },
  };
  sandbox.globalThis = sandbox;
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(recoverySource, sandbox);
  vm.runInContext(modelSource, sandbox);
  vm.runInContext(alertsSource, sandbox);
  const exported = iterator.next().value;
  iterator.next();

  const clickTarget = async (selectorMatch, dataset = {}, props = {}) => {
    const button = {
      disabled: false,
      dataset,
      attrs: new Map(),
      setAttribute(k, v) { this.attrs.set(k, v); },
      removeAttribute(k) { this.attrs.delete(k); },
      getAttribute(k) { return this.attrs.get(k) ?? null; },
      ...props,
    };
    const event = {
      stopPropagation() {},
      target: {
        closest: (selector) => (selector.split(",").map((s) => s.trim()).includes(selectorMatch) ? button : null),
      },
    };
    await bar.listeners.click(event);
    return button;
  };
  return {
    exported, shared, bar, recallBtn, storage, dockSyncs, toasts, busyCalls, apiCalls,
    clickMute: (id) => clickTarget("[data-resource-mute]", { resourceMute: id }),
    clickDismiss: (id) => clickTarget("[data-resource-dismiss]", { resourceDismiss: id, taDismiss: id }),
    clickSnoozeOpen: (id) => clickTarget("[data-ta-snooze-open]", { taSnoozeOpen: id }),
    clickSnoozeCancel: () => clickTarget("[data-ta-snooze-cancel]"),
    clickSnoozePick: (id, dur) => clickTarget("[data-ta-pick]", { itemId: id, taPick: dur }),
  };
}

const alert = (over = {}) => ({
  id: "ra-1", dismiss_id: "ra-1", machine_id: "hub", kind: "resource_critical", severity: "danger",
  summary: "hub 资源危险（已暂停新派活）", reason: "内存 6%", ...over,
});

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
  // Strictly no 4-level text pills (per #t78336/#t78340)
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

test("alert strings are escaped and small_model_fail keeps switch-model link", () => {
  const h = loadAlerts({
    alerts: [
      alert({ id: "xss", dismiss_id: "xss", summary: "<b>x</b>", reason: 'a"b' }),
      alert({ id: "sm-1", dismiss_id: "sm-1", kind: "small_model_fail", summary: "小模型调用失败：gw / mini" }),
    ],
  });
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /<b>x<\/b>/);
  assert.match(h.bar.innerHTML, /&lt;b&gt;x&lt;\/b&gt;/);
  assert.match(h.bar.innerHTML, /a&quot;b/);
  assert.match(h.bar.innerHTML, /<a class="btn small ghost ta-biz" href="#\/auto\/hooks\/ext\/small-model">去换模型<\/a>/);
});
