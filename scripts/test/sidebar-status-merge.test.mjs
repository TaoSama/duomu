import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n(lang = "zh") {
  const dict = {};
  const ctx = {
    globalThis: {},
  };
  ctx.globalThis.CollieI18n = {
    add(entries) { Object.assign(dict, entries); },
    t(key, vars, fallback) {
      const pair = dict[key];
      let out = pair ? pair[lang === "en" ? 1 : 0] : (fallback ?? key);
      if (vars) out = String(out).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? ""));
      return out;
    },
    localizeServerText: (s) => s,
    isEn: () => lang === "en",
  };
  vm.runInNewContext(readWeb("i18n-core.js"), ctx);
  vm.runInNewContext(readWeb("i18n-sessions.js"), ctx);
  return ctx.globalThis.CollieI18n;
}

// Load the real Feishu task module: the sidebar tests drive its genuine
// partition, fade-window and connector-predicate logic instead of stubbing it.
function loadLarkModule() {
  let exported;
  vm.runInNewContext(readWeb("app-sidebar-lark-tasks.js"), {
    collieApp: {
      register(gen) {
        const it = gen({});
        exported = it.next().value;
        it.next();
      },
    },
  });
  return exported;
}
const lark = loadLarkModule();

function createRuntime({
  lang = "zh",
  sideView = "status",
  sideKind = "",
  readOnly = false,
  agents = [],
  shells = [],
  ext = [],
  hist = [],
  marks = {},
  leaders = [],
  workers = [],
  machines = [{ id: "", name: "hub", local: true, online: true }, { id: "host-a", name: "host-a", online: true }],
  view = "collie",
  current = "",
  extCur = "",
  realOffline = false,
  storeSeed = {},
} = {}) {
  const i18n = makeI18n(lang);
  const saved = { sideView, sideKind, sideFold: {}, ...storeSeed };
  const apiCalls = [];
  const elements = {
    "#side-groups": { _html: "", innerHTML: "", addEventListener() {} },
    "#side-view": { _html: "", innerHTML: "" },
    "#side-only": { _html: "", innerHTML: "", hidden: false },
    "#side-search-input": { value: "" },
    "#side-search-clear": { hidden: true },
    "#side-batch-read": { title: "", setAttribute() {} },
    "#side-batch-unread-dot": { hidden: true },
  };
  const shared = {
    $: (sel) => elements[sel] || { addEventListener() {}, focus() {}, classList: { toggle() {}, add() {}, remove() {} }, style: {} },
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    store: {
      get: (k, d) => (k in saved ? JSON.parse(JSON.stringify(saved[k])) : d),
      set: (k, v) => { saved[k] = JSON.parse(JSON.stringify(v)); },
    },
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    SIDE_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"], ["term", "终端"]],
    KIND_LABEL: { claude: "claude", codex: "codex", agy: "antigravity" },
    STATUS_LABEL: {
      idle: "空闲", working: "工作中", compacting: "正在压缩上下文", waiting: "在等后台任务",
      blocked: "等你确认", done: "已完成", unknown: "运行中", starting: "启动中",
    },
    RECENT_N: 8,
    FOLDER_SVG: "<svg></svg>",
    ICON_PIN: "<svg></svg>",
    CTX_ICONS: { archive: "<svg></svg>" },
    prefs: { readOnly: () => readOnly },
    shortKind: (k) => (k === "antigravity" ? "agy" : k || ""),
    isLocalRouter: (a) => !!a.is_router && !a.hub,
    isRouterHistory: (h) => !!h.is_router,
    isWorker: (name) => workers.some((w) => w.name === name),
    workerOwnsPane: (w, v) => w.pane_id === v.pane_id,
    workerStatus: (w, v) => w.status || v.status,
    byTopic: () => false,
    autoName: () => false,
    recoveryStatus: () => false,
    title: (v) => v.topic || v.name || v.pane_id,
    termName: (v) => v.name || v.pane_id,
    extName: (e) => e.title || e.id,
    histName: (h) => h.title || h.topic || h.id,
    sessionGlyph: (k) => `<i>${k}</i>`,
    glyph: (v) => `<i>${v.kind || "shell"}</i>`,
    machineName: (id) => machines.find((m) => m.id === (id || ""))?.name || id || "hub",
    base: (p) => String(p || "").split("/").filter(Boolean).pop() || "",
    tilde: (p) => String(p || ""),
    sideQuery: "",
    highlightSide: (s) => String(s ?? ""),
    rowMatchesQuery: () => true,
    projectLabelMatches: () => false,
    repoOf: (p) => String(p || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectLabelOf: (r) => String(r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").filter(Boolean).pop() || "",
    rowProjectKey: (r) => (r.machine || "") + "\n" + String(r.projectDir || r.cwd || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, "").split("/").filter(Boolean).pop(),
    isDerivedRow: (r) => !!r.cwd && r.cwd !== String(r.cwd).replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    projectPin: () => false,
    derivedOpen: () => false,
    sideAllRows: [],
    sideVisibleRows: [],
    isRowUnread: (r) => !!r?.mark?.unread || (r?.src === "pane" && r?.status === "done"),
    isSideComposing: () => false,
    // Test doubles: the real renderers live in app-sidebar-projects.js and are
    // covered by sidebar-projects tests; keep the data-fold shell and row HTML.
    renderProjectGroup: (g, ctx = {}) => {
      const fk = "p:" + g.key;
      const folded = fk in (ctx.sideFold || {}) ? ctx.sideFold[fk] : false;
      return `<details class="group proj" data-fold="${fk}" data-dflt="0" ${folded ? "" : "open"}><summary><h2>${g.label}</h2></summary><ul class="list">${g.rows.map((r) => r.html).join("")}</ul></details>`;
    },
    ago: (t) => (t ? "1m" : ""),
    isArchivedHistory: (h) => !!h?.archived_at,
    archiveLabel: () => "",
    rememberShareTargets() {},
    draftSources: "",
    missingSince: new Map(),
    draftMissingFromLists: () => false,
    scheduleDraftPrune() {},
    sharePicker: { refresh() {} },
    // The offline cache and multi-select live in their own modules (covered by sidebar-offline tests and the browser check).
    withOfflineCache: (rows) => rows,
    machineColor: () => "",
    markOffline: (rows) => rows,
    syncSideSelect() {},
    // Real Feishu partition module so synthetic-task eligibility exercises the
    // same visibility/fade/pin predicates as production, not a test stub.
    partitionLarkTaskRows: lark.partitionLarkTaskRows,
    larkTaskGroup: () => null,
    placeLarkGroup: (groups, group) => {
      if (!group) return groups;
      const at = groups.findIndex((g) => g.key === "pinned");
      groups.splice(at < 0 ? 0 : at + 1, 0, group);
      return groups;
    },
    larkMatchesTerms: () => true,
    queryTerms: () => [],
    LARK_TASK_FOLD_KEY: lark.LARK_TASK_FOLD_KEY,
    larkConvExt: lark.larkConvExt,
    localState: { ok: true },
    localShareStateReady: true,
    localExtReady: true,
    state: { ok: true, agents, shells, machines },
    ext,
    hist,
    sup: { workers, leaders },
    view,
    current,
    extCur,
    lastSideRow: "",
    api: async (path, opts) => { apiCalls.push({ path, body: opts?.body }); return { marks }; },
    toast() {},
    setMark: async () => {},
  };

  // Load sidebar row HTML helpers, status ordering helpers, and session lifecycle module.
  const sidebarSrc = readWeb("app-sidebar.js");
  const startHTML = sidebarSrc.indexOf("  const schedIco =");
  const endHTML = sidebarSrc.indexOf("  const localMachineLabel =", startHTML);
  const sidebarHelpers = vm.runInNewContext([
    sidebarSrc.slice(startHTML, endHTML)
      .replace(/\(0, shared\.([$\w]+)\)/g, "shared.$1"),
    "({ sessionRowHTML, sideSessionHTML, panePresentation })",
  ].join("\n"), {
    shared,
    collieIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` },
    globalThis: { CollieI18n: i18n },
    machineName: shared.machineName,
    isCollieOwned: (v) => shared.isLocalRouter(v) || shared.isWorker(v.name),
  });
  Object.assign(shared, sidebarHelpers);

  const timeCtx = { window: {} };
  vm.runInNewContext(readWeb("time.js"), timeCtx);
  const registerModule = (filename) => {
    let mod;
    vm.runInNewContext(readWeb(filename), {
      collieApp: { register: (fn) => { mod = fn; } },
      globalThis: { CollieI18n: i18n, collieTime: timeCtx.window.collieTime },
      CSS: { escape: (s) => s },
      // The Feishu task folder reads its connector logo cache from window.
      window: {},
      document: { addEventListener() {} },
    });
    const gen = mod(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  };
  if (realOffline) registerModule("app-sidebar-offline.js");
  registerModule("app-sidebar-status.js");
  registerModule("app-sidebar-session-lifecycle.js");
  shared.marks = marks;

  const extractGroupHTML = (foldKey) => {
    const html = elements["#side-groups"].innerHTML;
    const re = new RegExp(`<details[^>]+data-fold="${foldKey.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}"[\\s\\S]*?<\\/details>`);
    return html.match(re)?.[0] || "";
  };
  const extractRowIds = (html) => [...html.matchAll(/<a\b[^>]*\bdata-row="([^"]+)"/g)].map((m) => m[1]);
  const extractTopLevelRowIds = (groupHtml) => {
    const stripped = groupHtml.replace(/<ul class="list leader-tree"[\s\S]*?<\/ul>/g, "");
    return extractRowIds(stripped);
  };

  return {
    shared, elements, extractGroupHTML, extractRowIds, extractTopLevelRowIds, saved, apiCalls,
    render() { shared.renderSessions(); return elements["#side-groups"].innerHTML; },
  };
}

const iso = (min) => new Date(Date.UTC(2026, 11, 8, 10, min, 0)).toISOString();

test("status view puts all unread before running with a B2 status-sublabel divider when both exist", () => {
  const rt = createRuntime({
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "a1", kind: "codex", status: "done", done_since: iso(50), human_at: iso(20), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w2:p1", workspace_id: "w2", workspace_number: 2, name: "a2", kind: "claude", status: "working", human_at: iso(40), cwd: "/repo/a", is_agent: true, machine: "", session: "s2" },
      { pane_id: "w3:p1", workspace_id: "w3", workspace_number: 3, name: "a3", kind: "agy", status: "waiting", human_at: iso(25), cwd: "/repo/b", is_agent: true, machine: "", session: "s3" },
      { pane_id: "w4:p1", workspace_id: "w4", workspace_number: 4, name: "a4", kind: "codex", status: "idle", human_at: iso(10), cwd: "/repo/b", is_agent: true, machine: "", session: "s4" },
    ],
    ext: [
      { id: "x-run", kind: "claude", live: true, status: "working", can_send: true, human_at: iso(35), started: iso(5), updated: iso(59), cwd: "/repo/a", machine: "", session: "sx1", app: "VS Code" },
      { id: "x-unread", kind: "codex", live: false, status: "idle", can_send: true, human_at: iso(15), started: iso(5), updated: iso(59), cwd: "/repo/a", machine: "", session: "sx2", app: "Codex Desktop" },
    ],
    hist: [
      { id: "h-unread", kind: "claude", ended: iso(30), human_at: iso(12), cwd: "/repo/a", machine: "", session: "sh1" },
    ],
    marks: {
      "|codex|s4": { unread: true, unread_at: iso(45) },
      "|codex|sx2": { unread: true, unread_at: iso(28) },
      "|claude|sh1": { unread: true }, // legacy unread=true, unread_at=0 -> falls back to ended_at (iso 30)
    },
  });
  const html = rt.render();
  assert.doesNotMatch(html, /data-fold="status:done"/);
  assert.doesNotMatch(html, /class="sublabel"/);
  assert.doesNotMatch(html, /inline-filter|if-pill/);

  const goingHtml = rt.extractGroupHTML("status:going");
  assert.match(goingHtml, /<span class="gname">进行中<\/span>/);
  assert.match(goingHtml, /<span class="cd-unread">4 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-run">3 在跑<\/span>/);
  assert.equal((goingHtml.match(/<li class="status-sublabel" role="presentation">正在运行<\/li>/g) || []).length, 1);

  // Plan B2 tiered order:
  // All unread first: w1:p1 (done_since 50) > w4:p1 (unread_at 45) > h:h-unread (ended 30) > x-unread (unread_at 28, NOT updated 59)
  // Then B2 status-sublabel divider, then all running: w2:p1 (human_at 40) > x-run (human_at 35, NOT updated 59) > w3:p1 (human_at 25)
  assert.deepEqual(rt.extractRowIds(goingHtml), ["w1:p1", "w4:p1", "h:h-unread", "x-unread", "w2:p1", "x-run", "w3:p1"]);
  const sepIdx = goingHtml.indexOf('<li class="status-sublabel" role="presentation">正在运行</li>');
  assert.ok(sepIdx > goingHtml.indexOf('data-row="x-unread"') && sepIdx < goingHtml.indexOf('data-row="w2:p1"'));
  assert.match(goingHtml, /class="item status-unread"[^>]*data-row="w1:p1"[\s\S]*?<div class="sub">codex · hub · a<\/div>/);
  assert.match(goingHtml, /data-row="w2:p1"[\s\S]*?<div class="sub">claude · hub · a<\/div>/);
  assert.match(goingHtml, /data-row="x-run"[\s\S]*?<div class="sub">VS Code<\/div>/);
  assert.match(goingHtml, /data-row="w3:p1"[\s\S]*?<div class="sub">antigravity · hub · b<\/div>/);
  assert.doesNotMatch(goingHtml, /sub-st|st-done|st-run|完成未看/);
  for (const [, subText] of goingHtml.matchAll(/<div class="sub">([\s\S]*?)<\/div>/g)) {
    assert.doesNotMatch(subText, /^\s*·|完成未看|正在运行|等后台任务|在干活/);
  }
});

test("single-segment counts and bilingual EN copy work when only unread or only running remain", () => {
  const onlyUnread = createRuntime({
    lang: "en",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", name: "a1", kind: "codex", status: "done", done_since: iso(20), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
    ],
  });
  const uHtml = onlyUnread.extractGroupHTML("status:going");
  assert.match(onlyUnread.render() && onlyUnread.extractGroupHTML("status:going"), /<span class="gname">Running<\/span>/);
  assert.equal(uHtml, ""); // before render
  const renderedU = onlyUnread.extractGroupHTML("status:going");
  assert.match(renderedU, /<span class="cd-unread">1 unread<\/span>/);
  assert.doesNotMatch(renderedU, /cd-run|cd-sep|status-sublabel/);
  assert.match(renderedU, /class="item status-unread"[\s\S]*?<div class="sub">codex · hub · a<\/div>/);
  assert.doesNotMatch(renderedU, /sub-st|Finished unread/);

  const onlyRunning = createRuntime({
    lang: "en",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", name: "a1", kind: "claude", status: "working", human_at: iso(20), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w2:p1", workspace_id: "w2", name: "a2", kind: "agy", status: "waiting", human_at: iso(15), cwd: "/repo/a", is_agent: true, machine: "", session: "s2" },
    ],
    ext: [
      { id: "x1", kind: "codex", live: true, status: "working", can_send: true, human_at: iso(10), started: iso(5), cwd: "/repo/a", machine: "", session: "sx1" },
    ],
  });
  onlyRunning.render();
  const renderedR = onlyRunning.extractGroupHTML("status:going");
  assert.match(renderedR, /<span class="cd-run">3 running<\/span>/);
  assert.doesNotMatch(renderedR, /cd-unread|cd-sep|status-sublabel/);
  assert.match(renderedR, /<div class="sub">claude · hub · a<\/div>/);
  assert.match(renderedR, /<div class="sub">antigravity · hub · a<\/div>/);
  assert.match(renderedR, /<div class="sub">codex<\/div>/);
  assert.doesNotMatch(renderedR, /sub-st|Waiting on background/);
});

test("status priority puts blocked > running (beats manual unread) > unread, with zero jitter on noise", () => {
  const agents = [
    { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "run-1", kind: "claude", status: "working", human_at: iso(40), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
    { pane_id: "w2:p1", workspace_id: "w2", workspace_number: 2, name: "run-2", kind: "codex", status: "waiting", human_at: iso(30), cwd: "/repo/a", is_agent: true, machine: "", session: "s2" },
    { pane_id: "w3:p1", workspace_id: "w3", workspace_number: 3, name: "quiet", kind: "claude", status: "blocked", quiet_ask: true, human_at: iso(20), cwd: "/repo/a", is_agent: true, machine: "", session: "s3" },
  ];
  const ext = [
    { id: "x1", kind: "codex", live: true, status: "working", can_send: true, human_at: iso(35), started: iso(5), updated: iso(36), cwd: "/repo/a", machine: "", session: "sx1" },
  ];
  const marks = {
    "|claude|s1": { unread: true, unread_at: iso(55), at: iso(55) }, // running strictly beats manual unread!
  };
  const rt = createRuntime({ agents, ext, marks });
  rt.render();
  const baseline = rt.extractRowIds(rt.extractGroupHTML("status:going"));
  assert.deepEqual(baseline, ["w1:p1", "x1", "w2:p1", "w3:p1"]);
  // w1:p1 is running, NOT unread, so count is 4 running / 0 unread.
  assert.match(rt.extractGroupHTML("status:going"), /<span class="cd-run">4 在跑<\/span>/);
  assert.doesNotMatch(rt.extractGroupHTML("status:going"), /cd-unread/);

  // Inject background noise: streaming updated, micro-state flips, quiet_ask, mark.at change, scheduled flag.
  ext[0].updated = iso(59);
  agents[0].status = "compacting";
  agents[1].status = "starting";
  agents[2].status = "working";
  agents[2].quiet_ask = false;
  agents[0].scheduled = true;
  marks["|claude|s1"].title = "Renamed";
  marks["|claude|s1"].at = iso(59);
  rt.render();
  assert.deepEqual(rt.extractRowIds(rt.extractGroupHTML("status:going")), baseline);
});

test("missing times sort after timed rows and tie-breakers are locale-independent with workspace 0 valid", () => {
  const same = iso(20);
  const rt = createRuntime({
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "ws1", kind: "codex", status: "working", human_at: same, cwd: "/r", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w0:p1", workspace_id: "w0", workspace_number: 0, name: "ws0", kind: "codex", status: "working", human_at: same, cwd: "/r", is_agent: true, machine: "", session: "s0" },
      { pane_id: "w2:p1@host-a", workspace_id: "w2@host-a", workspace_number: 2, name: "rem", kind: "codex", status: "working", human_at: same, cwd: "/r", is_agent: true, machine: "host-a", session: "sr" },
      { pane_id: "w9:p1", workspace_id: "w9", workspace_number: 9, name: "notime", kind: "codex", status: "working", cwd: "/r", is_agent: true, machine: "", session: "sn" },
    ],
    ext: [
      { id: "x-same", kind: "codex", live: true, status: "working", can_send: true, human_at: same, cwd: "/r", machine: "", session: "sx" },
    ],
    hist: [
      { id: "h-same", kind: "codex", ended: same, cwd: "/r", machine: "", session: "sh" },
    ],
    marks: {
      "|codex|sh": { unread: true }, // unread_at=0 -> fallback ended=same
    },
  });
  rt.render();
  // Same timestamp order under Plan B2:
  // Unread first (h:h-same), then running with tie-breakers:
  // machine "" < "host-a"; within "": pane (ws 0 < ws 1) < ext; untimed w9:p1 last.
  assert.deepEqual(rt.extractRowIds(rt.extractGroupHTML("status:going")), [
    "h:h-same", "w0:p1", "w1:p1", "x-same", "w2:p1@host-a", "w9:p1",
  ]);
});

test("cross-state leader children break out of leader-tree while same-state children stay nested", () => {
  const agents = [
    { pane_id: "p-root", workspace_id: "w1", workspace_number: 1, name: "root", kind: "claude", status: "working", human_at: iso(30), cwd: "/r", is_agent: true, machine: "", session: "s-root" },
    { pane_id: "p-run-kid", workspace_id: "w2", workspace_number: 2, name: "kid-run", kind: "codex", status: "working", human_at: iso(25), cwd: "/r", is_agent: true, machine: "", session: "s-k1" },
    { pane_id: "p-done-kid", workspace_id: "w3", workspace_number: 3, name: "kid-done", kind: "codex", status: "done", done_since: iso(45), cwd: "/r", is_agent: true, machine: "", session: "s-k2" },
    { pane_id: "p-blk-kid", workspace_id: "w4", workspace_number: 4, name: "kid-blk", kind: "codex", status: "blocked", human_at: iso(40), cwd: "/r", is_agent: true, machine: "", session: "s-k3" },
  ];
  const leaders = [
    { id: "L1", pane: "p-root", title: "Goal Root", machine_name: "hub", alias: "cc" },
    { id: "L2", parent: "L1", pane: "p-run-kid", title: "Running Child", machine_name: "hub", alias: "cx" },
    { id: "L3", parent: "L1", pane: "p-done-kid", title: "Unread Child", machine_name: "hub", alias: "cx" },
    { id: "L4", parent: "L1", pane: "p-blk-kid", title: "Blocked Child", machine_name: "hub", alias: "cx" },
  ];
  const rt = createRuntime({ agents, leaders });
  rt.render();

  const attnHtml = rt.extractGroupHTML("status:attn");
  const goingHtml = rt.extractGroupHTML("status:going");
  assert.deepEqual(rt.extractRowIds(attnHtml), ["p-blk-kid"]);
  // Top-level rows in going: promoted unread child p-done-kid AND running parent p-root (p-run-kid stays nested inside .leader-tree).
  assert.deepEqual(rt.extractTopLevelRowIds(goingHtml), ["p-done-kid", "p-root"]);
  // Nested inside .leader-tree: only same-state running child p-run-kid.
  const treeHtml = goingHtml.match(/<ul class="list leader-tree"[\s\S]*?<\/ul>/)?.[0] || "";
  assert.deepEqual(rt.extractRowIds(treeHtml), ["p-run-kid"]);
  // Counts include both top-level and nested rows: 1 unread, 2 running.
  assert.match(goingHtml, /<span class="cd-unread">1 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-run">2 在跑<\/span>/);
});

test("external blocked respects readOnlyHidden, promotes to attn in status view, and has zero leakage to project views", () => {
  const agents = [
    { pane_id: "p-root", workspace_id: "w1", workspace_number: 1, name: "root", kind: "claude", status: "working", human_at: iso(30), cwd: "/work/app", is_agent: true, machine: "", session: "s-root" },
    { pane_id: "p-done-kid", workspace_id: "w2", workspace_number: 2, name: "kid-done", kind: "codex", status: "done", done_since: iso(45), cwd: "/work/app", is_agent: true, machine: "", session: "s-k2" },
  ];
  const leaders = [
    { id: "L1", pane: "p-root", title: "Goal Root", machine_name: "hub", alias: "cc" },
    { id: "L2", parent: "L1", pane: "p-done-kid", title: "Done Child", machine_name: "hub", alias: "cx" },
  ];
  const ext = [
    { id: "x-blk-ro", kind: "codex", live: true, status: "blocked", can_send: false, human_at: iso(50), started: iso(10), updated: iso(50), cwd: "/work/infra", machine: "host-a", session: "s-ro" },
    { id: "x-blk-rw", kind: "codex", live: true, status: "blocked", can_send: true, human_at: iso(48), started: iso(10), updated: iso(48), cwd: "/work/infra", project_dir: "/work/repo/.claude/worktrees/w1", machine: "host-a", session: "s-rw" },
    { id: "x-live-idle", kind: "codex", live: true, status: "idle", can_send: true, started: iso(5), updated: iso(10), cwd: "/work/repo", machine: "", session: "s-li" },
    { id: "x-ended", kind: "codex", live: false, status: "idle", can_send: true, started: iso(5), updated: iso(20), cwd: "/work/repo", machine: "", session: "s-end" },
  ];

  // 1. Status view with readOnly=false and sideKind="claude":
  // x-blk-ro is filtered out by readOnlyHidden; x-blk-rw promotes to attn and bypasses kind filter.
  const statusRt = createRuntime({ sideView: "status", sideKind: "claude", readOnly: false, agents, ext, leaders });
  statusRt.render();
  assert.deepEqual(statusRt.extractRowIds(statusRt.extractGroupHTML("status:attn")), ["x-blk-rw"]);
  assert.doesNotMatch(statusRt.extractGroupHTML("status:going"), /x-blk-rw|x-blk-ro/);

  // 2. Project ("all") view: zero leakage!
  // - x-blk-rw stays in its project directory (repoOf(project_dir) -> "repo"), NOT in status:attn
  // - x-live-idle (rank 9, t=10) and x-ended (rank 9, t=20) sort by baseline t desc (x-ended before x-live-idle)
  // - Native leader tree nests p-done-kid under p-root even though states differ
  // - No .status-unread class or .sub-st prefix anywhere
  const allRt = createRuntime({ sideView: "all", readOnly: false, agents, ext, leaders });
  const allHtml = allRt.render();
  assert.equal(allRt.extractGroupHTML("status:attn"), "");
  assert.doesNotMatch(allHtml, /status-unread|sub-st|count-dual/);
  const repoLocal = allRt.extractGroupHTML("p:\nrepo");
  assert.deepEqual(allRt.extractRowIds(repoLocal), ["x-ended", "x-live-idle"]);
  const repoRemote = allRt.extractGroupHTML("p:host-a\nrepo");
  assert.deepEqual(allRt.extractRowIds(repoRemote), ["x-blk-rw"]);
  const appGroup = allRt.extractGroupHTML("p:\napp");
  assert.deepEqual(allRt.extractTopLevelRowIds(appGroup), ["p-root"]);
  const appTree = appGroup.match(/<ul class="list leader-tree"[\s\S]*?<\/ul>/)?.[0] || "";
  assert.deepEqual(allRt.extractRowIds(appTree), ["p-done-kid"]);
});

test("live external session with omitted status is classified as running and counted without subtitle prefix", () => {
  const agents = [
    { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "done-1", kind: "codex", status: "done", done_since: iso(25), cwd: "/r", is_agent: true, machine: "", session: "s1" },
  ];
  const ext = [
    { id: "codex-99", kind: "codex", live: true, can_send: true, human_at: iso(30), started: iso(20), cwd: "/r", machine: "", session: "sx-omit" },
  ];
  const rt = createRuntime({ sideView: "status", agents, ext });
  rt.render();
  const goingHtml = rt.extractGroupHTML("status:going");
  assert.deepEqual(rt.extractRowIds(goingHtml), ["w1:p1", "codex-99"]);
  assert.match(goingHtml, /<li class="status-sublabel" role="presentation">正在运行<\/li>/);
  assert.match(goingHtml, /<span class="cd-unread">1 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-run">1 在跑<\/span>/);
  const omitRow = goingHtml.match(/<li[^>]*><a[^>]*data-row="codex-99"[\s\S]*?<\/li>/)?.[0] || "";
  assert.match(omitRow, /<div class="sub">codex<\/div>/);
  assert.match(omitRow, /<span class="dot unknown" title="正在运行"><\/span>/);
  assert.doesNotMatch(omitRow, /sub-st/);
});

test("same-state blocked leader parent and child remain nested in attn while cross-state blocked child breaks tree", () => {
  const agents = [
    { pane_id: "p-blk-root", workspace_id: "w1", workspace_number: 1, name: "blk-root", kind: "claude", status: "blocked", human_at: iso(40), cwd: "/r", is_agent: true, machine: "", session: "s-br" },
    { pane_id: "p-blk-kid", workspace_id: "w2", workspace_number: 2, name: "blk-kid", kind: "codex", status: "blocked", human_at: iso(35), cwd: "/r", is_agent: true, machine: "", session: "s-bk" },
    { pane_id: "p-run-root", workspace_id: "w3", workspace_number: 3, name: "run-root", kind: "claude", status: "working", human_at: iso(30), cwd: "/r", is_agent: true, machine: "", session: "s-rr" },
    { pane_id: "p-cross-blk", workspace_id: "w4", workspace_number: 4, name: "cross-blk", kind: "codex", status: "blocked", human_at: iso(25), cwd: "/r", is_agent: true, machine: "", session: "s-cb" },
  ];
  const leaders = [
    { id: "LB1", pane: "p-blk-root", title: "Blocked Root", machine_name: "hub", alias: "cc" },
    { id: "LB2", parent: "LB1", pane: "p-blk-kid", title: "Blocked Child", machine_name: "hub", alias: "cx" },
    { id: "LR1", pane: "p-run-root", title: "Running Root", machine_name: "hub", alias: "cc" },
    { id: "LR2", parent: "LR1", pane: "p-cross-blk", title: "Cross Blocked Child", machine_name: "hub", alias: "cx" },
  ];
  const rt = createRuntime({ sideView: "status", agents, leaders });
  rt.render();

  const attnHtml = rt.extractGroupHTML("status:attn");
  assert.deepEqual(rt.extractTopLevelRowIds(attnHtml), ["p-blk-root", "p-cross-blk"]);
  const attnTree = attnHtml.match(/<ul class="list leader-tree"[\s\S]*?<\/ul>/)?.[0] || "";
  assert.deepEqual(rt.extractRowIds(attnTree), ["p-blk-kid"]);
});

test("live idle external session marked unread keeps dot.idle in all and machine views, dot.done only in status merged group", () => {
  const ext = [
    { id: "x-idle-unread", kind: "claude", live: true, status: "idle", can_send: true, started: iso(10), updated: iso(20), cwd: "/work/repo", machine: "", session: "s-iu" },
  ];
  const marks = {
    "|claude|s-iu": { unread: true, unread_at: iso(30), at: iso(30) },
  };

  for (const view of ["all", "m:"]) {
    const rt = createRuntime({ sideView: view, ext, marks });
    const html = rt.render();
    assert.match(html, /<span class="dot idle"/, `${view} view must keep .dot.idle`);
    assert.doesNotMatch(html, /<span class="dot done"/, `${view} view must not leak .dot.done`);
    assert.doesNotMatch(html, /status-unread|sub-st/);
  }

  const statusRt = createRuntime({ sideView: "status", ext, marks });
  statusRt.render();
  const goingHtml = statusRt.extractGroupHTML("status:going");
  assert.match(goingHtml, /<span class="dot done"/);
  assert.match(goingHtml, /status-unread/);
  assert.doesNotMatch(goingHtml, /sub-st|完成未看/);
});

test("unindexed external working session with zero started time stays at missing-time tail without jumping", () => {
  const agents = [
    { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "unread-1", kind: "codex", status: "done", done_since: iso(9), cwd: "/r", is_agent: true, machine: "", session: "s1" },
  ];
  const ext = [
    { id: "claude-4242", kind: "claude", live: true, status: "working", can_send: true, started: "0001-01-01T00:00:00Z", cwd: "/r", machine: "", session: "cd-1" },
  ];
  const rt = createRuntime({ sideView: "status", agents, ext });
  rt.render();
  const goingHtml = rt.extractGroupHTML("status:going");
  assert.deepEqual(rt.extractRowIds(goingHtml), ["w1:p1", "claude-4242"]);
  assert.match(goingHtml, /<span class="cd-unread">1 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-run">1 在跑<\/span>/);
  assert.doesNotMatch(goingHtml, /NaN|739/);
});

test("sidebar status view scope attribute is applied only in status view and cleared in all and machine views", () => {
  const agents = [
    { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "a1", kind: "codex", status: "working", human_at: iso(10), cwd: "/work/r", is_agent: true, machine: "", session: "s1" },
  ];
  for (const [view, wantAttr] of [["status", "status"], ["all", undefined], ["m:", undefined]]) {
    const sideEl = { dataset: {} };
    const rt = createRuntime({ sideView: view, agents });
    const origDollar = rt.shared.$;
    rt.shared.$ = (sel) => (sel === "#session-sidebar" ? sideEl : origDollar(sel));
    rt.render();
    assert.equal(sideEl.dataset.sideView, wantAttr, `view=${view}`);
  }
});

test("group summary focus-visible outline is scoped to status view only", () => {
  const layoutCss = readWeb("app-layout.css");
  assert.match(layoutCss, /\.side\[data-side-view="status"\]\s+\.group\s+summary:focus-visible\s*\{/);
  assert.doesNotMatch(layoutCss, /(^|[},\n])\s*\.group\s+summary:focus-visible\b/);
});

test("automatic retry keeps a calm working sidebar presentation", () => {
  const agents = [{ pane_id: "w1:p1", workspace_id: "w1", name: "worker-1", kind: "claude", status: "idle", cwd: "/work/r", is_agent: true, machine: "" }];
  const workers = [{ name: "worker-1", kind: "claude", pane_id: "w1:p1", status: "retrying", recovery: "retrying" }];
  const rt = createRuntime({ agents, workers });
  const row = rt.shared.panePresentation(agents[0]);
  assert.match(row.dot, /class="dot working"/);
  assert.doesNotMatch(row.dot, /retrying/);
  assert.doesNotMatch(row.sub, /重试中|retrying/i);
  assert.match(row.sub, /claude/);
});

test("status view merges idle into going with · M 空闲 count, divider, and no separate idle group", () => {
  // 1. Running + Idle (8 running + 1 idle, matching screenshot + ZH/EN)
  const makeRunAndIdle = (lang) => {
    const agents = [
      ...Array.from({ length: 8 }, (_, idx) => ({
        pane_id: `w${idx + 1}:p1`, workspace_id: `w${idx + 1}`, workspace_number: idx + 1,
        name: `run-${idx + 1}`, kind: "claude", status: "working", human_at: iso(40 - idx),
        cwd: "/repo/a", is_agent: true, machine: "", session: `sr-${idx + 1}`,
      })),
      {
        pane_id: "w9:p1", workspace_id: "w9", workspace_number: 9,
        name: "idle-1", topic: "Idle Task", kind: "agy", status: "idle", human_at: iso(55),
        cwd: "/repo/b", is_agent: true, machine: "", session: "si-1",
      },
    ];
    return createRuntime({ lang, sideView: "status", agents });
  };

  const zhRt = makeRunAndIdle("zh");
  const zhHtml = zhRt.render();
  assert.equal(zhRt.extractGroupHTML("status:idle"), "");
  assert.doesNotMatch(zhHtml, /data-fold="status:idle"/);
  const zhGoing = zhRt.extractGroupHTML("status:going");
  assert.match(zhGoing, /<span class="cd-run">8 在跑<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-idle">1 空闲<\/span>/);
  assert.doesNotMatch(zhGoing, /cd-unread/);
  assert.equal((zhGoing.match(/<li class="status-sublabel" role="presentation">空闲<\/li>/g) || []).length, 1);
  assert.doesNotMatch(zhGoing, /<li class="status-sublabel" role="presentation">正在运行<\/li>/);
  assert.deepEqual(zhRt.extractRowIds(zhGoing), [
    "w1:p1", "w2:p1", "w3:p1", "w4:p1", "w5:p1", "w6:p1", "w7:p1", "w8:p1", "w9:p1",
  ]);
  const idleSepIdx = zhGoing.indexOf('<li class="status-sublabel" role="presentation">空闲</li>');
  assert.ok(idleSepIdx > zhGoing.indexOf('data-row="w8:p1"') && idleSepIdx < zhGoing.indexOf('data-row="w9:p1"'));
  // Idle row preserves link navigation, idle dot, and row actions (pin/archive).
  const idleLi = zhGoing.match(/<li[^>]*><a[^>]*data-row="w9:p1"[\s\S]*?<\/li>/)?.[0] || "";
  assert.match(idleLi, /href="#\/p\/w9%3Ap1"/);
  assert.match(idleLi, /<span class="dot idle" title="空闲"><\/span>/);
  assert.match(idleLi, /data-row-act="pin"/);
  assert.match(idleLi, /data-row-act="archive"/);

  const enRt = makeRunAndIdle("en");
  enRt.render();
  const enGoing = enRt.extractGroupHTML("status:going");
  assert.match(enGoing, /<span class="cd-run">8 running<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-idle">1 idle<\/span>/);
  assert.equal((enGoing.match(/<li class="status-sublabel" role="presentation">Idle<\/li>/g) || []).length, 1);

  // 2. Unread + Running + Idle (all three sections with two restrained dividers)
  const threeRt = createRuntime({
    lang: "zh",
    sideView: "status",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "u1", kind: "codex", status: "done", done_since: iso(50), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w2:p1", workspace_id: "w2", workspace_number: 2, name: "r1", kind: "claude", status: "working", human_at: iso(40), cwd: "/repo/a", is_agent: true, machine: "", session: "s2" },
      { pane_id: "w3:p1", workspace_id: "w3", workspace_number: 3, name: "i1", kind: "agy", status: "idle", human_at: iso(45), cwd: "/repo/b", is_agent: true, machine: "", session: "s3" },
    ],
  });
  threeRt.render();
  const threeGoing = threeRt.extractGroupHTML("status:going");
  assert.match(threeGoing, /<span class="cd-unread">1 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-run">1 在跑<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-idle">1 空闲<\/span>/);
  assert.deepEqual(threeRt.extractRowIds(threeGoing), ["w1:p1", "w2:p1", "w3:p1"]);
  const runDiv = threeGoing.indexOf('<li class="status-sublabel" role="presentation">正在运行</li>');
  const idleDiv = threeGoing.indexOf('<li class="status-sublabel" role="presentation">空闲</li>');
  assert.ok(runDiv > threeGoing.indexOf('data-row="w1:p1"') && runDiv < threeGoing.indexOf('data-row="w2:p1"'));
  assert.ok(idleDiv > threeGoing.indexOf('data-row="w2:p1"') && idleDiv < threeGoing.indexOf('data-row="w3:p1"'));

  // 3. Unread + Idle (no running): divider before idle only
  const uiRt = createRuntime({
    lang: "zh",
    sideView: "status",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "u1", kind: "codex", status: "done", done_since: iso(50), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w2:p1", workspace_id: "w2", workspace_number: 2, name: "i1", kind: "agy", status: "idle", human_at: iso(45), cwd: "/repo/b", is_agent: true, machine: "", session: "s2" },
    ],
  });
  uiRt.render();
  const uiGoing = uiRt.extractGroupHTML("status:going");
  assert.match(uiGoing, /<span class="cd-unread">1 未看<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-idle">1 空闲<\/span>/);
  assert.doesNotMatch(uiGoing, /cd-run|正在运行/);
  assert.equal((uiGoing.match(/<li class="status-sublabel" role="presentation">空闲<\/li>/g) || []).length, 1);
});

test("only-idle status view renders visible going entry without leading divider and keeps running-only free of 0 空闲", () => {
  const onlyIdle = createRuntime({
    lang: "zh",
    sideView: "status",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "idle-older", kind: "agy", status: "idle", human_at: iso(15), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
      { pane_id: "w2:p1", workspace_id: "w2", workspace_number: 2, name: "idle-newer", kind: "codex", status: "idle", human_at: iso(35), cwd: "/repo/b", is_agent: true, machine: "", session: "s2" },
    ],
  });
  const html = onlyIdle.render();
  assert.doesNotMatch(html, /data-fold="status:idle"/);
  const goingHtml = onlyIdle.extractGroupHTML("status:going");
  assert.match(goingHtml, /<span class="cd-idle">2 空闲<\/span>/);
  assert.doesNotMatch(goingHtml, /cd-unread|cd-run|cd-sep|status-sublabel/);
  assert.deepEqual(onlyIdle.extractRowIds(goingHtml), ["w2:p1", "w1:p1"]);
  assert.match(goingHtml, /href="#\/p\/w2%3Ap1"/);

  const onlyIdleEn = createRuntime({
    lang: "en",
    sideView: "status",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "idle-1", kind: "agy", status: "idle", human_at: iso(15), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
    ],
  });
  onlyIdleEn.render();
  const goingEn = onlyIdleEn.extractGroupHTML("status:going");
  assert.match(goingEn, /<span class="cd-idle">1 idle<\/span>/);
  assert.doesNotMatch(goingEn, /cd-unread|cd-run|cd-sep|status-sublabel/);

  // Running-only must never emit redundant "0 空闲" or cd-idle.
  const onlyRunning = createRuntime({
    lang: "zh",
    sideView: "status",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "run-1", kind: "claude", status: "working", human_at: iso(20), cwd: "/repo/a", is_agent: true, machine: "", session: "s1" },
    ],
  });
  onlyRunning.render();
  const goingRun = onlyRunning.extractGroupHTML("status:going");
  assert.match(goingRun, /<span class="cd-run">1 在跑<\/span>/);
  assert.doesNotMatch(goingRun, /cd-idle|cd-sep|空闲|status-sublabel/);
});

test("idle leader child breaks out of running parent while idle-under-idle stays nested and counted", () => {
  const agents = [
    { pane_id: "p-run-root", workspace_id: "w1", workspace_number: 1, name: "run-root", kind: "claude", status: "working", human_at: iso(40), cwd: "/r", is_agent: true, machine: "", session: "s1" },
    { pane_id: "p-idle-cross", workspace_id: "w2", workspace_number: 2, name: "idle-cross", kind: "codex", status: "idle", human_at: iso(35), cwd: "/r", is_agent: true, machine: "", session: "s2" },
    { pane_id: "p-idle-root", workspace_id: "w3", workspace_number: 3, name: "idle-root", kind: "claude", status: "idle", human_at: iso(30), cwd: "/r", is_agent: true, machine: "", session: "s3" },
    { pane_id: "p-idle-kid", workspace_id: "w4", workspace_number: 4, name: "idle-kid", kind: "codex", status: "idle", human_at: iso(25), cwd: "/r", is_agent: true, machine: "", session: "s4" },
  ];
  const leaders = [
    { id: "L1", pane: "p-run-root", title: "Run Root", machine_name: "hub", alias: "cc" },
    { id: "L2", parent: "L1", pane: "p-idle-cross", title: "Cross Idle", machine_name: "hub", alias: "cx" },
    { id: "L3", pane: "p-idle-root", title: "Idle Root", machine_name: "hub", alias: "cc" },
    { id: "L4", parent: "L3", pane: "p-idle-kid", title: "Idle Kid", machine_name: "hub", alias: "cx" },
  ];
  const rt = createRuntime({ sideView: "status", agents, leaders });
  rt.render();
  const goingHtml = rt.extractGroupHTML("status:going");
  assert.match(goingHtml, /<span class="cd-run">1 在跑<\/span><span class="cd-sep" aria-hidden="true">·<\/span><span class="cd-idle">3 空闲<\/span>/);
  assert.deepEqual(rt.extractTopLevelRowIds(goingHtml), ["p-run-root", "p-idle-cross", "p-idle-root"]);
  const treeHtml = goingHtml.match(/<ul class="list leader-tree"[\s\S]*?<\/ul>/)?.[0] || "";
  assert.deepEqual(rt.extractRowIds(treeHtml), ["p-idle-kid"]);
});

test("a new pane and its live external session with the same key collapse to the pane row only", () => {
  const rt = createRuntime({
    sideView: "all",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "new-pane", kind: "codex", status: "working", human_at: iso(40), cwd: "/repo/a", is_agent: true, machine: "", session: "dup-session" },
    ],
    ext: [
      // Same machine|kind|session as the pane: the scan-window duplicate.
      { id: "x-dup", kind: "codex", live: true, status: "working", can_send: true, human_at: iso(39), started: iso(30), updated: iso(39), cwd: "/repo/a", machine: "", session: "dup-session" },
      // Different session stays.
      { id: "x-other", kind: "codex", live: true, status: "working", can_send: true, human_at: iso(38), started: iso(20), updated: iso(38), cwd: "/repo/a", machine: "", session: "other-session" },
      // No session key can collide.
      { id: "x-no-session", kind: "codex", live: true, status: "idle", can_send: true, started: iso(5), updated: iso(10), cwd: "/repo/a", machine: "", session: "" },
      // Same session id on another machine is a different key.
      { id: "x-remote", kind: "codex", live: true, status: "working", can_send: true, human_at: iso(37), cwd: "/repo/a", machine: "host-a", session: "dup-session" },
    ],
  });
  const html = rt.render();
  const ids = rt.extractRowIds(html);
  assert.ok(ids.includes("w1:p1"));
  assert.ok(!ids.includes("x-dup"), "the duplicate live ext row must be filtered");
  assert.ok(ids.includes("x-other"));
  assert.ok(ids.includes("x-no-session"));
  assert.ok(ids.includes("x-remote"));
  assert.equal(ids.filter((id) => id === "w1:p1").length, 1);
  // The pane row, not the ext row, carries the navigation target.
  assert.match(html, /href="#\/p\/w1%3Ap1"/);
  assert.doesNotMatch(html, /href="#\/x\/x-dup"/);
});

test("the pane dedupe does not drop an ended external row sharing a key", () => {
  const rt = createRuntime({
    sideView: "all",
    agents: [
      { pane_id: "w1:p1", workspace_id: "w1", workspace_number: 1, name: "new-pane", kind: "codex", status: "working", human_at: iso(40), cwd: "/repo/a", is_agent: true, machine: "", session: "dup-session" },
    ],
    ext: [
      { id: "x-ended-dup", kind: "codex", live: false, status: "idle", can_send: true, started: iso(5), updated: iso(20), cwd: "/repo/a", machine: "", session: "dup-session" },
    ],
  });
  const html = rt.render();
  // Ended ext rows keep the existing hist/ext mutual-exclusion path; this
  // fix only removes live duplicates of authoritative pane rows.
  assert.match(html, /data-row="w1:p1"/);
  assert.match(html, /data-row="x-ended-dup"/);
});

test("machine filter row hides every computer without sessions, then names hub chips hub and pins them last", () => {
  const machines = [
    { id: "", name: "hub-host", local: true, online: true },
    { id: "host-a", name: "host-a", online: true },
    // Remote hub ids carry the "!<key>" tag: a node and the hub itself.
    { id: "x!h2", name: "h2 · x", hub: "h2", online: true },
    { id: "!h2", name: "remote-hub", hub: "h2", local: false, online: true },
  ];
  const agentOn = (pane, machine) => ({ pane_id: pane, workspace_id: pane, name: pane, kind: "claude", status: "working", human_at: iso(10), cwd: "/r", is_agent: true, machine, session: "s-" + pane });

  // No sessions anywhere: the hub and every other computer stay hidden.
  const idleRt = createRuntime({ machines, agents: [], shells: [] });
  idleRt.render();
  assert.doesNotMatch(idleRt.elements["#side-view"].innerHTML, /data-view="m:/);

  const rt = createRuntime({
    machines,
    agents: [agentOn("w-local", ""), agentOn("w-a", "host-a"), agentOn("w-rh", "!h2")],
    shells: [],
  });
  rt.render();
  const chips = [...rt.elements["#side-view"].innerHTML.matchAll(/<button type="button" data-view="(m:[^"]*)"[^>]*>([\s\S]*?)<\/button>/g)]
    .map((m) => ({ view: m[1], label: m[2].replace(/<[^>]+>/g, ""), html: m[0] }));
  // The node without a session never earns a chip.
  assert.deepEqual(chips.map((c) => c.view), ["m:host-a", "m:", "m:!h2"]);
  const byView = Object.fromEntries(chips.map((c) => [c.view, c]));
  // Both hub computers carry the fixed "hub" visible name, never host names.
  assert.equal(byView["m:"].label, "hub");
  assert.equal(byView["m:!h2"].label, "hub");
  for (const c of chips) assert.doesNotMatch(c.label, /hub-host|remote-hub/);
  // The real names only survive as hover/assistive text so the hubs stay apart.
  assert.match(byView["m:"].html, /title="hub-host" aria-label="hub-host"/);
  assert.match(byView["m:!h2"].html, /title="remote-hub" aria-label="remote-hub"/);
  // The local hub chip carries the online dot from state.ok.
  assert.match(byView["m:"].html, /<span class="dot online"><\/span>hub/);
  assert.match(byView["m:!h2"].html, /<span class="dot online"><\/span>hub/);
});

test("a single-machine deployment with no rows shows no machine filter chips", () => {
  const rt = createRuntime({
    machines: [{ id: "", name: "hub-host", local: true, online: true }],
    agents: [],
    shells: [],
  });
  rt.render();
  const chips = rt.elements["#side-view"].innerHTML;
  assert.doesNotMatch(chips, /data-view="m:/);
  assert.match(chips, /data-view="all"/);
  assert.match(chips, /data-view="status"/);
});

test("a row-only machine appears while an idle hub stays hidden, and a busy hub joins last with the fixed hub name", () => {
  const agentOn = (pane, machine) => ({ pane_id: pane, workspace_id: pane, name: pane, kind: "claude", status: "working", human_at: iso(10), cwd: "/r", is_agent: true, machine, session: "s-" + pane });
  const machines = [
    { id: "", name: "hub-host", local: true, online: true },
    { id: "host-a", name: "host-a", online: true },
  ];

  // The hub has no session of its own: the known machine and the row-only
  // machine show, and the hub chip is absent entirely (real name absent too).
  const idleHub = createRuntime({ machines, agents: [agentOn("w1", "host-a"), agentOn("w2", "host-row")] });
  idleHub.render();
  const idleViews = [...idleHub.elements["#side-view"].innerHTML.matchAll(/data-view="(m:[^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(idleViews, ["m:host-a", "m:host-row"]);
  assert.doesNotMatch(idleHub.elements["#side-view"].innerHTML, /hub-host/);

  // Once the hub runs something it joins the row, named "hub" and last.
  const busyHub = createRuntime({ machines, agents: [agentOn("w1", "host-a"), agentOn("w2", "host-row"), agentOn("w3", "")] });
  busyHub.render();
  const chips = [...busyHub.elements["#side-view"].innerHTML.matchAll(/data-view="(m:[^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(chips, ["m:host-a", "m:host-row", "m:"]);
  const hubChip = busyHub.elements["#side-view"].innerHTML.match(/<button[^>]*data-view="m:"[\s\S]*?<\/button>/)[0];
  assert.match(hubChip, /<span class="dot online"><\/span>hub<\/button>/);
  assert.match(hubChip, /title="hub-host"/);
});

test("a saved filter on a machine absent from both the list and the rows falls back to all", () => {
  const rt = createRuntime({
    sideView: "m:ghost",
    machines: [{ id: "", name: "hub-host", local: true, online: true }, { id: "host-a", name: "host-a", online: true }],
    agents: [],
  });
  rt.render();
  const chips = rt.elements["#side-view"].innerHTML;
  assert.doesNotMatch(chips, /data-view="m:ghost"/);
  assert.match(chips, /data-view="all" class="on"/);
});

// Fixture for the synthetic-machine scenarios: alpha owns a reclaimed, still
// pinned Feishu task; worker-only host-c (not in machines/pane rows) owns an
// ended task inside the fade window. The chip set is derived globally.
function syntheticLarkFixture() {
  const recentIso = (msAgo) => new Date(Date.now() - msAgo).toISOString();
  const machines = [
    { id: "", name: "hub-host", local: true, online: true },
    { id: "alpha", name: "alpha", online: true },
    { id: "beta", name: "beta", online: true },
  ];
  const agentOn = (pane, machine) => ({ pane_id: pane, workspace_id: pane, name: pane, kind: "claude", status: "working", human_at: iso(10), cwd: "/r", is_agent: true, machine, session: "s-" + pane });
  const pinWorker = { name: "pin-a", kind: "claude", conv: "larkx:oc_a", machine: "alpha", session: "s-pin", pane_id: "", ended: true, ended_at: recentIso(45000), status: "done" };
  const endWorker = { name: "end-c", kind: "codex", conv: "lark-bot:oc_c", machine: "host-c", session: "s-end", pane_id: "", ended: true, ended_at: recentIso(30000), status: "done" };
  const workers = [pinWorker, endWorker];
  // markKey("alpha","claude","s-pin") -> "alpha|claude|s-pin".
  const marks = { "alpha|claude|s-pin": { pinned: true } };
  const baseAgents = [agentOn("w-beta", "beta"), agentOn("w-hub", "")];
  const chipViews = (rt) => [...rt.elements["#side-view"].innerHTML.matchAll(/data-view="(m:[^"]*)"/g)].map((m) => m[1]);
  const makeRt = (over = {}) => createRuntime({ machines, workers, marks, agents: baseAgents, shells: [], ...over });
  return { machines, workers, marks, baseAgents, pinWorker, endWorker, recentIso, chipViews, makeRt, expected: ["m:alpha", "m:beta", "m:host-c", "m:"] };
}

test("synthetic-only Feishu machines earn global chips with the hub still last", () => {
  const { chipViews, makeRt } = syntheticLarkFixture();
  const rt = makeRt();
  rt.render();
  assert.deepEqual(chipViews(rt), ["m:alpha", "m:beta", "m:host-c", "m:"]);
  const html = rt.elements["#side-groups"].innerHTML;
  assert.match(html, /data-row="larkw:pin-a"/);
  assert.match(html, /data-row="larkw:end-c"/);
});

test("switching between synthetic-only machines keeps every machine chip available", () => {
  const { chipViews, makeRt, expected } = syntheticLarkFixture();

  const onAlpha = makeRt({ sideView: "m:alpha" });
  onAlpha.render();
  assert.deepEqual(chipViews(onAlpha), expected);
  assert.match(onAlpha.elements["#side-view"].innerHTML, /data-view="m:alpha" class="on"/);
  let shown = onAlpha.elements["#side-groups"].innerHTML;
  assert.match(shown, /data-row="larkw:pin-a"/);
  assert.doesNotMatch(shown, /data-row="larkw:end-c"|data-row="w-beta/);

  // Direct switch to the worker-only machine must not strand its chip behind.
  const onHostC = makeRt({ sideView: "m:host-c" });
  onHostC.render();
  assert.deepEqual(chipViews(onHostC), expected);
  assert.match(onHostC.elements["#side-view"].innerHTML, /data-view="m:host-c" class="on"/);
  shown = onHostC.elements["#side-groups"].innerHTML;
  assert.match(shown, /data-row="larkw:end-c"/);
  assert.doesNotMatch(shown, /data-row="larkw:pin-a"|data-row="w-beta/);
});

test("a no-match search hides synthetic rows but not their machine chips", () => {
  const { chipViews, makeRt, expected } = syntheticLarkFixture();
  const rt = makeRt();
  rt.shared.larkMatchesTerms = () => false;
  rt.shared.sideQuery = "zzz-no-such-term";
  rt.render();
  assert.deepEqual(chipViews(rt), expected);
  assert.doesNotMatch(rt.elements["#side-groups"].innerHTML, /data-row="larkw:/);
});

test("an expired worker-only selected machine loses its chip and falls back to all", () => {
  const { chipViews, makeRt, pinWorker, endWorker, recentIso } = syntheticLarkFixture();
  const rt = makeRt({
    sideView: "m:host-c",
    workers: [pinWorker, { ...endWorker, ended_at: recentIso(lark.LARK_TASK_FADE_MS + 60000) }],
  });
  rt.render();
  assert.deepEqual(chipViews(rt), ["m:alpha", "m:beta", "m:"]);
  assert.match(rt.elements["#side-view"].innerHTML, /data-view="all" class="on"/);
  assert.doesNotMatch(rt.elements["#side-view"].innerHTML, /data-view="m:host-c"/);
});

test("a saved filter keeps a known idle machine selected and visible with no rows", () => {
  const rt = createRuntime({
    sideView: "m:host-a",
    machines: [{ id: "", name: "hub-host", local: true, online: true }, { id: "host-a", name: "host-a", online: false }],
    agents: [],
    shells: [],
  });
  rt.render();
  const chips = rt.elements["#side-view"].innerHTML;
  assert.match(chips, /data-view="m:host-a" class="on"/);
  assert.doesNotMatch(chips, /data-view="all" class="on"/);
  // The offline machine still carries its status dot.
  assert.match(chips, /data-view="m:host-a"[^>]*>[\s\S]*?<span class="dot offline"><\/span>/);
});

test("Collie-sent rows end their subtitle with the time, like every other session row", () => {
  const agents = [
    { pane_id: "p-w", workspace_id: "w1", workspace_number: 1, name: "fix-it", kind: "codex", status: "working", human_at: iso(30), cwd: "/r", is_agent: true, machine: "", session: "s-w", topic: "Fix it" },
    { pane_id: "p-root", workspace_id: "w2", workspace_number: 2, name: "root", kind: "claude", status: "working", human_at: iso(30), cwd: "/r", is_agent: true, machine: "", session: "s-root" },
    { pane_id: "p-kid", workspace_id: "w3", workspace_number: 3, name: "kid", kind: "codex", status: "working", human_at: iso(25), cwd: "/r", is_agent: true, machine: "", session: "s-kid" },
  ];
  const workers = [{ name: "fix-it", pane_id: "p-w", kind: "codex", status: "working", created_at: iso(20) }];
  const leaders = [
    { id: "L1", pane: "p-root", title: "Goal Root", machine_name: "hub", alias: "cc", created_at: iso(10) },
    { id: "L2", parent: "L1", pane: "p-kid", title: "Child", machine_name: "hub", alias: "cx", created_at: iso(12) },
  ];
  const hist = [{ id: "h1", kind: "claude", ended: iso(30), human_at: iso(12), cwd: "/r", machine: "", session: "sh1" }];
  const rt = createRuntime({ agents, workers, leaders, hist, sideView: "all" });
  const html = rt.render();
  const subOf = (id) => {
    const at = html.indexOf(`data-row="${id}"`);
    return html.slice(at).match(/<div class="sub[^"]*">([\s\S]*?)<\/div>/)?.[0] || "";
  };
  // A normal row keeps its plain subtitle, time included as text.
  assert.match(subOf("h:h1"), /^<div class="sub">[^<]* · 1m<\/div>$/);
  // A Collie-sent row ends with the same "· time", held whole after the text that may be cut.
  const timed = (lead) => new RegExp(`^<div class="sub sub-timed"><span class="sub-lead">${lead}</span><span class="sub-time"> · 1m</span>`);
  assert.match(subOf("p-w"), timed("[^<]*"));
  assert.match(subOf("p-root"), timed("hub · cc"));
  assert.match(subOf("p-root"), /<\/span><span class="leader-owner">/);
  assert.match(subOf("p-kid"), timed("hub · cx"));
  assert.doesNotMatch(html, /owned-ago/);
});

test("a reclaimed pinned Feishu task on an offline computer is a read-only cached row", () => {
  const { machines, makeRt } = syntheticLarkFixture();
  const down = machines.map((m) => (m.id === "alpha" ? { ...m, online: false } : m));
  const rt = makeRt({ machines: down, sideView: "all", realOffline: true });
  rt.render();
  const pinned = rt.shared.sideVisibleRows.find((r) => r.id === "larkw:pin-a");
  assert.ok(pinned, "the pinned task still shows");
  assert.equal(pinned.offlineCache, true);
  assert.match(pinned.html, /data-offline-cache="alpha"/);
  // Online, the same row stays a normal row.
  const up = makeRt({ sideView: "all", realOffline: true });
  up.render();
  assert.equal(up.shared.sideVisibleRows.find((r) => r.id === "larkw:pin-a").offlineCache, undefined);
});

test("a live pinned Feishu task whose pane is gone ends its subtitle with the time it was sent", () => {
  const { pinWorker, makeRt } = syntheticLarkFixture();
  const live = { ...pinWorker, ended: false, ended_at: "", status: "working", conv_name: "群", created_at: iso(5) };
  const rt = makeRt({ workers: [live], sideView: "all" });
  rt.render();
  const row = rt.shared.sideVisibleRows.find((r) => r.id === "larkw:pin-a");
  assert.ok(row?.presentation.sub.endsWith(" · 1m"), row?.presentation.sub);
  assert.match(row.presentation.sub, /^群 · /);
  const untimed = makeRt({ workers: [{ ...live, created_at: "" }], sideView: "all" });
  untimed.render();
  assert.doesNotMatch(untimed.shared.sideVisibleRows.find((r) => r.id === "larkw:pin-a").presentation.sub, / · $|1m/);
});

test("opening an offline computer's cached unread session marks nothing until it is back", async () => {
  const machines = [{ id: "", name: "hub", local: true, online: true }, { id: "host-a", name: "host-a", online: true }];
  const ext = [{ id: "rvU", kind: "claude", machine: "host-a", session: "rvU", status: "idle", live: false, can_send: true, updated: iso(5), ended_at: iso(5) }];
  const marks = { "host-a|claude|rvU": { unread: true } };
  const seen = createRuntime({ machines, ext, marks, sideView: "all", realOffline: true });
  seen.render();
  assert.ok(seen.saved.sideOfflineCache["host-a"].rows.some((r) => r.id === "rvU"));

  // Reloaded straight onto that session while host-a is down and the hub no longer lists it.
  const down = machines.map((m) => (m.id === "host-a" ? { ...m, online: false } : m));
  const rt = createRuntime({ machines: down, ext: [], marks, sideView: "all", realOffline: true, view: "ext", extCur: "rvU",
    storeSeed: { sideOfflineCache: seen.saved.sideOfflineCache } });
  rt.render();
  await Promise.resolve();
  const cached = rt.shared.sideVisibleRows.find((r) => r.id === "rvU");
  assert.equal(cached?.offlineCache, true);
  const writes = () => rt.apiCalls.filter((c) => c.path === "/api/marks" && c.body);
  assert.deepEqual(writes(), []);
  rt.render();
  await Promise.resolve();
  assert.deepEqual(writes(), []);

  // Back online with the session listed again: the usual read on open applies once.
  rt.shared.state.machines = machines;
  rt.shared.ext = ext;
  rt.render();
  await Promise.resolve();
  assert.equal(JSON.stringify(writes().map((c) => c.body)), JSON.stringify([{ key: "host-a|claude|rvU", unread: false }]));
});

test("status sections and 置顶 lead with the icons the app uses for those states", () => {
  const agents = [
    { pane_id: "p-run", workspace_id: "w1", workspace_number: 1, name: "run", kind: "claude", status: "working", human_at: iso(5), cwd: "/r", is_agent: true, machine: "", session: "s-run" },
    { pane_id: "p-ask", workspace_id: "w2", workspace_number: 2, name: "ask", kind: "claude", status: "blocked", human_at: iso(6), cwd: "/r", is_agent: true, machine: "", session: "s-ask" },
    { pane_id: "p-pin", workspace_id: "w3", workspace_number: 3, name: "pin", kind: "codex", status: "idle", human_at: iso(7), cwd: "/r", is_agent: true, machine: "", session: "s-pin" },
  ];
  const shells = [{ pane_id: "t1", workspace_id: "w4", workspace_number: 4, name: "sh", status: "idle", cwd: "/r", is_agent: false, machine: "" }];
  const hist = [{ id: "h1", kind: "claude", ended: iso(30), human_at: iso(12), cwd: "/r", machine: "", session: "sh1" }];
  const marks = { "|codex|s-pin": { pinned: true } };
  const rt = createRuntime({ agents, shells, hist, marks, sideView: "status" });
  rt.render();
  const html = rt.elements["#side-groups"].innerHTML;
  const iconOf = (key) => html.match(new RegExp(`data-fold="status:${key}"[^>]*>\\s*<summary[^>]*><h2><svg data-ico="([^"]+)"`))?.[1];
  assert.equal(iconOf("attn"), "hand");
  assert.equal(iconOf("going"), "play");
  assert.equal(iconOf("recent"), "circle-check");
  assert.equal(iconOf("term"), "terminal");
});

test("each computer's name in the machine filter carries its own color", () => {
  const machines = [{ id: "", name: "hub", local: true, online: true }, { id: "host-a", name: "host-a", online: true }, { id: "host-b", name: "host-b", online: false }];
  const agents = ["", "host-a", "host-b"].map((machine, i) => ({ pane_id: "p" + i, workspace_id: "w" + i, workspace_number: i, name: "a" + i, kind: "claude", status: "working", human_at: iso(5), cwd: "/r", is_agent: true, machine, session: "s" + i }));
  const rt = createRuntime({ machines, agents, sideView: "all", realOffline: true });
  rt.render();
  const view = rt.elements["#side-view"].innerHTML;
  const colorOf = (id) => view.match(new RegExp(`data-view="m:${id}"[^>]*style="--mc: ([^"]+)"`))?.[1];
  assert.ok(colorOf("host-a"), view);
  assert.notEqual(colorOf("host-a"), colorOf(""));
  // A computer that is down keeps the plain grey of an offline chip.
  assert.equal(colorOf("host-b"), undefined);
  assert.equal(rt.shared.machineColor("host-a"), "var(--topic-2)");
  assert.equal(rt.shared.machineColor("host-b"), "var(--topic-3)");
});
