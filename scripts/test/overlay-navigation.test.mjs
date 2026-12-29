import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const source = readFileSync(new URL("../../web/app-overlay-navigation.js", import.meta.url), "utf8");

function fixture(leaderChat = false) {
  const entries = [{ duomuIdx: 0 }, ...(leaderChat ? [{ duomuIdx: 1, leaderChat: true, leaderChatHash: "#/collie?entry=e1" }] : [])];
  const hashes = leaderChat ? ["#/collie", "#/collie?entry=e1"] : ["#/collie"];
  const location = { hash: hashes.at(-1) };
  const timers = [];
  let api, index = leaderChat ? 1 : 0;
  const shared = {
    $: () => null,
    get navCur() { return index; },
    navTrail: new Map(),
    layerStep(state) {
      if (leaderChat && state.overlays) entries[index] = { ...entries[index], ...state, duomuIdx: index };
      else entries.splice(++index, entries.length, { ...state, duomuIdx: index });
      hashes.splice(index, hashes.length, location.hash);
    },
  };
  const route = (previous) => {
    api.closeRouteOverlays(history.state.overlays);
    api.restoreRouteOverlays(history.state.overlays, previous);
  };
  const history = {
    get state() { return entries[index]; },
    replaceState(state) { entries[index] = state; },
    go(steps) {
      const previous = index;
      index += steps;
      location.hash = hashes[index];
      route(previous);
    },
    back() { this.go(-1); },
    navigate(hash, beforeRoute) {
      const previous = index;
      location.hash = hash;
      shared.layerStep({});
      if (beforeRoute) {
        const state = entries[index];
        entries[index] = null;
        beforeRoute();
        entries[index] = state;
      }
      route(previous);
    },
  };
  vm.runInNewContext(source, {
    duomuApp: { register(generator) {
      const module = generator(shared);
      api = module.next().value;
      module.next();
    } },
    location,
    window: { navigation: { get canGoForward() { return index < entries.length - 1; } } },
    history, setTimeout: (fn) => timers.push(fn), MutationObserver: class {},
  });
  const shows = new Set();
  function open(key, { restorable = true } = {}) {
    shows.add(key);
    api.trackOverlay(key, restorable ? () => shows.add(key) : null, () => shows.delete(key));
  }
  function close(key) {
    shows.delete(key);
    api.untrackOverlay(key);
  }
  return { shows, history, open, close, nextTick() { for (const fn of timers.splice(0)) fn(); } };
}

test("Back, Forward, and dismissal affect only the top overlay", () => {
  const { shows, history, open, close, nextTick } = fixture();
  open("image");
  open("options");
  history.back();
  assert.deepEqual([...shows], ["image"]);
  history.go(1);
  assert.deepEqual([...shows], ["image", "options"]);
  close("options");
  nextTick();
  assert.deepEqual([...shows], ["image"]);
  assert.equal(history.state.duomuIdx, 1);
  history.back();
  assert.equal(shows.size, 0);
});

test("Leader overlay dismissal replaces its current entry without Back", () => {
  const { shows, history, open, close, nextTick } = fixture(true);
  open("image");
  assert.equal(history.state.duomuIdx, 1);
  assert.equal(history.state.overlays.length, 1);
  close("image");
  nextTick();
  assert.equal(shows.size, 0);
  assert.equal(history.state.duomuIdx, 1);
  assert.equal(history.state.overlays.length, 0);
});

test("Leader Forward strips a consumed one-shot dialog without leaving the chat", () => {
  const { shows, history, open } = fixture(true);
  open("prompt", { restorable: false });
  assert.equal(history.state.duomuIdx, 1);
  history.back();
  assert.equal(history.state.duomuIdx, 0);
  history.go(1);
  assert.equal(history.state.duomuIdx, 1);
  assert.equal(history.state.leaderChat, true);
  assert.equal(history.state.overlays.length, 0);
  assert.equal(shows.size, 0);
});

