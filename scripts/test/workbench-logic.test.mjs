import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const hour = 60 * 60 * 1000;
const day = 24 * hour;

function loadWorkbench(files, globals = {}) {
  const context = vm.createContext({ window: {}, ...globals });
  for (const file of files) {
    const source = new URL(`../../web/workbench-${file}.js`, import.meta.url);
    vm.runInContext(readFileSync(source, "utf8"), context, { filename: source.pathname });
  }
  return context.window;
}

test("Today classifies pending decisions, reviews, timers and errors in time order", () => {
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "snooze", "today-data"]);
  const now = new Date(2026, 10, 30, 12);
  const at = (hours) => new Date(now.getTime() + hours * hour).toISOString();
  const snapshot = {
    pending: [
      { id: "gated", summary: "检查配置", at: at(-4), options: ["继续"] },
      { id: "snoozed", summary: "最近部署", at: at(-4) },
      { id: "due", summary: "确认提醒", at: at(-4) },
      { id: "done", summary: "处理报告", at: at(-4) },
    ],
    entries: [
      { id: "asked", ref: "worker", role: "event", text: "Worker 请求确认", at: at(-3), ask: { pane: "p1" } },
      { id: "settled", role: "collie", text: "可以继续吗？", options: ["可以"], at: at(-2) },
      { id: "answer", role: "user", at: at(-1), re: { entry: "settled" } },
      { id: "e42", role: "event", text: "部署失败", tone: "error", at: at(0) },
      { id: "handoff", role: "user", text: "请接手工作台事项「检查配置」（待确认 gated）。\n\n请核对", at: at(-0.5) },
      { id: "removed", role: "event", text: "已删除的错误", tone: "error", at: at(0), removed: true },
    ],
    workers: [{ name: "worker", status: "blocked" }],
    triageReview: {
      snoozed: { state: "snoozed", at: now.getTime() + hour },
      due: { state: "snoozed", at: now.getTime() - 1 },
      done: { state: "done", at: now.getTime() - 1.5 * hour },
    },
  };
  const timers = [
    { id: "m1", enabled: false, text: "已触发的定时", last_run: at(-2), next_run: at(1) },
    { enabled: true, text: "定时检查：按 /data/config/check.md 处理", next_run: at(2) },
  ];
  const result = duomuWorkbenchTodayData.agendaItems(snapshot, timers, now);
  // A "done" mark kept by an older version hides nothing: only an answer settles.
  assert.equal(result.active, 4);
  assert.deepEqual(Array.from(result.ordered, ({ kind, title }) => [kind, title]), [
    ["need", "检查配置"],
    ["need", "处理报告"],
    ["need", "Worker 请求确认"],
    ["done", "已触发的定时"],
    ["done", "可以继续吗？"],
    ["need", "确认提醒"],
    ["alert", "部署失败"],
    ["snoozed", "最近部署"],
    ["event", "定时检查"],
  ]);
  assert.equal(result.ordered.find((row) => row.kind === "alert").href, "#/duomu?entry=e42");
  assert.equal(result.ordered.find((row) => row.title === "已触发的定时").href, "#/auto");
  const due = result.ordered.find((row) => row.id === "due");
  assert.equal(due.href, "#/wb/_/item/due");
  assert.equal(due.actionHref, "#/d/due");
  assert.equal(result.pending.get("due").review, undefined);
  assert.equal(result.pending.get("done").review, undefined);
  // Handing over is read from the shared chat, and leaves the item open.
  assert.equal(result.pending.get("gated").handedAt, at(-0.5));
  assert.equal(result.pending.get("due").handedAt, undefined);
  assert.equal(result.pending.get("snoozed").review.state, "snoozed");
});

