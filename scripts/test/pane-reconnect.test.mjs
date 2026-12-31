import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
function section(from, to) {
  const start = app.indexOf(from), end = app.indexOf(to, start);
  assert.ok(start >= 0 && end > start);
  return app.slice(start, end);
}
const msg = (text) => ({ kind: "assistant", text });

function fixture({ mode = "chat", worker = false, random = 0.5, terminalLoad, loadPage = async () => ({ messages: [msg("older")], earlier: 0, generation: "one" }) } = {}) {
  const sources = [], timers = new Map(), shown = [], emptyStates = [], events = new EventTarget();
  const buttons = [];
  const document = Object.assign(new EventTarget(), {
    hidden: false,
    createElement: () => ({ remove() { buttons.splice(buttons.indexOf(this), 1); } }),
  });
  const nodes = {
    "#pane-reconnect": { textContent: "" }, "#thread": {}, "#gone": { hidden: true },
    "#screen": { append: (button) => buttons.push(button) },
  };
  let selector = 0;
  class Source extends EventTarget {
    constructor(url) { super(); this.url = url; sources.push(this); }
    close() { this.closed = true; }
    emit(type, data) {
      this.dispatchEvent(Object.assign(new Event(type), { data: JSON.stringify(data) }));
    }
  }
  const runtime = vm.runInNewContext([
    readFileSync(new URL("../../web/pane-startup.js", import.meta.url), "utf8"),
    "let stream = null, current = 'A', term = null, view = 'pane'; function ensureTerm() { term = { blur() {} }; }",
    section("  const PANE_RETRY_START_MS", "  function drawScreen("),
    "function drawScreen(frame) { if (term) paintScreenFrame(frame); return frame; }",
    section("  function openChat(", "  // Threads on a"),
    section("  function applyPatch(", "  // What you sent shows"),
    section("  const earlierCursor =", "  // Any conversation scrolled"),
    "({ open: () => openStream(), replace: () => openStream(), load: () => loadEarlier($('#thread')), switchTo(id) { closeStream(); resetChat(); current = id; openStream(); } })",
  ].join("\n"), {
    $: (s) => nodes[s], document, addEventListener: events.addEventListener.bind(events),
    window: terminalLoad ? {} : { Terminal: class {} },
    loadTermScript: () => typeof terminalLoad === "function" ? terminalLoad() : terminalLoad,
    navigator: { onLine: true }, Math: Object.assign(Object.create(Math), { random: () => random }),
    curMode: () => mode, applyMode() {}, primeThread() {}, keepThread() {},
    withSending: (_, msgs) => msgs, workerAtPane: () => worker && { status: "starting" },
    threadCache: new Map(),
    directOf: () => null, probeDirect: async () => null,
    find: () => ({ machine: "test-computer" }),
    openES: (url) => new Source(url), paneURL: (id, part) => `/${id}/${part}`,
    wheelOut: { drop() {} }, wheelUp: { home() {}, forget() {} },
    drawThread: (msgs, _, empty) => { shown.push(Array.from(msgs, (m) => m.text)); emptyStates.push(empty); },
    drawLog: (log) => shown.push(log), paintScreenFrame: (f) => shown.push(f.text),
    drawLive() {}, drawFallback: (log) => shown.push(log),
    openRecordOf() {},
    resetChat() { nodes["#thread"]._msgs = null; shown.push([]); },
    scroller: () => nodes["#thread"], toast() {},
    api: loadPage,
    setTimeout(callback, delay) { timers.set(++selector, { callback, delay }); return selector; },
    clearTimeout: (id) => timers.delete(id),
  });
  const runTimer = () => {
    const [[id, timer]] = timers;
    timers.delete(id);
    timer.callback();
    return timer.delay;
  };
  runtime.open();
  return { runtime, sources, timers, shown, emptyStates, nodes, events, document, buttons, runTimer };
}

