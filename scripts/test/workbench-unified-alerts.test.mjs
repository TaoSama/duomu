import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { loadAlerts } from "./resource-alerts-harness.mjs";

function loadWorkbenchStatus(globals = {}) {
  const ctx = vm.createContext({
    window: {},
    Date,
    Intl,
    Math,
    Number,
    String,
    Object,
    Array,
    Set,
    Map,
    JSON,
    encodeURIComponent,
    ...globals,
  });
  ctx.globalThis = ctx;
  for (const file of [
    "i18n.js",
    "i18n-automation.js",
    "i18n-server.js",
    "i18n-workbench.js",
    "top-alert-model.js",
    "workbench-shell.js",
    "workbench-text.js",
    "workbench-today-data.js",
    "workbench-today-status.js",
  ]) {
    const src = new URL(`../../web/${file}`, import.meta.url);
    vm.runInContext(readFileSync(src, "utf8"), ctx, { filename: src.pathname });
  }
  return ctx;
}

test("Workbench Today alerts sync dismiss and snooze bidirectionally with top alert bar and ignore recovered history", async () => {
  const now = new Date("2026-12-29T12:05:00+08:00");
  const alert = {
    id: "delivery:collie",
    machine_id: "hub",
    machine: "hub",
    kind: "delivery_fail",
    severity: "danger",
    summary: "没能把消息送进 Duomu 的终端（#t91088）",
    reason: "终端写入超时，未确认收到",
    since: "2026-12-29T12:02:00+08:00",
    dismiss_id: "dismiss-live-91088",
    entry_id: "e-live",
  };
  let agendaRefreshes = 0;
  const h = loadAlerts({ alerts: [alert] });
  h.shared.view = "wb";
  h.shared.workbench = { refreshAgenda() { agendaRefreshes++; } };
  h.exported.renderResourceAlerts();

  const ctx = loadWorkbenchStatus();
  const renderWb = () => ctx.window.duomuWorkbenchTodayStatus.render({
    esc: (v) => String(v ?? ""),
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    rows: [
      { id: "e-old-1", kind: "alert", title: "没能把消息送进 Duomu 的终端（#t90701）", source: "Duomu · 事件", at: "2026-12-29T03:41:00+08:00" },
      { id: "e-old-2", kind: "alert", title: "Duomu 连着 3 次没能启动，还在自动重试", source: "Duomu · 事件", at: "2026-12-29T09:04:00+08:00" },
    ],
    pending: new Map(),
    state: {
      alerts: h.exported.activeAlertItems.filter((item) => item.sev !== "info"),
      alertInlineSnoozeId: h.exported.topAlertInlineSnoozeId || "",
      activity: [],
      inboxAttention: [],
    },
    now,
    outcomes: [],
  });

  // 1) Renders active unified alert with interactive controls, never stale historical entries.
  const initialHTML = renderWb();
  assert.match(initialHTML, /没能把消息送进 Duomu 的终端（#t91088）/);
  assert.match(initialHTML, /data-ta-snooze-open="delivery:collie"/);
  assert.match(initialHTML, /data-resource-dismiss="dismiss-live-91088"/);
  assert.doesNotMatch(initialHTML, /data-resource-mute/, "runtime delivery_fail alert omits push mute icon");
  assert.doesNotMatch(initialHTML, /#t90701|连着 3 次没能启动/, "recovered historical chat errors are never surfaced as active exceptions");

  // 2) Opening inline snooze from Workbench Today expands the shared inline snooze capsule.
  const openBtn = { dataset: { taSnoozeOpen: "delivery:collie" } };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-snooze-open]" ? openBtn : null) },
  });
  assert.equal(h.exported.topAlertInlineSnoozeId, "delivery:collie");
  assert.ok(agendaRefreshes > 0);
  const inlineHTML = renderWb();
  assert.match(inlineHTML, /class="ta-inline-snooze"/);
  assert.match(inlineHTML, /data-ta-pick="1h"/);

  // 3) Picking 1h snooze hides alert from BOTH top alert bar and Workbench Today simultaneously.
  const pickBtn = { dataset: { taPick: "1h", itemId: "delivery:collie" } };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-pick]" ? pickBtn : null) },
  });
  assert.equal(h.bar.hidden, true);
  assert.equal(h.exported.activeAlertItems.length, 0);
  assert.doesNotMatch(renderWb(), /#t91088/);

  // 4) Restoring from top alert bar recall unsnoozes BOTH top bar and Workbench Today.
  const M = h.model;
  M.writeSnoozed(M.unsnoozeItem(M.readSnoozed(), "delivery:collie"));
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(renderWb(), /#t91088/);

  // 5) Dismissing from Workbench Today POSTs unified dismiss endpoint and syncs removal to both views.
  const dismissBtn = {
    dataset: { taDismiss: "delivery:collie", resourceDismiss: "dismiss-live-91088" },
    getAttribute: () => null,
  };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-dismiss], [data-resource-dismiss]" ? dismissBtn : null) },
  });
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls)), [{ url: "/api/super/resource-alert/dismiss", opts: { body: { id: "dismiss-live-91088" } } }]);
  h.shared.sup.resource_alerts = [{ ...alert, dismissed: true }];
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, true);
  assert.doesNotMatch(renderWb(), /#t91088/);
});

