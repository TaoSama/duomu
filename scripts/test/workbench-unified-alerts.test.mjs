import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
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
    "i18n-ext.js",
    "i18n-server.js",
    "i18n-workbench.js",
    "top-alert-model.js",
    "workbench-shell.js",
    "workbench-text.js",
    "workbench-snooze.js",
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

test("All backend alert templates localize cleanly across zh -> en -> zh switch with zero Han leakage in EN", () => {
  const now = new Date("2026-12-29T12:05:00Z");
  const backendAlertTemplates = [
    // 1. resource_critical (resource_alert.go:54, resource_state.go:336-349)
    {
      id: "resource:inc-1",
      kind: "resource_critical",
      severity: "danger",
      summary: "hub 资源危险（已暂停新派活）",
      reason: "可用内存 1.2 GiB / 32.0 GiB (3.8%)，PSI full=12.4；1m 负载 14.50 / 8 核",
    },
    // 2. node_offline (node_activity.go:384-385)
    {
      id: "node:inc-2",
      kind: "node_offline",
      severity: "danger",
      summary: "gpu-01 离线（有正在运行的任务）",
      reason: "已离线 12m0s",
    },
    // 3. cache_low (cache_guard.go:19,382,452-456)
    {
      id: "cache:hub:abcd1234",
      kind: "cache_low",
      severity: "warn",
      summary: "Router 会话 abcd1234 提示词缓存命中率 12%，连续 20 次低于 80%",
      reason: "hub；建议手动检查网关或账号",
    },
    // 4. small_model_fail & small_model_tunnel (small_model_alert.go)
    {
      id: "small-model:gw:mini",
      kind: "small_model_fail",
      severity: "danger",
      summary: "小模型调用失败：未命名提供方 / gpt-4o-mini",
      reason: "近 10 分钟失败 4/5 次（80%，15:18–15:21）；使用方：飞书规则「Alerts」、微信规则「Tickets」、知识库整理等 4 项；最近报错：上游返回 HTTP 429（请求限流或额度不足）；建议：到「自动化 → 接入 → 小模型」、对应消息回复规则或「自动化 → 知识库 → 设置」切换模型",
    },
    {
      id: "small-model-tunnel:node-a",
      kind: "small_model_tunnel",
      severity: "warn",
      summary: "节点隧道异常（小模型调用受影响）：node-a",
      reason: "连续失败 3 次（15:18–15:21）；使用方：飞书规则「Alerts」；最近报错：节点隧道超时；建议：检查节点 node-a 的网络连接与运行状态，无需更换模型",
    },
    // 5. router_launch_fail (self_heal.go, super_router.go, router_fallback_cold/launch/recovery.go, agents.go)
    {
      id: "router:launch:retry",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 连着 3 次没能启动，还在自动重试",
      reason: "agent_not_ready",
    },
    {
      id: "router:launch:missing-local",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 起不来",
      reason: "这台电脑上没装 Codex（找不到 codex 命令）。装上它，或在 自动化 → 设置 → Duomu 自己 里换一个 agent",
    },
    {
      id: "router:launch:missing-remote",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 起不来",
      reason: "mac-studio 上没装 Claude（找不到 claude 命令）。装上它，或在 自动化 → 设置 → Duomu 自己 里换一个 agent",
    },
    {
      id: "router:launch:offline",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 所在的电脑 mac-studio 一直没连上 hub，Duomu 起不来；连上后会自动启动",
      reason: "",
    },
    {
      id: "router:launch:sync",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "没能把 Duomu 的目录同步到 node-a：ssh timeout",
    },
    {
      id: "router:launch:cold-local",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "目标电脑 本机 未响应，请检查设备连接",
    },
    {
      id: "router:launch:cold-remote",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "目标电脑 node-b 未响应，请检查设备连接",
    },
    {
      id: "router:launch:cold-generic",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "目标电脑未响应，请检查设备连接",
    },
    {
      id: "router:launch:cold-state",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "主会话切换状态已变更",
    },
    {
      id: "router:launch:cold-mem",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "同步原会话记忆：i/o timeout",
    },
    {
      id: "router:launch:cold-cwd",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "无法确认主会话的启动目录",
    },
    {
      id: "router:launch:cold-dir",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "同步主会话目录：connection reset",
    },
    {
      id: "router:launch:cold-files",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "同步主会话启动文件：permission denied",
    },
    {
      id: "router:launch:cold-pane-name",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "无法确认新主会话的名称和窗格",
    },
    {
      id: "router:launch:cold-pane-changed",
      kind: "router_launch_fail",
      severity: "danger",
      summary: "Duomu 启动失败",
      reason: "新主会话的窗格已变更",
    },
    // 6. router_problem (super_watchdog.go:83, router_turn.go:266,306-323, self_heal.go:20)
    {
      id: "router:problem:stall",
      kind: "router_problem",
      severity: "danger",
      summary: "Duomu 再次卡住，可以查看终端或点「换 Agent 重试」。",
      reason: "",
    },
    {
      id: "router:problem:handoff",
      kind: "router_problem",
      severity: "danger",
      summary: "无法确认新会话收到了交接清单。可以换 Agent 重试。",
      reason: "",
    },
    {
      id: "router:problem:payload",
      kind: "router_problem",
      severity: "danger",
      summary: "请求体超限（413）。继续重试会增大请求体。请停掉旧会话，新开会话带上摘要继续。如需看图，先缩小图片体积。可点「换 Agent 重试」开启新会话。",
      reason: "",
    },
    {
      id: "router:problem:region",
      kind: "router_problem",
      severity: "danger",
      summary: "当前网络出口地区不受支持（常见为代理节点波动）。可切换代理后重试，或换 Agent 重试。",
      reason: "",
    },
    {
      id: "router:problem:err",
      kind: "router_problem",
      severity: "danger",
      summary: "Agent 的请求失败。可以检查登录、额度和网络，或换 Agent 重试。",
      reason: "",
    },
    {
      id: "router:problem:launch",
      kind: "router_problem",
      severity: "danger",
      summary: "Duomu 启动失败，请检查运行它的电脑和 Agent。",
      reason: "",
    },
    // 7. delivery_fail (trigger_delivery.go, worker_send_summary.go, delivery_timeout.go:158, worker_send_retry.go:206,215,221,261,280, super_delivery.go, prompt.go, lark_media_fetch.go)
    {
      id: "delivery:baseline",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-1 的终端（已自动重试 2 次，#t91100）「check build」",
      reason: "重试前无法读取终端屏幕和会话日志基线，未自动重发，请核对会话",
    },
    {
      id: "delivery:retry-status",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-2 的终端（#t91101）「deploy」",
      reason: "重试前无法读取终端状态，未自动重发，请核对会话",
    },
    {
      id: "delivery:retry-screen",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-3 的终端（共 2 条，已自动重试，涵盖 #t91102、#t91103）",
      reason: "重试前无法读取终端屏幕，未自动重发，请核对会话",
    },
    {
      id: "delivery:multi-front-count",
      kind: "delivery_fail",
      severity: "danger",
      summary: "2 条消息未送进 Duomu 的终端（#t91201、#t91202）",
      reason: "没能确认终端收到了这条消息",
    },
    {
      id: "delivery:retry-dialog",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-4 的终端（共 2 条，涵盖 #t91104、#t91105）",
      reason: "等待会话对话框确认超时，未自动重发，请核对会话",
    },
    {
      id: "delivery:retry-unconfirmed-input",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-5 的终端（#t91106）",
      reason: "输入框或待发队列已有未确认内容，未自动重发，请核对会话",
    },
    {
      id: "delivery:retry-log",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 wk-6 的终端",
      reason: "无法读取会话日志确认前次投递，未自动重发，请核对会话",
    },
    {
      id: "delivery:typed",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91107）",
      reason: "消息停在输入框里，没有提交",
    },
    {
      id: "delivery:missing",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91108）",
      reason: "终端里没看到这条消息",
    },
    {
      id: "delivery:unknown",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91109）",
      reason: "没能确认终端收到了这条消息",
    },
    {
      id: "delivery:interrupted",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91110）",
      reason: "Hub 重启或写入中断后无法确认终端是否收到，请核对后再决定是否重发",
    },
    {
      id: "delivery:rejected",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91111）",
      reason: "Duomu 拒绝了问题",
    },
    {
      id: "delivery:private-unconfirmed",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91112）",
      reason: "未能确认 Duomu 收到了问题",
    },
    {
      id: "delivery:draft",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91113）",
      reason: "无法确认终端是否收到草稿请求",
    },
    {
      id: "delivery:handoff",
      kind: "delivery_fail",
      severity: "danger",
      summary: "无法确认新会话收到了交接清单。未结算事件已保留，可以点「换 Agent 重试」。",
      reason: "无法确认交接清单已送达",
    },
    {
      id: "delivery:lark-media",
      kind: "delivery_fail",
      severity: "danger",
      summary: "没能把消息送进 Duomu 的终端（#t91114）",
      reason: "飞书附件拉取超时或扩展暂不可用，重试窗口已耗尽",
    },
  ].map((item, idx) => ({
    machine_id: "hub",
    machine: "hub",
    since: new Date(now.getTime() - idx * 1000).toISOString(),
    dismiss_id: `d-${idx}`,
    ...item,
  }));

  // 1) Verify Top Alert Bar across zh -> en -> zh live language switch.
  const h = loadAlerts({ lang: "zh", realI18n: true, alerts: backendAlertTemplates });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /重试前无法读取终端屏幕和会话日志基线/);
  assert.match(h.bar.innerHTML, /重试前无法读取终端状态/);
  assert.match(h.bar.innerHTML, /重试前无法读取终端屏幕，未自动重发/);

  h.i18n.setLang("en");
  assert.doesNotMatch(h.bar.innerHTML, /[\u4e00-\u9fff]/, `Top alert bar EN leaked Chinese: ${h.bar.innerHTML}`);
  assert.match(h.bar.innerHTML, /2 undelivered to Duomu \(#t91201, #t91202\)/);
  assert.match(h.bar.innerHTML, /Could not read terminal screen and session log baseline before retry/);
  assert.match(h.bar.innerHTML, /Could not read terminal status before retry/);
  assert.match(h.bar.innerHTML, /Could not read terminal screen before retry/);

  h.i18n.setLang("zh");
  assert.match(h.bar.innerHTML, /重试前无法读取终端屏幕和会话日志基线/);
  assert.match(h.bar.innerHTML, /Duomu 再次卡住/);

  // 2) Verify Workbench Today across zh -> en -> zh switch on the exact same full matrix.
  const ctx = loadWorkbenchStatus();
  const renderWb = () => ctx.window.duomuWorkbenchTodayStatus.render({
    esc: (v) => String(v ?? ""),
    ico: () => "",
    rows: [],
    pending: new Map(),
    state: {
      resource_alerts: backendAlertTemplates,
      activity: [{ title: "Long task", detail: "Detailed status", statusLabel: "Working", at: now.toISOString(), href: "#/p/1" }],
      inboxAttention: [],
    },
    now,
    outcomes: [],
  });

  ctx.DuomuI18n.setLang("zh");
  const zhHtml = renderWb();
  assert.match(zhHtml, /重试前无法读取终端屏幕和会话日志基线/);

  ctx.DuomuI18n.setLang("en");
  const enHtml = renderWb();
  assert.doesNotMatch(enHtml, /[\u4e00-\u9fff]/, `Workbench Today EN leaked Chinese: ${enHtml}`);
  assert.match(enHtml, /2 undelivered to Duomu \(#t91201, #t91202\)/);
  assert.match(enHtml, /Could not read terminal screen and session log baseline before retry/);
  assert.match(enHtml, /Could not read terminal status before retry/);
  assert.match(enHtml, /Could not read terminal screen before retry/);
  assert.match(enHtml, /Duomu stalled again/);

  ctx.DuomuI18n.setLang("zh");
  const zhAgainHtml = renderWb();
  assert.match(zhAgainHtml, /重试前无法读取终端屏幕和会话日志基线/);
  assert.match(zhAgainHtml, /Duomu 再次卡住/);
});

test("Workbench Today CSS clamps titles to 1 line and details to 2 lines across all status cards", () => {
  const css = readFileSync(new URL("../../web/workbench-today-status.css", import.meta.url), "utf8");
  assert.match(css, /\.wb-today-item-head\s*>\s*strong\.tm-title\s*\{[\s\S]*text-overflow:\s*ellipsis;[\s\S]*white-space:\s*nowrap;/);
  assert.match(css, /\.wb-today-item-foot\s*>\s*\.meta\s*\{[\s\S]*-webkit-line-clamp:\s*2;[\s\S]*overflow:\s*hidden;/);
  assert.doesNotMatch(css, /\.wb-today-attention\s+\.wb-today-item-copy/, "clamping must apply uniformly across all Today cards, not only attention");
});

test("extension alerts link directly to settings, keep details out of summaries and switch language live", () => {
  const alerts = [
    { extension_id: "github", summary: "GitHub 运行出错", reason: "unknown flag: --slurp" },
    { extension_id: "kb", summary: "知识库 启动失败", reason: "知识库运行代次已失效" },
  ].map((a) => ({ ...a, id: a.extension_id, dismiss_id: a.extension_id, kind: "extension", severity: "danger" }));
  const h = loadAlerts({ alerts, realI18n: true });
  const ctx = loadWorkbenchStatus();
  const wb = () => ctx.window.duomuWorkbenchTodayStatus.render({
    esc: String, ico: () => "", pending: new Map(), now: new Date(), outcomes: [],
    state: { alerts: h.exported.activeAlertItems },
  });
  h.exported.renderResourceAlerts();
  for (const lang of ["zh", "en", "zh"]) {
    h.i18n.setLang(lang);
    ctx.DuomuI18n.setLang(lang);
    assert.match(h.bar.innerHTML, lang === "zh" ? /GitHub 运行出错，点击查看设置/ : /GitHub encountered an error. View settings/);
    assert.match(h.bar.innerHTML, lang === "zh" ? /命令行工具.*不支持/ : /The command-line tool does not support/);
    assert.match(wb(), lang === "zh" ? /class="meta">点击查看设置</ : /class="meta">View settings</);
    assert.match(wb(), lang === "zh" ? /知识库 启动失败<\/strong>/ : /Knowledge Base failed to start<\/strong>/);
    for (const html of [h.bar.innerHTML, wb()]) {
      assert.match(html, /href="#\/auto\/hooks\/ext\/github"/);
      assert.match(html, /href="#\/auto\/hooks\/ext\/kb"/);
      assert.match(html, lang === "zh" ? /知识库 启动失败/ : /Knowledge Base failed to start/);
      assert.match(html, /data-ta-snooze-open="github"/);
      assert.match(html, /data-resource-dismiss="kb"/);
      assert.doesNotMatch(html, /data-resource-mute|>[^<]*--slurp/);
      if (lang === "en") assert.doesNotMatch(html, /\p{Script=Han}/u);
    }
  }
});

test("inline snooze state stays scoped to its active view and never leaks into parked Today or top bar", async () => {
  const alert = {
    id: "bulk:0",
    dismiss_id: "bulk:0",
    machine_id: "node-0",
    machine: "node-0",
    kind: "resource_critical",
    severity: "danger",
    summary: "node-0 资源危险（已暂停新派活）",
    since: "2026-12-29T12:00:00+08:00",
  };
  const staleCalls = [];
  const h = loadAlerts({ alerts: [alert] });
  h.shared.view = "collie";
  h.shared.tabShell = { parkedStale: (...ids) => staleCalls.push(ids) };
  h.exported.renderResourceAlerts();
  staleCalls.length = 0;

  // Opening inline snooze from #resource-alert-bar on #/duomu keeps topAlertInlineSnoozeId null
  // so a background-warmed/parked Today view (#v-wb) never paints a duplicate .ta-inline-snooze.
  const barBtn = { dataset: { taSnoozeOpen: "bulk:0" }, closest: (sel) => (sel === "#resource-alert-bar" ? {} : null) };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-snooze-open]" ? barBtn : null) },
  });
  assert.match(h.bar.innerHTML, /class="ta-inline-snooze"/);
  assert.equal(h.exported.topAlertInlineSnoozeId, null, "bar inline snooze must not leak to Workbench Today");
  assert.deepEqual(staleCalls, [], "opening bar inline snooze does not unnecessarily dirty parked Today");

  // Submitting 1h snooze from #resource-alert-bar marks parked Today stale so switching tabs drops the snoozed alert.
  const pickBtn = { dataset: { taPick: "1h", itemId: "bulk:0" } };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-pick]" ? pickBtn : null) },
  });
  assert.deepEqual(staleCalls, [["today"]], "committing snooze on #/duomu must mark parked Today stale");

  // Restore and switch to Today: opening inline snooze in #v-wb does not paint a duplicate capsule in #resource-alert-bar.
  const M = h.model;
  M.writeSnoozed(M.unsnoozeItem(M.readSnoozed(), "bulk:0"));
  h.shared.view = "wb";
  h.shared.workbench = { refreshAgenda() {} };
  h.exported.renderResourceAlerts();
  const wbBtn = { dataset: { taSnoozeOpen: "bulk:0" }, closest: (sel) => (sel === "#v-wb" ? {} : null) };
  await h.exported.handleTopAlertClick({
    stopPropagation() {},
    target: { closest: (sel) => (sel === "[data-ta-snooze-open]" ? wbBtn : null) },
  });
  assert.equal(h.exported.topAlertInlineSnoozeId, "bulk:0");
  assert.doesNotMatch(h.bar.innerHTML, /class="ta-inline-snooze"/, "Today inline snooze must not leak to #resource-alert-bar");
});