test("chat retries a 503 with increasing jittered backoff and clears status on a usable frame", () => {
  const f = fixture({ random: 0 });
  f.sources[0].emit("error");
  assert.equal(f.sources[0].closed, true);
  assert.equal(f.nodes["#pane-reconnect"].textContent, "重连中");
  const first = f.runTimer();
  f.sources[1].emit("error");
  const second = f.runTimer();
  assert.ok(first > 0 && second > first);
  f.sources[2].emit("open");
  assert.equal(f.nodes["#pane-reconnect"].textContent, "重连中");
  f.sources[2].emit("patch", { base: 0, from: 0, msgs: [msg("recovered")] });
  assert.equal(f.nodes["#pane-reconnect"].textContent, "");
  assert.deepEqual(f.shown.at(-1), ["recovered"]);
  f.sources[2].emit("error");
  assert.equal(f.runTimer(), first);
  const other = fixture({ random: 0.99 });
  other.sources[0].emit("error");
  assert.ok(other.runTimer() > first);
});

test("a reconnect reset waits for the new chat snapshot and preserves paged history", async () => {
  const f = fixture();
  f.sources[0].emit("patch", { base: 10, from: 10, earlier: 100, generation: "one", msgs: [msg("one"), msg("two")] });
  await f.runtime.load();
  f.sources[0].emit("error");
  f.runTimer();
  const fresh = f.sources[1];
  fresh.emit("reset");
  fresh.emit("meta", { structured: true });
  assert.deepEqual(f.shown.at(-1), ["older", "one", "two"]);
  fresh.emit("patch", { base: 0, from: 0, earlier: 200, generation: "one", msgs: [msg("two"), msg("three")] });
  assert.deepEqual(f.shown.at(-1), ["older", "one", "two", "three"]);
});

test("an in-flight earlier page keeps its cursor across a shifted reconnect snapshot", async () => {
  let finish;
  const f = fixture({ loadPage: () => new Promise((resolve) => { finish = resolve; }) });
  f.sources[0].emit("patch", { base: 10, from: 10, earlier: 100, generation: "one", msgs: [msg("one"), msg("two")] });
  const page = f.runtime.load();
  f.sources[0].emit("error");
  f.runTimer();
  f.sources[1].emit("reset");
  f.sources[1].emit("patch", { base: 0, from: 0, earlier: 200, generation: "one", msgs: [msg("two"), msg("three")] });
  finish({ messages: [msg("page in flight")], earlier: 0, generation: "one" });
  await page;
  assert.deepEqual(f.shown.at(-1), ["page in flight", "one", "two", "three"]);
});

test("an unrelated replacement transcript still discards the prior history", async () => {
  const f = fixture();
  f.sources[0].emit("patch", { base: 10, from: 10, earlier: 100, msgs: [msg("before")] });
  await f.runtime.load();
  assert.deepEqual(f.shown.at(-1), ["older", "before"]);
  f.sources[0].emit("error");
  f.runTimer();
  f.sources[1].emit("reset");
  f.sources[1].emit("patch", { base: 10, from: 10, earlier: 100, msgs: [msg("replacement")] });
  assert.deepEqual(f.shown.at(-1), ["replacement"]);
});

test("screen and log keep their frame through a disconnect and wake immediately when visible or online", () => {
  for (const [mode, signal] of [["screen", "visibilitychange"], ["log", "online"]]) {
    const f = fixture({ mode });
    f.sources[0].emit("frame", { text: "last terminal frame" });
    f.sources[0].emit("error");
    assert.deepEqual(f.shown, ["last terminal frame"]);
    f.document.hidden = true;
    f.document.dispatchEvent(new Event("visibilitychange"));
    assert.equal(f.sources.length, 1);
    f.document.hidden = false;
    (signal === "online" ? f.events : f.document).dispatchEvent(new Event(signal));
    assert.equal(f.sources.length, 2);
    assert.equal(f.timers.size, 0);
    f.sources[0].emit("frame", { text: "late" });
    f.sources[0].emit("gone");
    assert.equal(f.nodes["#gone"].hidden, true);
    assert.deepEqual(f.shown, ["last terminal frame"]);
    f.sources[1].emit("frame", { text: "new terminal frame" });
    assert.deepEqual(f.shown, ["last terminal frame", "new terminal frame"]);
    assert.equal(f.nodes["#pane-reconnect"].textContent, "");
  }
});