test("Workbench Today alerts localize runtime failure copy cleanly in EN without Han leakage", () => {
  const ctx = loadWorkbenchStatus();
  ctx.DuomuI18n.setLang("en");
  const now = new Date("2026-12-29T12:05:00Z");
  const html = ctx.window.duomuWorkbenchTodayStatus.render({
    esc: (v) => String(v ?? ""),
    ico: () => "",
    rows: [],
    pending: new Map(),
    state: {
      resource_alerts: [
        {
          id: "router:launch",
          machine_id: "hub",
          machine: "hub",
          kind: "router_launch_fail",
          severity: "danger",
          summary: "Duomu 连着 3 次没能启动，还在自动重试",
          reason: "agent_not_ready",
          since: now.toISOString(),
          dismiss_id: "d-launch",
        },
        {
          id: "delivery:collie",
          machine_id: "hub",
          machine: "hub",
          kind: "delivery_fail",
          severity: "danger",
          summary: "没能把消息送进 Duomu 的终端（#t91088）",
          reason: "终端写入超时，未确认收到",
          since: now.toISOString(),
          dismiss_id: "d-deliv",
        },
      ],
      activity: [{ title: "Long task", detail: "Detailed status", statusLabel: "Working", at: now.toISOString(), href: "#/p/1" }],
      inboxAttention: [],
    },
    now,
    outcomes: [],
  });
  assert.match(html, /Duomu failed to start 3 times in a row, retrying/);
  assert.match(html, /Couldn't deliver message to Duomu's terminal \(#t91088\)/);
  assert.match(html, /Terminal write timed out without confirmation/);
  assert.doesNotMatch(html, /[\u4e00-\u9fff]/, "EN workbench today status must have zero Han leakage");
});

test("Workbench Today CSS clamps titles to 1 line and details to 2 lines across all status cards", () => {
  const css = readFileSync(new URL("../../web/workbench-today-status.css", import.meta.url), "utf8");
  assert.match(css, /\.wb-today-item-head\s*>\s*strong\.tm-title\s*\{[\s\S]*text-overflow:\s*ellipsis;[\s\S]*white-space:\s*nowrap;/);
  assert.match(css, /\.wb-today-item-foot\s*>\s*\.meta\s*\{[\s\S]*-webkit-line-clamp:\s*2;[\s\S]*overflow:\s*hidden;/);
  assert.doesNotMatch(css, /\.wb-today-attention\s+\.wb-today-item-copy/, "clamping must apply uniformly across all Today cards, not only attention");
});
