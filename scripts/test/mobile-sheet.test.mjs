import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const source = readFileSync(new URL("../../web/app-mobile-sheet.js", import.meta.url), "utf8");
const app = readAppSource();
const fileSelector = ".has-file #file-view";
const fileSource = app.slice(app.indexOf('  const pane = $("#file-view");'), app.indexOf("  function openReaderLink("));
const chatDrawSource = app.slice(app.indexOf("  function renderBackgroundChat("), app.indexOf("  function routerRecoveryActions("));
const layersSource = app.slice(app.indexOf("  function layerStep("), app.indexOf("  function goBack("));
const runWidthSource = app.slice(app.indexOf("  const RUN_W ="), app.indexOf("  const ICON_RUN ="));
const runHistorySource = app.slice(app.indexOf("  let runTimer ="), app.indexOf("  // Redrawn with the chat"));
const besideSource = app.slice(app.indexOf("  const MAIN_MIN ="), app.indexOf("  // The sidebar's edge"));
const closedPaneSource = app.slice(app.indexOf("  function skipClosedPane("), app.indexOf("  const repeatableDialogs ="));
const focusFeedbackSource = app.slice(app.indexOf("  function focusFeedback("), app.indexOf("  function showFeedbackToast("));

function fixture({ width = 390, narrow = width <= 760, scrollTop = 0, header = false, nestedFiles = 1, nestedRun = false, deferCloseTimer = false, topLevelNavigation = false } = {}) {
  const listeners = new Map();
  const classes = new Set(nestedRun ? ["has-run"] : []);
  classes.contains = classes.has.bind(classes);
  classes.remove = classes.delete.bind(classes);
  const open = () => classes.contains("has-file");
  const entries = [{ duomuIdx: 0 }, { duomuIdx: 1, ...(nestedRun ? { run: "e12" } : {}) }];
  const motions = [];
  const closeTimers = new Map();
  let nextTimer = 0;
  let traversals = 0;
  const widths = new Map();
  const runPane = { hidden: !nestedRun, offsetWidth: 1 };
  const runInner = { get offsetWidth() { return widths.get("--run-w") ?? 420; } };
  const fileInner = { get offsetWidth() { return widths.get("--file-w") ?? 600; } };
  const sheet = {
    isConnected: true, hidden: true, offsetHeight: 844, offsetWidth: 1, classList: new Set(), style: {}, tagName: "ASIDE",
    matches: (selector) => open() && selector === fileSelector,
    closest: () => null,
    contains: (node) => node === sheet || node === target,
    getBoundingClientRect: () => ({ top: 0 }),
    animate(frames, options) {
      const motion = { frames, options, cancel() {} };
      motions.push(motion);
      return motion;
    },
  };
  sheet.classList.remove = sheet.classList.delete.bind(sheet.classList);
  sheet.classList.toggle = (name, on) => on ? sheet.classList.add(name) : sheet.classList.delete(name);
  const target = {
    parentElement: sheet, scrollTop, scrollHeight: 1600, clientHeight: 750,
    closest: (selector) => selector === fileSelector && open() ? sheet : selector === ".fv-head" && header ? target : null,
  };
  const env = {
    location: { hash: "#/collie" }, innerHeight: 844, performance: { now: () => 0 },
    window: { getSelection: () => null }, matchMedia: () => ({ matches: false }),
    requestAnimationFrame: (callback) => callback(),
    getComputedStyle: (node) => ({ overflowY: node === target ? "auto" : "hidden" }),
    document: {
      addEventListener: (type, callback) => listeners.set(type, callback),
      documentElement: { style: { setProperty: (name, value) => widths.set(name, parseInt(value, 10)) } },
    },
    navCur: 1, navHash: "#/collie", navTrail: new Map(), fileHistory: new Map(), fileSeq: 0, fileUrl: "",
    runOpen: nestedRun ? { root: "e12" } : null,
    $: (selector) => ({
      "#app": { classList: classes }, "#file-view": sheet, "#file-view .fv-inner": fileInner,
      "#run-view": runPane, "#run-view .run-inner": runInner, "#run-composer": { _selectDraft() {} },
      ".side": { offsetWidth: width >= 1001 ? 300 : 0 },
    })[selector],
    runPane, runBox: {}, runs: { threads: new Map(["e12", "e13"].map((id) => [id, { latest: id }])) },
    talkKey: (id) => id, markRunMore() {}, renderRun() {}, touchMQ: { matches: true },
    innerWidth: width, wideMQ: { matches: width >= 1001 }, store: { get: (_, fallback) => fallback },
    narrow: () => narrow, narrowMQ: { addEventListener: (type, fn) => listeners.set("viewport-" + type, fn) }, hdrStatus: {}, deliveryLayer: null,
    inboxOpen: () => false, discardForwardFiles() {}, syncFileSwipeState() {},
    quoteSelection: { clear() {} }, closeFeedbackMenu() {}, clearDirectoryView() {},
    clearTimeout(id) { closeTimers.delete(id); },
    setTimeout(close, delay) {
      if (!deferCloseTimer || delay !== 360) return close();
      closeTimers.set(++nextTimer, close);
      return nextTimer;
    },
    view: "collie", renderRouterFailover() {}, renderSuperMain() {}, renderResourceAlerts() {}, syncTopicDecor() {},
    openFile: (...args) => env.showFilePane(...args),
    keepFeedbackFile: false, feedbackDraft: () => ({}),
    route() {
      env.navHash = env.location.hash;
      env.navCur = entries.length - 1;
      env.syncFile();
    },
    history: {
      get state() { return entries[env.navCur]; },
      pushState(state, _, hash) {
        entries.splice(state.duomuIdx, entries.length, state);
        env.location.hash = hash;
      },
      replaceState(state, _, hash) {
        entries[env.navCur] = state;
        if (hash) env.location.hash = hash;
      },
      go(steps) {
        traversals++;
        const previous = env.navCur;
        env.navCur += steps;
        env.syncFile();
        env.syncRun();
        env.skipClosedPane(previous);
      },
      back() { this.go(-1); },
      forward() { this.go(1); },
    },
  };
  if (topLevelNavigation) {
    const entry = (index) => ({ index, key: String(index), sameDocument: true });
    env.window.navigation = {
      get currentEntry() { return entry(env.navCur); },
      entries: () => entries.map((_, index) => entry(index)),
      traverseTo(key) {
        env.history.go(Number(key) - env.navCur);
        return { finished: Promise.resolve() };
      },
    };
  }
  env.appLayout = env.$("#app");
  env.side = env.$(".side");
  env.duomuApp = { register(generator) {
    const shared = { narrow: () => narrow, dismissFile: () => env.dismissFile(), get navCur() { return env.navCur; } };
    const init = generator(shared);
    init.next();
    init.next();
  } };
  vm.createContext(env);
  vm.runInContext(layersSource + besideSource + runWidthSource + runHistorySource + fileSource + closedPaneSource + focusFeedbackSource + chatDrawSource, env);
  if (nestedRun) vm.runInContext("runIdx = navCur", env);
  for (let i = 0; i < nestedFiles; i++) env.showFilePane(`preview-${i}.md`, false, { relative: i > 0 });
  vm.runInContext(source, env);

  const emit = (type, y, timeStamp, { x = 90, count = 1 } = {}) => {
    const event = {
      target, touches: Array.from({ length: count }, () => ({ clientX: x, clientY: y })),
      timeStamp, cancelable: true, preventDefault() { this.defaultPrevented = true; },
    };
    listeners.get(type)(event);
    return !!event.defaultPrevented;
  };
  function setNarrow(next) {
    narrow = next;
    listeners.get("viewport-change")();
  }
  function finishCloseAnimation() {
    for (const [id, close] of closeTimers) {
      closeTimers.delete(id);
      close();
    }
  }
  return { emit, motions, sheet, env, open, widths, setNarrow, finishCloseAnimation, traversals: () => traversals };
}