test("Leader Back and Forward restore every stacked overlay", () => {
  const { shows, history, open } = fixture(true);
  open("image");
  open("options");
  history.back();
  assert.equal(shows.size, 0);
  history.go(1);
  assert.equal(history.state.duomuIdx, 1);
  assert.deepEqual([...shows], ["image", "options"]);
});

test("an action that closes a menu and opens a dialog reuses the same step", () => {
  const { shows, history, open, close, nextTick } = fixture();
  open("menu");
  close("menu");
  open("dialog");
  nextTick();
  assert.equal(history.state.duomuIdx, 1);
  history.back();
  history.go(1);
  assert.deepEqual([...shows], ["dialog"]);
});

test("rapid Back and Forward supersede the pending Back from a close control", () => {
  const { shows, history, open, close, nextTick } = fixture();
  open("menu");
  close("menu");
  history.back();
  history.go(1);
  nextTick();
  assert.equal(history.state.duomuIdx, 1);
  assert.deepEqual([...shows], ["menu"]);
});

test("Forward skips a prompt whose action has already ended", () => {
  const { shows, history, open } = fixture();
  open("lightbox");
  open("editor", { restorable: false });
  history.back();
  history.go(1);
  assert.equal(history.state.duomuIdx, 1);
  assert.deepEqual([...shows], ["lightbox"]);
});

test("a picker opened in a forward form carries its history snapshot", () => {
  const { history, open } = fixture();
  const inboxMenu = { kind: "forward", form: "fixture" };
  history.navigate("#/auto/inbox");
  history.replaceState({ ...history.state, inboxMenu });
  const picker = { closest: (selector) => selector === ".lark-inbox-menu" };
  open(picker);
  assert.equal(history.state.inboxMenu, inboxMenu);
});

test("a menu action that navigates consumes its history step in both directions", () => {
  for (const timerFirst of [false, true]) {
    const { shows, history, open, close, nextTick } = fixture();
    open("menu");
    close("menu");
    history.navigate("#/auto", timerFirst ? nextTick : null);
    nextTick();
    history.back();
    assert.equal(history.state.duomuIdx, 0);
    assert.equal(shows.size, 0);
    history.go(1);
    assert.equal(history.state.duomuIdx, 2);
    assert.equal(shows.size, 0);
  }
});

test("Back skips a finished one-shot dialog on the way from another route", () => {
  const { shows, history, open } = fixture();
  open("prompt", { restorable: false });
  history.navigate("#/auto");
  history.back();
  assert.equal(history.state.duomuIdx, 0);
  assert.equal(shows.size, 0);
  history.go(1);
  assert.equal(history.state.duomuIdx, 2);
});

const app = readAppSource();
const section = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));

test("Escape closes the reply drawer beside a pinned or collapsed task panel", () => {
  let keydown, dismissed = 0;
  const env = vm.createContext({
    $: () => ({ classList: { contains: () => false } }),
    document: {
      addEventListener: (_, listener) => { keydown = listener; },
      querySelector: () => null,
    },
    runOpen: {}, composing: () => false, hdrStatus: {}, pendingOpen: false,
    taskPanel: { hidden: false }, taskDock: { pinned: false },
    dismissRun: () => { dismissed++; },
  });
  vm.runInContext(section("  // Esc closes what is on top:", "  let runDragW"), env);
  keydown({ key: "Escape" });
  assert.equal(dismissed, 0);
  env.taskDock.pinned = true;
  for (const inert of [false, true]) {
    env.taskPanel.inert = inert;
    keydown({ key: "Escape" });
  }
  assert.equal(dismissed, 2);
});

