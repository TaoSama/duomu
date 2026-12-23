import { readAppSource } from "./app-source.cjs";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const link = app.match(/^  const duomuEntryLink = .*$/m)[0];
const begin = app.indexOf("  async function boot()");
const end = app.indexOf("  // On a computer", begin);
assert.ok(begin >= 0 && end > begin);

function startup(hash, fromSnap = false, authorized = true, offline = false) {
  const requests = [], paints = [], historyLoads = [];
  let receiveState;
  const state = new Promise((resolve) => { receiveState = resolve; });
  const waitForPaint = new Promise((resolve) => setImmediate(resolve));
  const appNode = { hidden: true };
  const context = {
    window: { duomuIcons: {} },
    URLSearchParams, location: { search: "", hash }, signOutVersion: 0,
    view: null, superRead: { read: null, receive() {} }, readPlacement: 0, jumpSeq: 0,
    draftsSignedOut: false, localShareStateReady: false, localState: {}, hubsLoaded: null, extTimer: null,
    readOpenPending: false,
    // Authenticated boots reload the shared prompt history; unauthorized ones
    // must never touch it (P1-2: a pre-auth request would 401 and fight login).
    promptHistory: { load() { historyLoads.push(1); }, clear() { historyLoads.push("clear"); } },
    loadSnap() {
      if (fromSnap) context.sup = { entries: ["cached"] };
      return fromSnap;
    },
    registerSW() {}, stripLarkJumpParams() {},
    draftStorage: { prune: async () => {} }, legacyDrafts: Promise.resolve(), syncDraftIndex() {},
    sharePicker: { refresh() {}, auth() {} }, loadHubs: async () => {},
    $: () => appNode,
    showApp() {
      paints.push([context.location.hash, context.sup?.entries]);
      appNode.hidden = false;
      context.view = hash === "#/collie" ? "collie" : hash.startsWith("#/wb") ? "wb" : "pane";
    },
    api: async (path) => {
      requests.push(path);
      if (path === "/api/state") return state;
      if (path === "/api/session" && !authorized) throw new Error("unauthorized");
      if (offline) throw new TypeError("Failed to fetch");
      return { entries: [], workbench: hash.startsWith("#/wb") };
    },
    sup: null, normSup: (data) => data,
    syncLeaderPins() {}, resetLeaderPins() {},
    applyWorkbench() {
      if (context.view === "wb" && context.sup.workbench === true && context.taskAuthenticated) context.completedTasksRequested = true;
    },
    setLocalState(data) { context.localState = data; },
    renderSide() {}, renderHead() {}, renderSuper() {}, taskAuthenticated: false, prefetchTasks() {},
    taskDock: { restoreSavedPin() { context.taskDockRestored = context.taskAuthenticated && context.view === "collie"; } },
    hubOf: () => false, current: null,
    scheduleDraftPrune() {}, connect() { context.connected = true; }, loadExternal() {}, fetchHeaderStatus() {},
    clearInterval() {}, setInterval() {}, loadHistory() {}, offerLocalApp() {}, syncPush() {},
    setTimeout() {}, saveSnap() {},
  };
  vm.createContext(context);
  vm.runInContext(readFileSync(new URL("../../web/task-delivery.js", import.meta.url), "utf8"), context);
  context.duomuTaskDelivery = context.window.duomuTaskDelivery;
  vm.runInContext(link + "\n" + app.slice(begin, end), context);
  const result = context.boot();
  return { appNode, requests, paints, receiveState, result, waitForPaint, context, historyLoads, signIn() { authorized = true; return context.boot(); } };
}

test("cold main chat is available while device state is still loading", async () => {
  const run = startup("#/collie");
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, false);
  assert.ok(run.requests.includes("/api/super?workers=summary&startup=1"));
  assert.equal(run.context.connected, true);
  assert.deepEqual(run.historyLoads, [1], "an authenticated boot loads prompt history once");
  const live = { source: "event stream" };
  run.context.localState = live;
  run.receiveState({ source: "startup request" });
  await run.result;
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(run.context.localState, live);
});

test("the PWA start URL uses the compact window and waits for the sidebar data", async () => {
  const run = startup("");
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, true);
  assert.ok(run.requests.includes("/api/super?workers=summary&startup=1"));
  run.receiveState({});
  await run.result;
  assert.equal(run.appNode.hidden, false);
});