test("pulling the mobile reader closed flushes before cleanup and preserves a pending bottom follow", () => {
  const f = fixture({ deferCloseTimer: true });
  const seen = [];
  f.env.renderSuperMain = (opts) => seen.push(["chat", opts]);
  const side = () => seen.push(["side"]);
  f.env.renderBackgroundChat({ scrollBottom: true, background: true });
  f.env.renderBackgroundChat({ preserve: false });
  f.env.drawBehindFile(side);
  f.env.renderBackgroundChat(); // state SSE
  f.env.drawBehindFile(side);
  assert.deepEqual(seen, []);

  f.emit("touchstart", 40, 0);
  f.emit("touchmove", 220, 210);
  f.emit("touchend", 220, 280, { count: 0 });
  f.motions[0].onfinish();
  assert.equal(f.sheet.hidden, false, "the transition cleanup is still pending");
  assert.deepEqual(seen, [["chat", { scrollBottom: true, background: true }], ["side"]]);

  f.env.renderBackgroundChat(); // state SSE before the close animation timer fires
  f.finishCloseAnimation();
  assert.equal(f.sheet.hidden, true);
  assert.deepEqual(seen, [["chat", { scrollBottom: true, background: true }], ["side"], ["chat", undefined]]);
});

test("a route change discards drawer work before landing on a historical entry", () => {
  const f = fixture({ deferCloseTimer: true });
  const seen = [];
  f.env.renderSuperMain = (opts) => seen.push(opts);
  f.env.renderBackgroundChat({ scrollBottom: true, background: true });
  f.env.closeFilePane({ routeChange: true });
  f.env.renderSuper({ force: true });
  f.finishCloseAnimation();
  assert.deepEqual(seen, [{ force: true }]);
});