test("screen receives frames before xterm loads and paints the latest buffered frame", async () => {
  let finishLoading;
  const terminalLoad = new Promise((resolve) => { finishLoading = resolve; });
  const f = fixture({ mode: "screen", terminalLoad });
  f.sources[0].emit("frame", { text: "first frame" });
  f.sources[0].emit("frame", { text: "newest frame" });
  assert.deepEqual(f.shown, []);
  finishLoading();
  await terminalLoad;
  assert.deepEqual(f.shown, ["newest frame"]);
  f.sources[0].emit("frame", { text: "live frame" });
  assert.deepEqual(f.shown, ["newest frame", "live frame"]);
});

test("a failed xterm download closes the buffered stream and retries on click", async () => {
  let attempt = 0;
  const f = fixture({
    mode: "screen",
    terminalLoad: () => attempt++ === 0 ? Promise.reject(new Error("download failed")) : Promise.resolve(),
  });
  f.sources[0].emit("frame", { text: "discarded frame" });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(f.sources[0].closed, true);
  assert.equal(f.buttons.length, 1);
  assert.equal(f.shown.length, 0);
  f.buttons[0].onclick();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(f.buttons.length, 0);
  assert.equal(f.sources.length, 2);
  f.sources[1].emit("frame", { text: "retried frame" });
  assert.deepEqual(f.shown, ["retried frame"]);
});

test("rapid A → B → A cancels retries and discards stale events even on the same pane", () => {
  const f = fixture();
  f.sources[0].emit("error");
  f.runtime.switchTo("B");
  f.runtime.switchTo("A");
  f.sources[2].emit("patch", { base: 0, from: 0, msgs: [msg("active")] });
  f.sources[0].emit("reset");
  f.sources[0].emit("patch", { base: 0, from: 0, msgs: [msg("stale")] });
  f.sources[1].emit("gone");
  assert.deepEqual(f.shown.at(-1), ["active"]);
  assert.equal(f.nodes["#gone"].hidden, true);
  assert.equal(f.timers.size, 0);
});

test("replacing a pane stream closes the previous source and ignores its events", () => {
  const f = fixture({ mode: "log" });
  f.runtime.replace();
  f.sources[0].emit("frame", { text: "stale" });
  f.sources[0].emit("gone");
  assert.equal(f.sources[0].closed, true);
  assert.equal(f.nodes["#gone"].hidden, true);
  f.sources[1].emit("frame", { text: "current" });
  assert.deepEqual(f.shown, ["current"]);
});

for (const generation of ["two", undefined]) {
  test(`reconnect to transcript generation ${generation} drops overlapping old messages`, async () => {
    const f = fixture();
    const call = { kind: "tool", name: "list", input: "." };
    f.sources[0].emit("patch", { base: 0, from: 0, earlier: 100, generation: "one", msgs: [call] });
    await f.runtime.load();
    f.sources[0].emit("error");
    f.runTimer();
    f.sources[1].emit("patch", { base: 0, from: 0, earlier: 100, generation, msgs: [call, msg("new")] });
    assert.deepEqual(f.shown.at(-1), [undefined, "new"]);
  });
}

test("a page resolved against a different transcript is ignored", async () => {
  const f = fixture({ loadPage: async () => ({ generation: "two", messages: [msg("wrong page")] }) });
  f.sources[0].emit("patch", { base: 0, from: 0, earlier: 100, generation: "one", msgs: [msg("current")] });
  await f.runtime.load();
  assert.deepEqual(f.shown.at(-1), ["current"]);
});

