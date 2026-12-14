import { readAppSource } from "./app-source.cjs";
// web/tasks.js: what the task panel reads out of a task file.
// node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { appStyles } from "./app-assets.mjs";

const ctx = { window: {}, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "tasks.js", "task-delivery.js"]) {
  vm.runInNewContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), ctx);
}
const parse = (name, text) => ({ ...ctx.window.collieTasks.parse(name, text) });
const app = readAppSource();
const emptyLeader = { leaderDetailHTML: () => "", leaderListHTML: () => "", setLeaderDetail: () => false, taskGoals: () => ({ count: null, html: "" }) };
const taskDock = { controlsHTML: () => "", pinHTML: "", pinHintHTML: "", canRestore: () => false, syncControls() {}, syncPanel() {} };
const css = appStyles.map((path) => readFileSync(new URL("../../web" + path, import.meta.url), "utf8")).join("");

function appSection(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

test("task memory jumps keep the tab, project folds and scroll on the originating chat history entry", () => {
  const closedGroup = "done:project:web";
  const chatHash = "#/collie?entry=e12";
  const taskPath = "tasks/done/archived & reviewed.md";
  const renders = [];
  const panel = vm.createContext({
    ...emptyLeader, taskDock,
    taskTab: "done", taskScrollRestore: 0, taskPanelLayer: 0, foldedTaskGroups: new Set([closedGroup]),
    taskCompletions: { snapshot: () => null }, taskAuthenticated: false,
    taskAt: Date.now(), TASK_REFRESH_MS: 10000, document: {},
    taskPanel: { hidden: false, scrollTop: 96 },
    taskBtn: { classList: { toggle() {} }, setAttribute() {} },
    taskErr: "", view: "collie", scrollByRoute: new Map([["auto:memory", {}]]),
    taskPanelHTML: () => renders.push(panel.taskTab),
    location: { hash: chatHash },
    memoryHash: (file) => "#/auto/memory?" + new URLSearchParams({ file }),
    history: {
      state: { collieIdx: 3, colliePrev: "#/collie" },
      replaceState(state) { this.state = state; },
    },
  });
  vm.runInContext(appSection("  function taskPanelSnapshot(", "  // The archive may"), panel);
  vm.runInContext(appSection("  function renderTaskPanel(", "  setInterval(renderTaskPanel") +
    appSection("  function syncTaskPanel(", "  taskBtn.addEventListener"), panel);

  panel.openTaskFile(taskPath, true);
  assert.equal(panel.taskPanel.hidden, true);
  assert.equal(panel.history.state.collieIdx, 3);
  assert.equal(panel.history.state.colliePrev, "#/collie");
  const query = panel.location.hash.split("?")[1];
  assert.equal(new URLSearchParams(query).get("file"), taskPath);
  assert.equal(panel.scrollByRoute.has("auto:memory"), false);

  const snapshot = panel.history.state.taskPanel;
  panel.taskTab = "active";
  panel.foldedTaskGroups.clear();
  panel.taskPanel.scrollTop = 0;
  panel.location.hash = chatHash;
  panel.syncTaskPanel(snapshot);
  assert.equal(panel.taskPanel.hidden, false);
  assert.deepEqual(renders, ["done"]);
  assert.deepEqual([...panel.foldedTaskGroups], [closedGroup]);
  assert.equal(panel.taskPanel.scrollTop, 0);
  panel.taskCompletions.snapshot = () => ({ tasks: [] });
  panel.renderTaskPanel();
  assert.equal(panel.taskPanel.scrollTop, 96);
  assert.equal(panel.taskScrollRestore, 0);

  panel.toggleTaskPanel(false);
  assert.equal(panel.history.state.taskPanel, undefined);
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "active");
  assert.equal(panel.foldedTaskGroups.size, 0);
  assert.equal(panel.taskPanel.scrollTop, 0);
});