test("a cold pane link still waits for its device state before routing", async () => {
  const run = startup("#/p/pane");
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, true);
  assert.ok(run.requests.includes("/api/super?workers=summary"));
  run.receiveState({});
  await run.result;
  assert.equal(run.appNode.hidden, false);
});

test("a warm open keeps the regular chat window when refreshing its snapshot", async () => {
  const run = startup("#/collie", true);
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, false);
  assert.ok(run.requests.includes("/api/super?workers=summary"));
  assert.ok(!run.requests.includes("/api/super?workers=summary&startup=1"));
  assert.equal(run.context.taskDockRestored, true);
  run.receiveState({});
  await run.result;
});

test("a Workbench completion deep link loads from a cached snapshot before the event stream", async () => {
  const run = startup("#/wb/_/completed/all", true);
  await run.waitForPaint;
  assert.equal(run.context.completedTasksRequested, true);
  run.receiveState({});
  await run.result;
});

test("a chat entry link waits for live history even with a cached snapshot", async () => {
  const run = startup("#/collie?entry=e42", true);
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, true);
  assert.ok(run.requests.includes("/api/super?workers=summary"));
  run.receiveState({});
  await run.result;
  assert.equal(run.appNode.hidden, false);
});

test("a decision entry link routes once live history is ready, even with a cached snapshot", async () => {
  const hash = "#/d/e42";
  const run = startup(hash, true);
  await run.waitForPaint;
  assert.deepEqual(run.paints, []);
  assert.ok(run.requests.includes("/api/super?workers=summary"));
  run.receiveState({});
  await run.result;
  assert.deepEqual(run.paints, [[hash, []]]);
});

test("a pane decision link still opens from a cached snapshot", async () => {
  const run = startup("#/d/pane/pane", true);
  await run.waitForPaint;
  assert.equal(run.appNode.hidden, false);
  run.receiveState({});
  await run.result;
});

test("an offline decision entry uses its cached chat and starts the event stream", async () => {
  const hash = "#/d/e42";
  const run = startup(hash, true, true, true);
  run.receiveState({});
  await run.result;
  assert.deepEqual(run.paints, [[hash, ["cached"]]]);
  assert.equal(run.context.connected, true);
});

test("an unauthorized decision entry keeps its cached chat hidden", async () => {
  const run = startup("#/d/e42", true, false);
  run.receiveState({});
  await run.result;
  assert.deepEqual(run.paints, []);
  assert.equal(run.context.connected, undefined);
  assert.deepEqual(run.historyLoads, [], "an unauthorized boot must not load prompt history");
});

test("delivery link keeps its hash through an unauthorized boot and routes after login", async () => {
  const hash = "#/collie?delivery=tasks%2Freview.md";
  const run = startup(hash, true, false);
  await run.result;
  assert.equal(run.appNode.hidden, true);
  assert.equal(run.context.taskAuthenticated, false);
  assert.equal(run.context.location.hash, hash);

  let routed;
  run.context.showApp = () => {
    assert.equal(run.context.taskAuthenticated, true);
    routed = run.context.location.hash;
  };
  run.receiveState({});
  await run.signIn();
  assert.equal(routed, hash);
  assert.ok(run.historyLoads.includes(1), "history loads after the sign-in boot");
});

test("the terminal script is shared across callers and can be retried after failure", async () => {
  const start = app.indexOf("  let termScript;");
  const finish = app.indexOf("  function ensureTerm()", start);
  assert.ok(start >= 0 && finish > start);
  const scripts = [];
  const window = {};
  const load = vm.runInNewContext(app.slice(start, finish) + "\nloadTermScript;", {
    window,
    document: {
      createElement: () => ({ remove() { this.removed = true; } }),
      head: { append: (script) => scripts.push(script) },
    },
  });
  const first = load();
  assert.equal(load(), first);
  assert.equal(scripts.length, 1);
  assert.equal(scripts[0].src, "vendor/xterm.js");
  scripts[0].onerror();
  await assert.rejects(first, /终端组件加载失败/);
  assert.equal(scripts[0].removed, true);

  const retry = load();
  assert.equal(scripts.length, 2);
  window.Terminal = function Terminal() {};
  scripts[1].onload();
  await retry;
  assert.equal(load(), retry);
});