test("Today keeps routine timers on the timeline and surfaces active unified alerts and decisions", () => {
  const wb = loadWorkbench(["text", "snooze", "today-data", "today-status"]);
  wb.duomuWorkbenchShell = { inboxPath: "#/auto/inbox", messagesPath: "#/wb/_/messages" };
  const now = new Date(2026, 10, 30, 12);
  const at = now.toISOString();
  const state = {
    workers: [],
    pending: [{ id: "e8", summary: "定时结果待确认", at }],
    entries: [
      { id: "e9", role: "event", tone: "error", text: "定时执行出错", at },
      { id: "e10", role: "event", tone: "error", text: "Duomu 连着 3 次没能启动，还在自动重试", at },
    ],
    resource_alerts: [
      {
        id: "delivery:collie",
        machine_id: "hub",
        machine: "hub",
        kind: "delivery_fail",
        severity: "danger",
        summary: "定时执行出错",
        reason: "终端写入超时",
        since: at,
        dismiss_id: "dismiss-e9",
        entry_id: "e9",
      },
      {
        id: "router:launch",
        machine_id: "hub",
        machine: "hub",
        kind: "router_launch_fail",
        severity: "danger",
        summary: "已关闭的历史告警",
        since: at,
        dismiss_id: "dismiss-old",
        dismissed: true,
      },
    ],
  };
  const timers = [
    { enabled: true, next_run: at, text: "正常预定时" },
    { enabled: false, last_run: at, text: "正常已触发" },
  ];
  const { ordered: rows, pending } = wb.duomuWorkbenchTodayData.agendaItems(state, timers, now);
  assert.ok(rows.some((row) => row.title === "正常预定时" && row.kind === "event"));
  assert.ok(rows.some((row) => row.title === "正常已触发" && row.kind === "done"));
  const html = wb.duomuWorkbenchTodayStatus.render({
    esc: (value) => String(value), ico: () => "", rows, pending, state, now, outcomes: [],
  });
  assert.doesNotMatch(html, /正常预定时|正常已触发/);
  assert.match(html, /#\/wb\/_\/item\/e8/);
  assert.match(html, /定时结果待确认/);
  assert.match(html, /#\/duomu\?entry=e9/);
  assert.match(html, /定时执行出错/);
  assert.match(html, /data-resource-dismiss="dismiss-e9"/);
  assert.match(html, /data-ta-snooze-open="delivery:collie"/);
  assert.doesNotMatch(html, /Duomu 连着 3 次没能启动/, "historical recovered error entry must not appear as active alert");
  assert.doesNotMatch(html, /已关闭的历史告警/, "dismissed unified alert must stay hidden");
});

function loadWorkbenchActivity(globals) {
  const source = readAppSource();
  const start = source.indexOf("  function workbenchActivity(");
  const end = source.indexOf("  function workbenchInboxAttention(", start);
  assert.ok(start >= 0 && end > start);
  const ctx = vm.createContext(globals);
  vm.runInContext(source.slice(start, end), ctx);
  return ctx.workbenchActivity;
}

test("Today uses persisted progress outside chat history and prefers a newer report in the same run", () => {
  const created = "2026-11-30T08:00:00Z";
  const reportAt = "2026-11-30T09:00:00Z";
  const worker = { name: "check", topic: "配置体检", created_at: created, status: "working" };
  const sup = { workers: [worker], entries: [] };
  const activity = loadWorkbenchActivity({
    sup, state: { agents: [] }, ext: [], STATUS_LABEL: { working: "工作中" },
    liveWorkerPane: () => ({ pane_id: "p1" }), workerStatus: (w) => w.status,
    workingStatus: (status) => status === "working", workerLabel: (w) => w.name,
    panePresentation: () => ({ sub: "会话 · 刚刚", subTime: "刚刚" }), workerHref: (_, pane) => "#/p/" + pane,
  });
  const saved = { check: { created_at: created, task: "核对配置", last_report: "已通过首轮核对", report_at: reportAt } };
  let [row] = activity(saved);
  assert.equal(row.title, "配置体检", "the topic names the work, never the dispatch text");
  assert.equal(row.detail, "已通过首轮核对");
  assert.equal(row.at, reportAt);
  assert.equal(row.href, "#/p/p1");

  sup.entries = [{ role: "event", tone: "done", ref: "check", text: "check 回报：开始回归", at: "2026-11-30T10:00:00Z" }];
  [row] = activity(saved);
  assert.equal(row.detail, "开始回归");

  worker.created_at = "2026-11-30T11:00:00Z";
  delete worker.topic;
  [row] = activity(saved);
  assert.equal(row.title, "check");
  assert.equal(row.detail, "会话");
});

test("Today activity hides the local Router and keeps workers and other sessions", () => {
  const activity = loadWorkbenchActivity({
    sup: { workers: [{ name: "check", status: "working" }], entries: [] },
    state: { agents: [
      { pane_id: "router", is_router: true, status: "working", kind: "codex", session: "router-session" },
      { pane_id: "other-pane", status: "working" },
      { pane_id: "remote-router", is_router: true, hub: "remote", status: "working" },
    ] },
    ext: [{ id: "router-record", kind: "codex", session: "router-session", status: "working", live: true }],
    STATUS_LABEL: { working: "工作中" },
    liveWorkerPane: () => ({ pane_id: "worker-pane" }), workerStatus: (w) => w.status,
    workerLabel: (w) => w.name, workerHref: (_, pane) => "#/p/" + pane,
    workingStatus: (status) => status === "working", isLocalRouter: (pane) => pane.is_router && !pane.hub,
    panePresentation: (pane) => ({ name: pane.pane_id, sub: "会话" }),
    readOnlyHidden: () => false, markKey: (machine, kind, id) => `${machine || ""}|${kind}|${id}`,
  });
  assert.deepEqual(Array.from(activity(), (row) => row.href), ["#/p/worker-pane", "#/p/other-pane", "#/p/remote-router"]);
});

test("Today keeps running sessions with the same ID from different agent kinds", () => {
  const activity = loadWorkbenchActivity({
    sup: { workers: [{ name: "check", kind: "codex", session: "shared", status: "idle" }], entries: [] },
    state: { agents: [] },
    ext: [
      { id: "duplicate", kind: "codex", session: "shared", status: "working", live: true },
      { id: "other-agent", kind: "claude", session: "shared", status: "working", live: true, app: "桌面" },
    ],
    marks: {}, STATUS_LABEL: { working: "工作中" },
    liveWorkerPane: () => null, workerStatus: (w) => w.status,
    workingStatus: (status) => status === "working", readOnlyHidden: () => false,
    markKey: (machine, kind, id) => `${machine || ""}|${kind}|${id}`,
    extName: (session) => session.id,
  });
  assert.deepEqual(Array.from(activity(), (row) => row.href), ["#/x/other-agent"]);
});

test("Today shows the conclusion itself and drops a sentence the hub cut short", () => {
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "snooze", "today-data"]);
  const start = new Date(2026, 10, 30), end = new Date(2026, 11, 1);
  const at = (hours) => new Date(start.getTime() + hours * hour).toISOString();
  const say = (id, hours, text) => ({ id, role: "collie", at: at(hours), text });
  const rows = duomuWorkbenchTodayData.outcomeItems({ workers: [], pending: [], entries: [
    say("e1", 9, "结论：今晚可以放量。\n北京时间 1 …"),
    say("e2", 10, "结论：\n缓存键漏了锁文件。\n已补上。"),
    say("e3", 11, "结论：排序稳定。\n两个边界都跑过。剩下的明天 1…"),
  ] }, [], start, end);
  assert.deepEqual(Array.from(rows, ({ title, detail }) => [title, detail]).sort(), [
    ["结论：今晚可以放量。", ""],
    ["结论：排序稳定。", "两个边界都跑过。"],
    ["结论：缓存键漏了锁文件。", "已补上。"],
  ].sort());
});

test("Today distinguishes recorded outcomes from progress and a planned release", () => {
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "snooze", "today-data"]);
  const start = new Date(2026, 10, 30);
  const end = new Date(2026, 11, 1);
  const at = (hours) => new Date(start.getTime() + hours * hour).toISOString();
  const state = {
    workers: [{ name: "pages", status: "working", created_at: at(8) }],
    pending: [{ id: "e5" }],
    entries: [
      { id: "e1", role: "event", tone: "done", ref: "pages", at: at(9), text: "pages 回报：正在跑回归" },
      { id: "e2", role: "collie", at: at(10), text: "计划发布 v2.1，等待验收" },
      { id: "e3", role: "collie", at: at(11), text: "结论：排序必须稳定。\n确认了两个边界场景。" },
      { id: "e4", role: "collie", at: at(14), text: "v2.1 已上线，验收通过。" },
      { id: "e5", role: "collie", at: at(15), text: "结论：可以上线吗？" },
      { id: "e6", role: "collie", at: at(16), text: "v2.2 已部署到测试环境。" },
      { id: "e7", role: "collie", at: at(13), text: "已发布 v2.1 软件包。" },
    ],
  };
  const closed = [{
    name: "tasks/done/docs.md", text: "# 发布说明\n旧描述", detail: "已由值班人归档。", closed_at: at(12), mod: at(-3),
  }];
  const results = duomuWorkbenchTodayData.outcomeItems(state, closed, start, end);
  assert.deepEqual(Array.from(results, ({ tag, href }) => [tag, href]), [
    ["已上线", "#/duomu?entry=e4"],
    ["已发布", "#/duomu?entry=e7"],
    ["已结案", "#/auto/memory?file=tasks%2Fdone%2Fdocs.md"],
    ["结论", "#/duomu?entry=e3"],
  ]);
  assert.equal(results[2].detail, "已由值班人归档。");
});

test("Today renders an empty archive and ignores outcomes without text", () => {
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "snooze", "today-data"]);
  const start = new Date(2026, 10, 30);
  const end = new Date(2026, 11, 1);
  const at = new Date(start.getTime() + hour).toISOString();
  const state = {
    pending: [],
    workers: [{ name: "check", task: "旧任务提示", status: "done", created_at: start.toISOString() }],
    entries: [
      { id: "e1", role: "collie", at },
      { id: "e2", role: "event", tone: "done", ref: "check", at, text: null },
      { id: "e3", role: "event", tone: "done", ref: "check", at, text: "check 回报：验收已完成\n回归通过" },
    ],
  };
  const files = [{ name: "tasks/done/empty.md", mod: at, text: null }];
  assert.deepEqual(Array.from(duomuWorkbenchTodayData.outcomeItems(state, files, start, end),
    ({ title, detail }) => [title, detail]), [["empty", ""], ["验收已完成", "回归通过"]]);
});