function tasksFixture() {
  const entries = [{ duomuIdx: 0 }], timers = [], popstate = new Set();
  let detail, panelClick;
  const env = {
    taskPanel: { hidden: true, scrollTop: 0, addEventListener(name, fn) { if (name === "click") panelClick = fn; } },
    taskDock: { canRestore: () => false, syncPanel() {} }, view: "collie", narrow: () => true, inSteppedDialog: () => false,
    taskBtn: { setAttribute() {}, classList: { toggle() {} } },
    taskPanelLayer: 0, taskScrollRestore: 0, taskTab: "active", taskErr: null, foldedTaskGroups: new Set(),
    navCur: 0, renderTaskPanel() {}, setLeaderDetail(id) { const changed = detail !== id; detail = id; return changed; },
    location: { hash: "#/collie" },
    layerStep(state) { entries.splice(++env.navCur, entries.length, { ...state, duomuIdx: env.navCur }); },
    pushHash(hash, extra, clean = false) { entries.splice(++env.navCur, entries.length, { ...(clean ? {} : env.history.state), ...extra, duomuIdx: env.navCur }); env.location.hash = hash; },
    replaceHash(hash, extra, _dropKeys, clean = false) { entries[env.navCur] = { ...(clean ? {} : env.history.state), ...extra, duomuIdx: env.navCur }; env.location.hash = hash; },
    route() {}, closeFilePane() {}, closeRun() {}, addEventListener(name, fn) { if (name === "popstate") popstate.add(fn); },
    setTimeout: (fn) => timers.push(fn),
    history: {
      get state() { return entries[env.navCur]; },
      replaceState(state) { entries[env.navCur] = state; },
      go(delta) {
        env.navCur += delta;
        env.syncTaskPanel(entries[env.navCur].taskPanel);
        for (const fn of [...popstate]) { popstate.delete(fn); fn(); }
      },
    },
  };
  vm.createContext(env);
  vm.runInContext(section("  function taskPanelSnapshot(", "  function openTaskFile(") +
    section("  function syncTaskPanel(", "  taskBtn.addEventListener") +
    section('  taskPanel.addEventListener("click"', "  function closeTaskOnOutsideClick(") +
    section("  function closeTaskOnOutsideClick(", '  document.addEventListener("click", closeTaskOnOutsideClick)'), env);
  const click = (...selectors) => env.closeTaskOnOutsideClick({ target: { closest: (selector) => selectors.includes(selector) } });
  return { env, get detail() { return detail; }, click, panelClick, nextTick() { for (const fn of timers.splice(0)) fn(); } };
}

test("following a task decision or same-page link leaves the pinned panel open", () => {
  const { env, click, panelClick } = tasksFixture();
  env.narrow = () => false;
  env.openTaskPanel();
  env.taskDock.pinned = true;
  const decisions = [];
  env.followDecision = (spec) => decisions.push(spec);
  panelClick({ target: { closest: (selector) => selector === "[data-task-decision]" ? { dataset: { taskDecision: "e42" } } : null } });
  assert.deepEqual(decisions, ["e42"]);
  assert.equal(env.taskPanel.hidden, false);
  click("#task-panel a[href]");
  assert.equal(env.taskPanel.hidden, false);
});

test("returning to Duomu without a history layer restores a saved task dock", () => {
  const { env } = tasksFixture();
  env.taskDock.canRestore = () => env.view === "collie";
  env.syncTaskPanel();
  assert.equal(env.taskPanel.hidden, false);
  env.view = "prefs";
  env.syncTaskPanel();
  assert.equal(env.taskPanel.hidden, true);
  env.view = "collie";
  env.syncTaskPanel();
  assert.equal(env.taskPanel.hidden, false);
});

test("the mobile task list and Leader detail own separate steps", () => {
  const tasks = tasksFixture(), { env } = tasks;
  env.openTaskPanel();
  env.taskPanel.scrollTop = 42;
  env.openTaskLeader("run-1");
  assert.equal(env.navCur, 2);
  assert.equal(tasks.detail, "run-1");
  env.history.go(-1);
  assert.equal(env.taskPanel.hidden, false);
  assert.equal(env.taskPanel.scrollTop, 42);
  assert.equal(tasks.detail, undefined);
  env.history.go(1);
  assert.equal(tasks.detail, "run-1");
  env.dismissTaskPanel();
  assert.equal(env.navCur, 0);
  assert.equal(env.taskPanel.hidden, true);
});

