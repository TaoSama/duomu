import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";

const source = readFileSync(new URL("../../web/app-sidebar-projects.js", import.meta.url), "utf8");

// The lifecycle module's fold rule, over a given set of folds made during a search.
const foldWith = (searchFold = {}) => (fk, saved, query, searched = false) => (query ? (fk in searchFold ? searchFold[fk] : searched) : saved);
const WORKTREE_RE = /\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/;
const repoOf = (p) => String(p || "").replace(WORKTREE_RE, "");

function loadModule(storeSeed = {}, rowsSeed = [], visibleSeed) {
  const saved = JSON.parse(JSON.stringify(storeSeed));
  const sideFold = JSON.parse(JSON.stringify(storeSeed.sideFold || {}));
  const listeners = {};
  const boxListeners = [];
  const els = {
    "#side-search-input": { value: "", addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); }, focus() {} },
    "#side-search-clear": { hidden: true, addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); } },
    "#side-batch-read": { addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); } },
    "#side-groups": { addEventListener: (type, fn, capture) => { boxListeners.push({ type, fn, capture: !!capture }); }, contains: () => true },
  };
  const toasts = [], markCalls = [], readRows = [], projectArchives = [];
  const shared = {
    store: {
      get: (k, d) => (k in saved ? JSON.parse(JSON.stringify(saved[k])) : d),
      set: (k, v) => { saved[k] = JSON.parse(JSON.stringify(v)); },
    },
    $: (sel) => els[sel],
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"),
    reEsc: (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    renderSessions() {},
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    ask: async () => true,
    busy() {},
    archiveProjectSessions: async (name, rows) => { projectArchives.push({ name, rows: [...rows] }); return { results: [] }; },
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    shortKind: (k) => (k === "antigravity" ? "agy" : k || ""),
    SIDE_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"], ["term", "终端"]],
    sessionGlyph: (k) => `<i>${k}</i>`,
    repoOf,
    base: (p) => String(p || "").split("/").filter(Boolean).pop() || "",
    highlightSide: (s) => String(s ?? ""),
    machineName: (id) => id || "local",
    machineOnline: (id) => id !== "down",
    searchFold: {},
    FOLDER_SVG: '<svg class="gico"></svg>',
    rowMatchesQuery: () => true,
    projectLabelMatches: () => true,
    sideAllRows: rowsSeed,
    sideVisibleRows: visibleSeed ?? rowsSeed,
    sideFold,
    isRowUnread: (r) => !!r?.mark?.unread || (r?.src === "pane" && r?.status === "done"),
    // Mirrors the shared seen+mark path; returns the key when an undo exists.
    readRow: async (r) => { readRows.push(r.id); const had = !!r.mark?.unread; if (had) markCalls.push([r.key, { unread: false }]); return had ? r.key : null; },
    setMark: async (key, change) => { markCalls.push([key, change]); return { marks: {} }; },
  };
  let register;
  const fakeI18n = { t: (_key, _vars, fallback) => fallback };
  vm.runInNewContext(source, { collieApp: { register: (fn) => { register = fn; } }, globalThis: { CollieI18n: fakeI18n } });
  const gen = register(shared);
  const api = gen.next().value;
  gen.next();
  shared.projectLabelOf = api.projectLabelOf;
  shared.rowProjectKey = api.rowProjectKey;
  return { api, shared, saved, sideFold, toasts, markCalls, listeners, els, boxListeners, readRows, projectArchives };
}

test("highlightSide escapes HTML and wraps every matched slice", () => {
  const { api } = loadModule();
  assert.equal(api.highlightSide("<b>repo</b>"), "&lt;b&gt;repo&lt;/b&gt;");
  api.sideQuery = "repo";
  assert.equal(api.highlightSide("My Repo thing"), 'My <mark class="side-mark">Repo</mark> thing');
  api.sideQuery = "repo <x>";
  const html = api.highlightSide("repo <x> twice repo <x>");
  assert.equal(html.match(/<mark class="side-mark">/g)?.length, 4);
  assert.doesNotMatch(html, /<x>/);
});

