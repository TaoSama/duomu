import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadPresence() {
  const modules = [];
  const apiCalls = [];
  const shared = {
    $: () => null,
    older: [], olderBusy: false, olderFailedBefore: false,
    view: "collie", jumpPinned: false,
    scrollByRoute: new Map(),
    optCompose: undefined,
    reconcileClearPendingLocal: () => {},
    sup: { workers: [], entries: [] },
    apiCalls,
    api(path) { apiCalls.push(path); return Promise.resolve({ worker: { name: path.split("/").pop(), task: "full" } }); },
  };
  const sandbox = {
    console, Date, Set, Map, WeakMap, URLSearchParams,
    CSS: { escape: (s) => s },
    document: { hidden: false, addEventListener() {}, documentElement: { dataset: {} } },
    window: {}, location: { hash: "#/collie" }, navigator: {},
    addEventListener() {}, setInterval: () => 0, setTimeout, clearTimeout,
    collieApp: { register(gen) { modules.push(gen(shared)); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-notifications-presence.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();
  return shared;
}

test("normSup defaults a missing leaders field to an empty array", () => {
  const shared = loadPresence();
  const out = shared.normSup({ entries: [], router: {} });
  assert.ok(Array.isArray(out.leaders), "leaders must be defined for a hub that has never run a leader");
  assert.equal(out.leaders.length, 0);
});

test("compact ended worker index becomes placeholder records in sup.workers", () => {  const shared = loadPresence();
  const out = shared.normSup({
    workers: [{ name: "live", ended: false }],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "x" },
      { name: "old-2", kind: "claude", status: "done", ended: true, created_at: "y" },
    ],
    ended_workers_total: 3,
    router: {}, pending: [], entries: [],
  });
  const names = out.workers.map((w) => w.name);
  assert.deepEqual(names, ["live", "old-1", "old-2"]);
  assert.equal(out.workers[1].ended_index, true, "index entries are marked as placeholders");
  assert.equal(out.ended_workers_total, 3);
});

test("hydrateWorker fetches full records and replaces placeholders once", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [{ name: "old-1", ended: true, ended_index: true }],
    router: {}, pending: [], entries: [],
  });
  const a = shared.hydrateWorker("old-1");
  const b = shared.hydrateWorker("old-1");
  assert.equal(a, b, "concurrent hydration shares one request");
  const full = await a;
  assert.equal(full.task, "full");
  assert.equal(shared.apiCalls.length, 1, "only one detail request for concurrent callers");
  assert.equal(shared.sup.workers[0].ended_index, undefined, "placeholder was replaced");
  // A second call after hydration needs no request.
  await shared.hydrateWorker("old-1");
  assert.equal(shared.apiCalls.length, 1);
});

test("a hydrated worker survives the next snapshot frame instead of becoming a placeholder again", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, pane_id: "w1:p9", created_at: "x" },
    ],
    router: {}, pending: [], entries: [],
  });
  assert.equal(shared.sup.workers[0].ended_index, true, "starts as a placeholder");
  assert.equal(shared.sup.workers[0].pane_id, "w1:p9", "placeholder carries pane_id for topic resolution");
  // Full worker records always serialize created_at, so the hydration response
  // carries the same generation as the index entry.
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return Promise.resolve({ worker: { name: "old-1", task: "full", ended: true, pane_id: "w1:p9", created_at: "x" } });
  };
  await shared.hydrateWorker("old-1");

  // A fresh SSE frame still caps this worker into the compact index.
  const next = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, pane_id: "w1:p9", created_at: "x" },
    ],
    router: {}, pending: [], entries: [],
  });
  const carried = next.workers.find((w) => w.name === "old-1");
  assert.equal(carried.ended_index, undefined, "hydrated full record is retained across frames");
  assert.equal(carried.task, "full", "full detail survives instead of the compact placeholder");
  assert.equal(shared.apiCalls.length, 1, "frame re-merge does not re-request the detail");
});

test("the cross-frame hydration cache is bounded and re-touch refreshes recency", () => {
  const src = readWeb("app-notifications-presence.js");
  // A defensive cap keeps the full-record cache from growing without limit.
  assert.match(src, /const hydratedWorkerCacheMax = 256/);
  assert.match(src, /while \(hydratedWorkerCache\.size > hydratedWorkerCacheMax\)/);
  // Insertion-order eviction drops the oldest entry.
  assert.match(src, /hydratedWorkerCache\.delete\(hydratedWorkerCache\.keys\(\)\.next\(\)\.value\)/);
});