test("a direct chat render invalidates a redraw queued behind the drawer", () => {
  const f = fixture({ deferCloseTimer: true });
  const seen = [];
  f.env.renderRouterFailover = () => seen.push("failover");
  f.env.renderSuperMain = (opts) => seen.push(opts);
  f.env.renderBackgroundChat({ scrollBottom: true, background: true });
  f.env.renderSuper({ force: true });
  f.env.dismissFile();
  f.finishCloseAnimation();
  assert.deepEqual(seen, ["failover", { force: true }]);
});

test("widening the viewport flushes the views and keeps the file open", () => {
  const f = fixture();
  const observed = [];
  const draw = (value) => observed.push(value);
  f.env.drawBehindFile(draw, "old");
  f.env.drawBehindFile(draw, "queued");
  assert.deepEqual(observed, []);
  f.setNarrow(false);
  assert.equal(f.open(), true);
  f.env.drawBehindFile(draw, "visible");
  assert.deepEqual(observed, ["queued", "visible"]);
});

test("a pull over the threshold dismisses all linked-file steps, and the next Back leaves chat", () => {
  const f = fixture({ header: true, scrollTop: 40, nestedFiles: 3 });
  f.emit("touchstart", 40, 0);
  assert.equal(f.emit("touchmove", 220, 210), true);
  assert.equal(f.sheet.style.translate, "0 126px");
  f.emit("touchend", 220, 280, { count: 0 });
  assert.equal(f.open(), true);
  f.motions[0].onfinish();
  assert.equal(f.open(), false);
  assert.equal(f.env.navCur, 1);
  assert.equal(f.traversals(), 1);
  f.env.history.back();
  assert.equal(f.env.navCur, 0);
});