test("stopped and trimmed workers keep their exact task generation link", () => {
  const bound = ctx.window.collieTasks.boundTaskWorkers;
  const createdAt = "2026-12-09T09:00:00Z";
  const stopped = { name: "builder", created_at: createdAt, ended: true, status: "done" };
  const reused = { name: "builder", created_at: "2026-12-10T09:00:00Z", ended: false, status: "working" };
  const followup = { worker: "builder", worker_created: createdAt };

  assert.deepEqual(bound(followup, [stopped, reused], []), [stopped]);
  const trimmed = bound(followup, [reused], []);
  assert.equal(trimmed.length, 1);
  assert.equal(trimmed[0].name, "builder");
  assert.equal(trimmed[0].created_at, createdAt);
  assert.equal(trimmed[0].ended, true);
  assert.notEqual(trimmed[0], reused);
});

test("the pane-closed banner does not position stopped worker dots", () => {
  assert.doesNotMatch(css, /(?:^|[{},])\s*\.gone\s*(?=[,{])/);
  assert.match(css, /#gone\s*\{[^}]*\bposition:\s*absolute\b/);
});

test("memory card edit and delete buttons wrap as a group", () => {
  const memory = appSection("  function memoryHTML(", '        <form class="mem-edit"');
  assert.match(memory, /<div class="mem-actions">\s*<button\b[^>]*\bdata-act="mem-edit"[^>]*>[^<]*<\/button>\s*<button\b[^>]*\bdata-act="mem-del"[^>]*>[^<]*<\/button>\s*<\/div>/);
  const actions = css.match(/\.mem-actions\s*\{([^}]*)\}/)?.[1] ?? "";
  assert.match(actions, /\bdisplay:\s*flex\b/);
  assert.doesNotMatch(actions, /\bflex-wrap:\s*wrap/);
});

test("a bare slug heading takes its title from the goal, without the ids", () => {
  const t = parse("tasks/deliver-check.md", "# deliver-check\n目标：「消息停在输入框没提交」误报（#t4109 实际已送达）→ 以 agent 记录确认送达+重试（t4116）。worker deliver-check。\n- 下一步：根因回来告诉人，合 main 排队发版。");
  assert.equal(t.slug, "deliver-check");
  assert.equal(t.title, "「消息停在输入框没提交」误报");
  assert.equal(t.goal, "");
  assert.equal(t.next, "根因回来告诉人，合 main 排队发版。");
});

test("a heading drops the slug it repeats and the trigger id", () => {
  const t = parse("tasks/ext-design.md", "# ext-design · 扩展（larkx/微信/市场）开发（t2609）\n目标：把扩展接进来。");
  assert.equal(t.title, "扩展（larkx/微信/市场）开发");
  assert.equal(t.goal, "把扩展接进来。");
});

test("a heading of its own stays as it is", () => {
  assert.equal(parse("tasks/ext-design.md", "# 飞书扩展（larkx）改进\nworker ext-design").title, "飞书扩展（larkx）改进");
});

test("nothing to go on: the slug", () => {
  const t = parse("tasks/db-lookup.md", "# db-lookup\n- 查一下表");
  assert.equal(t.title, "db-lookup");
  assert.equal(t.next, "");
  assert.equal(t.phase, "");
});

test("the newest timestamped entry says whether it waits on you or a release", () => {
  const ship = "# a\n- 下一步：截图\n- 17:02 已问人要不要\n- 18:35 合 main a0944af，随 .19。";
  assert.equal(parse("tasks/a.md", ship).phase, "ship");
  assert.equal(parse("tasks/a.md", "# a\n- 18:13 合 main 6200150\n- 18:34 清单完成，已问人。").phase, "ask");
  assert.equal(parse("tasks/a.md", "# a\n- 18:20 worker 保留待人看图").phase, "ask");
  assert.equal(parse("tasks/a.md", "# a\n- 18:31 人：三类都要能翻；resume worker").phase, "");
  // A plan is not a fact: 下一步 alone says nothing about where it stands.
  assert.equal(parse("tasks/a.md", "# a\n- 下一步：合 main 后截图给人，排队发版。").phase, "");
});

test("task cards distinguish answerable decisions, decision history and new Markdown questions", () => {
  const file = { name: "tasks/a.md", text: "# a\n- 18:34 已问人" };
  const panel = vm.createContext({
    ...emptyLeader, taskDock,
    window: ctx.window,
    collieTaskDelivery: ctx.window.collieTaskDelivery,
    taskFiles: [file],
    taskParseCache: ctx.window.collieTasks.parseCache(),
    taskFollowup: {},
    taskFollowupDeliveries: {},
    taskTab: "active",
    foldedTaskGroups: new Set(),
    taskCompletions: { snapshot: () => null },
    activePending: () => [],
    isOpenTask: () => true,
    taskWorkers: () => [{ name: "a", status: "idle" }],
    workerStatus: (w) => w.status,
    workerBusy: () => false,
    taskChipHTML: () => "",
    esc: String,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  const render = (followup) => {
    panel.taskFollowup[file.name] = followup;
    return panel.taskPanelHTML();
  };

  // The demo provides an answerable decision without the redundant waiting flag.
  const live = render({ status: "waiting", decision: "e1" });
  assert.match(live, /tp-st wait/);
  assert.match(live, /data-task-delivery[^>]*>查看交付<\/button>/);
  assert.match(live, /data-task-decision="e1">打开原问题/);

  const history = render({ status: "waiting", waiting: true, last_decision: "e1" });
  assert.match(history, /tp-st idle/);
  assert.match(history, /Collie 跟进/);
  assert.match(history, /data-task-decision="e1">查看原问题/);
  assert.doesNotMatch(history, /等你处理|打开原问题/);

  const active = render({ status: "active", last_decision: "e1" });
  assert.match(active, /tp-st wait/);
  assert.doesNotMatch(active, /data-task-decision/);
});

test("an unrelated message preserves option buttons and pending items until an explicit answer", () => {
  const b = { id: "task-b", role: "collie" };
  const a = { id: "task-a", role: "collie", options: ["升级", "先等等"] };
  for (const hasPending of [true, false]) {
    const entries = [b, a];
    const pending = vm.createContext({
      sup: {
        hasPending,
        pending: hasPending ? [{ id: "check", check: true }, { id: "bound", explicit: true }, a] : [],
      },
      pendingSays: [],
      dismissedLocal: new Set(),
      esc: (value) => value,
    });
    vm.runInContext(appSection("  function answersPending(", "  function clientPinSummary("), pending);
    vm.runInContext(appSection("  function replyOptsIn(", "  function renderSuper("), pending);
    const ids = () => Array.from(pending.activePending(), (item) => item.id);
    const buttons = () => pending.replyOptsIn([...entries, ...pending.pendingSays])(a, 1);
    const waiting = ["check", "bound", a.id];
    const messageB = { role: "user", text: "任务 B 的日志再保留一周", pending: true };
    pending.pendingSays.push(messageB);
    if (hasPending) assert.deepEqual(ids(), waiting);
    assert.match(buttons(), /data-opt="升级"/);

    entries.push({ ...pending.pendingSays.pop(), pending: false });
    if (hasPending) assert.deepEqual(ids(), waiting);
    assert.match(buttons(), /data-opt="升级"/);

    pending.pendingSays.push({ role: "user", text: "升级", pending: true, re: { entry: a.id } });
    if (hasPending) assert.deepEqual(ids(), ["check", "bound"]);
    const settled = buttons();
    assert.doesNotMatch(settled, /data-opt=/);
    assert.match(settled, /data-settled-record="task-a" data-settled-kind="opt"/);
    assert.match(settled, /<span class="settled-pill-txt">升级<\/span>/);
  }
});

function taskLoader() {
  let now = 60000;
  const requests = [], timeouts = [];
  const panel = vm.createContext({
    ...emptyLeader,
    Date: { now: () => now },
    clearDeliveryLink() {},
    document: {},
    history: { state: null },
    window: ctx.window,
    foldedTaskGroups: new Set(),
    taskCompletions: { clear() {}, refresh() {}, snapshot: () => null },
    AbortSignal: { timeout(ms) {
      const controller = new AbortController();
      timeouts.push({ ms, controller });
      return controller.signal;
    } },
    TASK_REFRESH_MS: 10000,
    view: "collie",
    taskAuthenticated: false,
    taskAt: 0,
    taskTab: "active",
    taskScrollRestore: 0,
    taskFiles: null,
    taskFollowup: {},
    taskFollowupDeliveries: {},
    taskTimezone: "",
    taskErr: "",
    taskLoad: null,
    taskParseCache: ctx.window.collieTasks.parseCache(),
    taskPanel: { hidden: true }, taskDock,
    taskBtn: { setAttribute() {}, classList: { toggle() {} } },
    taskReminder: { open: false },
    taskDelivery: { reset() {} },
    setInterval: () => {},
    taskPanelHTML: () => panel.taskFiles?.[0] ?? panel.taskErr ?? "",
    api: (path, { signal }) => new Promise((resolve, reject) => {
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      requests.push({ path, resolve, reject });
    }),
  });
  vm.runInContext(appSection("  function renderTaskPanel(", "  function editTaskReminder(") +
    appSection("  function toggleTaskPanel(", "  taskBtn.addEventListener(") +
    appSection("  const isOpenTask =", "  // A task names the workers") + "\nthis.isOpenTask = isOpenTask;", panel);
  return { panel, requests, timeouts, advance: (ms) => { now += ms; } };
}

test("task prefetch shares the first click and serves a fresh reopen without fetching", async () => {
  const { panel, requests, advance } = taskLoader();
  panel.prefetchTasks();
  assert.equal(requests.length, 0);

  panel.taskAuthenticated = true;
  panel.prefetchTasks();
  panel.toggleTaskPanel(true);
  panel.taskTab = "done";
  panel.foldedTaskGroups.add("done:multi");
  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskTab, "active");
  assert.equal(panel.foldedTaskGroups.size, 0);
  assert.deepEqual(requests.map(r => r.path), ["/api/super/memory?area=tasks"]);
  advance(20000);
  panel.renderTaskPanel();
  assert.equal(requests.length, 1);

  requests[0].resolve({ files: ["task A"] });
  await panel.taskLoad;
  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskPanel.innerHTML, "task A");
  assert.equal(requests.length, 1);

  advance(10000);
  panel.renderTaskPanel();
  assert.equal(panel.taskPanel.innerHTML, "task A");
  assert.equal(requests.length, 2);
});

test("task refresh after a reminder supersedes earlier data and sign-out clears it", async () => {
  const { panel, requests } = taskLoader();
  panel.taskAuthenticated = true;
  panel.prefetchTasks();
  const beforeWrite = panel.taskLoad;
  const afterWrite = panel.loadTasks(true);
  requests[1].resolve({ files: ["updated"], followup: { a: { version: 2 } }, timezone: "Asia/Shanghai" });
  await afterWrite;
  requests[0].resolve({ files: ["old"], followup: { a: { version: 1 } } });
  await beforeWrite;
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskPanel.innerHTML, "updated");
  assert.equal(panel.taskFollowup.a.version, 2);

  const pending = panel.loadTasks(true);
  panel.resetTaskPanel();
  requests[2].resolve({ files: ["after sign-out"] });
  await pending;
  assert.equal(panel.taskFiles, null);
  assert.equal(panel.taskPanel.innerHTML, "");
  assert.equal(panel.taskPanel.hidden, true);
});