test("rowMatchesQuery requires every term across name, sub and cwd", () => {
  const { api } = loadModule();
  const row = { name: "订单重试", presentation: { sub: "codex · shop-api" }, cwd: "/home/dev/shop-api", projectPath: "/storage/projects/shop-api" };
  api.sideQuery = "订单 shop";
  assert.equal(api.rowMatchesQuery(row), true);
  api.sideQuery = "storage shop";
  assert.equal(api.rowMatchesQuery(row), true);
  api.sideQuery = "订单 billing";
  assert.equal(api.rowMatchesQuery(row), false);
  api.sideQuery = "  ";
  assert.equal(api.rowMatchesQuery(row), true);
});

test("project keys, labels and derived detection follow the worktree repository", () => {
  const { api } = loadModule();
  const root = { machine: "host-a", cwd: "/work/repo" };
  const derived = { machine: "host-a", cwd: "/work/repo/.claude/worktrees/task-1" };
  assert.equal(api.isDerivedRow(root), false);
  assert.equal(api.isDerivedRow(derived), true);
  assert.equal(api.projectLabelOf(derived), "repo");
  assert.equal(api.rowProjectKey(derived), "host-a\n/work/repo");
  assert.equal(api.rowProjectKey(root), "host-a\n/work/repo");
});

test("project pin persists as the only local project preference", () => {
  const key = "host-a\nrepo";
  const { api, saved } = loadModule();
  assert.equal(api.projectPin(key), false);
  api.toggleProjectPin(key);
  assert.equal(api.projectPin(key), true);
  assert.deepEqual(saved.sideProjects[key], { p: true });
  api.toggleProjectPin(key);
  assert.equal(saved.sideProjects[key], undefined);
});

test("project archive submits every session with the same machine and repository", async () => {
  const rows = [
    { machine: "host-a", cwd: "/work/repo", key: "root", session: "s-root", name: "root" },
    { machine: "host-a", cwd: "/work/repo/.claude/worktrees/topic", key: "derived", session: "s-derived", name: "derived" },
    { machine: "host-a", cwd: "/work/repo", key: "pinned", session: "s-pinned", name: "pinned", pinned: true },
    { machine: "host-a", cwd: "/work/other", key: "other", session: "s-other", name: "other" },
    { machine: "host-b", cwd: "/work/repo", key: "remote", session: "s-remote", name: "remote" },
  ];
  const { api, saved, projectArchives } = loadModule({}, rows);
  await api.archiveProject(api.rowProjectKey(rows[0]));
  assert.equal(projectArchives.length, 1);
  assert.equal(projectArchives[0].name, "repo");
  assert.deepEqual(projectArchives[0].rows.map((r) => r.key), ["root", "derived", "pinned"]);
  assert.equal(saved.sideProjects, undefined, "project archive must not write a project archive flag");
});

test("C12-01: same machine and basename under different roots archive only the targeted root", async () => {
  const rows = [
    { machine: "host-a", cwd: "/work/alpha/repo", key: "alpha-root", session: "s-alpha-root", name: "alpha-root", kind: "codex", src: "pane" },
    { machine: "host-a", cwd: "/work/alpha/repo/.claude/worktrees/topic", key: "alpha-wt", session: "s-alpha-wt", name: "alpha-wt" },
    { machine: "host-a", cwd: "/work/beta/repo", key: "beta-root", session: "s-beta-root", name: "beta-root", kind: "codex", src: "pane" },
    { machine: "host-a", cwd: "/work/beta/repo/.claude/worktrees/topic", key: "beta-wt", session: "s-beta-wt", name: "beta-wt" },
  ];
  const { api, projectArchives } = loadModule({}, rows);
  const alphaKey = api.rowProjectKey(rows[0]);
  await api.archiveProject(alphaKey);
  assert.equal(projectArchives.length, 1);
  assert.deepEqual(projectArchives[0].rows.map((r) => r.key).sort(), ["alpha-root", "alpha-wt"]);

  assert.notEqual(api.rowProjectKey(rows[0]), api.rowProjectKey(rows[2]), "the full repository root must scope the project key");
  assert.equal(api.rowProjectKey(rows[1]), alphaKey, "worktrees fold into their own repository root");
  await api.archiveProject(api.rowProjectKey(rows[2]));
  assert.deepEqual(projectArchives[1].rows.map((r) => r.key).sort(), ["beta-root", "beta-wt"]);
  assert.equal(projectArchives[0].name, "alpha/repo");
  assert.equal(projectArchives[1].name, "beta/repo");
});