test("pulling a file closed returns to the replies drawer before the next Back returns to chat", () => {
  const f = fixture({ header: true, nestedRun: true });
  assert.equal(f.env.history.state.run, "e12");
  assert.equal(f.env.runOpen?.root, "e12");
  f.emit("touchstart", 40, 0);
  f.emit("touchmove", 220, 210);
  f.emit("touchend", 220, 280, { count: 0 });
  f.motions[0].onfinish();
  assert.equal(f.open(), false);
  assert.equal(f.env.runOpen?.root, "e12");
  assert.equal(f.env.history.state.run, "e12");
  assert.equal(f.env.navCur, 1);
  f.env.history.back();
  assert.equal(f.env.runOpen, null);
  assert.equal(f.env.navCur, 0);
});

test("a short slow pull from the top follows the finger and springs back", () => {
  const f = fixture();
  f.emit("touchstart", 40, 0);
  assert.equal(f.emit("touchmove", 95, 220), true);
  f.emit("touchend", 95, 310, { count: 0 });
  assert.equal(f.motions[0].frames[1].translate, "0 0px");
  f.motions[0].onfinish();
  assert.equal(f.sheet.classList.has("sheet-pulling"), false);
  assert.equal(f.open(), true);
  assert.equal(f.traversals(), 0);
});

test("a short fast flick from the top dismisses the preview", () => {
  const f = fixture();
  f.emit("touchstart", 40, 0);
  f.emit("touchmove", 95, 36);
  f.emit("touchend", 95, 45, { count: 0 });
  f.motions[0].onfinish();
  assert.equal(f.open(), false);
});

test("vertical scrolling away from the top, horizontal swipes, multi-touch and desktop pass through", () => {
  for (const [config, x, y, count] of [
    [{ scrollTop: 60 }, 90, 220, 1], [{}, 300, 60, 1], [{}, 90, 220, 2], [{ narrow: false }, 90, 220, 1],
  ]) {
    const f = fixture(config);
    assert.equal(f.emit("touchstart", 40, 0, { count }), false);
    assert.equal(f.emit("touchmove", y, 10, { x, count }), false);
    f.emit("touchend", y, 20, { count: 0 });
    assert.equal(f.motions.length, 0);
    assert.equal(f.open(), true);
  }
});

test("file close and browser Back still close the preview in one step", () => {
  for (const close of [(env) => env.dismissFile(), (env) => env.history.back()]) {
    const f = fixture();
    close(f.env);
    assert.equal(f.open(), false);
    assert.equal(f.env.navCur, 1);
    assert.equal(f.traversals(), 1);
  }
});

test("a wide reader yields the opening replies drawer and closing restores its step", () => {
  for (const close of [(env) => env.dismissFile(), (env) => env.history.back()]) {
    const { env, open } = fixture({ width: 1440, nestedFiles: 0 });
    env.openRun("e12");
    const runIdx = env.navCur;
    env.showFilePane("attachment.apk");
    assert.equal(env.history.state.run, undefined);
    assert.equal(env.runOpen, null);
    assert.equal(vm.runInContext("runShut", env), -1);
    close(env);
    assert.equal(env.navCur, runIdx);
    assert.equal(env.runOpen?.root, "e12");
    assert.equal(open(), false);
    env.history.back();
    assert.equal(env.navCur, runIdx - 1);
    assert.equal(env.runOpen, null);
  }
});

test("forward restores the wide replies drawer while the previous file column is still opening", () => {
  const { env, open, sheet, widths } = fixture({ width: 1440, topLevelNavigation: true });
  sheet.offsetWidth = widths.get("--file-w");
  env.openRun("e12");
  assert.equal(env.history.state.file, undefined);
  assert.equal(open(), false);
  env.dismissRun();
  assert.equal(open(), true);
  sheet.offsetWidth = 1;
  env.history.forward();
  assert.equal(env.runOpen?.root, "e12");
  assert.equal(env.history.state.file, undefined);
  assert.equal(open(), false);
});

