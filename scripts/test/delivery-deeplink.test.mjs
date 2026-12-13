import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const hashFor = (path) => "#/collie?delivery=" + encodeURIComponent(path);
const app = readAppSource();
const routeSource = app.slice(app.indexOf("  const collieEntryLink"), app.indexOf("  function route()"));
const deliverySource = readFileSync(new URL("../../web/task-delivery.js", import.meta.url), "utf8");
const tasksSource = readFileSync(new URL("../../web/tasks.js", import.meta.url), "utf8");

function routeFixture() {
  const reads = [], opened = [], notices = [];
  const state = {
    window: { collieIcons: {} },
    location: { hash: "#/collie" }, taskAuthenticated: true, active: null, panelOpen: false,
    narrow: () => false,
    history: { state: null },
    prevHistoryHash: () => "",
    replaceHash(hash) { state.location.hash = hash; },
    findDeliveryTitle(path) { return new Promise((resolve) => reads.push({ path, resolve })); },
    toggleTaskPanel(open) { state.panelOpen = open; },
    toast(text) { notices.push(text); },
    taskDelivery: {
      open(path, title, _panelState, close) {
        opened.push({ path, title });
        state.active = { close };
      },
      reset() { state.active = null; },
    },
  };
  vm.createContext(state);
  vm.runInContext(deliverySource, state);
  state.collieTaskDelivery = state.window.collieTaskDelivery;
  vm.runInContext(routeSource, state);
  return {
    state, reads, opened, notices,
    visit(hash = state.location.hash) {
      state.location.hash = hash;
      return state.syncDeliveryLink(hash);
    },
  };
}

test("a title resolves only from the authorized task files with the exact path", async () => {
  const files = [{ name: "tasks/review.md", text: "# Review delivery" }];
  const archived = [{ name: "tasks/done/review.md", text: "# Review complete" }];
  const { promise: loading, resolve } = Promise.withResolvers();
  const reads = [];
  const state = vm.createContext({
    window: {}, AbortSignal, TASK_REFRESH_MS: 10000, taskLoad: loading, taskErr: "",
    loadTasks: () => loading,
    api: async (path) => {
      reads.push(path);
      return { files: archived };
    },
  });
  vm.runInContext(tasksSource, state);
  state.taskParseCache = state.window.collieTasks.parseCache();
  vm.runInContext(app.match(/^  const isOpenTask = .*$/m)[0] + "\n" +
    app.slice(app.indexOf("  async function findDeliveryTitle"), app.indexOf("  function clearTaskSnapshot")), state);
  const pending = state.findDeliveryTitle("tasks/review.md");
  state.taskFiles = files;
  resolve();
  assert.equal(await pending, "Review delivery");
  assert.equal(await state.findDeliveryTitle("tasks/Review.md"), undefined);
  assert.equal(await state.findDeliveryTitle("notes/review.md"), undefined);
  assert.deepEqual(reads, []);
  assert.equal(await state.findDeliveryTitle("tasks/done/review.md"), "Review complete");
  assert.deepEqual(reads, ["/api/super/memory?area=closed-tasks"]);
});

test("delivery retries immediately after task prefetch fails", async () => {
  const reads = [];
  const now = 60_000;
  const state = vm.createContext({
    window: {}, AbortSignal, Date: { now: () => now }, TASK_REFRESH_MS: 10000,
    taskAuthenticated: true, view: "collie", taskAt: 0, taskLoad: null, taskErr: "",
    taskFiles: null, taskFollowup: {}, taskFollowupDeliveries: {}, taskTimezone: "",
    renderTaskPanel() {},
    async api(path) {
      reads.push(path);
      if (reads.length === 1) throw new Error("Network error");
      return { files: [{ name: "tasks/review.md", text: "# Review delivery" }] };
    },
  });
  vm.runInContext(tasksSource, state);
  state.taskParseCache = state.window.collieTasks.parseCache();
  vm.runInContext(app.match(/^  const isOpenTask = .*$/m)[0] + "\n" +
    app.slice(app.indexOf("  function prefetchTasks"), app.indexOf("  function clearTaskSnapshot")) +
    app.slice(app.indexOf("  function loadTasks("), app.indexOf("  function editTaskReminder")), state);
  state.prefetchTasks();
  await state.taskLoad;
  assert.equal(state.taskErr, "Network error");
  assert.equal(state.taskAt, now);
  assert.equal(await state.findDeliveryTitle("tasks/review.md"), "Review delivery");
  assert.equal(state.taskErr, "");
  assert.deepEqual(reads, Array(2).fill("/api/super/memory?area=tasks"));
});

test("delivery hash decodes once and rejects unsafe paths before reading tasks", async () => {
  const { reads, opened, notices, visit } = routeFixture();
  const invalid = [
    ...["/tasks/review.md", "C:/tasks/review.md", "tasks/../review.md", "tasks/done/../review.md",
      "tasks/with\\slash.md", "tasks/line\n.md", "tasks/null\0.md", "tasks/del\u007f.md", "tasks/nel\u0085.md"].map(hashFor),
    "#/collie?delivery=%FF", "#/collie?delivery=tasks%2Freview.md&delivery=tasks%2Fother.md",
    "#/collie?delivery=tasks%252Freview.md",
  ];
  for (const hash of invalid) await visit(hash);
  assert.deepEqual(reads, []);
  assert.deepEqual(opened, []);
  assert.equal(notices.length, invalid.length);
  assert.ok(notices.every((notice) => /路径无效/.test(notice)));

  const raw = "tasks/review%2f+&.md";
  const pending = visit(hashFor(raw));
  assert.equal(reads[0].path, raw);
  reads[0].resolve("Review");
  await pending;
  assert.deepEqual(opened, [{ path: raw, title: "Review" }]);
});