test("snooze offers future times only", () => {
  const { duomuWorkbenchTools } = loadWorkbench(["tools"]);
  const monday = new Date(2026, 10, 30, 18);
  const options = (now) => Array.from(duomuWorkbenchTools.snoozeOptions(now), (option) => Array.from(option));
  assert.deepEqual(options(monday), [
    ["一小时后", new Date(2026, 10, 30, 19).getTime(), 3600],
    ["今晚", new Date(2026, 10, 30, 20).getTime()],
    ["明早", new Date(2026, 11, 1, 9).getTime()],
    ["周六", new Date(2026, 11, 5, 9).getTime()],
  ]);
  assert.deepEqual(options(new Date(2026, 10, 30, 20)).map(([label]) => label), [
    "一小时后", "明早", "周六",
  ]);
});

test("workbench readouts count visible unread conversations, today-only data and active tasks", () => {
  const now = new Date(2026, 10, 30, 12).getTime();
  const Clock = class extends Date { static now() { return now; } };
  const { duomuWorkbenchReadouts, duomuWorkbenchShell } = loadWorkbench(["shell", "snooze", "readouts"], { Date: Clock });
  const { project } = duomuWorkbenchReadouts.mount({});
  const modules = [
    { id: "inbox", url: "auto:inbox" },
    { id: "inbox-alias", url: "auto:inbox" },
    { id: "timers", url: "auto:timers" },
    { id: "events", url: "auto:events" },
    { id: "devices", url: "devices:machines" },
  ].map((m) => ({ ...m, kind: "link", group: "work" }));
  const at = (delta) => new Date(now + delta).toISOString();
  const projected = project({ groups: [{ id: "work" }], modules }, {
    inbox: { convs: [{ unread: 2 }, { unread: 4 }, { unread: 0 }, { unread: 3, muted: true }, { unread: 4, hidden: true }] },
    timers: [{ enabled: true, next_run: at(hour) }, { enabled: false, next_run: at(hour) }, { enabled: true, next_run: at(day) }],
    entries: [
      { role: "event", tone: "error", at: at(-hour) },
      { role: "event", tone: "error", at: at(-day) },
      { role: "event", tone: "error", at: at(-hour), removed: true },
    ],
    machines: [{ online: true }, { online: false }, {}],
    workers: [{ status: "working" }, { status: "working", ended: true }, { status: "waiting" }, { status: "blocked" }],
    pending: [{ id: "ready" }, { id: "due" }, { id: "waiting" }, { id: "done" }],
    triageReview: {
      due: { state: "snoozed", at: now },
      waiting: { state: "snoozed", at: now + hour },
      done: { state: "done", at: now - hour },
    },
    router: { context: 42 },
  });
  assert.equal(projected.inbox.unread, 2);
  assert.equal(projected.collie.pending, 3);
  assert.equal(projected.collie.running, 2);
  assert.equal(projected.collie.context, 42);
  assert.deepEqual(Array.from(projected.metrics.work, ({ label, value, tone }) => [label, value, tone]), [
    ["未读会话", "2", undefined], ["今日定时", "1", undefined],
    ["今日错误", "1", "bad"], ["电脑在线", "1/2", "warn"],
  ]);
  assert.equal(projected.moduleMetrics["inbox-alias"].value, "2");
  assert.equal(projected.moduleMetrics["inbox-alias"].href, duomuWorkbenchShell.messagesPath);
  assert.equal(projected.moduleMetrics["inbox-alias"].linkKey, undefined);
});

test("workbench shows extension readiness while home feeds are still loading", async () => {
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "snooze", "readouts"], {
    AbortController, setInterval: () => 1, clearInterval() {},
  });
  const calls = [];
  const feed = { records: { text: "地点记录 0 条 · 轨迹 0 个", empty: true } };
  const extensions = { "smart-home": { text: "原生视图已就绪" } };
  let finishFeed;
  const pendingFeed = new Promise((resolve) => { finishFeed = resolve; });
  const { project, open, close } = duomuWorkbenchReadouts.mount({
    async api(path) {
      calls.push(path);
      if (path === "/api/wb/home-summaries?source=extension") return { summaries: extensions };
      if (path === "/api/wb/home-summaries?source=feed") return pendingFeed;
      return {
        state: "ready",
        view: {
          summary: "设备均在线",
          sections: [{ rows: [{ kind: "metric", label: "在线", value: "5" }] }],
        },
      };
    },
  });
  const cfg = {
    groups: [{ id: "life" }],
    modules: [
      { id: "records", group: "life", kind: "web", summary: "本周 3 处" },
      { id: "smart-home", group: "life", kind: "web" },
      { id: "home", group: "life", kind: "extension", ext_view: { state: "ready", capabilities: ["render"] } },
      { id: "private", group: "life", kind: "extension", sensitive: true, ext_view: { state: "ready", capabilities: ["render"] } },
    ],
  };
  assert.deepEqual({ ...project(cfg).moduleSummaries }, {});
  open(cfg);
  assert.deepEqual(calls, ["/api/wb/home/render"]);
  open(cfg, true);
  await new Promise(setImmediate);
  assert.deepEqual({ ...project(cfg).moduleSummaries }, extensions);
  finishFeed({ summaries: feed });
  await new Promise(setImmediate);
  const result = project(cfg);
  assert.deepEqual({ ...result.moduleSummaries }, { ...feed, ...extensions });
  assert.deepEqual(Array.from(result.metrics.life, ({ label, value }) => [label, value]), [["在线", "5"]]);
  close();
  assert.deepEqual({ ...project(cfg).moduleSummaries }, {});
});

test("workbench refreshes only when a home summary source changes", async () => {
  let now = 0, changes = 0;
  const Clock = class extends Date { static now() { return now; } };
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "snooze", "readouts"], {
    Date: Clock, AbortController, setInterval: () => 1,
    console: { warn() {} },
  });
  let feed = { records: { text: "地点记录", empty: true }, tracks: { text: "轨迹" } };
  const { open, project } = duomuWorkbenchReadouts.mount({
    async api(path) {
      if (path.endsWith("source=extension")) return { summaries: { home: { text: "已就绪" } } };
      if (!feed) throw new Error("feed unavailable");
      return { summaries: structuredClone(feed) };
    },
    onChange: () => { changes++; },
  });
  const cfg = {};
  async function poll() {
    changes = 0;
    open(cfg, true);
    await new Promise(setImmediate);
    now += 30_000;
    return changes;
  }
  assert.equal(await poll(), 2);
  feed = { tracks: { text: "轨迹", empty: false }, records: { text: "地点记录", empty: true } };
  assert.equal(await poll(), 0);
  feed.records.empty = false;
  assert.equal(await poll(), 1);
  feed.records.text = "新地点记录";
  assert.equal(await poll(), 1);
  feed = { ...feed, route: feed.tracks };
  delete feed.tracks;
  assert.equal(await poll(), 1);
  feed = null;
  assert.equal(await poll(), 1);
  assert.deepEqual({ ...project(cfg).moduleSummaries }, { home: { text: "已就绪" } });
  assert.equal(await poll(), 0);
  feed = {};
  assert.equal(await poll(), 1); // a failed read is no longer reported as one
  assert.equal(await poll(), 0);
});

