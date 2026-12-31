import { readAppSource } from "./app-source.cjs";
import { tabShellStub } from "./tab-shell-stub.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "./page-vm.mjs";

const app = readAppSource();
function section(start, end) {
  const i = app.indexOf(start), j = app.indexOf(end, i + start.length);
  assert.ok(i >= 0 && j > i, start);
  return app.slice(i, j);
}

test("opening remote hub history routes both hub-local and node transcripts via that hub", async () => {
  const hub = { key: "other", url: "https://other.example" };
  const els = new Map(), requests = [];
  const context = vm.createContext({
    sup: { workers: [{ ended: true, session: "b", machine: "box!other" }] },
    hubs: [hub], remote: new Map([[hub.key, { online: true }]]), URLSearchParams, AbortController,
    $: (id) => { if (!els.has(id)) els.set(id, {}); return els.get(id); },
    resetEarlier: (el) => (el._earlier = {}), resetTailView() {}, renderHistHead() {}, seeRecord() {}, primeThread() {}, keepThread() {}, sameMessages: (_, msgs) => msgs,
    threadMsgs: (el) => el._msgs, drawThread: (msgs, el) => { el.visible = msgs[0].text; },
    api: async (path, opts) => {
      if (path === "/api/history") {
        assert.equal(opts.hub, hub);
        return context.tagIds({ sessions: [
          { id: "local", kind: "codex", session: "a", cwd: "/fixture" },
          { id: "node", kind: "codex", session: "b", cwd: "/fixture", machine: "box" },
        ] }, hub.key);
      }
      const routed = context.routeReq(path);
      requests.push(routed.url);
      return { messages: [{ text: "transcript from remote" }] };
    },
  });
  vm.runInContext([
    section("  const tagged =", "  async function api("),
    section("  async function fromHubs(", "  // ───────────────────────────── ended sessions"),
    section("  let hist = [];", "  async function loadLifecycleDetails("),
    section("  async function openHist(", "  const RESUME"),
    `globalThis.tagIds = tagIds;
     let view = "ext", extCur;
     globalThis.open = async (id) => {
       hist = (await fromHubs("/api/history", "hist")).flat();
       extCur = "h:" + id + "!other";
       await openHist(extCur.slice(2));
       return hist.find(h => "h:" + h.id === extCur).machine;
     };`,
  ].join("\n"), context);
  assert.equal(await context.open("local"), "!other");
  assert.equal(els.get("#x-thread")._historyWorker, false);
  assert.equal(await context.open("node"), "box!other");
  assert.equal(els.get("#x-thread")._historyWorker, true);
  assert.equal(els.get("#x-thread").visible, "transcript from remote");
  assert.deepEqual(requests, [
    "https://other.example/api/transcript?kind=codex&session=a&cwd=%2Ffixture&machine=&stream=1",
    "https://other.example/api/transcript?kind=codex&session=b&cwd=%2Ffixture&machine=box&stream=1",
  ]);
});

test("R2 C12-01: project migration readiness waits for every local and remote source", async () => {
  const hub = { key: "other" };
  const remote = new Map([[hub.key, { online: true }]]);
  const context = vm.createContext({
    hubs: [hub], remote,
    localExtReady: false, localHistReady: false, localShareStateReady: false, shareHubsReady: false,
    tagIds: (row) => row, tagged: (id) => id,
    api: async () => ({ sessions: [] }),
  });
  vm.runInContext(section("  async function fromHubs(", "  // ───────────────────────────── ended sessions"), context);
  assert.equal(context.projectSourcesReady(), false);
  Object.assign(context, { localExtReady: true, localHistReady: true, localShareStateReady: true, shareHubsReady: true });
  assert.equal(context.projectSourcesReady(), false, "remote history has not answered");
  await context.fromHubs("/api/external", "ext");
  assert.equal(context.projectSourcesReady(), false, "remote external sessions alone are insufficient");
  await context.fromHubs("/api/history", "hist");
  assert.equal(context.projectSourcesReady(), true);
  remote.get(hub.key).online = false;
  assert.equal(context.projectSourcesReady(), false, "an offline hub may contain another same-named root");
  await context.fromHubs("/api/external", "ext");
  assert.equal(remote.get(hub.key).extReady, false);
});

test("R2 C12-01: a stale history failure cannot undo a newer ready response", async () => {
  let rejectOld, fail = true;
  const context = vm.createContext({
    sessionListsVersion: 1, localHistReady: false, hist: [],
    loadMarks() {}, fromHubs: async () => [], renderHist() {}, renderSuper() {}, renderHistHead() {}, followRecord() {},
    view: "other", extCur: null, tabShell: tabShellStub(),
    api: async () => {
      if (!fail) return { sessions: [] };
      return new Promise((_, reject) => { rejectOld = reject; });
    },
  });
  vm.runInContext(section("  async function loadHistory()", "  const ago ="), context);
  const oldRequest = context.loadHistory();
  assert.equal(typeof rejectOld, "function");
  context.sessionListsVersion++;
  fail = false;
  await context.loadHistory();
  assert.equal(context.localHistReady, true);
  rejectOld(new Error("stale failure"));
  await oldRequest;
  assert.equal(context.localHistReady, true);
});