test("an early page hide preserves the previous snapshot until devices are known", () => {
  const start = app.indexOf("  const SNAP_KEY = ");
  const finish = app.indexOf("  function loadSnap()", start);
  assert.ok(start >= 0 && finish > start);
  const writes = [];
  const empty = { ok: false, agents: [], shells: [] };
  const context = vm.createContext({
    initialPaneState: empty, localState: empty, booted: true,
    $: () => ({ hidden: false }), sup: { entries: [] }, superRead: { read: null },
    remote: new Map(), ext: [], hist: [], marks: {}, autoData: {},
    store: { set: (key, data) => writes.push({ key, data }) },
  });
  const save = vm.runInContext(app.slice(start, finish) + "\nsaveSnap;", context);
  save();
  assert.equal(writes.length, 0);
  context.localState = {};
  save();
  assert.equal(writes.length, 0);
  const cached = { ok: true, agents: [{ name: "last seen" }], shells: [] };
  context.localState = cached;
  save();
  assert.equal(writes[0].data.local, cached);
});

test("loadSnap discards a snapshot whose local state lacks pane lists", () => {
  const start = app.indexOf("  const SNAP_KEY = ");
  const finish = app.indexOf("  async function dropSnap", start);
  assert.ok(start >= 0 && finish > start);
  const deleted = [];
  let stored = { v: 1, sup: { entries: [] }, local: {} };
  let appliedLocal = null;
  const navWb = { hidden: true };
  const context = vm.createContext({
    $: () => navWb,
    store: { get: () => stored, del: (key) => deleted.push(key) },
    normSup: (s) => ({ entries: [], ...s }),
    superRead: { receive() {} },
    wbOn: () => false,
    remote: new Map(),
    setLocalState(next) { appliedLocal = next; },
    duomuExt: { learn() {} },
    sup: null, ext: null, hist: null, marks: null, autoData: null,
  });
  const load = vm.runInContext(app.slice(start, finish) + "\nloadSnap;", context);
  assert.equal(load(), false);
  assert.deepEqual(deleted, ["snap"]);
  assert.equal(appliedLocal, null);

  stored = {
    v: 1,
    sup: { entries: [] },
    local: { ok: true, agents: [], shells: [] },
    remote: [["broken", {}], ["good", { agents: [], shells: [] }]],
  };
  assert.equal(load(), true);
  assert.deepEqual([...context.remote.keys()], ["good"]);
  assert.equal(appliedLocal, stored.local);
});

test("setLocalState and mergedState normalize malformed pane states", () => {
  const start = app.indexOf("  const initialPaneState = ");
  const finish = app.indexOf("  function remoteChanged()", start);
  assert.ok(start >= 0 && finish > start);
  const context = vm.createContext({
    remote: new Map([["h1", { state: { agents: [{ pane_id: "p1" }] } }]]),
    tagged: (v, k) => `${v}!${k}`,
  });
  const api = vm.runInContext(app.slice(start, finish) + "\n({ setLocalState, getState: () => state });", context);
  api.setLocalState({});
  assert.deepEqual(JSON.parse(JSON.stringify(api.getState().agents)), [{ pane_id: "p1" }]);
  assert.deepEqual(JSON.parse(JSON.stringify(api.getState().shells)), []);

  context.remote.clear();
  api.setLocalState({});
  assert.deepEqual(JSON.parse(JSON.stringify(api.getState().agents)), []);
  assert.deepEqual(JSON.parse(JSON.stringify(api.getState().shells)), []);
});