test("Leader chat replaces the mobile task steps and returns before the panel", () => {
  const { env } = tasksFixture();
  env.openTaskLeader("run-1");
  assert.equal(env.navCur, 2);
  env.openLeaderChat("#/collie?entry=e1");
  assert.equal(env.navCur, 1);
  assert.equal(env.history.state.leaderChat, true);
  assert.equal(env.history.state.leaderChatHash, "#/collie?entry=e1");
  assert.equal(env.history.state.taskPanel, undefined);
  assert.equal(env.taskPanel.hidden, true);
  env.history.go(-1);
  assert.equal(env.navCur, 0);
});

test("Leader chat has one new history entry on desktop", () => {
  const { env } = tasksFixture();
  env.narrow = () => false;
  env.openTaskLeader("run-1");
  assert.equal(env.navCur, 0);
  env.openLeaderChat("#/collie?entry=e1");
  assert.equal(env.navCur, 1);
  assert.equal(env.history.state.leaderChat, true);
  env.history.go(-1);
  assert.equal(env.navCur, 0);
});

test("reopening the current Leader chat does not push a duplicate entry", () => {
  const { env } = tasksFixture();
  env.narrow = () => false;
  env.location.hash = "#/collie?entry=e1";
  Object.assign(env.history.state, { leaderChat: true, leaderChatHash: env.location.hash, duomuPrev: "#/collie", file: { path: "old.md" } });
  env.openLeaderChat(env.location.hash);
  assert.equal(env.navCur, 0);
  assert.equal(env.history.state.leaderChat, true);
  assert.equal(env.history.state.duomuPrev, "#/collie");
  assert.equal(env.history.state.file, undefined);
});

test("a task panel outside click pops Leader detail and its list", () => {
  const { env, click, nextTick } = tasksFixture();
  env.openTaskLeader("run-1");
  click();
  nextTick();
  assert.equal(env.navCur, 0);
  assert.equal(env.taskPanel.hidden, true);
});

test("task links preserve the source and outside clicks do not pop a newer step", () => {
  const { env, click, nextTick } = tasksFixture();
  env.openTaskLeader("run-1");
  const panel = env.history.state.taskPanel;
  click(".task-wrap", "#task-panel a[href]");
  assert.equal(env.history.state.taskPanel, panel);
  click();
  env.layerStep({ taskPanel: panel, overlays: [1] });
  nextTick();
  assert.equal(env.navCur, 3);
  assert.equal(env.history.state.taskPanel, panel);
});

test("device detail history restores its tab and the list scroll", () => {
  const body = { scrollTop: 72 }, entries = [{}];
  let index = 0;
  const env = {
    machineDetail: null, $: () => body, markProgrammaticScroll() {},
    selectMachineTab(tab) { env.machineDetail.tab = tab; }, drawFleetUp() {},
    layerStep(state) { entries.splice(++index, entries.length, state); },
  };
  vm.createContext(env);
  vm.runInContext(section("  function openMachineDetail(", "  async function selectMachineTab("), env);
  env.openMachineDetail("node", "disk");
  assert.equal(index, 1);
  assert.equal(body.scrollTop, 0);
  env.syncMachineDetail(entries[0].machine);
  assert.equal(env.machineDetail, null);
  assert.equal(body.scrollTop, 72);
  env.syncMachineDetail(entries[1].machine);
  assert.equal(env.machineDetail.id, "node");
  assert.equal(env.machineDetail.tab, "disk");
  assert.equal(index, 1);
});

test("a click counts as inside a dialog while any dialog is open", () => {
  let open = null;
  const context = {
    duomuApp: { register(generator) {
      const module = generator({ narrow: () => true });
      context.api = module.next().value;
      module.next();
    } },
    location: { hash: "#/collie" }, history: { state: null }, window: {},
    document: { documentElement: {}, querySelector: (selector) => (selector === "dialog[open]" ? open : null) },
    MutationObserver: class { observe() {} },
  };
  vm.runInNewContext(source, context);
  const outside = { closest: () => null };
  assert.equal(context.api.inSteppedDialog(outside), false);
  open = {};
  assert.equal(context.api.inSteppedDialog(outside), true);
});