test("R1 C12-01: project labels use the shortest suffix only for same-machine conflicts", () => {
  const rows = [
    { machine: "host-a", cwd: "/work/alpha/repo" },
    { machine: "host-a", cwd: "/work/beta/repo" },
    { machine: "host-a", cwd: "/work/solo/unique" },
    { machine: "host-b", cwd: "/elsewhere/repo" },
  ];
  const { api } = loadModule({}, rows);
  const labels = api.projectDisplayLabels?.(rows);
  assert.ok(labels, "project display label helper is available");
  assert.equal(labels.get("host-a\n/work/alpha/repo"), "alpha/repo");
  assert.equal(labels.get("host-a\n/work/beta/repo"), "beta/repo");
  assert.equal(labels.get("host-a\n/work/solo/unique"), "unique");
  assert.equal(labels.get("host-b\n/elsewhere/repo"), "repo");

  const deep = [
    { machine: "host-a", cwd: "/x/common/repo" },
    { machine: "host-a", cwd: "/y/common/repo" },
  ];
  const deepLabels = api.projectDisplayLabels(deep);
  assert.equal(deepLabels.get("host-a\n/x/common/repo"), "x/common/repo");
  assert.equal(deepLabels.get("host-a\n/y/common/repo"), "y/common/repo");
});

test("resolved project paths merge live and historical rows on the same machine", (t) => {
  const canonical = "/storage/home/developer";
  const alias = "/home/developer";
  const { api, saved } = loadModule({ sideProjects: { ["node-a\n" + alias]: { p: true } } });
  const shared = {
    ...api,
    state: { agents: Array.from({ length: 9 }, (_, i) => ({
      pane_id: `p${i}`, machine: "node-a", kind: "claude", status: "idle", cwd: canonical,
    })), shells: [] },
    hist: ["", "/.claude/worktrees/removed/nested"].map((suffix, i) => ({
      id: `h${i}`, machine: "node-a", kind: "claude", cwd: alias + suffix,
    })),
    ext: [], sup: { workers: [] }, KIND_LABEL: {},
    tilde: (p) => p, esc: (p) => p, isLocalRouter: () => false, isRouterHistory: () => false,
    shortKind: (kind) => kind, panePresentation: () => ({}), sideSessionHTML: () => "",
    sessionGlyph: () => "", histName: () => "", ago: () => "",
  };
  const lifecycle = readFileSync(new URL("../../web/app-sidebar-session-lifecycle.js", import.meta.url), "utf8");
  const groupCode = lifecycle.slice(lifecycle.indexOf("  function sideRows("), lifecycle.indexOf("  const sessionGroupTitle ="));
  const { sideRows, sideGroups } = vm.runInNewContext(groupCode + "\n({ sideRows, sideGroups })", {
    shared, repoOf, groupLabel: (_key, fallback) => fallback,
    marks: {}, markKey: () => "", isCollieArchived: () => false, isRowPinned: () => false,
    RANK: { done: 3, idle: 4 }, ENDED_RANK: 9,
  });
  // A pinned project is listed inside 置顶.
  const summary = (input) => Array.from(sideGroups(input, "all").flatMap((g) => (g.project ? [g] : g.projects || [])),
    (g) => [g.label, g.rows.length, g.title]).sort();
  const before = summary(sideRows());
  shared.hist = shared.hist.map((row) => ({ ...row, project_path: canonical + row.cwd.slice(alias.length) }));
  const fixed = sideRows();
  const after = summary(fixed);
  t.diagnostic(`Before: ${JSON.stringify(before)}. After: ${JSON.stringify(after)}.`);
  assert.deepEqual(before, [["home/developer", 2, alias], ["storage/home/developer", 9, canonical]]);
  assert.deepEqual(after, [["developer", 11, canonical]]);
  assert.equal(api.rowProjectKey({ ...fixed.at(-1), machine: "node-b" }), "node-b\n" + canonical);
  api.migrateProjectPrefs(fixed, true);
  assert.deepEqual(saved.sideProjects, { ["node-a\n" + canonical]: { p: true } });
});