test("opening after a failed task prefetch retries immediately", async () => {
  const { panel, requests } = taskLoader();
  panel.taskAuthenticated = true;
  panel.prefetchTasks();
  requests[0].reject(new Error("offline"));
  await panel.taskLoad;
  panel.toggleTaskPanel(true);
  assert.equal(panel.taskPanel.innerHTML, "offline");
  assert.equal(requests.length, 2);
  requests[1].resolve({ files: ["online"] });
  await panel.taskLoad;
  assert.equal(panel.taskPanel.innerHTML, "online");
});

test("task refresh can retry after a timeout or a bad successful response", async () => {
  const { panel, requests, timeouts } = taskLoader();
  panel.toggleTaskPanel(true);
  assert.equal(timeouts[0].ms, panel.TASK_REFRESH_MS);
  timeouts[0].controller.abort(new Error("timeout"));
  await panel.taskLoad;
  assert.equal(panel.taskLoad, null);
  assert.equal(panel.taskPanel.innerHTML, "timeout");

  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true);
  requests[1].resolve(null);
  await panel.taskLoad;
  assert.equal(panel.taskLoad, null);
  assert.match(panel.taskErr, /null/);

  panel.toggleTaskPanel(false);
  panel.toggleTaskPanel(true);
  requests[2].resolve({ files: ["recovered"] });
  await panel.taskLoad;
  assert.equal(panel.taskPanel.innerHTML, "recovered");
});

