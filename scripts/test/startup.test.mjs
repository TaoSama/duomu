import { readAppSource } from "./app-source.cjs";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const link = app.match(/^  const collieEntryLink = .*$/m)[0];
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
    window: { collieIcons: {} },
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
  context.collieTaskDelivery = context.window.collieTaskDelivery;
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
    collieExt: { learn() {} },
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
