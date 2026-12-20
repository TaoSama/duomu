import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-mobile-quickview-return.js", import.meta.url), "utf8");
const index = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");

function loadReturn(shared) {
  let factory;
  const history = {
    _state: null,
    get state() { return this._state ? JSON.parse(JSON.stringify(this._state)) : null; },
    set state(value) { this._state = value; },
    replaceState(state) { this._state = state; },
  };
  const location = { hash: "#/collie" };
  const context = {
    duomuApp: { register: (fn) => { factory = fn; } },
    history, location, console,
    document: { querySelector: () => null, addEventListener() {}, removeEventListener() {} },
    setTimeout: () => 0, clearTimeout() {}, requestAnimationFrame: () => 0,
    MutationObserver: class { observe() {} disconnect() {} },
    CSS: { escape: (value) => String(value).replace(/["\\]/g, "\\$&") },
  };
  vm.createContext(context);
  vm.runInContext(source, context, { filename: "app-mobile-quickview-return.js" });
  const generator = factory(shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(generator.next().value));
  generator.next();
  return { history, location };
}

function fixture() {
  const stores = { sideDerivedOpen: { main: true } };
  const calls = [];
  const shared = {
    navCur: 2, view: "collie", current: "chat:main", extCur: "",
    normHash: (hash) => (!hash || hash === "#" ? "#/" : hash === "#/wb/" ? "#/wb" : hash),
    sideQuery: "", sideView: "all", sideKind: "", extAll: false,
    sideFold: { going: true }, lastSideRow: "old",
    store: { get: (key, fallback) => structuredClone(stores[key] ?? fallback), set: (key, value) => { stores[key] = value; } },
    $: () => null,
    captureViewScroll: (...args) => {
      calls.push(["scroll", ...args]);
      return { routeKey: "collie", anchorId: "e101", top: 280 };
    },
    renderSessions: () => calls.push(["render"]),
    markProgrammaticScroll: () => {},
    captureMainRail: () => ({ selectedKey: "q1", searchOpen: true, searchQuery: "发布" }),
    restoreMainRail: (value) => calls.push(["rail", value]),
    captureGlobalSearch: () => ({ open: false, query: "验收", panelOpen: false }),
    restoreGlobalSearch: (value) => calls.push(["global-search", value]),
    captureQueryRails: () => ({ pane: { panelOpen: true } }),
    restoreQueryRails: (value) => calls.push(["query", value]),
    captureTaskView: () => ({ tab: "active", folded: ["p1"], scrollTop: 88 }),
    restoreTaskView: (value) => calls.push(["task", value]),
    replaceHash: (hash, extra, drop) => calls.push(["replace", hash, extra, drop]),
  };
  return { shared, calls, stores };
}

test("quickview modules load after their dependencies and the compass is distinct", () => {
  const nav = index.indexOf('<script src="/app-navigation.js"></script>');
  const task = index.indexOf('<script src="/app-task-panel.js"></script>');
  const rail = index.indexOf('<script src="/app-query-rail.js"></script>');
  const ret = index.indexOf('<script src="/app-mobile-quickview-return.js"></script>');
  const view = index.indexOf('<script src="/app-mobile-quickview.js"></script>');
  const app = index.indexOf('<script src="/app.js"></script>');
  assert.ok(nav >= 0 && task > nav && rail > task && ret > rail && view > ret && app > view);
  assert.match(index, /<link rel="stylesheet" href="\/app-mobile-quickview\.css">/);
  const icons = readFileSync(new URL("../../web/icons.js", import.meta.url), "utf8");
  assert.match(icons, /"compass-quickview": '<circle cx="12" cy="12" r="10"\/><path d="M17\.38 6\.62 14\.31 14\.31 6\.62 17\.38 9\.69 9\.69Z"\/>'/);
  assert.match(icons, /"panel-left"/);
  const shell = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");
  assert.match(shell, /id="quickview-btn"/);
  assert.match(shell, /id="new-btn"/);
});

test("quickview source captures sidebar, rail and task state without draft snapshots", () => {
  const { shared } = fixture();
  const env = loadReturn(shared);
  env.history.replaceState({ duomuIdx: 2 }, "");
  const snapshot = shared.captureQuickviewSource();
  assert.equal(snapshot.sourceIdx, 2);
  assert.equal(snapshot.sourceHash, "#/collie");
  assert.equal(snapshot.side.query, "");
  assert.deepEqual(snapshot.mainRail, { selectedKey: "q1", searchOpen: true, searchQuery: "发布" });
  assert.deepEqual(snapshot.globalSearch, { open: false, query: "验收", panelOpen: false });
  assert.deepEqual(snapshot.viewScroll, { routeKey: "collie", anchorId: "e101", top: 280 });
  assert.deepEqual(snapshot.task, { tab: "active", folded: ["p1"], scrollTop: 88 });
  assert.equal("draft" in snapshot, false);
  assert.equal(env.history.state.quickSource.token, snapshot.token);
});

test("Forward recapture refreshes source details while keeping the original source identity", () => {
  const { shared, calls } = fixture();
  const env = loadReturn(shared);
  shared.navCur = 3;
  shared.sideQuery = "shop-api";
  const previous = { sourceIdx: 2, sourceHash: "#/collie", view: "collie" };
  env.history.state = { duomuIdx: 3, quickView: { at: 1 }, quickSource: previous };

  const snapshot = shared.recaptureQuickviewSource();
  assert.equal(snapshot.sourceIdx, 2);
  assert.equal(snapshot.sourceHash, "#/collie");
  assert.equal(snapshot.side.query, "shop-api");
  assert.equal(calls.find(([name]) => name === "scroll")[3], 2, "scroll snapshot is stored under the source history index");
  assert.equal(env.history.state.quickSource.sourceIdx, 2);
  assert.equal(env.history.state.quickSource.side.query, "shop-api");
});

test("return restores once per history step and target replacement drops drawer layers", () => {
  const { shared, calls } = fixture();
  const env = loadReturn(shared);
  const side = {
    query: "订单", view: "status", kind: "codex", extAll: true,
    fold: { "status:going": false }, derived: { project: true }, lastRow: "w1:p1",
    scrollTop: 120, rowKey: "w1:p1", rowOffset: 42, viewsLeft: 12, onlyLeft: 0,
  };
  const source = {
    token: "qv-token", sourceIdx: 2, sourceHash: "#/collie", view: "collie", id: "chat:main",
    side, mainRail: { searchOpen: true, searchQuery: "订单" },
    globalSearch: { open: true, query: "验收", panelOpen: true },
    viewScroll: { routeKey: "collie", anchorId: "e101", top: 280 },
    queryRails: { pane: { panelOpen: false } }, task: { tab: "done", folded: [], scrollTop: 20 },
  };
  env.history.state = { duomuIdx: 2, quickSource: source };
  shared.restoreQuickviewReturn();
  assert.equal(shared.sideQuery, "订单");
  assert.equal(shared.sideView, "status");
  assert.equal(shared.sideKind, "codex");
  assert.equal(shared.extAll, true);
  assert.deepEqual(shared.sideFold, { "status:going": false });
  assert.equal(shared.lastSideRow, "w1:p1");
  assert.deepEqual(calls.filter(([name]) => name === "rail")[0][1], source.mainRail);
  assert.deepEqual(calls.filter(([name]) => name === "global-search")[0][1], source.globalSearch);
  assert.deepEqual(calls.filter(([name]) => name === "task")[0][1], source.task);
  assert.deepEqual(calls.filter(([name]) => name === "query")[0][1], source.queryRails);
  assert.equal(calls.filter(([name]) => name === "render").length, 1);
  assert.equal(env.history.state.quickSource, undefined, "the source snapshot is consumed with the return");
  const consumedState = env.history.state;
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "render").length, 1, "popstate and hashchange share one restore");

  shared.navCur = 3;
  env.history.state = { duomuIdx: 3, quickView: { at: 1 } };
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "render").length, 1);

  shared.navCur = 2;
  env.history.state = consumedState;
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "render").length, 1, "an ordinary later Back cannot restore stale quickview state");

  env.history.state = { duomuIdx: 2, quickSource: { ...source } };
  assert.equal(shared.takeQuickviewScroll(3, "pane"), null, "another route does not consume the saved position");
  assert.deepEqual(shared.takeQuickviewScroll(3, "collie"), source.viewScroll);
  assert.equal(env.history.state.quickSource.scrollConsumed, true, "consumption survives structured-clone history reads");
  assert.equal(shared.takeQuickviewScroll(3, "collie"), null, "the explicit quickview position is used only once");

  env.history.state = { quickSource: source };
  shared.replaceQuickviewTarget("#/auto/hooks");
  const [, hash, extra, drop] = calls.at(-1);
  assert.equal(hash, "#/auto/hooks");
  assert.equal(extra.duomuPrev, "#/collie");
  assert.equal("quickReturn" in extra, false);
  assert.ok(drop.includes("quickView") && drop.includes("quickSource") && drop.includes("taskPanel") && drop.includes("overlays"));
});