test("a cold worker stays in structured chat through the remote shell and log events", () => {
  const f = fixture({ worker: true });
  const [source] = f.sources;
  source.emit("meta", { status: "shell", structured: false });
  source.emit("log", { text: "remote startup terminal" });
  source.emit("live", { status: "shell" });
  assert.equal(f.emptyStates.at(-1), "Worker 正在启动，正在等待会话记录…");
  source.emit("reset");
  source.emit("meta", { status: "working", structured: true });
  source.emit("patch", { base: 0, from: 0, msgs: [msg("structured first message")] });
  assert.equal(f.sources.length, 1);
  assert.ok(f.shown.every(Array.isArray));
  assert.deepEqual(f.shown.at(-1), ["structured first message"]);
});

test("closing a worker chat stream cancels its startup fallback timer", () => {
  const f = fixture({ worker: true });
  const pending = [...f.timers.entries()].find(([, timer]) => timer.delay === 20000);
  assert.ok(pending, "worker watch should arm the startup fallback");
  f.sources[0].emit("gone");
  assert.equal(f.timers.has(pending[0]), false);
  assert.equal(f.nodes["#thread"]._startupWatch, null);
});

test("plan updates, including clearing, do not restore the older page's plan", async () => {
  const steps = [{ text: "Verify", status: "in_progress" }];
  const f = fixture({ loadPage: async () => ({
    messages: [msg("older")], earlier: 0, generation: "one",
    plan: [{ text: "Obsolete", status: "pending" }],
  }) });
  const [source] = f.sources;
  source.emit("patch", { base: 10, from: 10, earlier: 100, generation: "one", msgs: [msg("current")], plan: steps });
  const thread = f.nodes["#thread"];
  assert.equal(thread._plan[0].text, "Verify");
  await f.runtime.load();
  assert.equal(thread._plan[0].text, "Verify");
  source.emit("patch", { base: 10, from: 11, earlier: 100, generation: "one", msgs: [], plan: [] });
  assert.equal(thread._plan.length, 0);
  assert.deepEqual(f.shown.at(-1), ["older", "current"]);
});

test("paging uses distance from the bottom only when the worker redraw found no anchor", async () => {
  for (const anchored of [false, true]) {
    const f = fixture({ worker: true });
    f.sources[0].emit("patch", { base: 10, from: 10, earlier: 100, generation: "one", msgs: [msg("current")] });
    const thread = f.nodes["#thread"];
    Object.assign(thread, { scrollTop: 20, scrollHeight: 200, _renderedMsgs: [msg("current")] });
    thread._redraw = () => {
      if (thread._earlier.loading) return;
      thread.scrollHeight = 300;
      thread._anchored = anchored;
      if (anchored) thread.scrollTop = 70;
    };
    await f.runtime.load();
    assert.equal(thread.scrollTop, anchored ? 70 : 120);
  }
});

test("text append and reconnect keep the paged prefix, including an initially empty tail", async () => {
  const f = fixture();
  const first = f.sources[0];
  first.emit("patch", { base: 0, from: 0, earlier: 100, generation: "one", msgs: [{ kind: "assistant" }] });
  await f.runtime.load();
  first.emit("error");
  f.runTimer();
  const fresh = f.sources[1];
  fresh.emit("reset");
  fresh.emit("patch", { base: 0, from: 0, earlier: 100, generation: "one", msgs: [msg("新")] });
  assert.deepEqual(f.shown.at(-1), ["older", "新"]);
  fresh.emit("patch", { base: 0, from: 1, earlier: 100, generation: "one", append_text: "文字", msgs: [msg("next")] });
  assert.deepEqual(f.shown.at(-1), ["older", "新文字", "next"]);
});

test("a gone pane agent stops earlier requests until the conversation is reset", async () => {
  let calls = 0;
  const f = fixture({ loadPage() { calls++; throw Object.assign(new Error("Agent gone"), { code: "pane_agent_gone" }); } });
  f.sources[0].emit("patch", { base: 0, from: 0, earlier: 100, generation: "one", msgs: [msg("visible")] });
  await f.runtime.load();
  await f.runtime.load();
  assert.equal(calls, 1);
  assert.equal(f.nodes["#thread"]._loadMore, null);
  assert.deepEqual(f.shown.at(-1), ["visible"]);
});