test("delivery navigation waits for login and data, and repeated route events open once", async () => {
  const { state, reads, opened, visit } = routeFixture();
  const hash = hashFor("tasks/review.md");
  state.taskAuthenticated = false;
  await visit(hash);
  assert.equal(state.location.hash, hash);
  assert.deepEqual(reads, []);

  state.taskAuthenticated = true;
  const pending = visit();
  await visit();
  assert.deepEqual(opened, []);
  assert.equal(reads.length, 1);
  reads[0].resolve("Review");
  await pending;
  await visit();
  assert.deepEqual(opened, [{ path: "tasks/review.md", title: "Review" }]);
});

test("switching tasks, closing and Back ignore old delivery requests", async () => {
  const { state, reads, opened, visit } = routeFixture();
  const first = visit(hashFor("tasks/first.md"));
  const second = visit(hashFor("tasks/second.md"));
  reads[1].resolve("Second");
  await second;
  reads[0].resolve("First");
  await first;
  assert.deepEqual(opened.map(({ title }) => title), ["Second"]);

  state.active.close();
  assert.equal(state.location.hash, "#/collie");
  await visit();
  assert.equal(opened.length, 1);

  const third = visit(hashFor("tasks/third.md"));
  reads[2].resolve("Third");
  await third;
  await visit("#/collie");
  assert.equal(state.active, null);
  assert.equal(opened.length, 2);

  const pending = visit(hashFor("tasks/pending.md"));
  state.clearDeliveryLink();
  reads[3].resolve("Pending");
  await pending;
  assert.equal(opened.length, 2);
});

test("unlisted paths and a delivery 404 leave the task panel open with a readable message", async () => {
  const { state, reads, opened, notices, visit } = routeFixture();
  const missing = visit(hashFor("tasks/missing.md"));
  reads[0].resolve(undefined);
  await missing;
  assert.deepEqual(opened, []);
  assert.equal(state.panelOpen, true);
  assert.match(notices[0], /找不到这项交付/);
  assert.equal(state.location.hash, "#/collie");

  const archived = visit(hashFor("tasks/done/review.md"));
  reads[1].resolve("Review");
  await archived;
  state.active.close({ status: 404 });
  assert.equal(notices[1], notices[0]);
  assert.equal(state.location.hash, "#/collie");
});

test("failed and closed delivery links pop their history entry when chat is underneath", async () => {
  for (const failure of [true, false]) {
    const { state, reads, notices, visit } = routeFixture();
    const hash = hashFor("tasks/review.md");
    let wentBack = false;
    state.prevHistoryHash = () => "#/collie";
    state.history = { back() {
      assert.equal(state.location.hash, hash);
      assert.equal(state.panelOpen, failure);
      assert.equal(notices.length, Number(failure));
      wentBack = true;
    } };
    const pending = visit(hash);
    reads[0].resolve(failure ? undefined : "Review");
    await pending;
    if (!failure) state.active.close();
    assert.equal(wentBack, true);
    await visit("#/collie"); // The popstate and hashchange arrive after history.back().
    await visit();
    assert.equal(state.active, null);
    assert.equal(state.panelOpen, failure);
    assert.equal(notices.length, Number(failure));
  }
});

test("closing a valid mobile delivery link returns to its previous page", async () => {
  const { state, reads, notices, visit } = routeFixture();
  const prev = "#/wb";
  state.narrow = () => true;
  state.prevHistoryHash = () => prev;
  let back = 0;
  state.history = { back() { back++; } };

  const pending = visit(hashFor("tasks/review.md"));
  reads[0].resolve("Review");
  await pending;
  state.active.close();
  assert.equal(back, 1);
  await visit(prev); // The router receives popstate after history.back().
  assert.equal(state.active, null);
  assert.equal(state.panelOpen, false);
  assert.deepEqual(notices, []);
});

test("invalid and missing mobile deliveries keep the task panel open after arriving from another page", async () => {
  for (const prev of ["#/", "#/wb", "#/p/worker", "#/collie?entry=e12"]) {
    // Invalid paths fail before lookup; a 404 can still follow a successful lookup.
    for (const missing of [false, true]) {
      const { state, reads, notices, visit } = routeFixture();
      state.narrow = () => true;
      state.prevHistoryHash = () => prev;
      state.history = { back() { assert.fail("delivery error traversed back to " + prev); } };
      if (missing) {
        const pending = visit(hashFor("tasks/review.md"));
        reads[0].resolve("Review");
        await pending;
        state.active.close({ status: 404 });
      } else {
        await visit(hashFor("notes/review.md"));
        assert.deepEqual(reads, []);
      }
      assert.equal(state.location.hash, "#/collie");
      assert.equal(state.panelOpen, true);
      assert.equal(notices.length, 1);
      assert.match(notices[0], missing ? /找不到这项交付/ : /路径无效/);
    }
  }
});
