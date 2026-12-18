// web/app-resource-alerts.js regression: appearance, single-alert dismissal,
// all-muted state, mute API fan-out/optimistic update, failure toast, and
// automatic recovery disappearance with task-dock relayout.
// node --test scripts/test/resource-alerts-unit.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-resource-alerts.js", import.meta.url), "utf8");
const esc = (value) => String(value ?? "").replace(/[&<>"']/g, (c) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[c]));

function loadAlerts(options = {}) {
  const dockSyncs = [];
  const toasts = [];
  const busyCalls = [];
  const apiCalls = [];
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
  };
  const alerts = options.alerts ?? [];
  const shared = {
    $: (selector) => (selector === "#resource-alert-bar" ? bar : null),
    esc,
    ico: () => "<svg class='ico'></svg>",
    tx: (key, zh, vars) => String(zh).replace(/\{(\w+)\}/g, (_, name) => vars?.[name] ?? ""),
    sup: { resource_alerts: alerts },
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
    console,
    Date,
    Promise,
    DuomuI18n: { getLang: () => options.lang ?? "zh" },
    duomuApp: { register: (gen) => { iterator = gen(shared); } },
  };
  vm.createContext(sandbox);
  vm.runInContext(source, sandbox);
  const exported = iterator.next().value;
  iterator.next();
  const click = async (target, id) => {
    const button = {
      disabled: false,
      dataset: { resourceDismiss: id },
      attrs: new Map(),
      setAttribute(k, v) { this.attrs.set(k, v); },
      removeAttribute(k) { this.attrs.delete(k); },
      getAttribute(k) { return this.attrs.get(k) ?? null; },
    };
    const event = { target: { closest: (selector) => (selector === target ? button : null) } };
    await bar.listeners.click(event);
    return button;
  };
  const clickMute = () => click("[data-resource-mute]");
  const clickDismiss = (id) => click("[data-resource-dismiss]", id);
  return { exported, shared, bar, dockSyncs, toasts, busyCalls, apiCalls, clickMute, clickDismiss };
}

const alert = (over = {}) => ({
  id: "ra-1", machine_id: "hub", kind: "resource_critical", severity: "danger",
  summary: "hub 资源危险", reason: "内存 6%", ...over,
});

test("no alerts hides and empties the bar and syncs the dock once", () => {
  const h = loadAlerts({ alerts: [] });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
  assert.equal(h.bar.children, 1);
  assert.equal(h.dockSyncs.length, 1);
});

test("a single alert shows summary, reason, log deep link, and mute action", () => {
  const h = loadAlerts({ alerts: [alert()] });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /hub 资源危险/);
  assert.match(h.bar.innerHTML, /内存 6%/);
  assert.match(h.bar.innerHTML, /href="#\/auto\/events\/logs\?cat=alert"/);
  assert.match(h.bar.innerHTML, /data-resource-mute/);
  assert.match(h.bar.innerHTML, /暂时静音 2h/);
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-mute[^>]*disabled/);
  assert.equal(h.dockSyncs.length, 1);
});

test("multiple alerts show their own summaries, reasons and close buttons with shared mute", () => {
  const h = loadAlerts({
    alerts: [
      alert({ dismiss_id: "first", machine_id: "hub", reason: "内存不足" }),
      alert({ dismiss_id: "second", id: "ra-2", machine_id: "mac", kind: "disk_full", summary: "mac 磁盘满", reason: "磁盘 99%" }),
    ],
  });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /内存不足.*data-resource-dismiss="first"/s);
  assert.match(h.bar.innerHTML, /磁盘 99%.*data-resource-dismiss="second"/s);
  assert.match(h.bar.innerHTML, /全部静音 2h/);
});

test("multiple incidents on one machine render separately", () => {
  const h = loadAlerts({
    alerts: [
      alert({ id: "resource-1", reason: "内存不足" }),
      alert({ id: "node-1", kind: "node_offline", summary: "hub 离线", reason: "已离线 3m" }),
    ],
  });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /hub 资源危险.*内存不足/s);
  assert.match(h.bar.innerHTML, /hub 离线.*已离线 3m/s);
});

