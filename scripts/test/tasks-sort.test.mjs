// Stable task panel ordering for active and completed tasks, project grouping,
// and tasks-version SSE immediate refresh.
// node --test scripts/test/tasks-sort.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";
import { readAppSource } from "./app-source.cjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const ctx = { window: {}, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "time.js", "tasks.js", "task-delivery.js"]) {
  vm.runInNewContext(readWeb(file), ctx);
}
const tasksMod = ctx.window.duomuTasks;
const timeMod = ctx.window.duomuTime;
const app = readAppSource();

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

function renderOrder(html) {
  return [...html.matchAll(/data-task="([^"]+)"/g)].map((m) => m[1]);
}

function panelContext({
  files = [], followup = {}, workersByFile = {}, supWorkers = null,
  tab = "active", done = null, activePending = () => [], supFreshness = 0, taskFreshness = 0,
} = {}) {
  const panel = vm.createContext({
    leaderDetailHTML: () => "",
    leaderListHTML: () => "",
    setLeaderDetail: () => false,
    taskGoals: () => ({ count: null, html: "" }),
    taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} },
    window: { ...ctx.window, duomuWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    duomuTaskDelivery: ctx.window.duomuTaskDelivery,
    ico: ctx.window.duomuIcons.svg,
    sup: { workbench: false, ...(supWorkers ? { workers: supWorkers } : {}) },
    supFreshness,
    taskFreshness,
    taskFiles: files,
    taskParseCache: tasksMod.parseCache(),
    taskFollowup: followup,
    taskFollowupDeliveries: {},
    taskTab: tab,
    foldedTaskGroups: new Set(),
    taskCompletions: { snapshot: () => done },
    activePending,
    isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: (text) => workersByFile[text] || [],
    workerStatus: (w) => (w.status === "blocked" && w.quiet_ask ? "working" : w.status),
    workerBusy: (w) => !w.ended && ["working", "compacting", "starting", "waiting"].includes(w.status === "blocked" && w.quiet_ask ? "working" : w.status),
    taskChipHTML: () => "",
    esc: String,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  return panel;
}

test("active tasks sort in 2 tiers: real waiting first, then created_at desc and path asc", () => {
  const proj = [{ id: "p-main", name: "collie" }];
  const files = [
    { name: "tasks/legacy-b.md", text: "# legacy-b\n- 12:00 已问人", projects: proj },
    { name: "tasks/legacy-a.md", text: "# legacy-a\n- 12:00 合 main 待发版", projects: proj },
    { name: "tasks/working-old.md", text: "# working-old", projects: proj },
    { name: "tasks/idle-new.md", text: "# idle-new", projects: proj },
    { name: "tasks/quiet-ask.md", text: "# quiet-ask", projects: proj },
    { name: "tasks/decision-old.md", text: "# decision-old", projects: proj },
    { name: "tasks/blocked-new.md", text: "# blocked-new", projects: proj },
  ];
  const followup = {
    "tasks/working-old.md": { status: "active", created_at: "2026-12-08T09:00:00Z", last_progress_at: "2026-12-08T12:59:00Z" },
    "tasks/idle-new.md": { status: "active", created_at: "2026-12-08T11:00:00Z" },
    "tasks/quiet-ask.md": { status: "active", created_at: "2026-12-08T10:00:00Z" },
    "tasks/decision-old.md": { status: "waiting", decision: "e42", created_at: "2026-12-08T08:00:00Z" },
    "tasks/blocked-new.md": { status: "active", created_at: "2026-12-08T10:30:00Z" },
  };
  const workersByFile = {
    "# working-old": [{ name: "w-work", status: "working", ended: false }],
    "# idle-new": [{ name: "w-idle", status: "idle", ended: false }],
    "# quiet-ask": [{ name: "w-quiet", status: "blocked", quiet_ask: true, ended: false }],
    "# blocked-new": [{ name: "w-block", status: "blocked", quiet_ask: false, ended: false }],
  };

  const panel = panelContext({ files, followup, workersByFile });
  const html = panel.taskPanelHTML();

  // Tier 0: blocked-new (10:30) > decision-old (08:00).
  // Tier 1: idle-new (11:00) > quiet-ask (10:00) > working-old (09:00) > legacy-a (0) > legacy-b (0).
  assert.deepEqual(renderOrder(html), [
    "tasks/blocked-new.md",
    "tasks/decision-old.md",
    "tasks/idle-new.md",
    "tasks/quiet-ask.md",
    "tasks/working-old.md",
    "tasks/legacy-a.md",
    "tasks/legacy-b.md",
  ]);
  // Markdown ASK_RE / SHIP_RE still render their visual badges even though they do not move cards.
  assert.match(html, /data-task="tasks\/legacy-b\.md"[\s\S]*?tp-st wait/);
  assert.match(html, /data-task="tasks\/legacy-a\.md"[\s\S]*?tp-st ship/);

  // Toggling worker state between working, idle, and ended does not move any card in tier 1.
  workersByFile["# working-old"][0].status = "idle";
  workersByFile["# idle-new"][0].status = "working";
  assert.deepEqual(renderOrder(panel.taskPanelHTML()), [
    "tasks/blocked-new.md",
    "tasks/decision-old.md",
    "tasks/idle-new.md",
    "tasks/quiet-ask.md",
    "tasks/working-old.md",
    "tasks/legacy-a.md",
    "tasks/legacy-b.md",
  ]);
});

test("completed tab keeps fixed project group order and sorts each group by ClosedAt desc then path asc", () => {
  const alpha = { id: "p-alpha", name: "alpha" };
  const beta = { id: "p-beta", name: "beta" };
  const doneTasks = [
    { path: "tasks/done/u-old.md", title: "未知旧", at: "2026-12-08T09:00:00Z", projects: [] },
    { path: "tasks/done/u-new.md", title: "未知新", at: "2026-12-08T11:00:00Z", projects: [] },
    { path: "tasks/done/m-b.md", title: "跨项目B", at: "2026-12-08T10:00:00Z", projects: [alpha, beta] },
    { path: "tasks/done/m-a.md", title: "跨项目A", at: "2026-12-08T10:00:00Z", projects: [alpha, beta] },
    { path: "tasks/done/b-old.md", title: "Beta旧", at: "2026-12-08T08:00:00Z", projects: [beta] },
    { path: "tasks/done/b-new.md", title: "Beta新", at: "2026-12-08T12:00:00Z", projects: [beta] },
    { path: "tasks/done/a-tie-b.md", title: "Alpha同刻B", at: "2026-12-08T10:00:00Z", projects: [alpha] },
    { path: "tasks/done/a-tie-a.md", title: "Alpha同刻A", at: "2026-12-08T10:00:00Z", projects: [alpha] },
    { path: "tasks/just-closed.md", title: "刚关闭未归档", at: "2026-12-08T12:30:00Z", projects: [alpha] },
  ];

  const panel = panelContext({ tab: "done", done: { tasks: doneTasks } });
  const html = panel.taskPanelHTML();

  const groupOrder = [...html.matchAll(/data-task-group="done:([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(groupOrder, ["project:p-alpha", "project:p-beta", "multi", "unknown"]);
  assert.deepEqual(renderOrder(html), [
    // alpha: just-closed (12:30) > a-tie-a (10:00) > a-tie-b (10:00)
    "tasks/just-closed.md",
    "tasks/done/a-tie-a.md",
    "tasks/done/a-tie-b.md",
    // beta: b-new (12:00) > b-old (08:00)
    "tasks/done/b-new.md",
    "tasks/done/b-old.md",
    // multi: m-a (10:00) > m-b (10:00)
    "tasks/done/m-a.md",
    "tasks/done/m-b.md",
    // unknown: u-new (11:00) > u-old (09:00)
    "tasks/done/u-new.md",
    "tasks/done/u-old.md",
  ]);
});

test("completionSource.refresh(true) bypasses cooldown without clearing existing snapshot", async () => {
  const requests = [];
  let updates = 0;
  const source = tasksMod.completionSource(
    (path, { signal }) => new Promise((resolve, reject) => {
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      requests.push({ path, signal, resolve });
    }),
    10_000,
    () => updates++,
  );

  const first = source.refresh();
  requests[0].resolve({ tasks: [{ path: "tasks/done/a.md", title: "A", at: "2026-12-08T10:00:00Z" }] });
  await first;
  assert.equal(source.snapshot().tasks.length, 1);

  // Regular refresh within maxAge is skipped.
  await source.refresh();
  assert.equal(requests.length, 1);

  // Forced refresh bypasses maxAge while keeping the existing snapshot visible.
  const forced = source.refresh(true);
  assert.equal(requests.length, 2);
  assert.equal(source.snapshot().tasks.length, 1, "existing snapshot stays visible during forced refresh");
  requests[1].resolve({
    tasks: [
      { path: "tasks/b.md", title: "B", at: "2026-12-08T10:05:00Z" },
      { path: "tasks/done/a.md", title: "A", at: "2026-12-08T10:00:00Z" },
    ],
  });
  await forced;
  assert.equal(source.snapshot().tasks.length, 2);
  assert.equal(updates, 2);

  // invalidate() clears the cooldown without wiping snapshot, so the next regular refresh fetches.
  source.invalidate();
  assert.equal(source.snapshot().tasks.length, 2);
  const afterInvalidate = source.refresh();
  assert.equal(requests.length, 3);
  requests[2].resolve({ tasks: [] });
  await afterInvalidate;
  assert.equal(source.snapshot().tasks.length, 0);
});

test("tasks-version SSE event triggers tasksVersionChanged only on version changes", () => {
  const listeners = new Map();
  let versionCalls = 0;
  class FakeEventSource {
    constructor(url) { this.url = url; this.readyState = 1; }
    addEventListener(type, fn) { listeners.set(type, fn); }
    close() { this.readyState = 2; }
  }
  const shared = {
    $: () => ({ className: "", hidden: false, addEventListener() {}, focus() {} }),
    store: { get: () => null, set() {}, del() {} },
    duomuChatUnread: { create: () => ({ receive() {}, follow: () => false, seeLatest() {} }) },
    lifecycleChanged() {},
    tasksVersionChanged() { versionCalls++; },
    resetTaskPanel() {},
    dropSnap() {},
    sharePicker: { auth() {} },
    remote: new Map(),
    missingSince: new Map(),
    workbench: { close() {}, clearAnswers() {} },
  };
  let mod;
  vm.runInNewContext(readWeb("app-auth-state.js"), {
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuChatUnread: shared.duomuChatUnread,
    EventSource: FakeEventSource,
    document: { addEventListener() {}, hidden: false },
    navigator: { userAgent: "" },
    localStorage: {},
    setTimeout, clearTimeout,
  });
  const g = mod(shared);
  const exports = g.next().value;
  g.next();

  exports.connect();
  const onTasksVersion = listeners.get("tasks-version");
  assert.equal(typeof onTasksVersion, "function");

  // Initial connect digest establishes baseline without triggering redundant fetch.
  onTasksVersion({ data: '"1:aaaa"' });
  assert.equal(versionCalls, 0);
  // Duplicate digest is ignored.
  onTasksVersion({ data: '"1:aaaa"' });
  assert.equal(versionCalls, 0);
  // Changed digest immediately triggers refresh.
  onTasksVersion({ data: '"2:bbbb"' });
  assert.equal(versionCalls, 1);
  // After showLogin resets baseline, next initial connect digest does not spuriously refresh.
  exports.showLogin();
  exports.connect();
  listeners.get("tasks-version")({ data: '"3:cccc"' });
  assert.equal(versionCalls, 1);
  listeners.get("tasks-version")({ data: '"4:dddd"' });
  assert.equal(versionCalls, 2);
});

test("bound tasks judge waiting tier from bound worker identity, ignoring casually mentioned blocked workers", () => {
  const proj = [{ id: "p-main", name: "collie" }];
  const boundWorker = { name: "bound-live", created_at: "2026-12-08T09:00:00Z", status: "idle", ended: false };
  const casualBlocked = { name: "casual-live", created_at: "2026-12-08T09:05:00Z", status: "blocked", ended: false };
  const reusedNewBlocked = { name: "reused-w", created_at: "2026-12-08T11:00:00Z", status: "blocked", ended: false };
  const files = [
    { name: "tasks/first.md", text: "# first\n- bound-live checked casual-live", projects: proj },
    { name: "tasks/second.md", text: "# second", projects: proj },
    { name: "tasks/stale-gen.md", text: "# stale-gen\n- reused-w", projects: proj },
    { name: "tasks/unbound.md", text: "# unbound\n- casual-live", projects: proj },
  ];
  const followup = {
    "tasks/first.md": { status: "active", worker: "bound-live", worker_created: "2026-12-08T09:00:00Z", created_at: "2026-12-08T09:00:00Z" },
    "tasks/second.md": { status: "active", created_at: "2026-12-08T10:00:00Z" },
    "tasks/stale-gen.md": { status: "active", worker: "reused-w", worker_created: "2026-12-08T08:00:00Z", created_at: "2026-12-08T08:30:00Z" },
    "tasks/unbound.md": { status: "active", created_at: "2026-12-08T07:00:00Z" },
  };
  const workersByFile = {
    "# first\n- bound-live checked casual-live": [boundWorker, casualBlocked],
    "# second": [],
    "# stale-gen\n- reused-w": [reusedNewBlocked],
    "# unbound\n- casual-live": [casualBlocked],
  };

  const panel = panelContext({
    files,
    followup,
    workersByFile,
    supWorkers: [boundWorker, casualBlocked, reusedNewBlocked],
  });
  const html = panel.taskPanelHTML();
  // Only unbound (matching casual-live via fallback) is tier 0; bound tasks ignore casual-live and stale generation.
  assert.deepEqual(renderOrder(html), [
    "tasks/unbound.md",
    "tasks/second.md",
    "tasks/first.md",
    "tasks/stale-gen.md",
  ]);
});

test("sub-millisecond RFC 3339 timestamps preserve exact order in active and completed task lists", () => {
  const proj = [{ id: "p-main", name: "collie" }];
  const tEarly = "2026-12-08T10:00:00.001100Z";
  const tLate = "2026-12-08T10:00:00.001900Z";

  const activePanel = panelContext({
    files: [
      { name: "tasks/a.md", text: "# a", projects: proj },
      { name: "tasks/z.md", text: "# z", projects: proj },
    ],
    followup: {
      "tasks/a.md": { status: "active", created_at: tEarly },
      "tasks/z.md": { status: "active", created_at: tLate },
    },
  });
  assert.deepEqual(renderOrder(activePanel.taskPanelHTML()), ["tasks/z.md", "tasks/a.md"]);

  const donePanel = panelContext({
    tab: "done",
    done: {
      tasks: [
        { path: "tasks/done/a.md", title: "A", at: tEarly, projects: proj },
        { path: "tasks/done/z.md", title: "Z", at: tLate, projects: proj },
      ],
    },
  });
  assert.deepEqual(renderOrder(donePanel.taskPanelHTML()), ["tasks/done/z.md", "tasks/done/a.md"]);
});

test("decision freshness reconciles add, resolve, in-flight race, and worker dialogs identically to Android", async () => {
  const proj = [{ id: "p-main", name: "collie" }];
  const wIdle = { name: "w-a", created_at: "2026-12-08T09:00:00Z", status: "idle", ended: false };
  const wBlocked = { name: "w-a", created_at: "2026-12-08T09:00:00Z", status: "blocked", ended: false };
  const wQuiet = { name: "w-a", created_at: "2026-12-08T09:00:00Z", status: "blocked", quiet_ask: true, ended: false };
  const files = [
    { name: "tasks/a.md", text: "# a\n- w-a", projects: proj },
    { name: "tasks/z.md", text: "# z", projects: proj },
    { name: "tasks/m.md", text: "# m", projects: proj },
  ];
  const baseFollowup = {
    "tasks/a.md": { status: "waiting", decision: "e1", worker: "w-a", worker_created: "2026-12-08T09:00:00Z", created_at: "2026-12-08T09:00:00Z" },
    "tasks/z.md": { status: "active", created_at: "2026-12-08T10:00:00Z" },
    "tasks/m.md": { status: "active" },
  };
  let pending = [];
  const panel = panelContext({
    files,
    followup: baseFollowup,
    workersByFile: { "# a\n- w-a": [wIdle], "# z": [], "# m": [] },
    supWorkers: [wIdle],
    activePending: () => pending,
    supFreshness: 1,
    taskFreshness: 2,
  });

  // Direction 1 (add before super catches up): tasksFresh > supFresh -> trusts followup.decision.
  const addedHTML = panel.taskPanelHTML();
  assert.deepEqual(renderOrder(addedHTML), ["tasks/a.md", "tasks/z.md", "tasks/m.md"]);
  assert.match(addedHTML, /data-task-decision="e1">打开原问题/);

  // Newer super confirms e1 is pending -> still pinned.
  pending = [{ id: "e1", task: "w-a" }];
  panel.supFreshness = 3;
  assert.deepEqual(renderOrder(panel.taskPanelHTML()), ["tasks/a.md", "tasks/z.md", "tasks/m.md"]);

  // Direction 2 (resolve before task snapshot updates): newer super removes e1 -> reverts immediately.
  pending = [];
  panel.supFreshness = 4;
  const resolvedHTML = panel.taskPanelHTML();
  assert.deepEqual(renderOrder(resolvedHTML), ["tasks/z.md", "tasks/a.md", "tasks/m.md"]);
  assert.match(resolvedHTML, /data-task-decision="e1">查看原问题/);
  assert.doesNotMatch(resolvedHTML, /等你处理|打开原问题/);

  // Active non-quiet blocked worker dialog still pins the task even after chat decision cleared.
  panel.sup.workers = [wBlocked];
  assert.deepEqual(renderOrder(panel.taskPanelHTML()), ["tasks/a.md", "tasks/z.md", "tasks/m.md"]);

  // Quiet blocked worker does not pin the task after chat decision cleared.
  panel.sup.workers = [wQuiet];
  assert.deepEqual(renderOrder(panel.taskPanelHTML()), ["tasks/z.md", "tasks/a.md", "tasks/m.md"]);

  // In-flight race: loadTasks started before super SSE cleared e1, resolves after super SSE.
  let seq = 0, supFresh = 0, resolveTasks;
  const nextFreshness = () => ++seq;
  const racePanel = vm.createContext({
    leaderDetailHTML: () => "", leaderListHTML: () => "", setLeaderDetail: () => false,
    taskGoals: () => ({ count: null, html: "" }), taskDock: { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", syncControls() {} },
    window: { ...ctx.window, duomuWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    duomuTaskDelivery: ctx.window.duomuTaskDelivery, ico: ctx.window.duomuIcons.svg,
    document: {}, setInterval: () => {}, AbortSignal, TASK_REFRESH_MS: 10000,
    sup: { workbench: false, workers: [wIdle] },
    get supFreshness() { return supFresh; }, nextFreshness,
    taskPanel: { hidden: false, _html: "" }, taskAuthenticated: true, view: "collie",
    taskFiles: null, taskAt: 0, taskFreshness: 0, taskFollowup: {}, taskFollowupDeliveries: {}, taskTimezone: "", taskErr: "", taskLoad: null,
    taskTab: "active", taskScrollRestore: 0, foldedTaskGroups: new Set(),
    taskParseCache: tasksMod.parseCache(),
    taskCompletions: { snapshot: () => null, refresh() {}, clear() {} },
    activePending: () => [], isOpenTask: (f) => /^tasks\/[^/]+\.md$/.test(f.name),
    taskWorkers: () => [wIdle], workerStatus: (w) => w.status, workerBusy: () => false,
    taskChipHTML: () => "", esc: String,
    api: () => new Promise((r) => { resolveTasks = r; }),
  });
  vm.runInContext(
    appSection("  const TASK_STATE =", "  // A worker on a task") +
    appSection("  function renderTaskPanel(", "  function editTaskReminder("),
    racePanel,
  );
  const req = racePanel.loadTasks(true); // captures reqFreshness = 1
  supFresh = nextFreshness();            // super SSE arrives clearing e1 -> supFreshness = 2
  resolveTasks({ files, followup: baseFollowup, timezone: "UTC" });
  await req;
  assert.deepEqual(renderOrder(racePanel.taskPanel.innerHTML), ["tasks/z.md", "tasks/a.md", "tasks/m.md"]);
});

test("tasks share exact RFC 3339 offset and zero-value boundary behavior via duomuTime", () => {
  const proj = [{ id: "p-main", name: "collie" }];
  assert.equal(timeMod.compareExact("2026-12-08T10:00:00.001000001Z", "2026-12-08T18:00:00.001000001+08:00"), 0);
  const panel = panelContext({
    files: [
      { name: "tasks/z.md", text: "# z", projects: proj },
      { name: "tasks/a.md", text: "# a", projects: proj },
      { name: "tasks/zero.md", text: "# zero", projects: proj },
    ],
    followup: {
      "tasks/z.md": { status: "active", created_at: "2026-12-08T18:00:00.001000001+08:00" },
      "tasks/a.md": { status: "active", created_at: "2026-12-08T10:00:00.001000001Z" },
      "tasks/zero.md": { status: "active", created_at: "0001-01-01T00:00:00Z" },
    },
  });
  assert.deepEqual(renderOrder(panel.taskPanelHTML()), ["tasks/a.md", "tasks/z.md", "tasks/zero.md"]);
});