test("R1 C12-01: unique legacy project preferences migrate without overwriting new keys", () => {
  const rows = [{ machine: "host-a", cwd: "/work/alpha/repo" }];
  const oldKey = "host-a\nrepo", newKey = "host-a\n/work/alpha/repo";
  const seed = {
    sideProjects: { [oldKey]: { p: true } },
    sideFold: { ["p:" + oldKey]: true },
    sideDerivedOpen: { [oldKey]: true },
  };
  const { api, saved, sideFold } = loadModule(seed, rows);
  api.migrateProjectPrefs?.(rows, true);
  assert.deepEqual(saved.sideProjects, { [newKey]: { p: true } });
  assert.deepEqual(saved.sideFold, { ["p:" + newKey]: true });
  assert.deepEqual(saved.sideDerivedOpen, { [newKey]: true });
  assert.equal(sideFold["p:" + newKey], true, "the active first render sees the migrated fold");

  const preferred = loadModule({
    ...seed,
    sideProjects: { [oldKey]: { p: true }, [newKey]: { p: false } },
    sideFold: { ["p:" + oldKey]: true, ["p:" + newKey]: false },
    sideDerivedOpen: { [oldKey]: true, [newKey]: false },
  }, rows);
  preferred.api.migrateProjectPrefs(rows, true);
  assert.deepEqual(preferred.saved.sideProjects, { [newKey]: { p: false } });
  assert.equal(preferred.saved.sideFold["p:" + newKey], false);
  assert.equal(preferred.saved.sideDerivedOpen[newKey], false);
});

test("a session working in another repository leaves its launch directory's preferences", () => {
  const rows = [{ machine: "host-a", cwd: "/work/alpha/repo", workDir: "/work/beta/other", projectPath: "/work/beta/other" }];
  const oldKey = "host-a\n/work/alpha/repo";
  const seed = {
    sideProjects: { [oldKey]: { p: true } },
    sideFold: { ["p:" + oldKey]: true },
    sideDerivedOpen: { [oldKey]: true },
  };
  const { api, saved } = loadModule(seed, rows);
  api.migrateProjectPrefs(rows, true);
  assert.deepEqual(saved, seed);
});

test("R1 C12-01: ambiguous legacy project preferences stay untouched", () => {
  const rows = [
    { machine: "host-a", cwd: "/work/alpha/repo" },
    { machine: "host-a", cwd: "/work/beta/repo" },
  ];
  const oldKey = "host-a\nrepo";
  const seed = {
    sideProjects: { [oldKey]: { p: true } },
    sideFold: { ["p:" + oldKey]: true },
    sideDerivedOpen: { [oldKey]: true },
  };
  const { api, saved } = loadModule(seed, rows);
  api.migrateProjectPrefs?.(rows, true);
  assert.deepEqual(saved, seed);
});