test("api rejects malformed JSON on 200 responses while preserving 204 and HTTP error text", async () => {
  const start = app.indexOf("  let hubsLoaded;");
  const finish = app.indexOf("  async function readProgressFrames", start);
  assert.ok(start >= 0 && finish > start);
  let nextResponse;
  const context = vm.createContext({
    fetch: async () => nextResponse,
    noteBuild() {},
    showLogin() {},
  });
  const api = vm.runInContext(app.slice(start, finish) + "\napi;", context);

  nextResponse = {
    ok: true,
    status: 200,
    statusText: "OK",
    headers: { get: () => "application/json" },
    json: async () => { throw new SyntaxError("Unexpected end of JSON input"); },
  };
  await assert.rejects(api("/api/state"), /invalid JSON response/);

  nextResponse = {
    ok: true,
    status: 204,
    statusText: "No Content",
    headers: { get: () => "" },
    json: async () => { throw new Error("should not parse 204"); },
  };
  assert.deepEqual(JSON.parse(JSON.stringify(await api("/api/empty"))), {});

  nextResponse = {
    ok: false,
    status: 502,
    statusText: "Bad Gateway",
    headers: { get: () => "text/plain" },
    json: async () => { throw new SyntaxError("Unexpected token"); },
  };
  await assert.rejects(api("/api/state"), /Bad Gateway/);
});

function startupWithBootRuntime({
  hash = "",
  fromSnap = false,
  online = true,
  apiImpl,
  loadHubsImpl = async () => {},
} = {}) {
  const requests = [], paints = [], bootScreens = [], timers = [];
  let timerSeq = 0;
  let nextOnline = online;
  const appNode = { hidden: true };
  const loginNode = { hidden: true };
  const bootBegin = app.indexOf("  let bootSeq =");
  assert.ok(bootBegin >= 0, "expected boot state machine before boot()");
  const context = {
    window: { duomuIcons: {} },
    navigator: { get onLine() { return nextOnline; } },
    AbortController, URLSearchParams, location: { search: "", hash }, signOutVersion: 0,
    view: null, superRead: { read: null, receive() {} }, readPlacement: 0, jumpSeq: 0,
    draftsSignedOut: false, localShareStateReady: false, localState: {}, hubsLoaded: null, extTimer: null,
    readOpenPending: false, supFreshness: 0,
    promptHistory: { load() {}, clear() {} },
    loadSnap() {
      if (fromSnap) context.sup = { entries: ["cached"] };
      return fromSnap;
    },
    registerSW() {}, stripLarkJumpParams() {},
    draftStorage: { prune: async () => {} }, legacyDrafts: Promise.resolve(), syncDraftIndex() {},
    sharePicker: { refresh() {}, auth() {} },
    loadHubs: loadHubsImpl,
    $: (sel) => sel === "#login" ? loginNode : appNode,
    setBootScreen(state, detail) { bootScreens.push({ state, detail }); },
    showApp() {
      paints.push([context.location.hash, context.sup?.entries]);
      appNode.hidden = false;
      context.setBootScreen("hidden");
      context.view = hash === "#/collie" ? "collie" : hash.startsWith("#/wb") ? "wb" : "pane";
    },
    api: async (path, opts) => {
      requests.push(path);
      return apiImpl(path, opts);
    },
    sup: null,
    normSup: (data) => data,
    markSupFresh() { context.supFreshness++; return context.supFreshness; },
    syncLeaderPins() {}, resetLeaderPins() {},
    applyWorkbench() {},
    setLocalState(data) { context.localState = data; },
    renderSide() {}, renderHead() {}, renderSuper() {}, taskAuthenticated: false, prefetchTasks() {},
    taskDock: { restoreSavedPin() {} },
    hubOf: () => false, current: null,
    scheduleDraftPrune() {}, connect() { context.connected = (context.connected || 0) + 1; },
    loadExternal() {}, fetchHeaderStatus() {},
    clearInterval() {}, setInterval() {}, loadHistory() {}, offerLocalApp() {}, syncPush() {},
    setTimeout(fn, ms) {
      const id = ++timerSeq;
      timers.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const t = timers.find((x) => x.id === id);
      if (t) t.cleared = true;
    },
    saveSnap() {},
    console: { warn() {} },
  };
  vm.createContext(context);
  vm.runInContext(readFileSync(new URL("../../web/task-delivery.js", import.meta.url), "utf8"), context);
  context.duomuTaskDelivery = context.window.duomuTaskDelivery;
  vm.runInContext(link + "\n" + app.slice(bootBegin, end), context);
  const run = context.boot();
  return {
    appNode, loginNode, requests, paints, bootScreens, timers, run, context,
    setOnline(v) { nextOnline = v; },
    fireNextTimer() {
      const next = timers.find((t) => !t.cleared);
      if (!next) return null;
      next.cleared = true;
      next.fn();
      return next;
    },
  };
}

