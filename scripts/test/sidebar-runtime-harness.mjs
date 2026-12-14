// The sidebar's session lifecycle module run in a VM with its real row,
// status, Feishu and (optionally) offline modules, shared by the sidebar
// grouping, folding and hierarchy tests.
import { readFileSync } from "node:fs";
import vm from "node:vm";

export const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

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
export const lark = loadLarkModule();

export function createRuntime({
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
  const listeners = {};
  const elements = {
    "#side-groups": { _html: "", innerHTML: "", addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); } },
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
    // 置顶's count chips are rendered by app-sidebar-projects.js (sidebar-projects tests); keep the two numbers.
    pinnedCountHTML: (rows, projects) => `<span class="pin-count" data-sessions="${rows.length}" data-projects="${projects}"></span>`,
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
    unlinkRow: (html) => html,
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
    shared, elements, listeners, extractGroupHTML, extractRowIds, extractTopLevelRowIds, saved, apiCalls,
    render() { shared.renderSessions(); return elements["#side-groups"].innerHTML; },
  };
}

export const iso = (min) => new Date(Date.UTC(2026, 11, 8, 10, min, 0)).toISOString();

export function syntheticLarkFixture() {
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