test("R2 C12-01: partial project sources never claim an eventually ambiguous legacy key", () => {
  const alpha = { machine: "host-a", cwd: "/work/alpha/repo" };
  const beta = { machine: "host-a", cwd: "/work/beta/repo" };
  const oldKey = "host-a\nrepo";
  const seed = {
    sideProjects: { [oldKey]: { p: true } },
    sideFold: { ["p:" + oldKey]: true },
    sideDerivedOpen: { [oldKey]: true },
  };
  const staged = loadModule(seed, [alpha]);
  staged.api.migrateProjectPrefs([alpha], false);
  assert.deepEqual(staged.saved, seed, "the first partial response must not consume the legacy key");
  staged.api.migrateProjectPrefs([alpha, beta], true);
  assert.deepEqual(staged.saved, seed, "the completed ambiguous mapping must retain every legacy value");

  const unique = loadModule(seed, [alpha]);
  unique.api.migrateProjectPrefs([alpha], false);
  assert.deepEqual(unique.saved, seed, "an incomplete unique mapping also waits");
  unique.api.migrateProjectPrefs([alpha], true);
  const newKey = "host-a\n/work/alpha/repo";
  assert.deepEqual(unique.saved.sideProjects, { [newKey]: { p: true } });
  assert.deepEqual(unique.saved.sideFold, { ["p:" + newKey]: true });
  assert.deepEqual(unique.saved.sideDerivedOpen, { [newKey]: true });
});

test("derived groups stay collapsed until explicitly opened, per project key", () => {
  const key = "host-a\nrepo";
  const { api, saved } = loadModule();
  assert.equal(api.derivedOpen(key), false);
  api.setDerivedOpen(key, true);
  assert.equal(api.derivedOpen(key), true);
  assert.equal(saved.sideDerivedOpen[key], true);
  api.setDerivedOpen(key, false);
  assert.equal(saved.sideDerivedOpen[key], undefined);
});

test("markAllRead with no unread rows explains itself without calling the API", () => {
  const { api, markCalls, toasts } = loadModule();
  api.markAllRead();
  assert.equal(markCalls.length, 0);
  assert.equal(toasts[0].msg, "当前无未读会话");
});

test("markAllRead clears every unread mark and the toast action restores them", async () => {
  const rows = [
    { key: "k1", mark: { unread: true } },
    { key: "k2", mark: { unread: true } },
    { key: "k3", mark: { unread: false } },
    { key: "", mark: { unread: true } },
  ];
  const { api, markCalls, toasts } = loadModule({}, rows);
  await api.markAllRead();
  assert.equal(JSON.stringify(markCalls), JSON.stringify([["k1", { unread: false }], ["k2", { unread: false }]]));
  assert.match(toasts[0].msg, /已将 2 个未读会话标为已读/);
  await toasts[0].opts.action.onClick();
  assert.equal(JSON.stringify(markCalls.slice(2)), JSON.stringify([["k1", { unread: true }], ["k2", { unread: true }]]));
});

test("P1-1: a native done pane without an unread mark still counts as unread", () => {
  const { api } = loadModule();
  assert.equal(api.isRowUnread({ src: "pane", status: "done", mark: {} }), true);
  assert.equal(api.isRowUnread({ src: "pane", status: "idle", mark: {} }), false);
  assert.equal(api.isRowUnread({ src: "ext", mark: { unread: true } }), true);
  assert.equal(api.isRowUnread({ src: "ext", mark: {} }), false);
});

test("P1-1: batch read reaches a done-only pane and a marked row, scoped to visible rows", async () => {
  const rows = [
    { id: "done-pane", src: "pane", status: "done", mark: {} },
    { id: "marked", key: "k2", mark: { unread: true } },
    { id: "hidden", key: "k3", mark: { unread: true } },
  ];
  const { api, readRows, markCalls, toasts } = loadModule({}, rows, rows.slice(0, 2));
  await api.markAllRead();
  assert.equal(JSON.stringify(readRows), JSON.stringify(["done-pane", "marked"]));
  // The done-only pane offers no undo (native seen cannot be reversed); the marked row does.
  assert.equal(markCalls.length, 1);
  assert.match(toasts[0].msg, /2/);
});

