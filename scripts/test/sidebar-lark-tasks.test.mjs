import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// Load the real module by capturing its duomuApp.register generator. The
// folder logic has no shared-state dependencies, so an empty shared is enough.
function loadModule() {
  const src = readFileSync(join(import.meta.dirname, "../../web/app-sidebar-lark-tasks.js"), "utf8");
  let exported;
  const duomuApp = {
    register(gen) {
      const it = gen({});
      exported = it.next().value;
      // Run to completion so the const/function bindings after the yield are
      // initialized; the getters still close over them afterwards.
      it.next();
    },
  };
  vm.runInNewContext(src, { duomuApp });
  return exported;
}

const mod = loadModule();
const FADE = mod.LARK_TASK_FADE_MS;
const now = Date.parse("2026-12-11T10:00:00.000Z");
const iso = (offsetMs) => new Date(now + offsetMs).toISOString();

test("larkConvExt recognizes both Feishu extensions and nothing else", () => {
  assert.equal(mod.larkConvExt("larkx:oc_1"), "larkx");
  assert.equal(mod.larkConvExt("lark-bot:oc_2"), "lark-bot");
  assert.equal(mod.larkConvExt("wechat:wx_3"), "");
  assert.equal(mod.larkConvExt(""), "");
  assert.equal(mod.larkConvExt("plain"), "");
  assert.equal(mod.larkConvExt(null), "");
});

test("larkWorkerVisible keeps live workers and fades ended ones after two minutes", () => {
  assert.equal(mod.larkWorkerVisible({ conv: "larkx:oc", ended: false }, now), true);
  assert.equal(mod.larkWorkerVisible({ conv: "larkx:oc", ended: true, ended_at: iso(-FADE) }, now), true);
  assert.equal(mod.larkWorkerVisible({ conv: "larkx:oc", ended: true, ended_at: iso(-FADE - 1000) }, now), false);
  assert.equal(mod.larkWorkerVisible({ conv: "larkx:oc", ended: true }, now), false);
  assert.equal(mod.larkWorkerVisible({ conv: "larkx:oc", ended: true, ended_at: "" }, now), false);
  assert.equal(mod.larkWorkerVisible({ conv: "wechat:wx", ended: false }, now), false);
});

test("partitionLarkTaskRows moves live pane rows and reports ended workers without a pane", () => {
  const workers = [
    { name: "w-live", conv: "larkx:oc-a", pane_id: "p1", ended: false, kind: "claude" },
    { name: "w-blocked", conv: "larkx:oc-b", pane_id: "p2", ended: false, kind: "codex" },
    { name: "w-pinned", conv: "larkx:oc-c", pane_id: "p3", ended: false, kind: "claude" },
    { name: "w-ended", conv: "larkx:oc-d", pane_id: "p4", ended: true, ended_at: iso(-30000), kind: "codex" },
    { name: "w-other", conv: "wechat:wx", pane_id: "p5", ended: false, kind: "claude" },
  ];
  const rows = [
    { id: "p1", bucket: "going", pinned: false, kind: "claude" },
    { id: "p2", bucket: "attn", pinned: false, kind: "codex" },
    { id: "p3", bucket: "idle", pinned: true, kind: "claude" },
    { id: "p5", bucket: "going", pinned: false, kind: "claude" },
  ];
  const got = mod.partitionLarkTaskRows(workers, rows, now);

  assert.deepEqual([...got.movedIds].sort(), ["p1"]);
  assert.equal(got.live.length, 1);
  assert.equal(got.live[0].row.id, "p1");
  assert.equal(got.live[0].worker.name, "w-live");
  // blocked and pinned rows stay in their own groups
  assert.equal(got.movedIds.has("p2"), false);
  assert.equal(got.movedIds.has("p3"), false);
  // non-Feishu workers never participate
  assert.equal(got.movedIds.has("p5"), false);
  // the ended worker's pane is gone, so it is handed back for a fade row
  assert.equal(got.ended.length, 1);
  assert.equal(got.ended[0].name, "w-ended");
});

test("partitionLarkTaskRows does not double-count an ended worker whose pane still renders", () => {
  const workers = [
    { name: "w", conv: "larkx:oc", pane_id: "p1", ended: true, ended_at: iso(-10000), kind: "claude" },
  ];
  const rows = [{ id: "p1", bucket: "recent", pinned: false, kind: "claude" }];
  const got = mod.partitionLarkTaskRows(workers, rows, now);
  assert.equal(got.live.length, 1);
  assert.equal(got.ended.length, 0);
  assert.equal(got.movedIds.has("p1"), true);
});