test("replacing a wide file after shrinking the window removes the yielded run from that step", () => {
  const { env, open } = fixture({ width: 1920, nestedFiles: 0 });
  env.openRun("e12");
  env.showFilePane("first.apk");
  const fileIdx = env.navCur;
  assert.equal(env.history.state.run, "e12");
  env.innerWidth = 1440;
  env.showFilePane("second.apk");
  assert.equal(env.navCur, fileIdx);
  assert.equal(env.history.state.file.path, "second.apk");
  assert.equal(env.history.state.run, undefined);
  env.dismissFile();
  assert.equal(env.runOpen?.root, "e12");
  assert.equal(open(), false);
});

test("replacing a wide run after shrinking the window restores the prior file at its full width", () => {
  const { env, open, sheet, widths } = fixture({ width: 2000, topLevelNavigation: true });
  sheet.offsetWidth = widths.get("--file-w");
  env.openRun("e12");
  env.runPane.offsetWidth = widths.get("--run-w");
  const runIdx = env.navCur;
  assert.ok(env.history.state.file);
  env.innerWidth = 1750;
  env.openRun("e13");
  assert.equal(env.navCur, runIdx);
  assert.equal(env.history.state.run, "e13");
  assert.equal(env.history.state.file, undefined);
  assert.equal(open(), false);
  env.dismissRun();
  assert.equal(open(), true);
  assert.equal(env.runOpen, null);
  assert.equal(widths.get("--file-w"), 788);
  env.history.forward();
  assert.equal(env.runOpen?.root, "e13");
  assert.equal(open(), false);
});

test("opening a quote's reply target leaves the reader visible when both panes cannot fit", () => {
  const { env, open } = fixture({ width: 1440 });
  const fileIdx = env.navCur;
  env.focusFeedback({ id: "run:e12", scope: "e12", hash: "#/collie", form: { id: "run-composer", _refreshQuotes() {} } });
  assert.equal(env.navCur, fileIdx);
  assert.equal(env.runOpen, null);
  assert.equal(open(), true);
});

test("closing either lower pane skips its empty step on Back and Forward", () => {
  for (const lower of ["run", "file"]) {
    const { env, open } = fixture({ width: 2000, nestedFiles: 0 });
    const base = env.navCur;
    if (lower === "run") {
      env.openRun("e12");
      env.showFilePane("attachment.apk");
      env.dismissRun();
    } else {
      env.showFilePane("attachment.apk");
      env.openRun("e12");
      env.dismissFile();
    }
    const top = env.navCur;
    env.history.back();
    assert.equal(env.navCur, base);
    assert.equal(open(), false);
    assert.equal(env.runOpen, null);
    env.history.forward();
    assert.equal(env.navCur, top);
    assert.equal(open(), lower === "run");
    assert.equal(env.runOpen?.root, lower === "file" ? "e12" : undefined);
  }
});

test("discarded linked reader steps are skipped together on Back and Forward", () => {
  const { env, open } = fixture({ width: 2000, nestedFiles: 0 });
  const base = env.navCur;
  env.showFilePane("first.md");
  env.showFilePane("linked.md", false, { relative: true });
  env.openRun("e12");
  const top = env.navCur;
  env.dismissFile();
  env.history.back();
  assert.equal(env.navCur, base);
  assert.equal(env.runOpen, null);
  env.history.forward();
  assert.equal(env.navCur, top);
  assert.equal(env.runOpen?.root, "e12");
  assert.equal(open(), false);
});