test("r3 P1: a native-only batch exposes no undo action because seen cannot be reversed", async () => {
  const rows = [
    { id: "done-1", src: "pane", status: "done", mark: {} },
    { id: "done-2", src: "pane", status: "done", mark: {} },
  ];
  const { api, readRows, toasts } = loadModule({}, rows);
  await api.markAllRead();
  assert.deepEqual(readRows, ["done-1", "done-2"]);
  assert.equal(toasts[0].opts, undefined, "native seen has no restorable mark, so no Undo may be offered");
});

test("r3 P1: a mixed batch still offers undo that restores only the explicit marks", async () => {
  const rows = [
    { id: "done-pane", src: "pane", status: "done", mark: {} },
    { id: "marked", key: "k2", mark: { unread: true } },
  ];
  const { api, markCalls, toasts } = loadModule({}, rows);
  await api.markAllRead();
  assert.ok(toasts[0].opts?.action, "an undo must exist when at least one mark is restorable");
  const before = markCalls.length;
  await toasts[0].opts.action.onClick();
  // Only the explicit mark is restored; the native pane has nothing to restore.
  assert.equal(markCalls.length, before + 1);
  assert.equal(JSON.stringify(markCalls.at(-1)), JSON.stringify(["k2", { unread: true }]));
});

test("P1-2: the derived-group toggle listener is registered in the capture phase", () => {
  const { boxListeners } = loadModule();
  const toggle = boxListeners.find((l) => l.type === "toggle");
  assert.ok(toggle, "no toggle listener registered");
  assert.equal(toggle.capture, true, "toggle must use capture because the event does not bubble");
});

test("P1-2: a captured derived toggle persists the open state by project key", () => {
  const { api, boxListeners, saved } = loadModule();
  const toggle = boxListeners.find((l) => l.type === "toggle");
  const det = { dataset: { derived: "host\nrepo" }, open: true };
  toggle.fn({ target: { closest: () => det } });
  assert.equal(saved.sideDerivedOpen["host\nrepo"], true);
  assert.equal(api.derivedOpen("host\nrepo"), true);
  det.open = false;
  toggle.fn({ target: { closest: () => det } });
  assert.equal(saved.sideDerivedOpen["host\nrepo"], undefined);
});

test("P1-5: composition state gates query commits until compositionend", () => {
  const { api, listeners, els } = loadModule();
  const input = els["#side-search-input"];
  assert.equal(api.isSideComposing(), false);
  listeners.compositionstart[0]();
  assert.equal(api.isSideComposing(), true);
  // Input events while composing must not change the committed query.
  input.value = "nihao";
  listeners.input[0]({ isComposing: true });
  assert.equal(api.sideQuery, "");
  listeners.compositionend[0]();
  assert.equal(api.isSideComposing(), false);
  assert.equal(api.sideQuery, "nihao");
});

test("P1-3: the renderer keeps a collapse/show-less entry whenever history overflows", () => {
  const { api } = loadModule();
  const g = { key: "\nrepo", label: "repo", rows: [], rootRows: [], derivedRows: [], pinned: false };
  const many = Array.from({ length: 11 }, (_, i) => ({ id: "r" + i, html: "<a></a>", rank: 9 }));
  g.rows = many; g.rootRows = many;
  const ctx = { query: "", rows: many, sideFold: {}, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 };
  assert.match(api.renderProjectGroup(g, ctx), /data-act="ext-more"/);
  // With everything expanded, the same overflow still renders a show-less action.
  const ctxExpanded = { ...ctx, extAll: true };
  const html = api.renderProjectGroup(g, ctxExpanded);
  assert.match(html, /data-act="ext-more"/);
  assert.match(html, /Show less|收起/);
});