test("partitionLarkTaskRows returns nothing when there are no Feishu workers", () => {
  const got = mod.partitionLarkTaskRows(
    [{ name: "w", conv: "wechat:wx", pane_id: "p1", ended: false }],
    [{ id: "p1", bucket: "going", pinned: false }],
    now,
  );
  assert.equal(got.live.length, 0);
  assert.equal(got.ended.length, 0);
  assert.equal(got.movedIds.size, 0);
});

test("ended pinned worker stays out of the folder even after its pane row is gone", () => {
  // The pane row still carries the pinned mark; the ended worker must inherit
  // the exclusion rather than get a second folder row.
  const workers = [
    { name: "w-pinned", conv: "larkx:oc", pane_id: "p9", ended: true, ended_at: iso(-20000), kind: "claude" },
  ];
  const rows = [{ id: "p9", bucket: "idle", pinned: true, kind: "claude" }];
  const got = mod.partitionLarkTaskRows(workers, rows, now);
  assert.equal(got.ended.length, 0, "pinned ended worker must not enter the folder");
  assert.equal(got.movedIds.has("p9"), false);
});

test("ended attention worker stays out of the folder even after its pane row is gone", () => {
  const workers = [
    { name: "w-attn", conv: "larkx:oc", pane_id: "p8", ended: true, ended_at: iso(-20000), kind: "codex" },
  ];
  const rows = [{ id: "p8", bucket: "attn", pinned: false, kind: "codex" }];
  const got = mod.partitionLarkTaskRows(workers, rows, now);
  assert.equal(got.ended.length, 0, "attention ended worker must stay only in 需要你");
});

test("ended worker with a cleared pane id still gets one fade row", () => {
  const workers = [
    { name: "w-cleared", conv: "larkx:oc", pane_id: "", ended: true, ended_at: iso(-15000), kind: "claude" },
  ];
  const got = mod.partitionLarkTaskRows(workers, [], now);
  assert.equal(got.ended.length, 1);
  assert.equal(got.ended[0].name, "w-cleared");
});

test("larkMatchesTerms searches the real summary fields, not the omitted task body", () => {
  // Production workerSummary shape: no task, but title/topic/conv_name are present.
  const worker = { name: "larkx-weekly", conv: "larkx:oc", conv_name: "运营周报群", title: "整理周报数据并回传群里", topic: "" };
  const row = { name: "larkx-weekly", presentation: { sub: "claude · devbox" }, cwd: "/repo" };
  assert.equal(mod.larkMatchesTerms(worker, row, ["运营周报群"]), true);
  // The displayed ended/live title is searchable even with a null row.
  assert.equal(mod.larkMatchesTerms(worker, null, ["整理周报"]), true);
  assert.equal(mod.larkMatchesTerms(worker, row, ["不存在的会话"]), false);
  assert.equal(mod.larkMatchesTerms(worker, row, []), true);
  // topic is part of the haystack too.
  assert.equal(mod.larkMatchesTerms(
    { name: "w", conv: "larkx:oc", conv_name: "群", title: "t", topic: "发布会子话题" }, null,
    ["发布会子话题"]), true);
  // A word that exists ONLY in task (which the browser never receives) must not
  // match: this is the demo-only false-negative control from the r2 review.
  const withDemoTask = { ...worker, task: "仅存在于完整 Task 正文的内部词" };
  assert.equal(mod.larkMatchesTerms(withDemoTask, null, ["内部词"]), false);
});

test("partition keeps a muted-wait decision row in 需要你 via the injected predicate", () => {
  // Status view: the muted blocked row carries bucket "idle" but statusIsBlocked
  // still treats it as a waiting decision. The default bucket-only predicate
  // would wrongly move it into the Feishu folder.
  const workers = [
    { name: "w-muted", conv: "larkx:oc", pane_id: "p7", ended: false, kind: "claude", status: "blocked" },
  ];
  const row = { id: "p7", bucket: "idle", pinned: false, kind: "claude", status: "muted-wait" };
  // Default predicate (project view, bucket-driven): row is not "attn", so it moves.
  const byBucket = mod.partitionLarkTaskRows(workers, [row], now);
  assert.equal(byBucket.movedIds.has("p7"), true);
  // Status view predicate recognizes the muted-wait row as needing attention:
  // it must stay in its own group and never enter the folder.
  const isAttn = (r) => r.status === "muted-wait" || r.bucket === "attn";
  const byStatus = mod.partitionLarkTaskRows(workers, [row], now, isAttn);
  assert.equal(byStatus.live.length, 0, "muted-wait row must not move into the folder");
  assert.equal(byStatus.movedIds.has("p7"), false);
});