test("dismiss posts only the selected incident and applies visibility from the next snapshot", async () => {
  const first = alert({ dismiss_id: "first" });
  const second = alert({ id: "ra-2", dismiss_id: "second", summary: "另一条告警" });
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
  assert.match(h.bar.innerHTML, /全部静音 2h/);
  h.shared.sup.resource_alerts[1] = { ...second, dismissed: true };
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
});

test("a failed dismiss leaves the row visible and enables retry", async () => {
  const h = loadAlerts({ alerts: [alert({ dismiss_id: "first" })], apiError: new Error("dismiss failed") });
  h.exported.renderResourceAlerts();
  const button = await h.clickDismiss("first");
  assert.match(h.bar.innerHTML, /data-resource-dismiss="first"/);
  assert.deepEqual(h.toasts, ["dismiss failed"]);
  assert.equal(button.getAttribute("aria-busy"), null);
});

test("dismissing the small model alert hides its switch-model link while another alert remains", async () => {
  const model = alert({
    id: "model-alert", dismiss_id: "model-incident", kind: "small_model_fail", summary: "小模型调用失败",
  });
  const other = alert({ dismiss_id: "resource-incident" });
  const h = loadAlerts({ alerts: [model, other] });
  const switchModelLink = /href="#\/auto\/hooks\/ext\/small-model">去换模型<\/a>/;
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, switchModelLink);

  await h.clickDismiss("model-incident");
  h.shared.sup.resource_alerts = [{ ...model, dismissed: true }, other];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /data-resource-dismiss="resource-incident"/);
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-dismiss="model-incident"/);
  assert.doesNotMatch(h.bar.innerHTML, switchModelLink);
});

const cacheAlert = (over = {}) => {
  const view = alert({
    kind: "cache_low",
    severity: "warn",
    summary: "Router 会话 sess-rou 提示词缓存命中率 10%，连续 20 次低于 80%",
    reason: "建议手动检查网关或账号",
    ...over,
  });
  return { ...view, reason: `${view.machine || view.machine_id}；${view.reason}` };
};

test("a single cache alert shows its summary once and keeps machine and advice", () => {
  const view = cacheAlert();
  const h = loadAlerts({ alerts: [view] });
  h.exported.renderResourceAlerts();
  const html = h.bar.innerHTML;
  assert.equal(html.split(`<strong>${view.summary}</strong>`).length - 1, 1, html);
  assert.match(html, /hub；建议手动检查网关或账号/);
});

test("cache alerts on multiple machines retain every session, machine and hit rate", () => {
  const h = loadAlerts({
    alerts: [
      cacheAlert({ id: "cache-1", machine_id: "node-a", machine: "node-a" }),
      cacheAlert({
        id: "cache-2", machine_id: "node-b", machine: "node-b",
        summary: "Worker worker-1 会话 sess-wor 提示词缓存命中率 45%，连续 20 次低于 80%",
      }),
    ],
  });
  h.exported.renderResourceAlerts();
  const html = h.bar.innerHTML;
  for (const text of ["node-a", "node-b", "Router 会话 sess-rou", "10%", "Worker worker-1", "sess-wor", "45%"]) {
    assert.ok(html.includes(text), `resource bar lost ${text}: ${html}`);
  }
});

test("multiple cache sessions on one machine retain the non-first session details", () => {
  const h = loadAlerts({
    alerts: [
      cacheAlert(),
      cacheAlert({
        id: "cache-2",
        summary: "Worker worker-1 会话 sess-wor 提示词缓存命中率 45%，连续 20 次低于 80%",
      }),
    ],
  });
  h.exported.renderResourceAlerts();
  const html = h.bar.innerHTML;
  for (const text of ["Router 会话 sess-rou", "10%", "Worker worker-1", "sess-wor", "45%"]) {
    assert.ok(html.includes(text), `resource bar lost ${text}: ${html}`);
  }
});

test("all alerts with a future muted_until render the disabled muted state", () => {
  const future = new Date(Date.now() + 60 * 60 * 1000).toISOString();
  const h = loadAlerts({ alerts: [alert({ muted_until: future })] });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /data-resource-mute disabled/);
  assert.match(h.bar.innerHTML, /已静音 2h/);
});