test("workbench detects metric changes in home summaries, normalizes electricity readouts, and keeps other metrics verbatim", async () => {
  let now = Date.parse("2027-01-02T07:30:00+08:00"), changes = 0;
  const Clock = class extends Date { static now() { return now; } };
  const ctx = vm.createContext({
    Date: Clock, Intl, AbortController, setInterval: () => 1, clearInterval() {}, console: { warn() {} },
    document: { documentElement: { lang: "zh", dataset: { lang: "zh" } }, addEventListener() {} },
  });
  ctx.globalThis = ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-core.js", "i18n-workbench.js", "time.js", "workbench-reading.js", "workbench-shell.js", "workbench-snooze.js", "workbench-readouts.js"]) {
    const source = new URL(`../../web/${file}`, import.meta.url);
    vm.runInContext(readFileSync(source, "utf8"), ctx, { filename: source.pathname });
  }
  ctx.DuomuI18n.setLang("zh");
  const { duomuWorkbenchReadouts } = ctx.window;
  let summary = {
    text: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
    time_zone: "Asia/Singapore",
    metrics: [
      { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "", date: "2027-01-01" },
      { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "8.32 kWh", date: "2026-12-31" },
    ],
  };
  const { open, project } = duomuWorkbenchReadouts.mount({
    async api(path) {
      if (path.endsWith("source=extension")) return { summaries: { ha: structuredClone(summary) } };
      if (path.endsWith("source=feed")) return { summaries: {} };
      return {
        state: "ready",
        view: {
          updated_at: "2027-01-01T23:30:00Z",
          time_zone: "Asia/Singapore",
          sections: [{
            rows: [
              { kind: "metric", reading: "daily_electricity", label: "每日用电 1", value: "暂无数据", detail: "数据日期 · 2027-01-01" },
              { kind: "metric", reading: "daily_electricity", label: "每日用电 2", value: "11.50 kWh", detail: "数据日期 · 2026-12-31" },
              { kind: "metric", label: "完成度", value: "68%" },
              { kind: "metric", label: "电池电量", value: "68%" },
              { kind: "metric", label: "角度", value: "12.50 度" },
              { kind: "metric", label: "温度", value: "22.0 °C" },
              { kind: "metric", label: "电压", value: "0.00367 V" },
              { kind: "metric", label: "库存", value: "123456 件" },
              { kind: "metric", label: "天气", value: "多云" },
            ],
          }],
        },
      };
    },
    onChange: () => { changes++; },
  });
  const cfg = {
    groups: [{ id: "life" }],
    modules: [
      { id: "meter", group: "life", kind: "extension", ext_view: { state: "ready", capabilities: ["render"] } },
      { id: "ha", group: "life", kind: "extension", sensitive: true, ext_view: { state: "ready", capabilities: ["render"] } },
    ],
  };
  open(cfg, true);
  await new Promise(setImmediate);
  now += 30_000;
  const first = project(cfg);
  assert.deepEqual(Array.from(first.metrics.life, ({ label, value, date, time_zone }) => [label, value, date || "", time_zone || ""]), [
    ["每日用电", "暂无数据", "2027-01-01", "Asia/Singapore"],
    ["每日用电", "11.5 kWh", "2026-12-31", "Asia/Singapore"],
    ["完成度", "68%", "", ""],
    ["电池电量", "68%", "", ""],
    ["角度", "12.50 度", "", ""],
    ["温度", "22.0 °C", "", ""],
    ["电压", "0.00367 V", "", ""],
    ["库存", "123456 件", "", ""],
    ["天气", "多云", "", ""],
  ]);
  ctx.DuomuI18n.setLang("en");
  assert.deepEqual(Array.from(project(cfg).metrics.life, ({ label, value }) => [label, value]), [
    ["每日用电", "No data yet"],
    ["每日用电", "11.5 kWh"],
    ["完成度", "68%"],
    ["电池电量", "68%"],
    ["角度", "12.50 度"],
    ["温度", "22.0 °C"],
    ["电压", "0.00367 V"],
    ["库存", "123456 件"],
    ["天气", "多云"],
  ]);
  // Test home summary change detection with sensitive module only (no native render queue noise).
  const haOnly = { groups: [{ id: "life" }], modules: [cfg.modules[1]] };
  changes = 0;
  open(haOnly, true);
  await new Promise(setImmediate);
  assert.equal(changes, 0, "identical summary does not trigger redraw");
  now += 30_000;
  summary = {
    text: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
    time_zone: "Asia/Singapore",
    metrics: [{ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "9.42 kWh", date: "2027-01-01" }],
  };
  open(haOnly, true);
  await new Promise(setImmediate);
  assert.equal(changes, 1, "metrics change triggers redraw even when fallback text is unchanged");
});

test("Today holds a line for each reading and summary the hub is going to answer for", async () => {
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "snooze", "readouts"], {
    AbortController, setInterval: () => 1, clearInterval() {}, console: { warn() {} },
  });
  const view = (key, name, state = "ready") => ({ key, name, state, capabilities: ["render"] });
  const cfg = {
    groups: [{ id: "life" }],
    extensions: [view("ha:overview", "Home Assistant"), view("off:panel", "Off", "offline")],
    modules: [
      { id: "ha-web", group: "life", kind: "web", title: "home assistant" }, // answers for the view of that name
      { id: "ha", group: "life", kind: "extension", title: "HA", extension: "ha:overview", ext_view: view("ha:overview"), open_web_id: "ha-web" },
      { id: "off-web", group: "life", kind: "web", title: "Off" },
      { id: "notes", group: "life", kind: "web", title: "Notes", feed: "https://example.com/feed", share: "read" },
      { id: "private", group: "life", kind: "web", title: "Private", feed: "https://example.com/feed", share: "off" },
      { id: "timers", group: "life", kind: "link", title: "Timers", url: "auto:timers" },
    ],
  };
  let fail = true;
  const { open, project } = duomuWorkbenchReadouts.mount({
    load: async (name) => { if (fail) throw new Error("down"); return name === "timers" ? { timers: [] } : { convs: [] }; },
    async api(path) {
      if (fail) throw new Error("down");
      if (path.endsWith("/render")) return { state: "ready", view: { sections: [{ rows: [{ kind: "metric", label: "用电", value: "18" }] }] } };
      return { summaries: path.endsWith("=feed") ? {} : { "ha-web": { text: "18.32 kWh" } } };
    },
  });
  const waits = () => ({ ...project(cfg).summaryWaits });
  const lines = () => Array.from(project(cfg).readings.life, ({ label, value, wait }) => [label, value ?? wait]);
  assert.deepEqual(waits(), { "ha-web": "loading", ha: "loading", notes: "loading" });
  assert.deepEqual(lines(), [["HA", "loading"], ["今日定时", "loading"]]);
  assert.equal(project(cfg).metrics.life, undefined, "the overview does not see lines without a value");
  await open(cfg, true);
  assert.deepEqual(waits(), { "ha-web": "error", ha: "error", notes: "error" });
  assert.deepEqual(lines(), [["HA", "error"], ["今日定时", "error"]]);
  fail = false;
  await open(cfg, true, { force: true });
  assert.deepEqual(waits(), { notes: "none" });
  assert.deepEqual(lines(), [["用电", "18"], ["今日定时", "0"]]);
});