test("partition excludes an ended muted-wait worker through the injected predicate too", () => {
  const workers = [
    { name: "w-muted-ended", conv: "larkx:oc", pane_id: "p6", ended: true, ended_at: iso(-20000), kind: "claude" },
  ];
  const row = { id: "p6", bucket: "idle", pinned: false, kind: "claude", status: "muted-wait" };
  const isAttn = (r) => r.status === "muted-wait" || r.bucket === "attn";
  const got = mod.partitionLarkTaskRows(workers, [row], now, isAttn);
  assert.equal(got.ended.length, 0, "an ended muted-wait task stays out of the folder");
});

test("a reclaimed, persistently pinned worker is restored as a pinned orphan, not faded", () => {
  // The pane is truly gone: rows is empty AND pane_id was cleared. The persisted
  // pin (resolved by the caller from machine/kind/session) must keep the worker
  // out of the fade folder and hand it back as a pinned orphan for 置顶.
  const pinnedWorker = {
    name: "w-pinned", conv: "larkx:oc", pane_id: "", ended: true,
    ended_at: iso(-20000), kind: "claude", machine: "node-a", session: "s-1",
  };
  const isWorkerPinned = (w) => w.name === "w-pinned";
  const got = mod.partitionLarkTaskRows([pinnedWorker], [], now, undefined, isWorkerPinned);
  assert.equal(got.ended.length, 0, "pinned ended worker must never enter the fade folder");
  assert.equal(got.pinnedOrphans.length, 1, "pinned ended worker is returned as a pinned orphan");
  assert.equal(got.pinnedOrphans[0].name, "w-pinned");
  assert.equal(got.movedIds.size, 0);
});

test("a reclaimed, unpinned ended worker still takes the fade path", () => {
  // Same fully-reclaimed shape, but without a persisted pin: it must fade.
  const worker = {
    name: "w-plain", conv: "larkx:oc", pane_id: "", ended: true,
    ended_at: iso(-20000), kind: "claude", machine: "node-a", session: "s-2",
  };
  const got = mod.partitionLarkTaskRows([worker], [], now, undefined, () => false);
  assert.equal(got.ended.length, 1);
  assert.equal(got.ended[0].name, "w-plain");
  assert.equal(got.pinnedOrphans.length, 0);
});

test("r4: a pinned ended worker survives past the two-minute fade window", () => {
  // The pin decision runs before the ended-at filter: even 3 minutes after it
  // ended (well beyond FADE), a reclaimed pinned worker is still handed back as
  // a pinned orphan rather than disappearing from 置顶.
  const stalePinned = {
    name: "w-stale-pin", conv: "larkx:oc", pane_id: "", ended: true,
    ended_at: iso(-(FADE + 60000)), kind: "claude", machine: "node-a", session: "s-4",
  };
  const isPinned = (w) => w.name === "w-stale-pin";
  const got = mod.partitionLarkTaskRows([stalePinned], [], now, undefined, isPinned);
  assert.equal(got.ended.length, 0, "pinned worker never enters the fade list");
  assert.equal(got.pinnedOrphans.length, 1, "pinned worker survives the fade window as an orphan");
  assert.equal(got.pinnedOrphans[0].name, "w-stale-pin");
  // Control: the same worker without a pin has aged out and vanishes entirely.
  const control = mod.partitionLarkTaskRows([stalePinned], [], now, undefined, () => false);
  assert.equal(control.ended.length, 0, "unpinned stale worker is outside the fade window");
  assert.equal(control.pinnedOrphans.length, 0);
});