test("P1-4: a folded project is forced open during a search when it still has matches", () => {
  const { api } = loadModule();
  const rows = [{ id: "r1", html: "<a></a>", machine: "", cwd: "/repo" }];
  const g = { key: "\n/repo", label: "repo", rows, rootRows: rows, derivedRows: [], pinned: false };
  const folded = { "p:\n/repo": true };
  const closed = api.renderProjectGroup(g, { query: "", rows, sideFold: folded, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 });
  assert.doesNotMatch(closed, /\bopen\b/);
  const searched = api.renderProjectGroup(g, { query: "repo", rows, sideFold: folded, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 });
  assert.match(searched, /\bopen\b/);
});

test("sidebar search outer field starts at the navigation icon column", () => {
  const css = readFileSync(new URL("../../web/app-sidebar-projects.css", import.meta.url), "utf8");
  const rule = css.match(/\.side-search-row\s*\{([^}]*)\}/);
  assert.ok(rule, ".side-search-row rule must exist");
  // Both edges sit at the row inset, so the row's right edge lines up with the group titles too.
  assert.match(rule[1], /padding-inline:\s*var\(--row-px\)/);
});

test("sidebar search input keeps no border, outline or focus shadow so only the field shows one bubble", () => {
  const css = readFileSync(new URL("../../web/app-sidebar-projects.css", import.meta.url), "utf8");
  const rule = css.match(/\.side-search-field input\s*\{([^}]*)\}/);
  assert.ok(rule, ".side-search-field input rule must exist");
  assert.match(rule[1], /border:\s*0/);
  assert.match(rule[1], /outline:\s*0/);
  // A :focus-scoped reset beats the global input focus ring on specificity.
  assert.match(css, /\.side-search-field input:focus\s*\{\s*box-shadow:\s*none/);
  // The wrapping field still owns the visible focus state.
  assert.match(css, /\.side-search-field:focus-within\s*\{[^}]*box-shadow:\s*var\(--sel-ring\)/);
});

test("a project or derived fold made during a search holds for the search only", () => {
  const { api, shared, saved, boxListeners } = loadModule();
  const derived = { id: "d1", html: "<a></a>", machine: "", cwd: "/repo/.worktrees/x" };
  const rows = [{ id: "r1", html: "<a></a>", machine: "", cwd: "/repo" }, derived];
  const g = { key: "\n/repo", label: "repo", rows, rootRows: [rows[0]], derivedRows: [derived], pinned: false };
  const ctx = (query) => ({ query, rows, sideFold: {}, foldOf: foldWith(shared.searchFold), endedRank: 9, extAll: false, recentN: 8 });
  shared.searchFold["p:\n/repo"] = true;
  assert.doesNotMatch(api.renderProjectGroup(g, ctx("repo")), /data-dflt="0" open/);
  delete shared.searchFold["p:\n/repo"];
  assert.match(api.renderProjectGroup(g, ctx("repo")), /class="derived-group" data-derived="\n\/repo" open/);
  // Folding the derived group while searching keeps it apart from its saved state.
  api.sideQuery = "repo";
  const toggle = boxListeners.find((l) => l.type === "toggle").fn;
  const det = { open: false, dataset: { derived: "\n/repo" } };
  det.closest = () => det;
  toggle({ target: det });
  assert.equal(saved.sideDerivedOpen, undefined);
  assert.doesNotMatch(api.renderProjectGroup(g, ctx("repo")), /class="derived-group" data-derived="\n\/repo" open/);
});