// A hub shared by every page that is given it, as the snoozes API behaves.
function snoozeHub(now) {
  let rev = 1, items = {}, revs = {}, broken = false;
  const calls = [], refuse = (status, code, data) => { throw Object.assign(new Error(code), { status, code, data }); };
  const view = () => ({ rev, items: Object.fromEntries(Object.entries(items).map(([id, until]) => [id, { until, rev: revs[id], due: until > 0 && until <= now() }])) });
  return {
    view, calls, items: () => items, break: (on) => { broken = on; },
    api: async (path, { body }) => {
      assert.equal(path, "/api/wb/snooze");
      calls.push(body);
      if (broken) throw Object.assign(new Error("没有保存成功，请稍后重试"), { status: 503, code: "snooze_save" });
      let until = body.cancel ? 0 : body.until || now() + body.for_sec * 1000;
      if (body.undoes && until <= now()) until = 0;
      else if (!body.cancel && until <= now()) throw Object.assign(new Error("past"), { status: 400, code: "snooze_time" });
      if (body.id === "settled") throw Object.assign(new Error("已经处理过了"), { status: 409, code: "snooze_settled" });
      if (body.id.startsWith("dialog")) refuse(409, "snooze_local");
      if (body.undoes && body.undoes !== revs[body.id]) refuse(409, "snooze_changed", { wb_snoozes: view() });
      const replaced = items[body.id] || 0;
      if (!(body.migrate && body.id in items)) { items = { ...items, [body.id]: until }; rev += 1; revs = { ...revs, [body.id]: rev }; }
      return JSON.parse(JSON.stringify({ ...view(), replaced }));
    },
  };
}

function snoozePage(hub, now, marks = null, item = (id) => ({ id })) {
  const Clock = class extends Date { constructor(...args) { super(...(args.length ? args : [now()])); } static now() { return now(); } };
  const { duomuWorkbenchSnooze, duomuWorkbenchTools } = loadWorkbench(["snooze", "tools"], { Date: Clock, console: { warn() {} } });
  let shown = hub.view(), stored = marks;
  const store = duomuWorkbenchSnooze.mount({
    api: hub.api, hub: { read: () => shown, write: (view) => { shown = view; } },
    storage: { read: () => stored, write: (next) => { if (page.full) return false; stored = next; return true; }, clear: () => { if (!page.full) stored = null; } },
  });
  const nodes = new Map(), toasts = [];
  const $ = (key) => {
    if (!nodes.has(key)) nodes.set(key, {
      listeners: new Map(),
      addEventListener(type, fn) { this.listeners.set(type, fn); },
      showModal() { this.open = true; }, close() { this.open = false; },
      querySelector: () => ({ focus() {} }), querySelectorAll: () => [],
    });
    return nodes.get(key);
  };
  const page = { store, toasts, home: 0, stored: () => stored, sync: (view = hub.view()) => { shown = view; } };
  const tools = duomuWorkbenchTools.mount({
    $, esc: String, busy() {}, viewport: { addEventListener() {} }, storage: store,
    item, active: () => true, goHome() { page.home += 1; }, refresh() {},
    toast: (text, tone, opts) => toasts.push({ text, tone, undo: opts?.action.onClick }),
  });
  page.snooze = async (id, dataset) => {
    await tools.handleReview({ dataset: { wbItem: id, wbTriageAction: "snooze" } });
    page.offered = $("#wb-snooze-options").innerHTML || "";
    if (!$("#wb-snooze").open) return;
    const option = { dataset: Object.fromEntries(Object.entries(dataset).map(([k, v]) => [k, String(v)])) };
    await $("#wb-snooze").listeners.get("click")({ target: { closest: () => option } });
  };
  return page;
}

test("a snooze is saved on the hub, undone there, and never undoes another device's change", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime();
  const hub = snoozeHub(now), a = snoozePage(hub, now), b = snoozePage(hub, now);
  await a.snooze("e1", { wbSnoozeAt: now() + 9, wbSnoozeFor: 3600 });
  assert.equal(a.home, 1);
  assert.equal(a.store.read().e1.at, now() + hour, "the hub counts from when it got the request");
  b.sync();
  assert.equal(b.store.read().e1.at, now() + hour);

  await b.snooze("e1", { wbSnoozeAt: now() + 2 * hour });
  a.sync();
  assert.equal(a.store.read().e1.at, now() + 2 * hour);
  await a.toasts[0].undo();
  assert.equal(hub.items().e1, now() + 2 * hour, "the later change stands");
  assert.equal(a.toasts.at(-1).tone, "attn", "and says it was not undone");

  // The same when this page has not heard of the change, or it picked the same time.
  await a.snooze("e3", { wbSnoozeAt: now() + hour });
  await b.snooze("e3", { wbSnoozeAt: now() + hour });
  await a.toasts.at(-1).undo();
  assert.equal(hub.items().e3, now() + hour, "an unseen change stands");
  await b.snooze("e3", { wbSnoozeAt: now() + 3 * hour });
  await a.snooze("e3", { wbSnoozeAt: now() + 4 * hour });
  const undoA = a.toasts.at(-1).undo;
  await b.snooze("e3", { wbSnoozeAt: now() + 5 * hour });
  await undoA();
  assert.equal(a.store.read().e3.at, now() + 5 * hour, "the refusal brings this page up to date");

  await b.toasts[0].undo();
  assert.equal(hub.items().e1, now() + hour, "undo goes back to the earlier time");
  await a.snooze("e2", { wbSnoozeAt: now() + hour });
  await a.toasts.at(-1).undo();
  assert.equal(hub.items().e2, 0);
  assert.equal(a.store.read().e2, undefined);
});

test("a snooze that was not saved leaves everything as it was and says so", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime();
  const hub = snoozeHub(now), page = snoozePage(hub, now);
  hub.break(true);
  await page.snooze("e1", { wbSnoozeAt: now() + hour });
  assert.deepEqual([page.home, Object.keys(page.store.read()).length], [0, 0]);
  assert.deepEqual(page.toasts.map(({ text, tone }) => [text, tone]), [["没有保存成功，请稍后重试", "attn"]]);

  hub.break(false);
  await page.snooze("e1", { wbSnoozeAt: now() + hour });
  hub.break(true);
  await page.toasts.at(-1).undo();
  assert.equal(page.store.read().e1.at, now() + hour, "a failed undo stays put off");
  assert.equal(page.toasts.at(-1).tone, "attn");
});