test("cold start with no snapshot recovers from transient 503 with bounded retry and never stays blank", async () => {
  let sessionCalls = 0;
  const run = startupWithBootRuntime({
    hash: "",
    apiImpl: async (path) => {
      if (path === "/api/session") {
        sessionCalls++;
        if (sessionCalls === 1) throw Object.assign(new Error("Service Unavailable"), { status: 503 });
        return { ok: true };
      }
      if (path.startsWith("/api/super") && sessionCalls === 1) {
        return new Promise(() => {}); // hung /api/super must not block 503 retry UI
      }
      if (path === "/api/state") return { ok: true, agents: [], shells: [] };
      return { entries: [] };
    },
  });
  await run.run;
  assert.equal(run.appNode.hidden, true);
  assert.equal(run.bootScreens[0].state, "loading", "cold start immediately shows loading state");
  assert.equal(run.bootScreens.at(-1).state, "retrying", "transient 503 enters retry state without waiting on hung /api/super");
  assert.equal(run.context.connected, undefined, "no SSE stream before app mounts");

  const retryTimer = run.fireNextTimer();
  assert.ok(retryTimer && retryTimer.ms > 0, "bounded backoff retry is scheduled");
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(run.appNode.hidden, false, "app mounts automatically once session recovers");
  assert.equal(run.bootScreens.at(-1).state, "hidden");
  assert.equal(run.context.connected, 1);
});

test("cold start offline waits for online resumeBoot without spinning timers and recovers when online", async () => {
  let onlineNow = false;
  const run = startupWithBootRuntime({
    hash: "",
    online: false,
    apiImpl: async (path) => {
      if (!onlineNow) throw new TypeError("Failed to fetch");
      if (path === "/api/state") return { ok: true, agents: [], shells: [] };
      return { entries: [] };
    },
  });
  await run.run;
  assert.equal(run.bootScreens.at(-1).state, "offline");
  assert.equal(run.timers.filter((t) => !t.cleared).length, 0, "offline cold start waits for online event instead of busy-retrying");

  onlineNow = true;
  run.setOnline(true);
  assert.equal(run.context.resumeBoot(), true, "resumeBoot handles incomplete cold start");
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(run.appNode.hidden, false);
  assert.equal(run.context.connected, 1);
  assert.equal(run.context.resumeBoot(), false, "resumeBoot becomes a no-op once booted");
});

test("cold start default route does not hang behind a stalled /api/hubs request", async () => {
  const run = startupWithBootRuntime({
    hash: "",
    loadHubsImpl: () => new Promise(() => {}),
    apiImpl: async (path) => {
      if (path === "/api/state") return { ok: true, agents: [], shells: [] };
      return { entries: [] };
    },
  });
  await run.run;
  assert.equal(run.appNode.hidden, false, "default route mounts without waiting for /api/hubs");
  assert.equal(run.context.connected, 1);
});

test("cold start stops automatic retries after bounded attempts and keeps manual retry available", async () => {
  const run = startupWithBootRuntime({
    hash: "",
    apiImpl: async () => { throw Object.assign(new Error("Bad Gateway"), { status: 502 }); },
  });
  await run.run;
  let fired = 0;
  while (fired < 12) {
    const t = run.fireNextTimer();
    if (!t) break;
    fired++;
    await new Promise((resolve) => setImmediate(resolve));
  }
  assert.ok(fired >= 3 && fired <= 8, `expected bounded automatic retries, got ${fired}`);
  assert.equal(run.bootScreens.at(-1).state, "failed", "after bounded retries, stay in explicit failed/retryable state");
});