test("Back to the first linked file does not reopen the explicitly closed run", () => {
  const { env, open } = fixture({ width: 2000, nestedFiles: 0 });
  const base = env.navCur;
  env.openRun("e12");
  const runStart = env.navCur;
  env.showFilePane("first.md");
  const first = env.navCur;
  env.showFilePane("linked.md", false, { relative: true });
  const linked = env.navCur;
  assert.equal(env.history.state.runStart, runStart);
  env.dismissRun();
  env.history.back();
  assert.equal(env.navCur, first);
  assert.equal(env.history.state.file.path, "first.md");
  assert.equal(env.history.state.runStart, undefined);
  assert.equal(env.runOpen, null);
  assert.equal(open(), true);
  env.history.forward();
  assert.equal(env.navCur, linked);
  assert.equal(env.history.state.file.path, "linked.md");
  assert.equal(env.runOpen, null);
  env.dismissFile();
  assert.equal(env.navCur, base);
  assert.equal(open(), false);
});

test("an old run history entry can still be explicitly closed before a file", () => {
  const { env, open } = fixture({ width: 2000, nestedFiles: 0, nestedRun: true });
  assert.equal(env.history.state.runStart, undefined);
  env.history.replaceState({ ...env.history.state, duomuPrev: "#/collie" });
  env.showFilePane("attachment.apk");
  env.dismissRun();
  env.dismissFile();
  assert.equal(env.navCur, 0);
  assert.equal(open(), false);
  assert.equal(env.runOpen, null);
});

test("explicitly replacing an inherited run takes ownership of the current history step", () => {
  const { env, open } = fixture({ width: 2000, nestedFiles: 0, topLevelNavigation: true });
  env.openRun("e12");
  const firstRun = env.navCur;
  env.showFilePane("first.md");
  const replacement = env.navCur;
  env.openRun("e13");
  assert.equal(env.history.state.runStart, replacement);
  env.dismissRun();
  assert.equal(env.navCur, firstRun);
  assert.equal(env.runOpen?.root, "e12");
  assert.equal(open(), false);
});

test("a step with a dismissed lower reader still restores its task panel", () => {
  const { env, open } = fixture({ width: 2000, nestedFiles: 0 });
  env.showFilePane("attachment.apk");
  const fileIdx = env.navCur;
  const taskPanel = { layer: true };
  env.history.replaceState({ ...env.history.state, taskPanel });
  env.openRun("e12");
  env.dismissFile();
  env.history.back();
  assert.equal(env.navCur, fileIdx);
  assert.equal(env.history.state.taskPanel, taskPanel);
  assert.equal(open(), false);
});

test("closing a carried reader keeps its destination route and preserves the origin history step", () => {
  const { env, open } = fixture({ width: 1440 });
  const origin = env.history.state;
  const index = env.navCur + 1;
  env.focusFeedback({ id: "p:worker", hash: "#/p/worker", form: { _refreshQuotes() {} } });
  assert.equal(env.navCur, index);
  assert.equal(env.history.state.file.path, origin.file.path);
  assert.equal(open(), true);
  env.dismissFile();
  assert.equal(env.navCur, index);
  assert.equal(open(), false);
  assert.equal(env.history.state.file, null);
  env.navHash = "#/collie";
  env.history.back();
  assert.equal(open(), true);
  assert.equal(env.history.state, origin);
});

test("closing a linked carried reader keeps the destination and preserves browser navigation", () => {
  const { env, open } = fixture({ width: 1440 });
  const origin = env.history.state;
  env.focusFeedback({ id: "p:worker", hash: "#/p/worker", form: { _refreshQuotes() {} } });
  const destination = env.navCur;
  env.showFilePane("linked.md", false, { relative: true });
  assert.equal(env.history.state.file.carried, true);
  env.dismissFile(true);
  assert.equal(env.navCur, destination);
  assert.equal(env.history.state.file.path, origin.file.path);
  assert.equal(open(), true);
  env.history.forward();
  assert.equal(env.history.state.file.path, "linked.md");
  env.history.back();
  assert.equal(env.history.state.file.path, origin.file.path);
  env.history.forward();
  env.dismissFile();
  assert.equal(env.navCur, destination);
  assert.equal(env.history.state.file, null);
  assert.equal(open(), false);
  env.navHash = "#/collie";
  env.history.back();
  assert.equal(env.history.state, origin);
  assert.equal(open(), true);
  env.navHash = "#/p/worker";
  env.history.forward();
  assert.equal(open(), false);
  env.history.forward();
  assert.equal(env.history.state.file.path, "linked.md");
  assert.equal(open(), true);
});