test("a save's answer does not replace a newer snapshot", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime();
  const hub = snoozeHub(now);
  let shown = hub.view();
  const store = loadWorkbench(["snooze"]).duomuWorkbenchSnooze.mount({
    storage: { read: () => null }, hub: { read: () => shown, write: (view) => { shown = view; } },
    api: async (path, options) => {
      const answer = await hub.api(path, options);
      await hub.api(path, { body: { id: "e1", until: now() + 3 * hour } }); // another device, its snapshot here first
      shown = hub.view();
      return answer;
    },
  });
  await store.save("e1", { until: now() + hour });
  assert.equal(shown.items.e1.until, now() + 3 * hour);
});

test("an undo never brings back a time cancelled on another device", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime();
  const hub = snoozeHub(now), a = snoozePage(hub, now), b = snoozePage(hub, now);
  await a.snooze("e1", { wbSnoozeAt: now() + hour });
  b.sync();
  await hub.api("/api/wb/snooze", { body: { id: "e1", cancel: true } }); // on B; A has not heard
  assert.equal(a.store.read().e1.at, now() + hour);
  await a.snooze("e1", { wbSnoozeAt: now() + 2 * hour });
  await a.toasts.at(-1).undo();
  assert.equal(hub.items().e1, 0);

  // Whether the earlier time has come is for the hub's clock, not a slow page's.
  let ahead = 0;
  const later = snoozeHub(() => now() + ahead), slow = snoozePage(later, now);
  await slow.snooze("e2", { wbSnoozeAt: now() + hour });
  ahead = 2 * hour;
  await slow.snooze("e2", { wbSnoozeAt: now() + 5 * hour });
  await slow.toasts.at(-1).undo();
  assert.equal(later.items().e2, 0);
});

test("a snooze this browser could not keep says so and leaves the item", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime(), hub = snoozeHub(now);
  const page = snoozePage(hub, now, null, (id) => ({ id, snoozeHere: true }));
  page.full = true;
  await page.snooze("dialog1", { wbSnoozeAt: now() + hour });
  assert.deepEqual([page.home, page.toasts.map(({ tone, undo }) => [tone, !!undo])], [0, [["attn", false]]]);
  page.full = false;
  await page.snooze("dialog1", { wbSnoozeAt: now() + hour });
  assert.equal(page.home, 1);
  page.full = true;
  await page.toasts.at(-1).undo();
  assert.equal(page.toasts.at(-1).tone, "attn", "nor does an undo that was not kept pass for done");
});

test("this browser's old snoozes move to the hub once and never replace its records", async () => {
  let clock = new Date(2026, 10, 30, 12).getTime();
  const now = () => clock, hub = snoozeHub(now);
  await hub.api("/api/wb/snooze", { body: { id: "newer", until: now() + 5 * hour } });
  await hub.api("/api/wb/snooze", { body: { id: "cancelled", cancel: true } });
  const mark = (at, state = "snoozed") => ({ at, state });
  const page = snoozePage(hub, now, { keep: mark(now() + hour), newer: mark(now() + hour), cancelled: mark(now() + hour),
    settled: mark(now() + hour), past: mark(now() - 1), done: mark(now(), "done") });
  assert.equal(page.store.read().keep.state, undefined, "shown until it has moved: a missed reminder is worse than an extra one");
  hub.break(true);
  await page.store.migrate();
  assert.ok(page.stored().keep, "kept for another try");
  hub.break(false);
  await page.store.migrate();
  assert.equal(hub.items().keep, undefined, "not retried at once");
  clock += 60_000;
  await page.store.migrate();
  assert.deepEqual(hub.items(), { newer: now() - 60_000 + 5 * hour, cancelled: 0, keep: now() - 60_000 + hour });
  assert.equal(page.stored(), null);
});

test("putting off a dialog or a required choice stays in this browser", async () => {
  let clock = new Date(2026, 10, 30, 12).getTime();
  const now = () => clock, hub = snoozeHub(now);
  const { duomuWorkbenchSnooze: { markOf, isLater } } = loadWorkbench(["snooze"]);
  const item = (id) => ({ id, snoozeHere: true, expiresAt: new Date(now() + 60_000).toISOString() });
  const later = (page, id, here = true) => isLater(markOf(page.store.read(), id, here), now());
  // One left by an earlier version, and one put off now.
  const page = snoozePage(hub, now, { dialog0: { state: "snoozed", at: now() + 3 * hour } }, item), other = snoozePage(hub, now, null, item);
  assert.ok(later(page, "dialog0"));
  await page.store.migrate();
  await page.store.migrate();
  assert.equal(hub.calls.length, 1, "asked once whether the hub takes it");
  assert.ok(later(page, "dialog0"), "kept as it was");

  await page.snooze("dialog1", { wbSnoozeAt: 0, wbSnoozeFor: 3600 });
  assert.equal(page.home, 1);
  assert.ok(later(page, "dialog1"));
  await page.store.migrate();
  assert.equal(hub.calls.length, 1, "nothing is sent to the hub");
  other.sync();
  assert.equal(later(other, "dialog1"), false);
  assert.equal(later(page, "dialog1", false), false, "a mark kept here never hides an ordinary item");
  await page.snooze("dialog1", { wbSnoozeAt: now() + 2 * hour });
  await page.toasts.at(-1).undo();
  assert.equal(page.store.read().dialog1.here.at, now() + hour);
  await page.toasts[0].undo();
  assert.equal(later(page, "dialog1"), false);
  clock += 4 * hour;
  assert.equal(later(page, "dialog0"), false, "due by this browser's clock");
});

test("Today keeps local and shared snoozes to the items they are for", () => {
  const { duomuWorkbenchTodayData, duomuWorkbenchReadouts } = loadWorkbench(["text", "snooze", "today-data", "shell", "readouts"]);
  const now = new Date(2026, 10, 30, 12), at = new Date(now.getTime() - hour).toISOString(), shared = { state: "snoozed", at: now.getTime() + hour };
  const mark = { ...shared, here: true };
  const active = (triageReview) => duomuWorkbenchTodayData.agendaItems({
    pending: [{ id: "plain", summary: "看结果", at }, { id: "must", summary: "选方案", at, options: ["甲"], require_choice: true }],
    entries: [{ id: "dialog", role: "event", ref: "w", text: "等你确认", at, ask: { pane: "p1", choices: ["Yes"] } }],
    workers: [{ name: "w", status: "blocked" }], triageReview,
  }, [], now);
  assert.equal(active({}).active, 3);
  const all = (value) => Object.fromEntries(["plain", "must", "dialog"].map((id) => [id, value]));
  const synced = active(all(shared));
  assert.deepEqual([...synced.pending.values()].filter((item) => !item.review).map((item) => item.id).sort(), ["dialog", "must"]);
  assert.equal(synced.active, 2);
  const local = active(all({ here: mark }));
  assert.deepEqual([...local.pending.values()].filter((item) => !item.review).map((item) => item.id), ["plain"]);
  assert.equal(local.pending.get("dialog").review.here, true);
  const count = (triageReview) => duomuWorkbenchReadouts.mount({}).project({}, { triageReview: Object.fromEntries(Object.entries(triageReview).map(([id, m]) =>
    [id, { ...m, at: Date.now() + hour, ...(m.here ? { here: { ...m.here, at: Date.now() + hour } } : {}) }])),
  pending: [{ id: "plain" }, { id: "must", require_choice: true }] }).collie.pending;
  assert.equal(count(all(shared)), 1);
  assert.equal(count(all({ here: mark })), 1);
});

