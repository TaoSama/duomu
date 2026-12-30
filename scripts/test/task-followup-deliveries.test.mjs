// Follow-up delivery receipts (scheduled reviews and worker nudges) projected
// onto task panel rows.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const app = readAppSource();

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function loadTasksEnv(lang) {
  const ctx = { window: {}, globalThis: null, AbortController, AbortSignal, URLSearchParams };
  ctx.globalThis = ctx;
  const store = new Map([["collie.lang", lang]]);
  Object.assign(ctx, {
    document: { documentElement: { lang: "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: lang, languages: [lang] },
    localStorage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, String(v)) },
    Intl,
  });
  for (const file of ["i18n.js", "i18n-core.js", "i18n-chat.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  vm.runInNewContext(readWeb("icons.js"), ctx);
  // Browser globals live on window; the isolated vm needs them on the root too.
  ctx.duomuIcons = ctx.window.duomuIcons;
  for (const file of ["tasks.js", "task-delivery.js", "delivery-receipts.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  return ctx;
}

function makePanelCtx(ctx, overrides = {}) {
  const panel = vm.createContext({
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    taskGoals: () => ({ count: null, html: "" }),
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} },
    window: { ...ctx.window, duomuWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    globalThis: ctx,
    duomuTaskDelivery: ctx.window.duomuTaskDelivery,
    duomuDeliveryReceipts: ctx.window.duomuDeliveryReceipts,
    ico: ctx.window.duomuIcons.svg,
    sup: { workbench: true },
    taskFiles: [],
    taskParseCache: ctx.window.duomuTasks.parseCache(),
    taskFollowup: {},
    taskFollowupDeliveries: {},
    taskTab: "active",
    foldedTaskGroups: new Set(),
    taskCompletions: { snapshot: () => ({ tasks: [] }) },
    activePending: () => [],
    isOpenTask: () => true,
    taskWorkers: () => [],
    workerStatus: (w) => w.status,
    workerBusy: () => false,
    taskChipHTML: () => '<a class="chip tp-chip" href="#/p/w1">worker-1</a>',
    // Fixtures carry +08:00 offsets; pin the zone so assertions hold on UTC CI runners.
    hhmm: (t) => new Date(t).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone: "Asia/Shanghai" }),
    esc: String,
    ...overrides,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  return panel;
}

const taskPath = "tasks/e2e-linux.md";
const follow = { [taskPath]: { status: "review", detail: "核对截图差异", next_at: "2026-12-11T21:30:00+08:00", version: 1 } };
const file = { name: taskPath, text: "# e2e-linux · Linux 端到端验收\n- 下一步：补齐截图" };
const deliveries = [
  { kind: "nudge", trigger_id: "t9102", target: "worker-e2e", receipt: { state: "queued", received: "2026-12-11T20:10:00+08:00" } },
  { kind: "nudge", trigger_id: "t9088", target: "worker-e2e", receipt: { state: "in_session", received: "2026-12-11T19:28:00+08:00" } },
  { kind: "review", trigger_id: "t9071", target: "collie", receipt: { state: "delivered", received: "2026-12-11T19:27:00+08:00" } },
];

test("task row shows review and nudge deliveries with kind, target, state and time", () => {
  const ctx = loadTasksEnv("zh");
  const panel = makePanelCtx(ctx, {
    taskFiles: [file],
    taskFollowup: follow,
    taskFollowupDeliveries: { [taskPath]: deliveries },
  });
  const html = panel.taskPanelHTML();
  assert.match(html, /<div class="tp-deliveries">/);
  assert.match(html, /data-delivery-trigger="t9102"/);
  assert.match(html, /催办 · worker-e2e/);
  assert.match(html, /核查 · Duomu/);
  assert.match(html, /class="delivery-receipt wait"[\s\S]*?排队/);
  assert.match(html, /class="delivery-receipt ok"[\s\S]*?已送进会话/);
  assert.match(html, /class="delivery-receipt ok"[\s\S]*?已送达/);
  assert.match(html, /<time class="tp-delivery-time">20:10<\/time>/);
});

test("task row without follow-up deliveries renders no delivery block", () => {
  const ctx = loadTasksEnv("zh");
  const panel = makePanelCtx(ctx, { taskFiles: [file], taskFollowup: follow });
  assert.doesNotMatch(panel.taskPanelHTML(), /tp-deliveries/);
});

test("delivery labels are bilingual and rows without a state are skipped", () => {
  const en = loadTasksEnv("en");
  const panel = makePanelCtx(en, {
    taskFiles: [file],
    taskFollowup: follow,
    taskFollowupDeliveries: {
      [taskPath]: [
        { kind: "review", trigger_id: "t1", target: "collie", receipt: { state: "offline", received: "2026-12-11T20:10:00+08:00" } },
        { kind: "nudge", trigger_id: "t2", target: "w1", receipt: {} },
      ],
    },
  });
  const html = panel.taskPanelHTML();
  assert.match(html, /Review · Duomu/);
  assert.match(html, /Waiting for computer/);
  assert.doesNotMatch(html, /data-delivery-trigger="t2"/);
});

test("shown time follows the latest milestone, not the queue time", () => {
  const ctx = loadTasksEnv("zh");
  // Same nudge at two stages: queued shows queue time, then in_session shows
  // the later confirmation milestone even though received stays unchanged.
  const panel = makePanelCtx(ctx, {
    taskFiles: [file],
    taskFollowup: follow,
    taskFollowupDeliveries: {
      [taskPath]: [
        { kind: "nudge", trigger_id: "t-queued", target: "w1",
          receipt: { state: "queued", received: "2026-12-11T20:10:00+08:00" } },
        { kind: "nudge", trigger_id: "t-settled", target: "w1",
          receipt: { state: "in_session", received: "2026-12-11T20:10:00+08:00", started: "2026-12-11T20:12:00+08:00", confirmed: "2026-12-11T20:15:00+08:00", finished: "2026-12-11T20:15:01+08:00" } },
      ],
    },
  });
  const html = panel.taskPanelHTML();
  const row = (id) => html.match(new RegExp(`<div class="tp-delivery" data-delivery-trigger="${id}"[\\s\\S]*?</div>`))[0];
  assert.match(row("t-queued"), /20:10/);
  // finished wins over confirmed/started/received.
  assert.match(row("t-settled"), /20:15/);
  assert.doesNotMatch(row("t-settled"), /20:10|20:12/);
});

test("a late confirmation after unknown beats the earlier finished time", () => {
  const ctx = loadTasksEnv("zh");
  // unknown flow: finished was recorded first, then a late confirmation
  // arrives afterwards; the row must show the newer milestone.
  const panel = makePanelCtx(ctx, {
    taskFiles: [file],
    taskFollowup: follow,
    taskFollowupDeliveries: {
      [taskPath]: [
        { kind: "nudge", trigger_id: "t-late", target: "w1",
          receipt: { state: "delivered", received: "2026-12-11T20:10:00+08:00", finished: "2026-12-11T20:14:00+08:00", confirmed: "2026-12-11T20:15:00+08:00" } },
      ],
    },
  });
  const html = panel.taskPanelHTML();
  const row = html.match(/<div class="tp-delivery" data-delivery-trigger="t-late"[\s\S]*?<\/div>/)[0];
  assert.match(row, /20:15/);
  assert.doesNotMatch(row, /20:14/);
});