test("a reused worker name starts a new generation instead of reusing stale hydrated data", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T01:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return Promise.resolve({ worker: { name: "old-1", task: "full", ended: true, created_at: "2026-12-11T01:00:00Z" } });
  };
  await shared.hydrateWorker("old-1");
  assert.equal(shared.sup.workers[0].ended_index, undefined, "first generation is fully hydrated");

  // A later snapshot reuses the name for a new worker generation. The cached
  // t1 record must not shadow the t2 placeholder.
  const next = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  const fresh = next.workers.find((w) => w.name === "old-1");
  assert.equal(fresh.ended_index, true, "new generation surfaces as a placeholder, not the stale full record");
  assert.equal(fresh.created_at, "2026-12-11T02:00:00Z");
  assert.equal(fresh.task, undefined, "no hydrated detail leaks across generations");
});

test("a changed pane_id at the same creation time also splits generations", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z", pane_id: "w1:p9" },
    ],
    router: {}, pending: [], entries: [],
  });
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return Promise.resolve({ worker: { name: "old-1", task: "full", ended: true, created_at: "2026-12-11T02:00:00Z", pane_id: "w1:p9" } });
  };
  await shared.hydrateWorker("old-1");
  assert.equal(shared.sup.workers[0].ended_index, undefined);

  // Same created_at, another pane: the cached hydration belongs to the old pane.
  const next = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z", pane_id: "w1:p8" },
    ],
    router: {}, pending: [], entries: [],
  });
  const replaced = next.workers.find((w) => w.name === "old-1");
  assert.equal(replaced.ended_index, true, "pane change forces a placeholder for the new generation");
  assert.equal(replaced.pane_id, "w1:p8");
});

test("a stale in-flight hydration response cannot overwrite a newer same-name worker", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T01:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  let resolveFull;
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return new Promise((resolve) => {
      resolveFull = () => resolve({ worker: { name: "old-1", task: "full", ended: true, created_at: "2026-12-11T01:00:00Z" } });
    });
  };
  const inflight = shared.hydrateWorker("old-1");

  // While the t1 detail request is in flight, a live t2 worker takes the name.
  shared.sup.workers[0] = { name: "old-1", ended: false, status: "running", created_at: "2026-12-11T02:00:00Z" };
  resolveFull();
  await inflight;

  const kept = shared.sup.workers.find((w) => w.name === "old-1");
  assert.equal(kept.created_at, "2026-12-11T02:00:00Z", "the newer live worker is not downgraded by the stale response");
  assert.equal(kept.ended, false);
  assert.equal(kept.task, undefined);

  // The stale t1 detail must not win the cache slot: a t2 index frame stays a
  // placeholder rather than being replaced by the t1 hydration.
  const frame = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  assert.equal(frame.workers.find((w) => w.name === "old-1").ended_index, true);
});

test("a stale in-flight response cannot replace a newer same-name placeholder either", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T01:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  let resolveFull;
  shared.api = () => new Promise((resolve) => {
    resolveFull = () => resolve({ worker: { name: "old-1", task: "full-t1", ended: true, created_at: "2026-12-11T01:00:00Z" } });
  });
  const inflight = shared.hydrateWorker("old-1");

  // A new generation reuses the name while the t1 detail request is in flight.
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  assert.equal(shared.sup.workers[0].ended_index, true);
  assert.equal(shared.sup.workers[0].created_at, "2026-12-11T02:00:00Z");
  resolveFull();
  await inflight;

  const kept = shared.sup.workers.find((w) => w.name === "old-1");
  assert.equal(kept.ended_index, true, "the t2 placeholder survives the late t1 detail");
  assert.equal(kept.created_at, "2026-12-11T02:00:00Z");
  assert.equal(kept.task, undefined, "no t1 detail leaks onto the new generation");

  // The normal happy path still applies: an inflight detail for the current
  // placeholder generation replaces it once the response lands.
  const shared2 = loadPresence();
  shared2.sup = shared2.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T03:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  shared2.api = () => Promise.resolve({ worker: { name: "old-1", task: "full-t3", ended: true, created_at: "2026-12-11T03:00:00Z" } });
  await shared2.hydrateWorker("old-1");
  const applied = shared2.sup.workers.find((w) => w.name === "old-1");
  assert.equal(applied.ended_index, undefined, "same-generation detail still replaces the placeholder");
  assert.equal(applied.task, "full-t3");
});