test("no time past a question's own end is offered", async () => {
  const now = () => new Date(2026, 10, 30, 12).getTime(), hub = snoozeHub(now); // Monday noon
  const until = (ms) => snoozePage(hub, now, null, (id) => ({ id, expiresAt: ms && new Date(now() + ms).toISOString() }));
  const offered = async (page) => { await page.snooze("e1", { wbSnoozeAt: now() + hour }); return (page.offered.match(/data-wb-snooze-at/g) || []).length; };
  assert.equal(await offered(until(null)), 4);
  assert.equal(await offered(until(day)), 3);
  assert.equal(await offered(until(2 * hour)), 1);
  const late = until(hour / 2);
  assert.equal(await offered(late), 0);
  assert.deepEqual([late.home, late.toasts.map((toast) => toast.tone)], [0, ["attn"]]);
});

test("Today shows a snoozed item again when the hub says it is due, even on a slow clock", () => {
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "snooze", "today-data"]);
  const now = new Date(2026, 10, 30, 12), until = now.getTime() + 5 * 60_000;
  const at = (due, when = now) => duomuWorkbenchTodayData.agendaItems({
    pending: [{ id: "e1", summary: "选部署方式", at: new Date(now.getTime() - hour).toISOString() }], entries: [], workers: [],
    triageReview: { e1: { state: "snoozed", at: until, due } },
  }, [], when);
  assert.equal(at(false).active, 0);
  assert.equal(at(true).active, 1);
  assert.equal(at(false, new Date(until + 6 * hour)).active, 1, "a page that slept goes by the clock");
});

test("a triage answer goes to the shared decision, never to this browser's marks", async () => {
  const { duomuWorkbenchTools } = loadWorkbench(["text", "snooze", "today-data", "tools"]);
  const calls = [], writes = [], toasts = [];
  let home = 0, settles = true, release;
  const draft = { value: "请核对后说明", focus() {} };
  const tools = duomuWorkbenchTools.mount({
    $: (key) => key === "#wb-triage-draft" ? draft : { addEventListener() {} },
    viewport: { addEventListener() {} },
    storage: { read: () => ({}), write: (next) => writes.push(next) },
    item: (id) => ({ id, title: "选部署方式", options: ["灰度", "全量"] }),
    active: () => true, goHome: () => { home += 1; }, refresh() {}, busy() {}, ask: async () => true,
    toast: (text) => toasts.push(text),
    handOffOnce: async (from, content, compose) => { calls.push([from, compose()]); return true; },
    decisions: {
      ack: async (id) => { calls.push(["ack", id]); return settles; },
      ignore: async (id) => { calls.push(["ignore", id]); return settles; },
      pick: (item, choice) => { calls.push(["pick", item.id, choice]); return new Promise((done) => { release = () => done(true); }); },
    },
  });
  const act = (wbTriageAction, wbChoice) => tools.handleReview({ dataset: { wbItem: "e1", wbTriageAction, wbChoice } });
  await act("ack");
  await act("ignore");
  assert.equal(home, 2);

  settles = false; // a failed answer keeps the item on screen
  await act("ack");
  assert.equal(home, 2);

  const first = act("pick", "灰度");
  await act("pick", "全量"); // a second tap while the first is in flight
  await act("ignore");
  release();
  await first;
  assert.equal(home, 3);
  await act("pick", "没有的选项");

  await act("delegate");
  assert.equal(home, 4);
  assert.deepEqual(toasts, ["已交给 Duomu"]);
  assert.deepEqual(calls, [
    ["ack", "e1"], ["ignore", "e1"], ["ack", "e1"], ["pick", "e1", "灰度"],
    ["workbench e1", "请接手工作台事项「选部署方式」（待确认 e1）。\n\n请核对后说明"],
  ]);
  assert.deepEqual(writes, []);
});

