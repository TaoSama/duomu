// web/app-resource-alerts.js regression: EN i18n templates, Go reset_hint
// variants, long dual-rule usage truncation, normSup truncated/bare frames,
// and primary_ready display-only dismissal.
// node --test scripts/test/resource-alerts-i18n-sse.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "./page-vm.mjs";
import { alert, loadAlerts, readWeb } from "./resource-alerts-harness.mjs";

test("English localization strips Chinese from real alert templates and all Go failover reset_hint variants including title attr", () => {
  const resetHints = [
    "等待配额明天 09:00 重置",
    "等待模型配额于 12月24日 09:00 重置",
    "12月24日 09:00",
    "12月24日",
    "今日 21:00",
    "明日 01:08",
    "3 天后重置",
    "可于 today 23:50 后重试",
    "today 23:50 后重试",
    "03:02 UTC 后重试",
    "11:02 UTC后重试",
    "11:02 UTC (in 3h15m) 后重试。",
    "可于 12月24日 09:00 后重试",
    "可于 今日 23:50 后重试",
    "今日 23:50 后重试",
    "可于 明日 01:08 后重试",
    "明日 01:08 后重试",
    "可于 11:02 UTC (in 3h15m)",
    "30分钟后重试",
    "2小时后重试",
    "1天后重试",
    "请稍后重试",
  ];
  for (const resetHint of resetHints) {
    const h = loadAlerts({
      lang: "en",
      realI18n: true,
      alerts: [
        alert({
          id: "sm-real",
          kind: "small_model_fail",
          summary: "小模型调用失败：未命名提供方 / gpt-4o-mini",
          reason: "近 10 分钟失败 4/5 次（80%，15:18–15:21）；使用方：飞书规则「Alerts」、微信规则「Tickets」、知识库整理等 4 项；最近报错：上游返回 HTTP 429（请求限流或额度不足）；建议：到「自动化 → 接入 → 小模型」、对应消息回复规则或「自动化 → 知识库 → 设置」切换模型",
        }),
        alert({
          id: "small-model-tunnel:node-a",
          machine_id: "node-a",
          machine: "node-a",
          kind: "small_model_tunnel",
          severity: "warn",
          summary: "节点隧道异常（小模型调用受影响）：node-a",
          reason: "连续失败 3 次（15:18–15:21）；使用方：飞书规则「Alerts」；最近报错：节点隧道超时；建议：检查节点 node-a 的网络连接与运行状态，无需更换模型",
        }),
        alert({
          id: "ra-real",
          kind: "resource_critical",
          summary: "hub 资源危险（已暂停新派活）",
          reason: "可用内存 1.2 GiB / 32.0 GiB (3.8%)，PSI full=12.4；1m 负载 14.50 / 8 核",
        }),
        alert({
          id: "node-real",
          kind: "node_offline",
          summary: "gpu-01 离线（有正在运行的任务）",
          reason: "已离线 12m0s",
        }),
        alert({
          id: "cache-real",
          kind: "cache_low",
          severity: "warn",
          summary: "Router 会话 abcd1234 提示词缓存命中率 12%，连续 20 次低于 80%",
          reason: "hub；建议手动检查网关或账号",
        }),
        alert({
          id: "router:problem",
          kind: "router_problem",
          severity: "danger",
          summary: "Duomu 再次卡住，可以查看终端或点「换 Agent 重试」。",
          reason: "",
        }),
        alert({
          id: "delivery:wk-1",
          kind: "delivery_fail",
          severity: "danger",
          summary: "没能把消息送进 wk-1 的终端（已自动重试 2 次，#t91100）「check build」",
          reason: "消息停在输入框里，没有提交",
        }),
        alert({
          id: "delivery:wk-2",
          kind: "delivery_fail",
          severity: "danger",
          summary: "2 条消息未送进 wk-2 的终端（#t91101、#t91102）",
          reason: "飞书附件拉取超时或扩展暂不可用，重试窗口已耗尽",
        }),
        alert({
          id: "router:launch",
          kind: "router_launch_fail",
          severity: "danger",
          summary: "Duomu 起不来",
          reason: "mac 上没装 Codex（找不到 codex 命令）。装上它，或在 自动化 → 设置 → Duomu 自己 里换一个 agent",
        }),
      ],
      router: {
        fallback: {
          phase: "active",
          current_slot_id: "fb_1",
          current_slot_number: 1,
          current: { kind: "codex", alias: "codex-pool" },
          primary_cooldown_end: new Date(Date.now() + 3600_000).toISOString(),
          reset_hint: resetHint,
        },
      },
    });
    h.exported.renderResourceAlerts();
    assert.doesNotMatch(h.bar.innerHTML, /[\u4e00-\u9fff]/, `English HTML leaked Chinese for hint "${resetHint}": ${h.bar.innerHTML}`);
    assert.match(h.bar.innerHTML, /2 undelivered to wk-2 \(#t91101, #t91102\)/);
    assert.match(h.bar.innerHTML, /Upstream HTTP 429/);
    assert.match(h.bar.innerHTML, /Primary reset hint:/);
  }
});

test("R4 P1#1: long dual-rule usage (33 'a' + support) and legacy truncated '等 …' never leak Chinese in EN", () => {
  const fixedGoReason = `连续失败 3 次（17:00–17:02）；使用方：飞书规则「${"a".repeat(26)} …」等 2 项；最近报错：上游返回 HTTP 502（上游网关异常）；建议：到「自动化 → 接入 → 小模型」或「接入 → 飞书 → 消息回复规则」切换模型`;
  const legacyTruncatedReason = `连续失败 3 次（17:00–17:02）；使用方：飞书规则「${"a".repeat(33)}」等 …；最近报错：上游返回 HTTP 502（上游网关异常）；建议：到「自动化 → 接入 → 小模型」或「接入 → 飞书 → 消息回复规则」切换模型`;

  for (const [label, reason, wantFragment] of [
    ["fixed Go output", fixedGoReason, "(2 total)"],
    ["legacy truncated 等 …", legacyTruncatedReason, "(and more)"],
  ]) {
    const h = loadAlerts({
      lang: "en",
      realI18n: true,
      alerts: [
        alert({
          id: "sm-long-rule",
          kind: "small_model_fail",
          summary: "小模型调用失败：gw-502 / mini-502",
          reason,
        }),
      ],
    });
    h.exported.renderResourceAlerts();
    assert.doesNotMatch(h.bar.innerHTML, /[\u4e00-\u9fff]/, `${label} leaked Chinese: ${h.bar.innerHTML}`);
    assert.ok(h.bar.innerHTML.includes(wantFragment), `${label} missing ${wantFragment}: ${h.bar.innerHTML}`);
  }
});

test("primary_ready keeps explicit business buttons and X only closes the notice", async () => {
  const h = loadAlerts({
    lang: "en",
    realI18n: true,
    alerts: [],
    router: {
      fallback: {
        phase: "primary_ready",
        primary: { kind: "claude", alias: "ccl5" },
        current: { kind: "agy", alias: "agyn" },
        current_slot_id: "fb_1",
        current_slot_number: 1,
        ready_dismissed_at: "0001-01-01T00:00:00Z",
      },
    },
  });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /data-fallback-action="restore"/);
  assert.match(h.bar.innerHTML, /data-fallback-action="dismiss"/);
  assert.match(h.bar.innerHTML, /data-ta-snooze-open="router:failover"/);
  assert.match(h.bar.innerHTML, /data-ta-dismiss="router:failover"/);
  await h.clickDismiss("router:failover");
  assert.equal(h.bar.hidden, true);
  assert.deepEqual(h.apiCalls, []);
});

test("R3 P1#1: normSup preserves alerts, failover, snoozes, and header recall across truncated and bare {} super frames", async () => {
  const presSrc = readWeb("app-notifications-presence.js");
  const nsStart = presSrc.indexOf("  function normSup(");
  const nsEnd = presSrc.indexOf("\n  const isWorker =", nsStart);
  assert.ok(nsStart >= 0 && nsEnd > nsStart);

  const a1 = alert({ id: "ra-1", kind: "resource_critical", summary: "hub 资源危险（已暂停新派活）", since: "2026-12-23T07:00:00.000Z" });
  const a2 = alert({ id: "sm-1", kind: "small_model_fail", summary: "小模型调用失败：gw / mini", since: "2026-12-23T07:00:00.000Z" });
  const fb = { phase: "active", current_slot_id: "fb_1", current_slot_number: 1, switch_gen: 1, current: { kind: "codex", alias: "codex-pool" } };
  const h = loadAlerts({ alerts: [a1, a2], router: { status: "idle", fallback: fb } });
  const { normSup } = vm.runInNewContext(
    presSrc.slice(nsStart, nsEnd) + "\n({ normSup })",
    { shared: h.shared, pinnedLocal: new Map(), AT_BOTTOM_PX: 36, hydratedWorkerCache: new Map(), sameWorkerGeneration: () => false },
  );

  h.shared.sup = normSup({ pending: [], resource_alerts: [a1, a2], router: { status: "idle", fallback: fb } });
  assert.equal(h.shared.sup.liveAlerts, true);
  assert.equal(h.shared.sup.liveFallback, true);
  h.exported.renderResourceAlerts();

  await h.clickSnoozeOpen("ra-1");
  await h.clickSnoozePick("ra-1", "1h");
  await h.clickSnoozeOpen("sm-1");
  await h.clickSnoozePick("sm-1", "change");
  assert.equal(h.recallBtn.hidden, false);
  assert.match(h.recallBtn.innerHTML, /<span class="ta-recall-badge">2<\/span>/);

  // 1) Truncated frame omitting resource_alerts and router.fallback
  h.shared.sup = normSup({ pending: [], router: { status: "working" } });
  assert.equal(h.shared.sup.liveAlerts, false);
  assert.equal(h.shared.sup.liveFallback, false);
  h.exported.renderResourceAlerts();
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 2, "truncated frame must keep 1h and change snoozes");
  assert.equal(h.recallBtn.hidden, false, "truncated frame must keep header recall button visible");
  assert.match(h.recallBtn.innerHTML, /<span class="ta-recall-badge">2<\/span>/);
  assert.doesNotMatch(h.bar.innerHTML, /data-alert-id="ra-1"|data-alert-id="sm-1"/);

  // 2) Bare {} frame
  h.shared.sup = normSup({});
  assert.equal(h.shared.sup.liveAlerts, false);
  assert.equal(h.shared.sup.liveFallback, false);
  h.exported.renderResourceAlerts();
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 2, "bare {} frame must keep snoozes");
  assert.equal(h.recallBtn.hidden, false, "bare {} frame must keep header recall button visible");
  assert.match(h.recallBtn.innerHTML, /<span class="ta-recall-badge">2<\/span>/);

  // 3) Replay same alerts -> stay snoozed, do not pop up early
  h.shared.sup = normSup({ pending: [], resource_alerts: [a1, a2], router: { status: "idle", fallback: fb } });
  h.exported.renderResourceAlerts();
  assert.doesNotMatch(h.bar.innerHTML, /data-alert-id="ra-1"|data-alert-id="sm-1"/);
  assert.match(h.recallBtn.innerHTML, /<span class="ta-recall-badge">2<\/span>/);

  // 4) Authoritative recovery frame -> clears snoozes, then new since pops up immediately
  h.shared.sup = normSup({ pending: [], resource_alerts: [], router: { status: "idle", fallback: { phase: "" } } });
  h.exported.renderResourceAlerts();
  assert.equal(Object.keys(h.model.readSnoozed(h.storage)).length, 0);
  assert.equal(h.recallBtn.hidden, true);

  const a1Next = { ...a1, since: "2026-12-23T08:15:00.000Z" };
  h.shared.sup = normSup({ pending: [], resource_alerts: [a1Next], router: { status: "idle", fallback: { phase: "" } } });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /data-alert-id="ra-1"/);
});