test("an in-flight detail for another pane at the same time cannot replace the placeholder", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T04:00:00Z", pane_id: "w1:p9" },
    ],
    router: {}, pending: [], entries: [],
  });
  let resolveFull;
  shared.api = () => new Promise((resolve) => {
    // The response belongs to an older pane, though the creation time matches.
    resolveFull = () => resolve({
      worker: { name: "old-1", task: "from-p8", ended: true, created_at: "2026-12-11T04:00:00Z", pane_id: "w1:p8" },
    });
  });
  const inflight = shared.hydrateWorker("old-1");

  // A new snapshot moves the same-name placeholder to a different pane.
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T04:00:00Z", pane_id: "w1:p9" },
    ],
    router: {}, pending: [], entries: [],
  });
  resolveFull();
  await inflight;

  const kept = shared.sup.workers.find((w) => w.name === "old-1");
  assert.equal(kept.ended_index, true, "the p9 placeholder is not replaced by the p8 detail");
  assert.equal(kept.pane_id, "w1:p9");
  assert.equal(kept.task, undefined);
});

test("a legacy placeholder without a creation timestamp still accepts its detail", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true },
    ],
    router: {}, pending: [], entries: [],
  });
  assert.equal(shared.sup.workers[0].created_at, undefined);
  shared.api = () => Promise.resolve({
    worker: { name: "old-1", task: "full-legacy", ended: true, created_at: "2026-12-11T05:00:00Z" },
  });
  await shared.hydrateWorker("old-1");
  const applied = shared.sup.workers.find((w) => w.name === "old-1");
  assert.equal(applied.ended_index, undefined, "the timestamp-less placeholder is replaced once the detail lands");
  assert.equal(applied.task, "full-legacy");
});

test("the hydration cache fast path rejects a record from another generation", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T01:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return Promise.resolve({ worker: { name: "old-1", task: "full-t1", ended: true, created_at: "2026-12-11T01:00:00Z" } });
  };
  await shared.hydrateWorker("old-1");
  assert.equal(shared.apiCalls.length, 1);

  // A later frame reuses the name for a new generation while the cache still
  // holds t1. The fast path must not hand back the stale cached record.
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  shared.api = (path) => {
    shared.apiCalls.push(path);
    return Promise.resolve({ worker: { name: "old-1", task: "full-t2", ended: true, created_at: "2026-12-11T02:00:00Z" } });
  };
  const next = await shared.hydrateWorker("old-1");
  assert.equal(shared.apiCalls.length, 2, "a generation mismatch issues a fresh detail request");
  assert.equal(next.task, "full-t2");
  const applied = shared.sup.workers.find((w) => w.name === "old-1");
  assert.equal(applied.task, "full-t2");
  assert.equal(applied.created_at, "2026-12-11T02:00:00Z");
});

test("in-flight hydration is keyed by generation, not the reused name alone", async () => {
  const shared = loadPresence();
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T01:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  const resolvers = [];
  const payloads = [
    { worker: { name: "old-1", task: "task-1", ended: true, created_at: "2026-12-11T01:00:00Z" } },
    { worker: { name: "old-1", task: "task-2", ended: true, created_at: "2026-12-11T02:00:00Z" } },
  ];
  shared.api = (path) => {
    shared.apiCalls.push(path);
    const payload = payloads[resolvers.length]; // captured at request time, not resolve time
    return new Promise((resolve) => resolvers.push(() => resolve(payload)));
  };
  const t1Inflight = shared.hydrateWorker("old-1");
  assert.equal(shared.apiCalls.length, 1);

  // Before t1 resolves, a t2 placeholder takes the name. A second hydration
  // must not await the t1 promise; it opens its own generation-scoped request.
  shared.sup = shared.normSup({
    workers: [],
    ended_worker_index: [
      { name: "old-1", kind: "claude", status: "done", ended: true, created_at: "2026-12-11T02:00:00Z" },
    ],
    router: {}, pending: [], entries: [],
  });
  const t2Inflight = shared.hydrateWorker("old-1");
  assert.notEqual(t1Inflight, t2Inflight, "different generations get distinct in-flight promises");
  assert.equal(shared.apiCalls.length, 2, "the new generation issues its own detail request");

  resolvers[1]();
  const t2 = await t2Inflight;
  assert.equal(t2.task, "task-2");
  assert.equal(shared.sup.workers.find((w) => w.name === "old-1").task, "task-2", "t2 placeholder is filled by its own response");
  resolvers[0]();
  await t1Inflight;
  assert.equal(shared.sup.workers.find((w) => w.name === "old-1").task, "task-2",
    "the late t1 response cannot downgrade the t2 generation that already applied");
});