test("Forward-reopened quickview can arm a return source after the original was consumed", () => {
  const { shared, calls } = fixture();
  const env = loadReturn(shared);
  const source = {
    token: "qv-forward", sourceIdx: 2, sourceHash: "#/collie", view: "collie", id: "chat:main",
    side: {}, globalSearch: { open: false, query: "", panelOpen: false },
    viewScroll: { routeKey: "collie", anchorId: "e101", top: 280 },
  };
  shared.navCur = 3;
  env.history.state = { duomuIdx: 3, quickView: { at: 1 }, quickSource: source };
  shared.replaceQuickviewTarget("#/collie");

  // The first Back from the drawer consumed the copy on history idx 0. Forward
  // reopening and choosing search must still carry the drawer's source home.
  shared.navCur = 2;
  env.history.state = { duomuIdx: 2 };
  assert.deepEqual(shared.takeQuickviewScroll(3, "collie"), source.viewScroll);
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "global-search").length, 1);
  assert.equal(env.history.state.quickSource, undefined);

  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "global-search").length, 1, "armed source is consumed once");
});

test("return waits until the source view can accept it without consuming the snapshot", () => {
  const { shared, calls } = fixture();
  const env = loadReturn(shared);
  shared.view = "auto";
  shared.current = null;
  env.history.state = {
    duomuIdx: 2,
    quickSource: { sourceIdx: 2, sourceHash: "#/collie", view: "collie", id: "chat:main", side: {} },
  };
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "render").length, 0);
  assert.ok(env.history.state.quickSource, "not consumed before the route is ready");

  shared.view = "collie";
  shared.restoreQuickviewReturn();
  assert.equal(calls.filter(([name]) => name === "render").length, 1);
  assert.equal(env.history.state.quickSource, undefined);
});

test("quickview engineering row truncates long machine names before #PR and CI badges", () => {
  const css = readFileSync(new URL("../../web/app-mobile-quickview.css", import.meta.url), "utf8");
  const machRule = css.match(/\.qv-row-eng \.qv-eng-mach\s*\{([^}]*)\}/);
  assert.ok(machRule, "expected .qv-row-eng .qv-eng-mach rule");
  assert.match(machRule[1], /flex:\s*0\s+1\s+auto/);
  assert.match(machRule[1], /min-width:\s*0/);
  assert.match(machRule[1], /max-width:\s*9em/);
  assert.match(machRule[1], /overflow:\s*hidden/);
  assert.match(machRule[1], /text-overflow:\s*ellipsis/);
  assert.match(css, /\.qv-row-eng \.qv-eng-pr\s*\{[^}]*flex:\s*none/);
  assert.match(css, /\.qv-row-eng \.qv-eng-ci\s*\{[^}]*flex:\s*none/);
});