test("a cross-conversation quote replaces the menu step with the destination reader", () => {
  const { env, open } = fixture({ width: 1440 });
  const origin = env.history.state;
  env.layerStep({ overlays: [1] });
  const menuIdx = env.navCur;
  env.focusFeedback({ id: "p:worker", hash: "#/p/worker", form: { _refreshQuotes() {} } }, undefined, true);
  assert.equal(env.navCur, menuIdx);
  assert.equal(env.navHash, "#/p/worker");
  assert.equal(env.history.state.overlays, undefined);
  assert.equal(env.history.state.file.path, origin.file.path);
  assert.equal(open(), true);
  env.navHash = "#/collie";
  env.history.back();
  assert.equal(env.history.state, origin);
});

test("a browser Back during the exit animation cannot trigger a second traversal", () => {
  const f = fixture();
  f.emit("touchstart", 40, 0);
  f.emit("touchmove", 220, 210);
  f.emit("touchend", 220, 280, { count: 0 });
  f.env.history.back();
  f.motions[0].onfinish();
  assert.equal(f.env.navCur, 1);
  assert.equal(f.traversals(), 1);
});

test("delivery opened from the task list owns one mobile history step", () => {
  const layerSource = app.slice(app.indexOf("  let deliveryLayer"), app.indexOf("  function clearDeliveryLink("));
  const env = {
    navCur: 1, taskAuthenticated: true, location: { hash: "#/collie" },
    narrow: () => true, clearDeliveryLink() {},
    layerStep(state) { env.navCur++; env.history.state = state; },
    history: {
      state: {},
      back() { env.navCur--; env.history.state = {}; env.syncDeliveryLayer(null); },
    },
    taskDelivery: {
      open(_path, _title, _panel, close) { env.close = close; },
      reset() { env.close = null; },
    },
  };
  vm.createContext(env);
  vm.runInContext(layerSource, env);
  for (const dismiss of [() => env.close(), () => env.history.back()]) {
    env.openTaskDelivery("tasks/review.md", "Review", {});
    assert.equal(env.history.state.delivery.start, 2);
    dismiss();
    assert.equal(env.navCur, 1);
    assert.equal(env.close, null);
  }
});

test("a reader left behind by another layer starts a new file step in that layer", () => {
  const f = fixture({ narrow: false, nestedFiles: 2 });
  const { env } = f;
  env.$("#app").classList.add("has-run");
  env.layerStep({ run: "e13" });
  const runIdx = env.navCur;
  env.directoryHistoryIndex = () => { throw new Error("must not consult the old reader history"); };
  const opened = [];
  env.openReaderLink = (...args) => opened.push(args);
  env.openDirectoryCrumb("~/docs", "");
  assert.equal(JSON.stringify(opened), JSON.stringify([["~/docs", "", { directory: true }]]));
  assert.equal(env.startReaderFile("~/other", { source: {} }, false), true);
  assert.equal(f.traversals(), 0);
  env.showFilePane("~/other");
  assert.equal(env.history.state.file.start, runIdx + 1);
  assert.equal(env.history.state.run, "e13");
});

test("closing the reader restores a chat link only for that opening", () => {
  const { env } = fixture();
  let focused = 0;
  const source = { focus() { focused++; } };
  env.startReaderFile("~/from-chat", { source }, false);
  env.closeFilePane();
  assert.equal(focused, 1);
  env.closeFilePane();
  assert.equal(focused, 1);
  env.startReaderFile("~/from-chat", { source }, false);
  env.startReaderFile("~/from-task", {}, false);
  env.closeFilePane();
  assert.equal(focused, 1);
});