test("r4: a pinned worker whose pane still renders is not duplicated as an orphan", () => {
  // Pane row present (with its pin mark): the existing row already sits in
  // 置顶, so no synthetic orphan may be produced, regardless of end time.
  const worker = {
    name: "w-live-pin", conv: "lark-bot:oc", pane_id: "p5", ended: true,
    ended_at: iso(-(FADE + 30000)), kind: "codex", machine: "", session: "s-5",
  };
  const rows = [{ id: "p5", bucket: "pinned", pinned: true, kind: "codex" }];
  const got = mod.partitionLarkTaskRows([worker], rows, now, undefined, (w) => w.name === "w-live-pin");
  assert.equal(got.pinnedOrphans.length, 0, "live pinned pane row must not be duplicated");
  assert.equal(got.ended.length, 0);
  assert.equal(got.movedIds.size, 0, "pinned pane row stays in its original 置顶 group");
});

test("a reclaimed pinned worker whose pane id lingers is still a pinned orphan", () => {
  // pane_id remains on the summary but no live row references it (reclaimed):
  // the pin predicate, not the absent row, decides ownership.
  const worker = {
    name: "w-lingering", conv: "lark-bot:oc", pane_id: "p8", ended: true,
    ended_at: iso(-15000), kind: "codex", machine: "", session: "s-3",
  };
  const got = mod.partitionLarkTaskRows([worker], [], now, undefined, (w) => w.name === "w-lingering");
  assert.equal(got.ended.length, 0);
  assert.equal(got.pinnedOrphans[0]?.name, "w-lingering");
});

test("compact ended index placeholder keeps Feishu pin grouping", () => {
  const worker = {
    name: "w-indexed-pin", ended_index: true, conv: "larkx:oc", conv_name: "运营周报群",
    title: "生成发布会海报文案", pane_id: "", ended: true,
    ended_at: iso(-(FADE + 60000)), kind: "claude", machine: "node-a", session: "s-index",
  };
  const got = mod.partitionLarkTaskRows([worker], [], now, undefined, () => true);
  assert.equal(got.pinnedOrphans.length, 1);
  assert.equal(got.pinnedOrphans[0].title, "生成发布会海报文案");
  assert.equal(mod.larkMatchesTerms(worker, {}, ["运营周报群"]), true);
});

test("placeLarkGroup slots the folder directly below 置顶 when it renders", () => {
  // Project view shape: 需要你, 置顶, then project folders.
  const lark = { key: "lark-tasks", lark: true };
  const groups = [
    { key: "attn", rows: [{}] },
    { key: "pinned", rows: [{}] },
    { key: "proj-a", project: true, rows: [{}] },
    { key: "proj-b", project: true, rows: [{}] },
  ];
  mod.placeLarkGroup(groups, lark);
  assert.deepEqual(groups.map((g) => g.key),
    ["attn", "pinned", "lark-tasks", "proj-a", "proj-b"]);
});

test("placeLarkGroup keeps the same relative slot under 需要你 when 置顶 is empty", () => {
  // An empty 置顶 group is filtered out before this runs, so the folder must
  // stay directly below 需要你 rather than jumping above it.
  const lark = { key: "lark-tasks", lark: true };
  const groups = [
    { key: "attn", rows: [{}] },
    { key: "proj-a", project: true, rows: [{}] },
  ];
  mod.placeLarkGroup(groups, lark);
  assert.deepEqual(groups.map((g) => g.key), ["attn", "lark-tasks", "proj-a"]);
});

test("placeLarkGroup handles the status view and groups without 需要你", () => {
  // Status view shape: the same pinned/attn keys decide the slot.
  const statusGroups = [
    { key: "attn", rows: [{}] },
    { key: "pinned", rows: [{}] },
    { key: "going", rows: [{}] },
    { key: "recent", rows: [{}] },
  ];
  mod.placeLarkGroup(statusGroups, { key: "lark-tasks", lark: true });
  assert.deepEqual(statusGroups.map((g) => g.key),
    ["attn", "pinned", "lark-tasks", "going", "recent"]);

  // Neither 需要你 nor 置顶 renders: the folder leads, ahead of project folders.
  const onlyProjects = [{ key: "proj-a", project: true, rows: [{}] }];
  mod.placeLarkGroup(onlyProjects, { key: "lark-tasks", lark: true });
  assert.deepEqual(onlyProjects.map((g) => g.key), ["lark-tasks", "proj-a"]);
});

test("placeLarkGroup leaves the groups untouched when there is no folder", () => {
  const groups = [{ key: "attn", rows: [{}] }, { key: "pinned", rows: [{}] }];
  const snapshot = groups.map((g) => g.key);
  assert.equal(mod.placeLarkGroup(groups, null), groups);
  assert.deepEqual(groups.map((g) => g.key), snapshot);
});