test("share groups index live targets once and opening rechecks availability", async () => {
  let externalReads = 0, paneReads = 0;
  const ext = Array.from({ length: 500 }, (_, i) => ({
    get id() { externalReads++; return "ext" + i; }, can_send: true,
  }));
  const knownShareTargets = ext.map((e) => ({ src: "ext", id: e.id }));
  externalReads = 0;
  const offline = { src: "ext", id: "offline", machine: "offline" };
  knownShareTargets.push({ src: "ext", id: "missing" }, { src: "ext", id: "view-only" }, offline,
    { src: "pane", id: "agent" }, { src: "pane", id: "shell" }, { src: "pane", id: "gone" });
  const context = vm.createContext({
    knownShareTargets, sideByRow: new Map(), ext: [...ext, { id: "view-only", can_send: false }],
    state: { machines: [], agents: [{ get pane_id() { paneReads++; return "agent"; } }],
      shells: [{ get pane_id() { paneReads++; return "shell"; } }] },
    shareHostDown: (id) => id === "offline",
    sideGroups: (rows) => [{ rows }], machineName: () => "", KIND_LABEL: {}, tilde: () => "",
    sup: { router: { machine: "" } }, GLYPHS: { collie: "" },
    sessionGlyph: () => "", base: () => "", $: () => ({ _draftInfo() {} }),
  });
  const { shareGroups, openShareTarget } = vm.runInContext([
    section("  const find = (id)", "  // What to call an agent"),
    section("  const mainChatTarget =", "  function describeFeedback("),
    section("  const shareForm =", "  const sharePicker ="),
    "({ shareGroups, openShareTarget })",
  ].join("\n"), context);
  const [main, group] = shareGroups();
  assert.deepEqual(Array.from(main.rows, (r) => r.href), ["#/duomu"]);
  assert.deepEqual(Array.from(group.rows, (r) => r.id), [
    ...Array.from({ length: 500 }, (_, i) => "ext" + i), "offline", "agent", "shell",
  ]);
  assert.equal(group.rows[500].offline, true);
  assert.deepEqual([externalReads, paneReads], [500, 2]);
  ext[0].can_send = false;
  await assert.rejects(openShareTarget(group.rows[0], "", []), /分享会话已变更/);
});

test("share picker groups a remembered session by its assigned project", () => {
  const saved = new Map();
  const rows = [
    { id: "moved", cwd: "/work/old", projectDir: "/work/new" },
    { id: "legacy", cwd: "/work/old" },
  ].map((row) => ({ ...row, src: "ext", kind: "codex", machine: "", presentation: {} }));
  const { rememberShareTargets, shareGroups } = vm.runInNewContext([
    section("  const STATUS_GROUPS =", "  // Another app's session Duomu can only read"),
    section("  function sideGroups(", "  const sessionGroupTitle ="),
    section("  let knownShareTargets =", "  const openShareTarget ="),
    "({ rememberShareTargets, shareGroups })",
  ].join("\n"), {
    store: { get: (key, fallback) => saved.get(key) || fallback, set: (key, value) => saved.set(key, value) },
    sideAllRows: rows,
    migrateProjectPrefs() {},
    projectSourcesReady: () => true,
    projectDisplayLabels: () => new Map(),
    ext: rows.map(({ id }) => ({ id, can_send: true })),
    state: { machines: [], agents: [], shells: [] },
    hubSuffix: () => "", remote: new Map(), sideByRow: new Map(),
    mainChatTarget: () => ({ form: { _draftInfo() {} } }),
    $: () => ({ hidden: false, _draftInfo() {} }),
    machineName: () => "", KIND_LABEL: {}, base: (path) => path.split("/").at(-1), tilde: (path) => path,
    repoOf: (p) => String(p || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectLabelOf: (r) => (r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").at(-1),
    rowProjectKey: (r) => (r.machine || "") + "\n" + (r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").at(-1),
    isDerivedRow: (r) => !!r.cwd && r.cwd !== String(r.cwd).replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectPin: () => false,
  });
  rememberShareTargets(rows);
  const groups = shareGroups();
  const moved = groups.find((g) => g.label === "new");
  const legacy = groups.find((g) => g.label === "old");
  assert.deepEqual(Array.from(moved?.rows || [], (row) => row.id), ["moved"]);
  assert.deepEqual(Array.from(legacy.rows, (row) => row.id), ["legacy"]);
  assert.equal(moved.rows[0].displayDir, "/work/old");
  assert.equal(saved.get("share-targets")[0].projectDir, "/work/new");
});

test("sharing to Duomu's chat uses the draft on the Router's computer, not the dispatch pick", () => {
  const { mainChatTarget, describeFeedback } = vm.runInNewContext([
    section("  const mainChatTarget =", "    if (id.startsWith(\"p:\")) {"),
    "  return null; }",
    "({ mainChatTarget, describeFeedback })",
  ].join("\n"), {
    sup: { router: { machine: "router-box" } }, targetNow: () => ({ machine: "worker-box" }),
    runs: { threads: new Map([["r1", {}]]) }, $: () => ({}),
  });
  assert.equal(mainChatTarget().node, "router-box");
  assert.equal(describeFeedback("run:r1").node, "router-box");
});