test("a project with no session on main lists its derived sessions directly under a sub-label", () => {
  const { api } = loadModule();
  const ctx = (rows) => ({ query: "", rows, sideFold: {}, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 });
  const d1 = { id: "d1", html: '<a id="d1"></a>', rank: 1, machine: "", cwd: "/repo/.worktrees/a" };
  const d2 = { id: "d2", html: '<a id="d2"></a>', rank: 1, machine: "", cwd: "/repo/.worktrees/b" };
  const only = { key: "\n/repo", label: "repo", rows: [d1, d2], rootRows: [], derivedRows: [d1, d2], pinned: false };
  const flat = api.renderProjectGroup(only, ctx(only.rows));
  assert.doesNotMatch(flat, /class="derived-group"/, "no second fold inside the project");
  assert.match(flat, /<ul class="list"><li class="status-sublabel" role="presentation">没有 main 上的会话 · 2\u00a0个在派生分支<\/li><a id="d1"><\/a><a id="d2"><\/a>/);
  // A project with a session on main keeps the derived fold and no sub-label.
  const root = { id: "r1", html: '<a id="r1"></a>', rank: 1, machine: "", cwd: "/repo" };
  const mixed = { ...only, rows: [root, d1, d2], rootRows: [root] };
  const html = api.renderProjectGroup(mixed, ctx(mixed.rows));
  assert.match(html, /class="derived-group"/);
  assert.doesNotMatch(html, /status-sublabel/);
});

test("a project on a computer that is down is marked for the read-only notice, even with one computer", () => {
  const { api } = loadModule();
  const rows = [{ id: "r1", html: "<a></a>", machine: "down", cwd: "/repo" }];
  const g = { key: "down\n/repo", machine: "down", label: "repo", rows, rootRows: rows, derivedRows: [], pinned: true };
  const html = api.renderProjectGroup(g, { query: "", rows, sideFold: {}, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 });
  assert.match(html, /<details class="group proj" data-machine-offline="down"/);
  const up = api.renderProjectGroup({ ...g, machine: "" }, { query: "", rows, sideFold: {}, foldOf: foldWith(), endedRank: 9, extAll: false, recentN: 8 });
  assert.doesNotMatch(up, /data-machine-offline/);
});

test("C14-04: an empty batch read sends nothing and shows no zero-count toast", async () => {
  const { api, readRows, toasts } = loadModule();
  await api.markRowsRead([]);
  assert.deepEqual(readRows, []);
  assert.equal(toasts.length, 0);
});

test("C14-04: a derived-group toggle resyncs multi-select picks", () => {
  const { shared, boxListeners } = loadModule();
  let syncs = 0;
  shared.syncSideSelect = () => { syncs++; };
  const toggle = boxListeners.find((l) => l.type === "toggle");
  toggle.fn({ target: { closest: () => ({ dataset: { derived: "host\nrepo" }, open: true }) } });
  assert.equal(syncs, 1, "rows revealed or hidden by the fold must gain or drop their pick state");
});

test("置顶 counts in the project chips: sessions by agent marks, then a folder chip for projects", () => {
  const { api } = loadModule();
  const rows = [{ kind: "claude" }, { kind: "claude" }, { kind: "codex" }];
  const both = api.pinnedCountHTML(rows, 2);
  const chips = [...both.matchAll(/<span class="proj-agents([^"]*)"[^>]*aria-label="([^"]*)">([\s\S]*?)<span class="pa-n">(\d+)<\/span><\/span>/g)]
    .map((m) => ({ cls: m[1], label: m[2], marks: m[3], n: m[4] }));
  assert.equal(chips.length, 2);
  assert.equal(chips[0].n, "3", "the session chip counts the pinned sessions");
  assert.match(chips[0].marks, /<i>claude<\/i>[\s\S]*<i>codex<\/i>/, "led by their agents' marks, most used first");
  assert.equal(chips[1].cls, " pin-projects");
  assert.equal(chips[1].n, "2", "the folder chip counts the pinned projects");
  assert.match(chips[1].marks, /data-ico="folder"/, "with the folder icon from the shared set");
  assert.equal(chips[1].label, "2 个项目");
  // Without pinned projects it is just the session chip; without sessions just the folder.
  assert.doesNotMatch(api.pinnedCountHTML(rows, 0), /pin-projects/);
  assert.match(api.pinnedCountHTML([], 1), /^<span class="proj-agents pin-projects"/);
});