test("modal dialogs get an overlay step only when they do not already own a history step", () => {
  const entries = [{ duomuIdx: 0 }];
  let index = 0, observerCb;
  const shared = {
    narrow: () => true,
    get navCur() { return index; },
    navHash: "#/auto",
    navTrail: new Map([[0, "#/auto"]]),
    dismissDialog: (dlg) => { dlg.open = false; },
    isSheetSubmitting: () => false,
    hasCustomSheetGuard: () => false,
    hasUnsavedSheetEdits: () => false,
    layerStep(state) {
      const next = { ...entries[index], ...state, duomuIdx: ++index };
      if (!state.inboxMenu) delete next.inboxMenu;
      entries.splice(index, entries.length, next);
    },
  };
  const location = { hash: "#/auto" };
  const history = {
    get state() { return entries[index]; },
    replaceState(st) { entries[index] = st; },
    back() { index = Math.max(0, index - 1); },
  };
  const makeDialog = ({ id = "", classes = [] } = {}) => ({
    id, localName: "dialog", open: true, isConnected: true,
    matches(sel) {
      if (sel === ":modal") return true;
      if (sel === ".lark-inbox-menu") return classes.includes("lark-inbox-menu");
      return false;
    },
    closest() { return null; },
  });
  vm.runInNewContext(source, {
    duomuApp: { register(gen) { const m = gen(shared); m.next(); m.next(); } },
    location, history, window: {},
    duomuTaskDelivery: { deliveryLink: /^#\/d\// },
    duomuShare: { request: (h) => h.startsWith("#/share?") ? new URLSearchParams(h.slice(8)) : null },
    document: { documentElement: {}, querySelector: () => null },
    MutationObserver: class { constructor(cb) { observerCb = cb; } observe() {} },
    setTimeout() {}, clearTimeout() {},
  });

  // Inbox forward-detail owns history.state.inboxMenu -> observer must NOT push a second step.
  entries.splice(++index, entries.length, { duomuIdx: index, inboxMenu: { kind: "forward-detail", id: "m1" } });
  const inboxFwd = makeDialog({ classes: ["lark-inbox-menu", "im-forward-dialog"] });
  observerCb([{ type: "attributes", target: inboxFwd }]);
  assert.equal(index, 1, "inbox forward-detail with inboxMenu keeps a single history step");
  assert.equal(history.state.overlays, undefined);

  // Archived forward-detail has NO history.state.inboxMenu -> observer MUST assign one step.
  entries.splice(++index, entries.length, { duomuIdx: index });
  const archivedFwd = makeDialog({ classes: ["lark-inbox-menu", "im-forward-dialog"] });
  observerCb([{ type: "attributes", target: archivedFwd }]);
  assert.equal(index, 3, "archived forward-detail without inboxMenu receives one overlay step");
  assert.equal(history.state.overlays?.length, 1);

  // #quickview-dialog owns history.state.quickView -> no duplicate step.
  entries.splice(++index, entries.length, { duomuIdx: index, quickView: { at: 1 } });
  observerCb([{ type: "attributes", target: makeDialog({ id: "quickview-dialog" }) }]);
  assert.equal(index, 4, "quickview with quickView state does not get a second step");

  // #share-sheet on #/share? route -> no duplicate step.
  location.hash = "#/share?id=abc";
  entries.splice(++index, entries.length, { duomuIdx: index });
  observerCb([{ type: "attributes", target: makeDialog({ id: "share-sheet" }) }]);
  assert.equal(index, 5, "share-sheet on #/share? route does not get a second step");

  // #task-delivery with history.state.delivery -> no duplicate step; without -> gets one step.
  location.hash = "#/collie";
  entries.splice(++index, entries.length, { duomuIdx: index, delivery: { start: index } });
  observerCb([{ type: "attributes", target: makeDialog({ id: "task-delivery" }) }]);
  assert.equal(index, 6, "task-delivery with delivery state does not get a second step");

  entries.splice(++index, entries.length, { duomuIdx: index });
  observerCb([{ type: "attributes", target: makeDialog({ id: "task-delivery" }) }]);
  assert.equal(index, 8, "task-delivery without delivery state or link receives one overlay step");
});