test("triage says a question once when the original already opens with it", () => {
  const { duomuWorkbenchTriage } = loadWorkbench(["text", "snooze", "today-data", "triage"]);
  const html = (item) => duomuWorkbenchTriage.render({ esc: String, ico: () => "", item: { id: "e1", context: [], href: "#/d/e1", ...item } });
  const long = "旧脚本整理完了，那三个从没在生产环境跑过的回滚脚本要怎么处理才合适，是移走留档还是直接删掉，你来定一下就行？";
  assert.match(html({ title: long, body: long }), /<h2 id="wb-triage-title" class="visually-hidden">/);
  assert.match(html({ title: "发布说明", body: "写好了，要直接开 PR 吗？" }), /<h2 id="wb-triage-title">发布说明/);
  assert.match(html({ title: "合并 PR #12", body: "合并 PR #123 前要先看测试" }), /<h2 id="wb-triage-title">合并 PR #12</);
  assert.match(html({ title: "合并 PR #12", body: "合并 PR #12？测试都过了" }), /class="visually-hidden"/);
  assert.match(html({ title: "发布说明", body: "" }), /<h2 id="wb-triage-title">发布说明/);
  assert.match(html({ title: long, body: long }), /Duomu 的判断[^]*这项确认正在等你处理。/);
});

test("triage offers the same settling buttons as the chat card", () => {
  const { duomuWorkbenchTriage } = loadWorkbench(["text", "snooze", "today-data", "triage"]);
  const actions = (extra) => {
    const html = duomuWorkbenchTriage.render({ esc: String, ico: () => "", item: { id: "e1", title: "事项", context: [], href: "#/d/e1", ...extra } });
    return Array.from(html.matchAll(/data-wb-triage-action="([a-z]+)"/g), (m) => m[1]).sort();
  };
  const choices = { options: ["是", "否"] };
  assert.deepEqual(actions({ check: true }), ["ack", "delegate", "snooze"]);
  assert.deepEqual(actions(choices), ["delegate", "ignore", "pick", "pick", "snooze"]);
  assert.deepEqual(actions({ ...choices, requireChoice: true }), ["delegate", "pick", "pick", "snooze"]);
  // A terminal dialog is answered on its own card, and only next to what it asks.
  const terminal = { ...choices, isWorker: true };
  for (const dialog of [undefined, { loading: true }, { missing: true }, { html: "<div class=ask></div>" }]) {
    assert.deepEqual(actions({ ...terminal, dialog }), ["delegate", "snooze"]);
  }
});

test("the assistant reads this page and sends a common question in one tap", async () => {
  const { duomuWorkbenchTools } = loadWorkbench(["text", "tools"], {
    AbortController, crypto: globalThis.crypto, setTimeout: () => 0, clearTimeout() {},
    document: { createElement: () => make() },
  });
  const nodes = new Map();
  const make = () => ({
    listeners: new Map(),
    addEventListener(type, fn) { this.listeners.set(type, fn); },
    show() { this.open = true; this.presentation = "side"; },
    showModal() { this.open = true; this.presentation = "modal"; },
    close() { this.open = false; this.listeners.get("close")?.(); },
    focus() { this.focused = true; },
    scrollIntoView() {},
    replaceChildren() {},
    append() {},
    querySelector: (selector) => select(selector),
  });
  const select = (key) => {
    if (!nodes.has(key)) nodes.set(key, make());
    return nodes.get(key);
  };
  const dialog = select("#wb-assistant");
  const trigger = select("[data-wb-assist]");
  trigger.setAttribute = (name, value) => { trigger[name] = String(value); };
  select("#wb-acts").querySelectorAll = () => [trigger];
  const viewport = { matches: false, addEventListener: (type, fn) => select("viewport").listeners.set(type, fn) };
  const source = { id: "books", title: "读书", kind: "web", sensitive: true, share: "off" };
  const calls = [], toasts = [];
  let current = source;
  let response = { text: "旧接口全文", summary: "**本周读完两本**", read_at: "2026-11-30T13:00:00Z" };
  const tools = duomuWorkbenchTools.mount({
    $: select, viewport, share: { off: "不允许" }, ico: () => "", esc: (value) => String(value ?? ""),
    storage: { read: () => ({}) },
    module: () => current,
    readable: (m) => !!m,
    route: () => current?.id ?? "",
    read: async (id, signal) => { calls.push(["read", id, signal]); return response; },
    api: async (path, { body }) => {
      if (!body) return { question: "测试问题", state: "queued", replies: [] };
      assert.equal(path, "/api/wb/asks");
      assert.match(body.client_id, /^[a-f0-9]{32}$/);
      calls.push(["send", body.module ?? null, body.summary, body.question]);
      return { id: `test-ask-${calls.length}`, state: "queued" };
    },
    toast: (message) => toasts.push(message),
    busy() {},
  });
  await tools.openAssistant();
  assert.equal(dialog.presentation, "side");
  assert.equal(trigger["aria-expanded"], "true");
  assert.equal(calls.length, 1);
  assert.equal(select("#wb-assistant-preview").textContent, "本周读完两本");
  assert.equal(select("#wb-assistant-sharing").textContent, "允许 Duomu 查看 · 不允许（你仍可手动发送） · 隐私内容：只在你和 Duomu 的对话里使用");
  assert.match(select("time").textContent, /^读取于 /);
  const suggestions = select("#wb-assistant-suggestions");
  const tapQuestion = (textContent, detail = 1) => suggestions.listeners.get("click")({ detail, target: { closest: () => ({ textContent }) } });
  assert.deepEqual([...select("#wb-assistant-questions").innerHTML.matchAll(/<span>(.*?)<\/span>/g)].map((m) => m[1]),
    ["总结一下读书", "有没有异常", "要我做什么"]);
  assert.equal(suggestions.disabled, false);
  select("#wb-assistant-question").value = "写到一半";
  tapQuestion("总结一下读书");
  tapQuestion("总结一下读书", 2);
  await new Promise(setImmediate);
  assert.equal(calls.length, 2, "a double click asks once");
  assert.equal(select("#wb-assistant-question").value, "写到一半", "the unsent draft stays");
  const submit = dialog.listeners.get("submit");
  assert.deepEqual(calls[1], ["send", "books", "本周读完两本", "总结一下读书"]);
  assert.equal(dialog.open, true);
  assert.equal(select("#wb-assistant-sent").hidden, false);
  assert.deepEqual(toasts, []);
  current = { ...source, id: "other", title: "其他模块" };
  response = { summary: "", data_at: "2026-11-30T08:00:00Z" };
  await tools.syncPage(current);
  assert.equal(dialog.open, true);
  assert.equal(select("#wb-assistant-source").textContent, current.title);
  assert.equal(select("#wb-assistant-sent").hidden, true);
  assert.equal(select("#wb-assistant-question").value, "");
  assert.equal(select("#wb-assistant-send").disabled, true);
  assert.equal(suggestions.disabled, true, "nothing to ask about without a summary");
  assert.match(select("time").textContent, / 的数据$/);
  assert.equal(calls[0][2].aborted, true);
  assert.deepEqual(calls[2].slice(0, 2), ["read", "other"]);
  await tools.syncPage(current);
  assert.equal(calls.length, 3);
  tools.syncPage(null);
  assert.equal(dialog.open, false);
  assert.equal(trigger["aria-expanded"], "false");
  assert.equal(calls[2][2].aborted, true);
  tools.close();
  viewport.matches = true;
  response = { text: "旧接口全文", summary: "", data_at: "2026-11-30T08:00:00Z" };
  await tools.openAssistant();
  assert.equal(dialog.presentation, "modal");
  assert.match(select("time").textContent, / 的数据$/);
  assert.equal(select("#wb-assistant-send").disabled, true);
  current = { id: "other" };
  select("#wb-assistant-question").value = "继续";
  await submit({ preventDefault() {} });
  assert.equal(calls.filter(([method]) => method === "send").length, 1);

  tools.toggleAssistant();
  assert.equal(dialog.open, false);
  current = null;
  await tools.openAssistant("先预填的问题");
  assert.equal(select("#wb-assistant-source").textContent, "不附页面数据");
  assert.equal(select("#wb-assistant-preview").hidden, true);
  assert.equal(suggestions.hidden, true);
  assert.equal(select("#wb-assistant-question").value, "先预填的问题");
  await tools.openAssistant("更新的问题");
  await tools.syncPage(null);
  assert.equal(dialog.open, true);
  assert.equal(calls.filter(([method]) => method === "read").length, 3);
  assert.equal(calls.filter(([method]) => method === "send").length, 1);
  await submit({ preventDefault() {} });
  assert.deepEqual(calls.at(-1), ["send", null, undefined, "更新的问题"]);
  current = source;
  tools.syncPage(current);
  assert.equal(dialog.open, false);
});

test("turning the workbench off moves a page open inside it to the same page outside", () => {
  const { duomuWorkbenchShell } = loadWorkbench(["shell"]);
  const hosted = duomuWorkbenchShell.hostedAt("#/wb/_/memory");
  assert.equal(hosted.source, "#/auto/memory");
  assert.equal(duomuWorkbenchShell.hostedAt("#/wb/_/settings"), null);
  const app = readAppSource(), from = app.indexOf("  const wbOn = "), to = app.indexOf("  function normSup(");
  const calls = [];
  const context = vm.createContext({
    sup: { workbench: false }, view: "auto", hostedPage: hosted, $: () => ({}), narrow: () => false, workbenchInbox: () => false,
    replaceHash: (hash) => calls.push(hash), route: () => calls.push("route"), workbench: { refreshAgenda: () => calls.push("refresh") },
  });
  vm.runInContext(app.slice(from, to), context);
  vm.runInContext("applyWorkbench()", context);
  assert.deepEqual(calls, ["#/auto/memory", "route"]);
  vm.runInContext("sup.workbench = true; applyWorkbench()", context);
  assert.deepEqual(calls.slice(2), ["refresh"]);
  vm.runInContext("hostedPage = null; applyWorkbench()", context);
  assert.equal(calls.length, 3, "the same page outside the workbench is left alone");
});