test("one expired mute among alerts keeps the action enabled", () => {
  const past = new Date(Date.now() - 60 * 1000).toISOString();
  const future = new Date(Date.now() + 60 * 60 * 1000).toISOString();
  const h = loadAlerts({
    alerts: [alert({ muted_until: past }), alert({ id: "ra-2", machine_id: "m2", muted_until: future })],
  });
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-mute disabled/);
});

test("mute fans out one POST per alert, applies the server muted_until, and re-renders disabled", async () => {
  const mutedUntil = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString();
  const h = loadAlerts({
    mutedUntil,
    alerts: [alert({ machine_id: "hub", kind: "resource_critical" }), alert({ id: "ra-2", machine_id: "mac", kind: "disk_full" })],
  });
  h.exported.renderResourceAlerts();
  const button = await h.clickMute();
  assert.equal(h.apiCalls.length, 2);
  assert.deepEqual(h.apiCalls.map((c) => c.url), [
    "/api/super/resource-alert/mute",
    "/api/super/resource-alert/mute",
  ]);
  assert.deepEqual(h.apiCalls.map((c) => ({ ...c.opts.body })), [
    { machine_id: "hub", kind: "resource_critical" },
    { machine_id: "mac", kind: "disk_full" },
  ]);
  assert.equal(h.busyCalls[0].on, true);
  assert.equal(h.busyCalls.at(-1).on, false);
  assert.equal(button.getAttribute("aria-busy"), null, "busy state is cleared in finally");
  assert.ok(h.shared.sup.resource_alerts.every((a) => a.muted_until === mutedUntil));
  assert.match(h.bar.innerHTML, /data-resource-mute disabled/);
  assert.match(h.bar.innerHTML, /已静音 2h/);
});

test("mute API failure toasts, clears busy, and keeps the bar usable", async () => {
  const h = loadAlerts({ alerts: [alert()], apiError: new Error("mute boom") });
  h.exported.renderResourceAlerts();
  await h.clickMute();
  assert.deepEqual(h.toasts, ["mute boom"]);
  assert.equal(h.busyCalls.at(-1).on, false);
  assert.match(h.bar.innerHTML, /暂时静音 2h/);
  assert.doesNotMatch(h.bar.innerHTML, /data-resource-mute disabled/);
});

test("identical snapshots do not rewrite the bar, but recovery to empty hides it", () => {
  const h = loadAlerts({ alerts: [alert()] });
  h.exported.renderResourceAlerts();
  const setsAfterFirst = h.bar.htmlSets;
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.htmlSets, setsAfterFirst, "signature cache skips identical render");
  assert.equal(h.dockSyncs.length, 1);

  // Automatic recovery: the next snapshot carries no alerts.
  h.shared.sup.resource_alerts = [];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
  assert.equal(h.bar.children, 1);
  assert.equal(h.dockSyncs.length, 2, "dock relayout runs again on disappearance");
});

test("alert strings are escaped in the bar markup", () => {
  const h = loadAlerts({ alerts: [alert({ summary: "<b>x</b>", reason: 'a"b' })] });
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /<b>x<\/b>/);
  assert.match(h.bar.innerHTML, /&lt;b&gt;x&lt;\/b&gt;/);
  assert.match(h.bar.innerHTML, /a&quot;b/);
  assert.doesNotMatch(h.bar.innerHTML, /#\/auto\/hooks\/ext\/small-model/);
});

test("small_model_fail alert adds switch-model entry link reusing ghost small button", () => {
  const h = loadAlerts({
    alerts: [alert({
      id: "small-model:prov_1:fast-mini",
      kind: "small_model_fail",
      summary: "小模型调用失败：gateway-a / fast-mini",
      reason: "连续失败 3 次（16:40–16:42）",
    })],
  });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /<a class="btn small ghost" href="#\/auto\/hooks\/ext\/small-model">去换模型<\/a>/);
  assert.match(h.bar.innerHTML, /href="#\/auto\/events\/logs\?cat=alert"/);
  assert.match(h.bar.innerHTML, /data-resource-mute/);
});