test("an active task edit invalidates the snapshot and detaches an older refresh", async () => {
  const { panel, requests } = taskLoader();
  panel.taskAuthenticated = true;
  panel.prefetchTasks();
  requests[0].resolve({ files: ["old snapshot"] });
  await panel.taskLoad;

  panel.view = "auto";
  const beforeEdit = panel.loadTasks(true);
  panel.taskMemoryChanged("notes/note.md");
  panel.taskMemoryChanged("tasks/done/archived.md");
  assert.equal(panel.taskFiles[0], "old snapshot");
  assert.equal(panel.taskLoad, beforeEdit);

  panel.taskMemoryChanged("tasks/a.md");
  assert.equal(panel.taskFiles, null);
  assert.equal(panel.taskLoad, null);
  assert.equal(requests.length, 2);
  requests[1].resolve({ files: ["old response"] });
  await beforeEdit;
  assert.equal(panel.taskFiles, null);

  panel.view = "collie";
  panel.prefetchTasks();
  panel.toggleTaskPanel(true);
  requests[2].resolve({ files: ["after edit"] });
  await panel.taskLoad;
  assert.equal(panel.taskPanel.innerHTML, "after edit");
});


test("task panel reuses Markdown across redraws and clears it on edit, replacement and sign-out", async () => {
  const { panel, requests } = taskLoader();
  const name = "tasks/a.md", text = "# a · Review notes\n目标：Read the notes";
  const cache = panel.taskParseCache, parsed = [];
  const worker = { name: "a", status: "working" };
  Object.assign(panel, {
    collieTaskDelivery: ctx.window.collieTaskDelivery,
    activePending: () => [],
    taskWorkers: () => [worker],
    workerStatus: (w) => w.status,
    workerBusy: (w) => w.status === "working",
    taskChipHTML: () => "",
    esc: String,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  const load = async (fileText) => {
    const loaded = panel.loadTasks(true);
    requests.at(-1).resolve({ files: [{ name, text: fileText }] });
    await loaded;
  };

  await load(text);
  panel.taskParseCache = { get: ctx.window.collieTasks.parse };
  const uncachedHTML = panel.taskPanelHTML();
  const get = cache.get;
  cache.get = (...args) => {
    const result = get(...args);
    parsed.push(result);
    return result;
  };
  panel.taskParseCache = cache;
  assert.match(uncachedHTML, /tp-st work/);
  assert.equal(panel.taskPanelHTML(), uncachedHTML);
  await load(text);
  assert.equal(panel.taskPanelHTML(), uncachedHTML);
  assert.equal(parsed[1], parsed[0]);

  worker.status = "blocked";
  assert.match(panel.taskPanelHTML(), /tp-st wait/);
  assert.equal(parsed.at(-1), parsed[0]);
  panel.taskFollowup[name] = { status: "waiting", decision: "e2" };
  assert.match(panel.taskPanelHTML(), /data-task-decision="e2"/);
  assert.equal(parsed.at(-1), parsed[0]);

  panel.taskMemoryChanged(name);
  await load(text);
  panel.taskPanelHTML();
  assert.notEqual(parsed.at(-1), parsed[0]);
  const beforeReplace = parsed.at(-1);
  await load("# a · Revised notes");
  await load(text);
  panel.taskPanelHTML();
  assert.notEqual(parsed.at(-1), beforeReplace);

  const beforeSignOut = parsed.at(-1);
  panel.resetTaskPanel();
  await load(text);
  panel.taskPanelHTML();
  assert.notEqual(parsed.at(-1), beforeSignOut);
});

test("completed task links remain usable when only the Workbench link is gated", () => {
  const result = { title: "整理文档", path: "tasks/done/docs.md", at: "2026-12-02T08:00:00Z", projects: [] };
  const panel = vm.createContext({
    ...emptyLeader, taskDock,
    window: { ...ctx.window, collieWorkbenchShell: { completedTasksPath: "#/wb/_/completed/all" } },
    collieTaskDelivery: ctx.window.collieTaskDelivery,
    ico: ctx.window.collieIcons.svg,
    sup: {}, activePending: () => [], isOpenTask: () => true, taskFiles: [], taskTab: "done",
    foldedTaskGroups: new Set(), taskCompletions: { snapshot: () => ({ tasks: [result] }) },
    esc: String,
  });
  vm.runInContext(appSection("  const TASK_STATE =", "  // A worker on a task"), panel);
  for (const status of [undefined, false, true]) {
    panel.sup.workbench = status;
    const html = panel.taskPanelHTML();
    assert.match(html, /role="tab"[^>]*aria-selected="true"[^>]*>今日完成 1/);
    assert.match(html, /data-task="tasks\/done\/docs.md"[\s\S]*class="tp-actions"/);
    assert.ok(html.includes(ctx.window.collieTaskDelivery.action()));
    assert.match(html, /data-task-delivery[^>]*>查看交付<\/button>/);
    assert.equal(html.includes('href="#/wb/_/completed/all"'), status === true);
    assert.equal(html.includes('M7 17 17 7'), status === true);
  }
});

test("group identity keeps same-named repositories distinct and a cross-project task appears once", () => {
  const first = { id: "first", name: "docs", context: "hub" };
  const second = { id: "second", name: "docs", context: "devbox" };
  const tasks = [
    { title: "A", projects: [first] },
    { title: "B", projects: [second] },
    { title: "C", projects: [first, second] },
  ];
  const html = ctx.window.collieTasks.groupsHTML(tasks, "active", new Set(["active:multi"]),
    ({ title }, labels) => `<p>${title} ${labels.join(" / ")}</p>`, String);
  assert.match(html, /docs · hub <small>1/);
  assert.match(html, /docs · devbox <small>1/);
  assert.match(html, /data-task-group="active:multi" aria-expanded="false"/);
  assert.equal(html.match(/<p>C docs · devbox \/ docs · hub<\/p>/g).length, 1);
});

test("completion summary shares requests, follows the local day and ignores a cleared response", async () => {
  const { completionSource } = ctx.window.collieTasks;
  const requests = [];
  let updates = 0;
  const source = completionSource((path, { signal }) => new Promise((resolve) => requests.push({ path, signal, resolve })),
    10_000, () => updates++);
  const older = source.refresh();
  await source.refresh();
  assert.equal(requests.length, 1);
  const params = new URLSearchParams(requests[0].path.split("?")[1]);
  const now = new Date();
  assert.equal(params.get("from"), new Date(now.getFullYear(), now.getMonth(), now.getDate()).toISOString());
  assert.equal(params.get("to"), new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1).toISOString());
  source.clear();
  assert.equal(requests[0].signal.aborted, true);
  const fresh = source.refresh();
  requests[0].resolve({ tasks: ["older"] });
  await older;
  assert.equal(source.snapshot(), null);
  requests[1].resolve({ tasks: ["fresh"] });
  await fresh;
  assert.equal(source.snapshot().tasks[0], "fresh");
  assert.equal(updates, 1);
});