test("cold start aborts a hung /api/session request after timeout and enters retryable state", async () => {
  let aborted = false;
  let calls = 0;
  const run = startupWithBootRuntime({
    hash: "",
    apiImpl: (path, opts) => {
      if (path === "/api/session") {
        calls++;
        if (calls === 1) {
          return new Promise((_, reject) => {
            opts?.signal?.addEventListener("abort", () => {
              aborted = true;
              reject(Object.assign(new Error("Aborted"), { name: "AbortError" }));
            });
          });
        }
        return Promise.resolve({ ok: true });
      }
      if (path === "/api/state") return Promise.resolve({ ok: true, agents: [], shells: [] });
      return Promise.resolve({ entries: [] });
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  const timeoutTimer = run.fireNextTimer();
  assert.ok(timeoutTimer && timeoutTimer.ms > 0, "session request schedules an abort timeout");
  await run.run;
  assert.equal(aborted, true, "hung /api/session is aborted on timeout");
  assert.equal(run.bootScreens.at(-1).state, "retrying", "aborted /api/session transitions to retrying UI");
  run.fireNextTimer();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(run.appNode.hidden, false, "recovers cleanly on retry");
});

test("cold start caps stalled /api/super and ignores late response once SSE updates freshness", async () => {
  let resolveSuper;
  const run = startupWithBootRuntime({
    hash: "#/collie",
    apiImpl: async (path) => {
      if (path.startsWith("/api/super")) {
        return new Promise((resolve) => { resolveSuper = resolve; });
      }
      if (path === "/api/state") return { ok: true, agents: [], shells: [] };
      return { ok: true };
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  const stepTimeout = run.fireNextTimer();
  assert.ok(stepTimeout && stepTimeout.ms > 0, "stalled /api/super hits bounded wait cap");
  await run.run;
  assert.equal(run.appNode.hidden, false, "app mounts even when /api/super stalls past cap");
  // Simulate SSE delivering fresher state before the stalled /api/super finally resolves.
  run.context.sup = { entries: ["from-sse"] };
  run.context.markSupFresh();
  resolveSuper({ entries: ["stale-http"] });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(run.context.sup.entries, ["from-sse"], "late /api/super must not overwrite fresher SSE data");
});

test("warm start from snapshot never shows #boot-screen and 401 unauthorized hides it immediately", async () => {
  const warm = startupWithBootRuntime({
    hash: "#/collie",
    fromSnap: true,
    apiImpl: async (path) => {
      if (path === "/api/state") return { ok: true, agents: [], shells: [] };
      return { entries: ["live"] };
    },
  });
  await warm.run;
  assert.ok(!warm.bootScreens.some((x) => x.state !== "hidden"), "warm start never flashes #boot-screen");

  const unauth = startupWithBootRuntime({
    hash: "",
    apiImpl: async (path) => {
      if (path === "/api/session") throw new Error("unauthorized");
      return { entries: [] };
    },
  });
  await unauth.run;
  assert.equal(unauth.bootScreens.at(-1).state, "hidden", "401 hides #boot-screen for login");
  assert.equal(unauth.timers.filter((t) => !t.cleared).length, 0, "401 schedules no retry timers");
});

test("failed cold start aborts hung /api/super and /api/state so retries are not cache-locked", async () => {
  let superAborted = false, stateAborted = false, sessionCalls = 0, stateCalls = 0, superCalls = 0;
  const run = startupWithBootRuntime({
    hash: "",
    apiImpl: (path, opts) => {
      if (path === "/api/session") {
        sessionCalls++;
        if (sessionCalls === 1) return Promise.reject(Object.assign(new Error("503"), { status: 503 }));
        return Promise.resolve({ ok: true });
      }
      if (path.startsWith("/api/super") && ++superCalls === 1) {
        return new Promise((_, reject) => {
          opts?.signal?.addEventListener("abort", () => {
            superAborted = true;
            reject(Object.assign(new Error("Aborted"), { name: "AbortError" }));
          });
        });
      }
      if (path === "/api/state" && ++stateCalls === 1) {
        return new Promise((_, reject) => {
          opts?.signal?.addEventListener("abort", () => {
            stateAborted = true;
            reject(Object.assign(new Error("Aborted"), { name: "AbortError" }));
          });
        });
      }
      if (path === "/api/state") return Promise.resolve({ ok: true, agents: [], shells: [] });
      return Promise.resolve({ entries: [] });
    },
  });
  await run.run;
  assert.equal(superAborted, true, "hung /api/super from failed attempt is aborted immediately");
  assert.equal(stateAborted, true, "hung /api/state from failed attempt is aborted immediately");
  run.context.retryBoot();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(run.appNode.hidden, false, "manual retry boots cleanly after aborting stale fetches");
});

test("stale boot-attempt /api/hubs is aborted on failure and late 401 from an older boot generation never forces login", async () => {
  const hubsCalls = [];
  let sessionCalls = 0;
  const run = startupWithBootRuntime({
    hash: "",
    loadHubsImpl: (opts) => {
      hubsCalls.push(opts);
      return new Promise(() => {});
    },
    apiImpl: (path) => {
      if (path === "/api/session") {
        sessionCalls++;
        if (sessionCalls === 1) return Promise.reject(Object.assign(new Error("503"), { status: 503 }));
        return Promise.resolve({ ok: true });
      }
      if (path === "/api/state") return Promise.resolve({ ok: true, agents: [], shells: [] });
      return Promise.resolve({ entries: [] });
    },
  });
  await run.run;
  assert.equal(hubsCalls.length, 1);
  assert.equal(hubsCalls[0]?.bootGen, 1, "first boot passes bootGen 1 to loadHubs");
  assert.equal(hubsCalls[0]?.signal?.aborted, true, "failed first boot aborts its /api/hubs signal immediately");

  run.context.retryBoot();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(hubsCalls.length, 2);
  assert.equal(hubsCalls[1]?.bootGen, 2, "retry advances bootGen to 2");
  assert.equal(run.appNode.hidden, false);

  // Verify web/app-hubs.js api() ignores a late 401 from bootGen 1 or an aborted signal while bootGeneration is 2.
  let loginCalls = 0;
  let apiExports;
  const shared = {
    signOutVersion: 0,
    bootGeneration: 2,
    noteBuild() {},
    showLogin() { loginCalls++; },
  };
  const hubsCtx = vm.createContext({
    shared,
    fetch: async () => ({
      ok: false,
      status: 401,
      statusText: "Unauthorized",
      headers: { get: () => "application/json" },
      json: async () => ({ error: "unauthorized" }),
    }),
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        apiExports = g.next().value;
        g.next();
      },
    },
    globalThis: {},
  });
  vm.runInContext(readFileSync(new URL("../../web/app-hubs.js", import.meta.url), "utf8"), hubsCtx);

  // Stale bootGen 1 returning 401 must NOT trigger showLogin().
  await assert.rejects(() => apiExports.api("/api/hubs", { bootGen: 1 }), /unauthorized/);
  assert.equal(loginCalls, 0, "stale bootGen 401 must not kick recovered app to login");

  // Aborted signal returning 401 must NOT trigger showLogin().
  const abortedCtrl = new AbortController();
  abortedCtrl.abort();
  await assert.rejects(() => apiExports.api("/api/hubs", { signal: abortedCtrl.signal, bootGen: 2 }), /unauthorized/);
  assert.equal(loginCalls, 0, "aborted request 401 must not trigger login");

  // Current bootGen 2 returning genuine 401 MUST trigger showLogin().
  await assert.rejects(() => apiExports.api("/api/hubs", { bootGen: 2 }), /unauthorized/);
  assert.equal(loginCalls, 1, "genuine current-generation 401 still transitions to login");
});

test("boot retry button enforces desktop 32-34px floor across all skins and 44px on mobile", () => {
  const css = readFileSync(new URL("../../web/app.css", import.meta.url), "utf8");
  assert.match(css, /\.boot-actions\s+\.btn\s*\{\s*height:\s*clamp\(32px,\s*var\(--btn-h\),\s*34px\);/, "desktop boot retry height clamps --btn-h to 32-34px (Linear included)");
  assert.match(css, /@media\s*\(max-width:\s*760px\),\s*\(max-height:\s*500px\)\s*and\s*\(pointer:\s*coarse\)\s*\{[^}]*\.boot-actions\s+\.btn\s*\{[^}]*min-height:\s*44px;/, "mobile boot retry keeps 44px touch target");
});

test("boot screen renders Duomu logo loader without spinner and toggles title visibility by state", () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  const css = readFileSync(new URL("../../web/app.css", import.meta.url), "utf8");
  const bootSection = html.match(/<section id="boot-screen"[\s\S]*?<\/section>/)?.[0] || "";
  assert.ok(bootSection.includes('id="boot-logo"'), "#boot-screen includes #boot-logo");
  assert.ok(bootSection.includes('class="boot-logo-coral"'), "#boot-logo uses Duomu coral paw toe mark");
  assert.equal((bootSection.match(/<path\b/g) || []).length, 5, "#boot-logo inlines all 5 Duomu paw paths");
  assert.ok(!bootSection.includes("boot-spinner") && !bootSection.includes('class="spinner"'), "#boot-screen removes the old spinner");
  assert.match(css, /\.boot-logo\s+svg\s*\{[^}]*stroke:\s*none;/, "inline paw SVG disables global icon stroke");
  assert.match(css, /@media\s*\(prefers-reduced-motion:\s*no-preference\)\s*\{[^}]*\.boot-screen\[data-state="loading"\]\s+\.boot-logo,\s*\.boot-screen\[data-state="retrying"\]\s+\.boot-logo/, "logo breathe animation runs only for active loading/retrying under no-preference");

  // Exercise real renderBootScreen state transitions from web/app-auth-state.js.
  const makeNode = (id, cls = []) => {
    const classes = new Set(cls);
    const attrs = new Map();
    return {
      id,
      hidden: true,
      textContent: "",
      dataset: {},
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      removeAttribute(k) { attrs.delete(k); },
      getAttribute(k) { return attrs.get(k) ?? null; },
      addEventListener() {},
    };
  };
  const nodes = {
    "boot-screen": makeNode("boot-screen"),
    "boot-title": makeNode("boot-title", ["boot-title", "visually-hidden"]),
    "boot-detail": makeNode("boot-detail"),
    "boot-actions": makeNode("boot-actions"),
    "boot-retry": makeNode("boot-retry"),
  };
  let exportsObj;
  const authSrc = readFileSync(new URL("../../web/app-auth-state.js", import.meta.url), "utf8");
  const authCtx = vm.createContext({
    document: {
      getElementById: (id) => nodes[id] || null,
      addEventListener() {},
      hidden: false,
    },
    navigator: { userAgent: "Chrome" },
    addEventListener() {},
    location: { hash: "" },
    duomuChatUnread: { create: () => ({}) },
    duomuApp: {
      register(fn) {
        const g = fn({
          $: () => ({ addEventListener() {}, hidden: true, value: "", textContent: "", focus() {} }),
          $$: () => [],
          remote: new Map(),
          store: { get: () => null, set() {}, del() {} },
          hubs: [],
        });
        exportsObj = g.next().value;
        g.next();
      },
    },
    globalThis: {
      DuomuI18n: {
        t: (k) => ({
          "boot.loading": "Connecting to Duomu…",
          "boot.retryingTitle": "Unable to connect",
          "boot.retryingDetail": "Retrying automatically.",
          "boot.offlineTitle": "You're offline",
          "boot.offlineDetail": "Will reconnect automatically.",
          "boot.failedTitle": "Unable to connect",
          "boot.failedDetail": "Check your connection.",
        })[k],
      },
    },
  });
  vm.runInContext(authSrc, authCtx);

  exportsObj.setBootScreen("loading");
  assert.equal(nodes["boot-screen"].hidden, false);
  assert.equal(nodes["boot-screen"].dataset.state, "loading");
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), "true");
  assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), true, "loading hides visible text behind logo while keeping sr-only status");
  assert.equal(nodes["boot-title"].textContent, "Connecting to Duomu…");
  assert.equal(nodes["boot-detail"].hidden, true);
  assert.equal(nodes["boot-actions"].hidden, true);

  exportsObj.setBootScreen("retrying");
  assert.equal(nodes["boot-screen"].dataset.state, "retrying");
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), "true");
  assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), false, "retrying reveals recovery heading");
  assert.equal(nodes["boot-detail"].hidden, false);
  assert.equal(nodes["boot-actions"].hidden, false);

  exportsObj.setBootScreen("offline");
  assert.equal(nodes["boot-screen"].dataset.state, "offline");
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), null, "offline clears aria-busy");
  assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), false);
  assert.equal(nodes["boot-actions"].hidden, false);

  exportsObj.setBootScreen("hidden");
  assert.equal(nodes["boot-screen"].hidden, true);
  assert.equal(nodes["boot-screen"].dataset.state, undefined);
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), null);
});
