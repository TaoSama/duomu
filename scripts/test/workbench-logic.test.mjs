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
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "today-data"]);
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
  const wb = loadWorkbench(["text", "today-data", "today-status"]);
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
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "today-data"]);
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
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "today-data"]);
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
  const { duomuWorkbenchTodayData } = loadWorkbench(["text", "today-data"]);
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
    ["一小时后", new Date(2026, 10, 30, 19).getTime()],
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
  const { duomuWorkbenchReadouts, duomuWorkbenchShell } = loadWorkbench(["shell", "readouts"], { Date: Clock });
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
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "readouts"], {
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
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "readouts"], {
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

test("Today holds a line for each reading and summary the hub is going to answer for", async () => {
  const { duomuWorkbenchReadouts } = loadWorkbench(["shell", "readouts"], {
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

test("snooze records prune expired entries, restore prior marks and ignore stale undo", async () => {
  let now = new Date(2026, 10, 30, 12).getTime();
  const Clock = class extends Date { static now() { return now; } };
  const { duomuWorkbenchTools } = loadWorkbench(["tools"], { Date: Clock });
  const earlier = { state: "snoozed", at: now + hour };
  let records = {
    expired: { state: "snoozed", at: now - 7 * day },
    recent: { state: "snoozed", at: now - 7 * day + 1 },
    current: earlier,
  };
  const undo = [], nodes = new Map();
  const $ = (key) => {
    if (!nodes.has(key)) nodes.set(key, {
      listeners: new Map(),
      addEventListener(type, fn) { this.listeners.set(type, fn); },
      showModal() { this.open = true; }, close() { this.open = false; },
      querySelector: () => ({ focus() {} }), querySelectorAll: () => [],
    });
    return nodes.get(key);
  };
  const tools = duomuWorkbenchTools.mount({
    $, esc: String,
    viewport: { addEventListener() {} },
    storage: { read: () => records, write: (next) => { records = next; } },
    item: (id) => ({ id }),
    active: () => true,
    goHome() {},
    refresh() {},
    toast: (_text, _tone, { action }) => undo.push(action.onClick),
  });
  const snooze = async (id, at) => {
    await tools.handleReview({ dataset: { wbItem: id, wbTriageAction: "snooze" } });
    $("#wb-snooze").listeners.get("click")({ target: { closest: (key) => key === "[data-wb-snooze-at]" ? { dataset: { wbSnoozeAt: String(at) } } : null } });
  };
  await snooze("current", now + 2 * hour);
  assert.equal(records.expired, undefined);
  assert.equal(records.recent.state, "snoozed");
  assert.equal(records.current.at, now + 2 * hour);
  undo[0]();
  assert.equal(records.current, earlier);
  assert.equal(records.expired, undefined);

  await snooze("new", now + hour);
  const staleUndo = undo.at(-1);
  await snooze("new", now + 3 * hour);
  staleUndo();
  assert.equal(records.new.at, now + 3 * hour);
});

test("a triage answer goes to the shared decision, never to this browser's marks", async () => {
  const { duomuWorkbenchTools } = loadWorkbench(["text", "today-data", "tools"]);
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
    api: async (path, { body }) => { calls.push([path, body.text]); },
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
    ["/api/super/say", "请接手工作台事项「选部署方式」（待确认 e1）。\n\n请核对后说明"],
  ]);
  assert.deepEqual(writes, []);
});

test("triage says a question once when the original already opens with it", () => {
  const { duomuWorkbenchTriage } = loadWorkbench(["text", "today-data", "triage"]);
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
  const { duomuWorkbenchTriage } = loadWorkbench(["text", "today-data", "triage"]);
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
