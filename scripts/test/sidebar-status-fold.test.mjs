import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();

function sliceBetween(startMarker, endMarker) {
  const start = app.indexOf(startMarker);
  assert.notEqual(start, -1, `missing start marker: ${startMarker}`);
  const end = app.indexOf(endMarker, start);
  assert.notEqual(end, -1, `missing end marker: ${endMarker}`);
  return app.slice(start, end);
}

const groupsCode = sliceBetween("  const RECENT_N = 8;", "  function lifecycleRow(");
const sideGroupsCode = sliceBetween("  function sideGroups(", "  const sideHere =");
const leaderCode = sliceBetween("  const foldedLeaders =", '  $("#side-groups").addEventListener("click",');
const renderCode = sliceBetween("  function renderSessions() {", "  // Look up the open session again");
const loaderCode = sliceBetween("  async function loadLifecycle(group", "  async function lifecycleChanged()");
const labelCode = sliceBetween("  const autoArchiveLabel =", "  const historyEntry =");
const clickCode = sliceBetween('  $(".side-scroll").addEventListener("click",', "  // ───────────────────────────── the app's own confirm");

function createSidebarFixture(initialStore = {}, cold = {}) {
  const saved = { ...initialStore };
  const elements = {
    "#side-groups": { _html: "", innerHTML: "" },
    "#side-view": { _html: "", innerHTML: "" },
    "#side-only": { _html: "", innerHTML: "", hidden: false },
    "#side-search-input": { value: "" },
    "#side-search-clear": { hidden: true },
    "#side-batch-read": { setAttribute() {} },
    "#side-batch-read-tip > strong": { textContent: "" },
    "#side-batch-unread-dot": { hidden: true },
  };
  let clickHandler = null;
  const rows = [
    { id: "p1", kind: "codex", bucket: "done", rank: 3, t: 30, machine: "", cwd: "/repo/a", html: "<li>cx-done</li>" },
    { id: "p2", kind: "codex", bucket: "going", rank: 0, t: 20, machine: "", cwd: "/repo/a", html: "<li>cx-going</li>" },
    { id: "p3", kind: "claude", bucket: "done", rank: 3, t: 10, machine: "", cwd: "/repo/b", html: "<li>cl-done</li>" },
    { id: "p4", kind: "", bucket: "term", rank: 4, t: 5, machine: "", cwd: "/repo/a", term: "zsh", html: "<li>term-1</li>" },
  ];

  rows.push(...(cold.recent || []));
  const loads = [];
  let poll;
  const queryHolder = { sideQuery: "" };
  const runtime = vm.runInNewContext([
    groupsCode,
    sideGroupsCode,
    "function readOnOpen() {}",
    cold.api ? loaderCode : "function loadVisibleLifecycle() {}\nfunction loadLifecycle(group) { loads.push(group); }",
    "function lifecycleRow(row) { return row; }",
    "function sideRows() { return mockRows; }",
    leaderCode,
    renderCode,
    clickCode,
    "({ renderSessions, setSideQuery: (q) => { sideQuery = q; }, getState: () => ({ sideView, sideKind, sideFold: { ...sideFold } }) })",
  ].join("\n"), {
    mockRows: rows,
    migrateProjectPrefs() {},
    projectDisplayLabels: () => new Map(),
    lifecycle: cold.pages || {},
    lifecycleCounts: cold.counts || { kind: null, counts: {} },
    loads,
    api: cold.api,
    AbortController, URLSearchParams,
    document: { hidden: false },
    setInterval: (callback) => { poll = callback; },
    console: { warn() {} },
    toast() {},
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    store: {
      get: (k, d) => (k in saved ? JSON.parse(JSON.stringify(saved[k])) : d),
      set: (k, v) => { saved[k] = JSON.parse(JSON.stringify(v)); },
    },
    state: { agents: [], shells: [], machines: [] },
    ext: [], sup: { leaders: [] },
    localState: { ok: true },
    localShareStateReady: true,
    localExtReady: true,
    projectSourcesReady: () => true,
    draftSources: "",
    missingSince: new Map(),
    draftMissingFromLists: () => false,
    scheduleDraftPrune: () => {},
    rememberShareTargets: () => {},
    sharePicker: { refresh() {} },
    // The offline cache and multi-select live in their own modules (covered by sidebar-offline tests and the browser check).
    withOfflineCache: (rows) => rows,
    machineColor: () => "",
    markOffline: (rows) => rows,
    syncSideSelect() {},
    sessionGlyph: (k) => `<i>${k}</i>`,
    // The Feishu task folder lives in its own module; stub an empty partition
    // so the status-fold tests exercise only the pre-existing grouping logic.
    partitionLarkTaskRows: () => ({ live: [], ended: [], pinnedOrphans: [], movedIds: new Set() }),
    larkTaskGroup: () => null,
    placeLarkGroup: (groups) => groups,
    larkMatchesTerms: () => true,
    queryTerms: () => [],
    LARK_TASK_FOLD_KEY: "lark:tasks",
    larkConvExt: () => "",
    view: "collie",
    extCur: "",
    sideByRow: new Map(),
    machineName: (id) => id,
    base: (p) => p.split("/").filter(Boolean).pop() || "",
    tilde: (p) => p,
    esc: (s) => String(s ?? ""),
    sideQuery: "",
    highlightSide: (s) => {
      const text = String(s ?? "");
      const q = queryHolder.sideQuery.trim();
      if (!q) return text;
      return text.replace(new RegExp("(" + q.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + ")", "i"), '<mark class="side-mark">$1</mark>');
    },
    rowMatchesQuery: (r) => {
      const q = queryHolder.sideQuery.trim().toLowerCase();
      if (!q) return true;
      const hay = [r.name, r.term, r.cwd, r.projectDir, r.session].filter((v) => v != null).join(" ").toLowerCase();
      return q.split(/\s+/).every((word) => hay.includes(word));
    },
    projectLabelMatches: (label) => {
      const q = queryHolder.sideQuery.trim().toLowerCase();
      return !!q && String(label || "").toLowerCase().includes(q);
    },
    projectLabelOf: (r) => (r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").filter(Boolean).pop() || "",
    rowProjectKey: (r) => (r.machine || "") + "\n" + (r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").filter(Boolean).pop(),
    isDerivedRow: (r) => !!r.cwd && r.cwd !== String(r.cwd).replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectPin: (key) => !!saved.sideProjects?.[key]?.p,
    derivedOpen: (key) => !!saved.sideDerivedOpen?.[key],
    repoOf: (p) => String(p || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    ico: (name, cls = "") => `<svg data-ico="${name}${cls ? " " + cls : ""}"></svg>`,
    FOLDER_SVG: '<svg data-ico="folder"></svg>',
    sideAllRows: rows,
    sideVisibleRows: rows,
    isRowUnread: (r) => !!r?.mark?.unread || (r?.src === "pane" && r?.status === "done"),
    isSideComposing: () => false,
    // Test double preserving the data-fold shell, pin state and derived group;
    // full rendering is covered by sidebar-projects + browser tests.
    // 置顶's count chips are rendered by app-sidebar-projects.js (sidebar-projects tests); keep the two numbers.
    pinnedCountHTML: (rows, projects) => `<span class="pin-count" data-sessions="${rows.length}" data-projects="${projects}"></span>`,
    renderProjectGroup: (g, ctx = {}) => {
      const fk = "p:" + g.key;
      const folded = fk in (ctx.sideFold || {}) ? ctx.sideFold[fk] : false;
      const q = ctx.query || "";
      const pinMark = `<button class="proj-act-btn${g.pinned ? " on" : ""}" data-proj-pin></button>`;
      const derived = g.derivedRows || [];
      const derivedExpanded = ctx.query ? true : !!saved.sideDerivedOpen?.[g.key];
      const derivedHTML = derived.length ? `<details class="derived-group" ${derivedExpanded ? "open" : ""}><ul class="list">${derived.map((r) => r.html).join("")}</ul></details>` : "";
      return `<details class="group proj" data-fold="${fk}" data-dflt="0" ${folded ? "" : "open"}><summary><h2><span class="gname">${g.label}</span></h2>${pinMark}</summary><ul class="list">${(g.rootRows || g.rows).map((r) => r.html).join("")}</ul>${derivedHTML}</details>`;
    },
    $: (sel) => {
      if (sel === ".side-scroll") {
        return { addEventListener: (_type, fn) => { clickHandler = fn; } };
      }
      return elements[sel];
    },
  });

  function parseDetails() {
    const html = elements["#side-groups"].innerHTML;
    const out = {};
    const re = /<details\b[^>]*data-fold="([^"]+)"[^>]*data-dflt="([01])"([^>]*)>/g;
    for (const m of html.matchAll(re)) {
      out[m[1]] = { dflt: m[2], open: /\bopen\b/.test(m[3]) };
    }
    return out;
  }

  function clickView(v) {
    clickHandler({
      preventDefault() {},
      target: { closest: (sel) => (sel === "[data-view]" ? { dataset: { view: v } } : null) },
    });
  }

  function clickKind(k) {
    clickHandler({
      preventDefault() {},
      target: { closest: (sel) => (sel === "[data-kind]" ? { dataset: { kind: k } } : null) },
    });
  }

  function clickGroupSummary(foldKey) {
    const info = parseDetails()[foldKey];
    assert.ok(info, `group ${foldKey} not rendered`);
    let prevented = false;
    const det = { open: info.open, dataset: { fold: foldKey, dflt: info.dflt } };
    clickHandler({
      preventDefault() { prevented = true; },
      target: { closest: (sel) => (sel === "summary" ? { parentElement: det } : null) },
    });
    assert.equal(prevented, true);
  }

  return { ...runtime, parseDetails, clickView, clickKind, clickGroupSummary, saved, elements, loads, poll: () => poll(),
    setQuery: (q) => { queryHolder.sideQuery = q; runtime.setSideQuery(q); },
  };
}

test("status groups stay collapsible when a CLI kind filter is active", () => {
  const f = createSidebarFixture({ sideView: "status", sideKind: "" });
  f.renderSessions();
  assert.equal(f.parseDetails()["status:done"], undefined);
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.match(f.elements["#side-groups"].innerHTML, /2 未看[\s\S]*1 在跑/);

  // Select Codex filter under 状态 view
  f.clickKind("codex");
  assert.equal(f.getState().sideView, "status");
  assert.equal(f.getState().sideKind, "codex");
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.match(f.elements["#side-groups"].innerHTML, /1 未看[\s\S]*1 在跑/);

  // Collapse merged 进行中 while Codex filter is active
  f.clickGroupSummary("status:going");
  assert.equal(f.parseDetails()["status:going"].open, false);
  assert.equal(f.saved.sideFold["status:going"], true);

  // Expand 进行中 back
  f.clickGroupSummary("status:going");
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.equal("status:going" in f.saved.sideFold, false);
});

test("terminal status group defaults folded overall, opens when filtered to term, and still folds on click", () => {
  const f = createSidebarFixture({ sideView: "status", sideKind: "" });
  f.renderSessions();
  assert.equal(f.parseDetails()["status:term"].open, false);

  f.clickKind("term");
  assert.equal(f.parseDetails()["status:term"].open, true);

  f.clickGroupSummary("status:term");
  assert.equal(f.parseDetails()["status:term"].open, false);

  f.clickGroupSummary("status:term");
  assert.equal(f.parseDetails()["status:term"].open, true);
});

test("cold groups use independent counts and cursors without changing the CLI chips", () => {
  const f = createSidebarFixture({ sideView: "status" }, {
    pages: {
      stopped: { rows: [], kind: "", next: "1:s-stopped" },
      archived: { rows: [], kind: "", next: "" },
    },
    counts: { kind: "", counts: { stopped: 22, archived: 0 } },
  });
  f.renderSessions();
  assert.deepEqual(f.parseDetails()["status:stopped"], { dflt: "1", open: false });
  assert.equal(f.parseDetails()["status:archived"], undefined);
  assert.match(f.elements["#side-groups"].innerHTML, /已停止<\/span><span class="count">22/);
  assert.match(f.elements["#side-only"].innerHTML, /aria-label="Codex 2"/);
  f.clickGroupSummary("status:stopped");
  assert.deepEqual(f.loads, ["stopped"]);
  assert.equal(f.parseDetails()["status:stopped"].open, true);
  assert.match(f.elements["#side-groups"].innerHTML, /data-lifecycle-more="stopped"/);
  assert.doesNotMatch(f.elements["#side-groups"].innerHTML, /data-lifecycle-more="archived"/);
});

test("recent renders the same rows and order before and after opening or folding stopped", () => {
  const recent = Array.from({length: 24}, (_, i) => ({
    id: "old-" + i, key: "codex|session-" + i, kind: "codex", bucket: "recent",
    rank: 10, t: 100 - i, machine: "", html: "<li>recent-" + i + "</li>",
  }));
  const rows = recent.slice(0, 20).map(({ id, ...row }) => ({ ...row, id: "s-" + id, html: "<li>stopped-" + id + "</li>" }));
  const page = { rows: [], kind: null, next: "" };
  const f = createSidebarFixture({ sideView: "status" }, {
    recent,
    pages: { stopped: page },
    counts: { kind: "", counts: { stopped: 24 } },
  });
  const recentHTML = () => f.elements["#side-groups"].innerHTML.match(/<details[^>]+data-fold="status:recent"[\s\S]*?<\/details>/)?.[0];
  f.renderSessions();
  const before = recentHTML();
  assert.match(before, /recent-0/);
  assert.match(before, /还有 16 个/);
  f.clickGroupSummary("status:stopped");
  assert.equal(recentHTML(), before);
  f.clickGroupSummary("status:stopped");
  // The first page arrives after the user closes the group.
  Object.assign(page, { rows, kind: "", next: "1:s-next" });
  f.renderSessions();
  assert.equal(recentHTML(), before);
  f.clickGroupSummary("status:stopped");
  assert.equal(recentHTML(), before);
  f.clickGroupSummary("status:stopped");
  assert.equal(recentHTML(), before);
});

test("archive discovers only while open and expanded groups survive failed filter requests", async () => {
  const requests = [];
  const api = (path) => new Promise((resolve, reject) => requests.push({ path, resolve, reject }));
  const f = createSidebarFixture({ sideView: "status" }, {
    api,
    pages: { stopped: { rows: [], kind: null, next: "" }, archived: { rows: [], kind: null, next: "" } },
    counts: { kind: "", counts: { stopped: 2, archived: 0 } },
  });
  f.renderSessions();
  assert.equal(f.parseDetails()["status:archived"].open, false);
  f.poll();
  assert.deepEqual(requests, []);
  f.clickGroupSummary("status:stopped");
  assert.match(requests[0].path, /group=stopped/);
  f.poll();
  assert.equal(requests.length, 1);
  f.clickGroupSummary("status:archived");
  assert.match(requests[1].path, /group=archived/);
  f.clickKind("codex");
  assert.equal(f.parseDetails()["status:stopped"].open, true);
  assert.equal(f.parseDetails()["status:archived"].open, true);
  assert.equal(requests.filter(({ path }) => path.includes("kind=codex")).length, 3);
  for (const request of requests.splice(0)) request.reject(new Error("failed"));
  await new Promise(setImmediate);
  assert.equal(f.parseDetails()["status:stopped"].open, true);
  assert.equal(f.parseDetails()["status:archived"].open, true);
  f.poll();
  assert.deepEqual(requests.map(({ path }) => path), ["/api/session-lifecycle?group=archived&kind=codex"]);
  requests.shift().resolve({ sessions: [], next: "" });
  await new Promise(setImmediate);
  assert.equal(f.parseDetails()["status:archived"].open, true);
  f.clickGroupSummary("status:archived");
  assert.equal(f.parseDetails()["status:archived"], undefined);
  const beforeFoldedPoll = requests.length;
  f.poll();
  assert.equal(requests.length, beforeFoldedPoll);
});

test("stopped labels preserve confirmed errors and Duomu ownership", () => {
  const label = vm.runInNewContext(labelCode + "\narchiveLabel");
  assert.equal(label({ owned: true, stopped_at: "time" }), "Duomu 派出");
  assert.equal(label({ owned: true, stopped_at: "time", stop_reason: "runtime_error" }), "异常退出");
  assert.equal(label({ stopped_at: "time" }), "会话已退出");
});

test("a session's subtitle names the checkout it works in, never a worktree directory", () => {
  const presentation = vm.runInNewContext([
    sliceBetween("  const KIND_LABEL =", "  const STATUS_LABEL ="),
    sliceBetween("  function panePresentation(", "  const machineName ="),
    "(v) => panePresentation({ is_agent: true, kind: \"claude\", status: \"idle\", ...v }).sub",
  ].join("\n"), {
    state: {}, sup: { workers: [] },
    isLocalRouter: () => false, isWorker: () => false, isDuomuOwned: () => false,
    title: () => "Session", base: (path) => path.split("/").pop(), tilde: (path) => path,
    STATUS_LABEL: { idle: "Idle" }, esc: String, recoveryStatus: () => false, glyph: () => "",
  });
  assert.equal(presentation({ cwd: "/work/alpha" }), "claude · alpha");
  assert.equal(presentation({ cwd: "/work/alpha", work_dir: "/work/beta", git: { worktree: "main", main_worktree: true, branch: "fix" } }), "claude · beta");
  assert.equal(presentation({ cwd: "/work/beta", work_dir: "/work/beta/.claude/worktrees/x", git: { worktree: "x", branch: "feat/y" } }), "claude");
});

test("existing and cold sidebar rows show the same engine names", () => {
  const render = vm.runInNewContext([
    sliceBetween("  const KIND_LABEL =", "  const STATUS_LABEL ="),
    sliceBetween("  function panePresentation(", "  const machineName ="),
    sliceBetween("  function lifecycleRow(", "  function sideRows()"),
    `(kind, archived) => ({
      pane: panePresentation({ is_agent: true, kind, cwd: "/project", status: "idle" }).sub,
      cold: lifecycleRow({ kind, id: "session", archived_at: archived }).html,
    })`,
  ].join("\n"), {
    state: {}, sup: { workers: [] },
    isLocalRouter: () => false, isWorker: () => false, isDuomuOwned: () => false,
    title: () => "Session", base: (path) => path, tilde: (path) => path,
    STATUS_LABEL: { idle: "Idle" }, esc: String, recoveryStatus: () => false, glyph: () => "",
    marks: {}, markKey: () => "key", histName: () => "Session", isArchivedHistory: (h) => !!h.archived_at,
    sessionGlyph: () => "", archiveLabel: () => "", machineName: () => "Local",
    sideSessionHTML: (row) => row.sub, view: "collie", ENDED_RANK: 10,
    isRowUnread: (r) => !!r?.mark?.unread || (r?.src === "pane" && r?.status === "done"),
  });
  for (const [kind, expected] of [["claude", "claude"], ["codex", "codex"], ["agy", "antigravity"], ["antigravity", "antigravity"], ["other", "other"]]) {
    for (const archived of [false, true]) {
      const { pane, cold } = render(kind, archived);
      assert.equal(pane.split(" · ")[0], expected);
      assert.equal(cold.split(" · ")[0], expected);
    }
  }
});

test("unarchiving an automatic archive also restores its native mark when present", async () => {
  const actions = [];
  const restore = vm.runInNewContext(
    sliceBetween("  async function unarchiveLifecycle(", "  // workerHist:") + "\nunarchiveLifecycle", {
      api: async (path) => actions.push(path),
      setMark: async (_key, mark) => actions.push(mark.expected_version),
      markKey: () => "key", sessionPath: (h) => h.session, toast() {},
      lifecycleChanged: async () => actions.push("refresh"),
    });
  const automatic = { id: "s-auto", session: "native-id", kind: "codex", auto_reason: "stopped", version: 7 };
  await restore({ ...automatic, native_at: "date" });
  assert.deepEqual(actions.splice(0), ["/api/sessions/native-id/unarchive", 7, "refresh"]);
  await restore(automatic);
  assert.deepEqual(actions, [7, "refresh"]);
  const label = vm.runInNewContext(labelCode + "\narchiveLabel");
  assert.equal(label({ archived_at: "date", auto_reason: "task_closed" }), "任务完成");
  assert.equal(label({ archived_at: "date", auto_reason: "stopped" }), "自动归档");
});

test("project groups use the external session's assigned project with a cwd fallback", () => {
  const groups = vm.runInNewContext([
    sliceBetween("  const RANK =", "  function renderExt()"),
    sliceBetween("  function sideRows()", "  const sessionGroupTitle ="),
    '() => sideGroups(sideRows(), "all").filter((g) => g.project)',
  ].join("\n"), {
    ext: [
      { id: "moved", kind: "codex", cwd: "/work/old", project_dir: "/work/new/.claude/worktrees/task", can_send: true },
      { id: "legacy", kind: "codex", cwd: "/work/old", can_send: true },
    ],
    state: { machines: [], agents: [], shells: [] },
    sideAllRows: [],
    migrateProjectPrefs() {},
    projectSourcesReady: () => true,
    projectDisplayLabels: () => new Map(),
    sup: { workers: [] }, hist: [], marks: {},
    KIND_LABEL: { codex: "Codex" },
    markKey: (_machine, _kind, session) => session,
    isDuomuArchived: () => false, isRowPinned: () => false,
    ago: () => "", extName: (e) => e.id, sessionGlyph: () => "",
    sideSessionHTML: () => "", esc: String, shortKind: (kind) => kind,
    view: "", lastSideRow: "", base: (p) => p.split("/").at(-1), tilde: (p) => p,
    repoOf: (p) => String(p || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectLabelOf: (r) => (r.projectDir || r.cwd || "").split("/").at(-1) === "" ? "" : (r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").at(-1),
    rowProjectKey: (r) => (r.machine || "") + "\n" + ((r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").at(-1) || ""),
    projectPin: () => false,
    isDerivedRow: (r) => !!r.cwd && r.cwd !== String(r.cwd).replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    isRowUnread: (r) => !!r?.mark?.unread || (r?.src === "pane" && r?.status === "done"),
  })();
  const moved = groups.find((g) => g.label === "new");
  const legacy = groups.find((g) => g.label === "old");
  assert.equal(moved?.title, "/work/new");
  assert.equal(moved.rows.length, 1);
  assert.equal(moved.rows[0].id, "moved");
  assert.equal(moved.rows[0].cwd, "/work/old");
  assert.equal(legacy?.rows.length, 1);
  assert.equal(legacy.rows[0].id, "legacy");
});

test("R1 C12-01: path suffixes preserve machine labels for cross-machine basename conflicts", () => {
  const rows = [
    { id: "a1", machine: "host-a", cwd: "/x/repo" },
    { id: "a2", machine: "host-a", cwd: "/y/repo" },
    { id: "b1", machine: "host-b", cwd: "/h/repo" },
  ].map((row, i) => ({ ...row, bucket: "done", rank: 3, t: i, human: i, pinned: false }));
  const labels = new Map([
    ["host-a\n/x/repo", "x/repo"],
    ["host-a\n/y/repo", "y/repo"],
  ]);
  const groups = vm.runInNewContext([
    sliceBetween("  function sideGroups(", "  const sessionGroupTitle ="),
    '() => sideGroups(mockRows, "all").filter((g) => g.project)',
  ].join("\n"), {
    mockRows: rows,
    sideAllRows: rows,
    projectDisplayLabels: () => labels,
    migrateProjectPrefs() {},
    projectSourcesReady: () => true,
    repoOf: (p) => p,
    projectLabelOf: (r) => r.cwd.split("/").at(-1),
    rowProjectKey: (r) => r.machine + "\n" + r.cwd,
    tilde: (p) => p,
    projectPin: () => false,
    machineName: (id) => id,
    isDerivedRow: () => false,
    groupLabel: (_key, label) => label,
  })();
  for (const row of rows) {
    const group = groups.find((g) => g.key === row.machine + "\n" + row.cwd);
    assert.equal(group.label, labels.get(group.key) || "repo");
    assert.equal(group.on, row.machine, "another machine uses the same original basename");
  }
});

test("merged idle sessions fold with status:going, drop stale status:idle fold state, and respond to kind filters", () => {
  const f = createSidebarFixture(
    { sideView: "status", sideKind: "", sideFold: { "status:idle": true, "status:done": true } },
    {
      recent: [
        { id: "p5", kind: "agy", bucket: "idle", rank: 4, t: 15, machine: "", cwd: "/repo/c", html: "<li>agy-idle</li>" },
      ],
    },
  );
  assert.equal("status:idle" in f.getState().sideFold, false);
  assert.equal("status:done" in f.getState().sideFold, false);

  f.renderSessions();
  assert.equal(f.parseDetails()["status:idle"], undefined);
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.match(f.elements["#side-groups"].innerHTML, /2 未看[\s\S]*1 在跑[\s\S]*1 空闲/);
  assert.match(f.elements["#side-groups"].innerHTML, /<li class="status-sublabel" role="presentation">空闲<\/li><li>agy-idle<\/li>/);

  // Clicking summary folds and unfolds the merged group just like before.
  f.clickGroupSummary("status:going");
  assert.equal(f.parseDetails()["status:going"].open, false);
  assert.equal(f.saved.sideFold["status:going"], true);
  f.clickGroupSummary("status:going");
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.equal("status:going" in f.saved.sideFold, false);

  // Filtering to agy leaves only the idle session: going stays visible with "1 空闲" and no divider.
  f.clickKind("agy");
  assert.equal(f.parseDetails()["status:going"].open, true);
  assert.match(f.elements["#side-groups"].innerHTML, /<span class="cd-idle">1 空闲<\/span>/);
  assert.doesNotMatch(f.elements["#side-groups"].innerHTML, /status-sublabel/);
  assert.match(f.elements["#side-groups"].innerHTML, /<li>agy-idle<\/li>/);
});

test("worktree-derived sessions fold under their repository and remember the open state", () => {
  const f = createSidebarFixture({}, {
    recent: [
      { id: "w1", kind: "codex", bucket: "idle", rank: 4, t: 1, machine: "", cwd: "/repo/a/.claude/worktrees/feat-x", html: "<li>wt-row</li>" },
    ],
  });
  f.renderSessions();
  const html = f.elements["#side-groups"].innerHTML;
  const derived = html.match(/<details class="derived-group"[^>]*>[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(derived, /<li>wt-row<\/li>/);
  assert.doesNotMatch(derived, /<details[^>]*\bopen\b/);
  // Root rows of the same project stay outside the derived group.
  assert.match(html, /<li>cx-going<\/li>/);

  f.saved.sideDerivedOpen = { "\na": true };
  f.renderSessions();
  const reopened = f.elements["#side-groups"].innerHTML.match(/<details class="derived-group"[^>]*>[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(reopened, /\bopen\b/);
});

test("a pinned project sits inside 置顶, shows its pin on and folds with it", () => {
  const f = createSidebarFixture({ sideProjects: { "\na": { p: true } } });
  f.renderSessions();
  const html = f.elements["#side-groups"].innerHTML;
  assert.match(html, /class="proj-act-btn on" data-proj-pin/);
  const pinnedAt = html.indexOf('data-fold="status:pinned"');
  const posA = html.indexOf('data-fold="p:\na"');
  const posB = html.indexOf('data-fold="p:\nb"');
  assert.ok(pinnedAt >= 0 && posA > pinnedAt && posB > posA, JSON.stringify({ pinnedAt, posA, posB }));
  // a is nested in the 置顶 details: between a and b both a and 置顶 close.
  assert.equal((html.slice(posA, posB).match(/<\/details>/g) || []).length, 2);
  assert.match(html.slice(pinnedAt, html.indexOf("</summary>", pinnedAt)), /data-ico="pin\b/);
  // Folding 置顶 folds the pinned project with it.
  const folded = createSidebarFixture({ sideProjects: { "\na": { p: true } }, sideFold: { "status:pinned": true } });
  folded.renderSessions();
  const foldedHTML = folded.elements["#side-groups"].innerHTML;
  assert.match(foldedHTML, /data-fold="status:pinned"/);
  assert.equal(foldedHTML.indexOf('data-fold="p:\na"'), -1);
  assert.ok(foldedHTML.indexOf('data-fold="p:\nb"') >= 0);
});

test("the search query filters projects and gives a dedicated empty hint", () => {
  const f = createSidebarFixture();
  f.renderSessions();
  f.setQuery("b");
  f.renderSessions();
  const html = f.elements["#side-groups"].innerHTML;
  assert.match(html, /data-fold="p:\nb"/);
  assert.doesNotMatch(html, /data-fold="p:\na"/);

  f.setQuery("zzz-nope");
  f.renderSessions();
  assert.match(f.elements["#side-groups"].innerHTML, /未找到匹配/);
});

test("the mark-all-read control shows an info dot only while unread rows exist", () => {
  const f = createSidebarFixture({}, {
    recent: [
      { id: "u1", key: "codex|u1", mark: { unread: true }, kind: "codex", bucket: "done", rank: 3, t: 2, machine: "", cwd: "/repo/a", html: "<li>unread-row</li>" },
    ],
  });
  f.renderSessions();
  assert.equal(f.elements["#side-batch-unread-dot"].hidden, false);
  assert.match(f.elements["#side-batch-read-tip > strong"].textContent, /1 未读/);

  const g = createSidebarFixture();
  g.renderSessions();
  assert.equal(g.elements["#side-batch-unread-dot"].hidden, true);
  assert.match(g.elements["#side-batch-read-tip > strong"].textContent, /当前无未读会话/);
});

test("a fold clicked during a search holds for the search and never touches the saved folds", () => {
  const fx = createSidebarFixture({ sideView: "status" });
  fx.renderSessions();
  fx.setQuery("repo");
  fx.renderSessions();
  assert.equal(fx.parseDetails()["status:going"].open, true);
  fx.clickGroupSummary("status:going");
  assert.equal(fx.parseDetails()["status:going"].open, false, "the click folds it at once");
  assert.equal(fx.saved.sideFold?.["status:going"], undefined, "nothing is saved while searching");
  fx.setQuery("");
  fx.renderSessions();
  assert.equal(fx.parseDetails()["status:going"].open, true, "the saved state comes back with the search cleared");
  assert.equal(fx.saved.sideFold?.["status:going"], undefined);
});

test("archived background refresh preserves loaded pages beyond 200 and keeps tail cursor", async () => {
  const mkArchived = (i) => {
    const ms = 2_000_000_000_000 - i * 1000;
    return {
      id: `s-${String(i).padStart(3, "0")}`,
      kind: "codex",
      archived_at: new Date(ms).toISOString(),
      ms,
    };
  };
  let db = Array.from({ length: 260 }, (_, idx) => mkArchived(idx + 1));
  const queries = [];
  const api = async (path) => {
    queries.push(path);
    if (path.startsWith("/api/session-lifecycle/counts")) return { stopped: 0, archived: db.length, archived_total: db.length };
    const q = new URLSearchParams(path.split("?")[1] || "");
    const limit = Math.min(200, Math.max(20, Number(q.get("limit")) || 20));
    let list = db;
    const before = q.get("before");
    if (before) {
      const [stamp, id] = before.split(":");
      const ms = Number(stamp);
      list = db.filter((row) => row.ms < ms || (row.ms === ms && row.id < id));
    }
    const slice = list.slice(0, limit);
    const hasMore = list.length > limit;
    const last = slice.at(-1);
    return {
      sessions: slice,
      next: hasMore && last ? `${last.ms}:${last.id}` : "",
    };
  };
  const page = { rows: db.slice(0, 220), kind: "", next: `${db[219].ms}:${db[219].id}` };
  const f = createSidebarFixture(
    { sideView: "status", sideFold: { "status:archived": false } },
    {
      api,
      pages: { stopped: { rows: [], kind: null, next: "" }, archived: page },
      counts: { kind: "", counts: { stopped: 0, archived: 260, archived_total: 260 } },
    },
  );
  f.renderSessions();

  // Trigger 20s poll while 220 archived items are already loaded.
  f.poll();
  await new Promise(setImmediate);
  await new Promise(setImmediate);

  assert.equal(page.rows.length, 220, "background refresh must not truncate rows beyond 200");
  assert.equal(page.rows[219].id, "s-220");
  assert.equal(page.next, `${db[219].ms}:${db[219].id}`, "tail cursor must stay at item 220");
  assert.match(queries[0], /limit=200/, "refresh request should cap limit at 200");

  // A head item (s-005) removed on another device is dropped while tail 201..220 survives,
  // and a newly archived head item (s-000) is prepended cleanly.
  const newest = { id: "s-000", kind: "codex", archived_at: new Date(2_000_000_010_000).toISOString(), ms: 2_000_000_010_000 };
  db = [newest, ...db.filter((row) => row.id !== "s-005")];
  f.poll();
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(page.rows[0].id, "s-000");
  assert.equal(page.rows.some((row) => row.id === "s-005"), false, "removed head item is dropped");
  assert.equal(page.rows.some((row) => row.id === "s-220"), true, "tail item 220 is preserved");
  assert.equal(page.rows.length, 220);
  assert.equal(page.next, `${db.find((r) => r.id === "s-220").ms}:s-220`);
});

test("archived background refresh does not abort an in-flight load-more pagination request", async () => {
  const mkArchived = (i) => {
    const ms = 2_000_000_000_000 - i * 1000;
    return { id: `s-${String(i).padStart(3, "0")}`, kind: "codex", archived_at: new Date(ms).toISOString(), ms };
  };
  const db = Array.from({ length: 260 }, (_, idx) => mkArchived(idx + 1));
  const inflight = [];
  const api = (path, opts = {}) => new Promise((resolve, reject) => {
    if (path.startsWith("/api/session-lifecycle/counts")) {
      resolve({ stopped: 0, archived: db.length, archived_total: db.length });
      return;
    }
    const rec = { path, signal: opts.signal, aborted: false, resolve, reject };
    opts.signal?.addEventListener("abort", () => {
      rec.aborted = true;
      reject(Object.assign(new Error("Aborted"), { name: "AbortError" }));
    });
    inflight.push(rec);
  });
  const page = { rows: db.slice(0, 220), kind: "", next: `${db[219].ms}:${db[219].id}` };
  const f = createSidebarFixture(
    { sideView: "status", sideFold: { "status:archived": false } },
    {
      api,
      pages: { stopped: { rows: [], kind: null, next: "" }, archived: page },
      counts: { kind: "", counts: { stopped: 0, archived: 260, archived_total: 260 } },
    },
  );
  f.renderSessions();

  // Start "Load more" (rows 221..240) and then fire the 20s refresh concurrently.
  const moreBtn = { dataset: { lifecycleMore: "archived" } };
  // Invoke via DOM click path on .side-scroll? Use direct click on [data-lifecycle-more].
  f.elements["#side-groups"].innerHTML;
  // Trigger load-more then poll:
  const clickLoader = vm.runInNewContext([
    groupsCode,
    sideGroupsCode,
    "function readOnOpen() {}",
    loaderCode,
    "({ loadLifecycle })",
  ].join("\n"), {
    lifecycle: { stopped: { rows: [], kind: null, next: "" }, archived: page },
    lifecycleCounts: { kind: "", counts: { stopped: 0, archived: 260, archived_total: 260 } },
    sideView: "status",
    sideKind: "",
    sideFold: { "status:archived": false },
    api,
    AbortController, URLSearchParams,
    document: { hidden: false },
    setInterval() {},
    console: { warn() {} },
    toast() {},
    renderSessions() {},
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    store: { get: (k, d) => ({ sideView: "status", sideKind: "", sideFold: { "status:archived": false } }[k] ?? d), set() {} },
  });

  const morePromise = clickLoader.loadLifecycle("archived", true);
  const refreshPromise = clickLoader.loadLifecycle("archived", false);
  assert.equal(inflight.length, 2, "refresh and load-more run independently");
  assert.equal(inflight[0].aborted, false, "background refresh must not abort in-flight load-more");
  assert.equal(inflight[1].aborted, false);

  // Resolve refresh first (head 1..200 + tail chunk 201..220), then load-more (221..240).
  inflight[1].resolve({ sessions: db.slice(0, 200), next: `${db[199].ms}:${db[199].id}` });
  await new Promise(setImmediate);
  assert.equal(inflight.length, 3, "refresh continues to revalidate visited tail beyond 200");
  assert.equal(inflight[0].aborted, false, "tail revalidation still does not abort load-more");
  inflight[2].resolve({ sessions: db.slice(200, 220), next: `${db[219].ms}:${db[219].id}` });
  await refreshPromise;
  assert.equal(page.rows.length, 220);
  inflight[0].resolve({ sessions: db.slice(220, 240), next: `${db[239].ms}:${db[239].id}` });
  await morePromise;
  assert.equal(page.rows.length, 240);
  assert.equal(page.rows[239].id, "s-240");
  assert.equal(page.next, `${db[239].ms}:${db[239].id}`);

  // Reverse ordering: load-more finishes BEFORE refresh finishes.
  inflight.length = 0;
  const refresh2 = clickLoader.loadLifecycle("archived", false);
  const more2 = clickLoader.loadLifecycle("archived", true);
  assert.equal(inflight.length, 2);
  assert.equal(inflight[0].aborted, false);
  assert.equal(inflight[1].aborted, false);
  inflight[1].resolve({ sessions: db.slice(240, 260), next: "" });
  await more2;
  assert.equal(page.rows.length, 260);
  assert.equal(page.next, "");
  inflight[0].resolve({ sessions: db.slice(0, 200), next: `${db[199].ms}:${db[199].id}` });
  await new Promise(setImmediate);
  assert.equal(inflight.length, 3);
  inflight[2].resolve({ sessions: db.slice(200, 240), next: `${db[239].ms}:${db[239].id}` });
  await refresh2;
  assert.equal(page.rows.length, 260, "late refresh must keep newly appended tail 241..260");
  assert.equal(page.next, "", "late refresh must keep exhausted tail cursor");

  // Authoritative refresh returning empty cursor (all rows fit in head after deletions) aborts stale load-more.
  inflight.length = 0;
  page.next = `${db[239].ms}:${db[239].id}`;
  const staleMore = clickLoader.loadLifecycle("archived", true);
  const authoritativeRefresh = clickLoader.loadLifecycle("archived", false);
  assert.equal(inflight.length, 2);
  inflight[1].resolve({ sessions: db.slice(0, 120), next: "" });
  await authoritativeRefresh;
  assert.equal(inflight[0].aborted, true, "authoritative refresh with empty next aborts stale load-more");
  assert.equal(page.rows.length, 120);
  assert.equal(page.next, "");
  await staleMore;
  assert.equal(page.rows.length, 120);
});

test("archived refresh revalidates visited tail beyond 200 and removes server-deleted tail rows", async () => {
  const mkArchived = (i) => {
    const ms = 2_000_000_000_000 - i * 1000;
    return {
      id: `s-${String(i).padStart(3, "0")}`,
      kind: "codex",
      archived_at: new Date(ms).toISOString(),
      version: 1,
      ms,
    };
  };
  let db = Array.from({ length: 260 }, (_, idx) => mkArchived(idx + 1));
  const api = async (path) => {
    if (path.startsWith("/api/session-lifecycle/counts")) return { stopped: 0, archived: db.length, archived_total: db.length };
    const q = new URLSearchParams(path.split("?")[1] || "");
    const limit = Math.min(200, Math.max(20, Number(q.get("limit")) || 20));
    let list = db;
    const before = q.get("before");
    if (before) {
      const [stamp, id] = before.split(":");
      const ms = Number(stamp);
      list = db.filter((row) => row.ms < ms || (row.ms === ms && row.id < id));
    }
    const slice = list.slice(0, limit);
    const hasMore = list.length > limit;
    const last = slice.at(-1);
    return { sessions: slice, next: hasMore && last ? `${last.ms}:${last.id}` : "" };
  };
  const page = { rows: db.slice(0, 220), kind: "", next: `${db[219].ms}:${db[219].id}` };
  const f = createSidebarFixture(
    { sideView: "status", sideFold: { "status:archived": false } },
    {
      api,
      pages: { stopped: { rows: [], kind: null, next: "" }, archived: page },
      counts: { kind: "", counts: { stopped: 0, archived: 260, archived_total: 260 } },
    },
  );
  f.renderSessions();

  // Delete s-210 from the visited >200 tail and add a new head item s-000.
  const headNew = {
    id: "s-000",
    kind: "codex",
    archived_at: new Date(2_000_000_010_000).toISOString(),
    version: 1,
    ms: 2_000_000_010_000,
  };
  db = [headNew, ...db.filter((row) => row.id !== "s-210")];

  f.poll();
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  await new Promise(setImmediate);

  assert.equal(page.rows[0].id, "s-000", "newly archived head item is prepended");
  assert.equal(page.rows.some((row) => row.id === "s-210"), false, "deleted tail row s-210 is removed authoritatively");
  assert.equal(page.rows.some((row) => row.id === "s-220"), true, "live tail row s-220 stays visible");
  assert.ok(page.rows.length > 200, `visited depth beyond 200 is preserved (got ${page.rows.length})`);

  // A second refresh keeps s-210 absent and list stable.
  f.poll();
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(page.rows.some((row) => row.id === "s-210"), false);
});

test("late load-more response cannot overwrite a newer re-archived head record or break ordering", async () => {
  const mkArchived = (i) => {
    const ms = Date.parse("2026-12-21T03:33:00.000Z") - i * 1000;
    return {
      id: `s-${String(i).padStart(3, "0")}`,
      kind: "codex",
      archived_at: new Date(ms).toISOString(),
      version: 1,
      ms,
    };
  };
  const db = Array.from({ length: 260 }, (_, idx) => mkArchived(idx + 1));
  const inflight = [];
  const api = (path, opts = {}) => new Promise((resolve, reject) => {
    if (path.startsWith("/api/session-lifecycle/counts")) {
      resolve({ stopped: 0, archived: db.length, archived_total: db.length });
      return;
    }
    const rec = { path, signal: opts.signal, aborted: false, resolve, reject };
    opts.signal?.addEventListener("abort", () => {
      rec.aborted = true;
      reject(Object.assign(new Error("Aborted"), { name: "AbortError" }));
    });
    inflight.push(rec);
  });
  const page = { rows: db.slice(0, 220), kind: "", next: `${db[219].ms}:${db[219].id}` };
  const loader = vm.runInNewContext([
    groupsCode,
    sideGroupsCode,
    "function readOnOpen() {}",
    loaderCode,
    "({ loadLifecycle })",
  ].join("\n"), {
    lifecycle: { stopped: { rows: [], kind: null, next: "" }, archived: page },
    lifecycleCounts: { kind: "", counts: { stopped: 0, archived: 260, archived_total: 260 } },
    sideView: "status",
    sideKind: "",
    sideFold: { "status:archived": false },
    api,
    AbortController, URLSearchParams,
    document: { hidden: false },
    setInterval() {},
    console: { warn() {} },
    toast() {},
    renderSessions() {},
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    store: { get: (k, d) => ({ sideView: "status", sideKind: "", sideFold: { "status:archived": false } }[k] ?? d), set() {} },
  });

  // 1. Suspend load-more that will later deliver stale s-250 at 03:29:10Z (version 1).
  const staleS250 = {
    id: "s-250",
    kind: "codex",
    archived_at: "2026-12-21T03:29:10.000Z",
    version: 1,
    ms: Date.parse("2026-12-21T03:29:10.000Z"),
  };
  const morePromise = loader.loadLifecycle("archived", true);
  assert.equal(inflight.length, 1);

  // 2. Re-archive s-250 to the top of the list at 03:33:21Z (version 2) and finish refresh FIRST.
  const freshS250 = {
    id: "s-250",
    kind: "codex",
    archived_at: "2026-12-21T03:33:21.000Z",
    version: 2,
    ms: Date.parse("2026-12-21T03:33:21.000Z"),
  };
  const refreshedDb = [freshS250, ...db.filter((r) => r.id !== "s-250")];
  const refreshPromise = loader.loadLifecycle("archived", false);
  assert.equal(inflight.length, 2);
  inflight[1].resolve({ sessions: refreshedDb.slice(0, 200), next: `${refreshedDb[199].ms}:${refreshedDb[199].id}` });
  await new Promise(setImmediate);
  assert.equal(inflight.length, 3);
  inflight[2].resolve({ sessions: refreshedDb.slice(200, 221), next: `${refreshedDb[220].ms}:${refreshedDb[220].id}` });
  await refreshPromise;
  assert.equal(page.rows[0].id, "s-250");
  assert.equal(page.rows[0].archived_at, "2026-12-21T03:33:21.000Z");

  // 3. Stale load-more finally resolves with s-221..s-249 + stale s-250 (03:29:10Z, version 1).
  const stalePage = [...db.slice(220, 249), staleS250];
  inflight[0].resolve({ sessions: stalePage, next: `${staleS250.ms}:${staleS250.id}` });
  await morePromise;

  assert.equal(page.rows[0].id, "s-250", "s-250 stays at index 0");
  assert.equal(page.rows[0].archived_at, "2026-12-21T03:33:21.000Z", "stale load-more must not roll back fresher archived_at");
  assert.equal(page.rows[0].version, 2, "newer version wins on overlap");
  assert.equal(page.rows.filter((r) => r.id === "s-250").length, 1, "no duplicate s-250 entry");
  for (let i = 1; i < page.rows.length; i++) {
    const prevMs = Date.parse(page.rows[i - 1].archived_at);
    const curMs = Date.parse(page.rows[i].archived_at);
    assert.ok(
      prevMs > curMs || (prevMs === curMs && page.rows[i - 1].id > page.rows[i].id),
      `rows must remain strictly sorted desc at index ${i}: ${page.rows[i - 1].id} vs ${page.rows[i].id}`,
    );
  }
  assert.equal(page.next, `${staleS250.ms}:${staleS250.id}`, "cursor advances to the deeper boundary");
});

test("deep archived refresh beyond 4,200 rows continues across batches without truncating or rewinding cursor", async () => {
  const baseMs = 1_800_000_000_000;
  const mkArchived = (i) => {
    const ms = baseMs - i * 1000;
    return {
      id: `s-${String(i).padStart(5, "0")}`,
      kind: "codex",
      archived_at: new Date(ms).toISOString(),
      version: 1,
      ms,
    };
  };
  let db = Array.from({ length: 4250 }, (_, idx) => mkArchived(idx + 1));
  let reqCount = 0;
  const api = async (path) => {
    if (path.startsWith("/api/session-lifecycle/counts")) return { stopped: 0, archived: db.length, archived_total: db.length };
    reqCount++;
    const q = new URLSearchParams(path.split("?")[1] || "");
    const limit = Math.min(200, Math.max(20, Number(q.get("limit")) || 20));
    let startIdx = 0;
    const before = q.get("before");
    if (before) {
      const [stamp, id] = before.split(":");
      const ms = Number(stamp);
      startIdx = db.findIndex((row) => row.ms < ms || (row.ms === ms && row.id < id));
      if (startIdx < 0) return { sessions: [], next: "" };
    }
    const slice = db.slice(startIdx, startIdx + limit);
    const hasMore = startIdx + limit < db.length;
    const last = slice.at(-1);
    return { sessions: slice, next: hasMore && last ? `${last.ms}:${last.id}` : "" };
  };
  const origCursor = `${db[4219].ms}:s-04220`;
  const page = { rows: db.slice(0, 4220), kind: "", next: origCursor };
  const loader = vm.runInNewContext([
    groupsCode,
    sideGroupsCode,
    "function readOnOpen() {}",
    loaderCode,
    "({ loadLifecycle })",
  ].join("\n"), {
    lifecycle: { stopped: { rows: [], kind: null, next: "" }, archived: page },
    lifecycleCounts: { kind: "", counts: { stopped: 0, archived: db.length, archived_total: db.length } },
    sideView: "status",
    sideKind: "",
    sideFold: { "status:archived": false },
    api,
    AbortController, URLSearchParams,
    document: { hidden: false },
    setInterval() {},
    console: { warn() {} },
    toast() {},
    renderSessions() {},
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    store: { get: (k, d) => ({ sideView: "status", sideKind: "", sideFold: { "status:archived": false } }[k] ?? d), set() {} },
  });

  await loader.loadLifecycle("archived", false);
  assert.equal(page.rows.length, 4220, "all 4,220 visited rows survive refresh past the 20-chunk batch boundary");
  assert.equal(page.rows[4219].id, "s-04220");
  assert.equal(page.next, origCursor, "cursor stays at s-04220 and never rewinds to s-04200");
  assert.equal(reqCount, 22, "head 200 + 20 chunks of 200 + final chunk of 20 = 22 requests");

  // Deleting s-04210 in the deep >4,200 tail is also revalidated and removed cleanly.
  db = db.filter((row) => row.id !== "s-04210");
  await loader.loadLifecycle("archived", false);
  assert.equal(page.rows.some((row) => row.id === "s-04210"), false, "deleted deep tail row s-04210 is removed");
  assert.equal(page.rows.some((row) => row.id === "s-04220"), true, "live deep tail row s-04220 stays visible");
  assert.ok(page.rows.length >= 4219);
});

test("in-flight load-more spanning a session-lifecycle event discards stale deleted rows and refetches from current cursor", async () => {
  const baseMs = 1_800_000_000_000;
  const mkArchived = (i) => {
    const ms = baseMs - i * 1000;
    return {
      id: `s-${String(i).padStart(5, "0")}`,
      kind: "codex",
      archived_at: new Date(ms).toISOString(),
      version: 1,
      ms,
    };
  };
  let db = Array.from({ length: 260 }, (_, idx) => mkArchived(idx + 1));
  let holdFirstMore = true;
  let releaseHeldMore = null;
  const queryServer = (path) => {
    const q = new URLSearchParams(path.split("?")[1] || "");
    const limit = Math.min(200, Math.max(20, Number(q.get("limit")) || 20));
    let list = db;
    const before = q.get("before");
    if (before) {
      const [stamp, id] = before.split(":");
      const ms = Number(stamp);
      list = db.filter((row) => row.ms < ms || (row.ms === ms && row.id < id));
    }
    const slice = list.slice(0, limit);
    const hasMore = list.length > limit;
    const last = slice.at(-1);
    return { sessions: slice, next: hasMore && last ? `${last.ms}:${last.id}` : "" };
  };
  const api = (path) => {
    if (path.startsWith("/api/session-lifecycle/counts")) {
      return Promise.resolve({ stopped: 0, archived: db.length, archived_total: db.length });
    }
    const snap = queryServer(path);
    if (path.includes("before=") && holdFirstMore) {
      holdFirstMore = false;
      return new Promise((resolve) => { releaseHeldMore = () => resolve(snap); });
    }
    return Promise.resolve(snap);
  };
  const lifecycleChangedCode = sliceBetween("  async function lifecycleChanged()", "  async function unarchiveLifecycle(");
  const page = { rows: db.slice(0, 220), kind: "", next: `${db[219].ms}:s-00220` };
  const runner = vm.runInNewContext([
    groupsCode,
    sideGroupsCode,
    "function readOnOpen() {}",
    loaderCode,
    lifecycleChangedCode,
    "({ loadLifecycle, lifecycleChanged })",
  ].join("\n"), {
    lifecycle: { stopped: { rows: [], kind: null, next: "" }, archived: page },
    lifecycleCounts: { kind: "", counts: { stopped: 0, archived: db.length, archived_total: db.length } },
    sideView: "status",
    sideKind: "",
    sideFold: { "status:archived": false },
    view: "collie",
    extCur: "",
    loadMarks() {},
    api,
    AbortController, URLSearchParams,
    document: { hidden: false },
    setInterval() {},
    console: { warn() {} },
    toast() {},
    renderSessions() {},
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    store: { get: (k, d) => ({ sideView: "status", sideKind: "", sideFold: { "status:archived": false } }[k] ?? d), set() {} },
  });

  // 1. Start load-more which captures pre-deletion s-00221..s-00240 (including s-00230) and suspends.
  const morePromise = runner.loadLifecycle("archived", true);
  assert.ok(releaseHeldMore, "pre-deletion load-more snapshot is captured and held");

  // 2. Delete s-00230 on another device, emit session-lifecycle event, wait for refresh to finish.
  db = db.filter((row) => row.id !== "s-00230");
  await runner.lifecycleChanged();
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(page.rows.length, 220);

  // 3. Release stale pre-deletion load-more response (which still contains s-00230).
  releaseHeldMore();
  await morePromise;

  assert.equal(page.rows.some((row) => row.id === "s-00230"), false, "deleted s-00230 must NEVER resurrect from stale pre-event load-more");
  assert.equal(page.rows.length, 240, "post-event refetch loads 20 live rows beyond 220");
  assert.equal(page.rows.at(-1).id, "s-00241", "replacement page advances past deleted s-00230 to s-00241");
});