test("small_model_tunnel alert localizes cleanly across zh -> en -> zh language switches without switch-model CTA", () => {
  const h = loadAlerts({
    lang: "zh",
    realI18n: true,
    alerts: [
      alert({
        id: "small-model-tunnel:node-a",
        dismiss_id: "smt-lang",
        machine_id: "node-a",
        machine: "node-a",
        kind: "small_model_tunnel",
        severity: "warn",
        summary: "节点隧道异常（小模型调用受影响）：node-a",
        reason: "连续失败 3 次（15:18–15:21）；使用方：飞书规则「Alerts」；最近报错：节点隧道断连；建议：检查节点 node-a 的网络连接与运行状态，无需更换模型",
      }),
    ],
  });
  h.exported.renderResourceAlerts();
  assert.match(h.bar.innerHTML, /节点隧道异常（小模型调用受影响）：node-a/);
  assert.match(h.bar.innerHTML, /节点隧道断连/);
  assert.doesNotMatch(h.bar.innerHTML, /href="#\/auto\/hooks\/ext\/small-model"/);

  h.i18n.setLang("en");
  assert.doesNotMatch(h.bar.innerHTML, /[\u4e00-\u9fff]/, `EN leaked Chinese: ${h.bar.innerHTML}`);
  assert.match(h.bar.innerHTML, /Node tunnel issue \(small model affected\): node-a/);
  assert.match(h.bar.innerHTML, /Node tunnel disconnected/);
  assert.match(h.bar.innerHTML, /no need to switch model/);
  assert.doesNotMatch(h.bar.innerHTML, /href="#\/auto\/hooks\/ext\/small-model"/);

  h.i18n.setLang("zh");
  assert.match(h.bar.innerHTML, /节点隧道异常（小模型调用受影响）：node-a/);
  assert.match(h.bar.innerHTML, /无需更换模型/);
});
