import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function fixture(active = true) {
  const timers = new Map();
  const listeners = {};
  let nextTimer = 0, hasMessages = false, draws = 0, screens = 0;
  const empty = { innerHTML: "Worker 正在启动" };
  const el = { querySelector: (selector) => selector === ".thread-empty" ? empty : null };
  const context = vm.createContext({
    window: { duomuMarkdown: { esc: (s) => String(s).replace(/</g, "&lt;") } },
    document: { addEventListener(type, fn) { listeners[type] = fn; } },
    setTimeout(fn, delay) { timers.set(++nextTimer, { fn, delay }); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
  });
  vm.runInContext(readFileSync(new URL("../../web/pane-startup.js", import.meta.url), "utf8"), context);
  let control;
  const redraw = () => { draws++; empty.innerHTML = "Worker 正在启动"; control.render(); };
  const options = { active, hasMessages: () => hasMessages, redraw, screen: () => { screens++; } };
  control = context.window.duomuPaneStartup.watch(el, options);
  const runTimer = () => {
    const [[id, timer]] = timers;
    timers.delete(id);
    timer.fn();
    return timer.delay;
  };
  const click = () => {
    const button = { closest: (selector) => selector === "[data-startup-screen]" ? button : null };
    const thread = Object.assign(el, { closest: undefined });
    button.closest = (selector) => selector === "[data-startup-screen]" ? button : selector === ".thread" ? thread : null;
    listeners.click({ target: button });
  };
  return { timers, empty, el, control, runTimer, click, setMessages(value) { hasMessages = value; },
    rewatch() { control = context.window.duomuPaneStartup.watch(el, options); return control; },
    peekTimer() { return [...timers.values()][0]?.fn; },
    get draws() { return draws; }, get screens() { return screens; } };
}

for (const [kind, copy] of [["login", "需要登录"], ["trust", "目录信任"], ["error", "启动命令报错"]]) {
  test(`${kind} diagnosis immediately renders a safe terminal action`, () => {
    const f = fixture();
    f.control.update(kind);
    assert.match(f.empty.innerHTML, new RegExp(copy));
    assert.match(f.empty.innerHTML, /data-startup-screen/);
    assert.equal(f.timers.size, 0);
    f.click();
    assert.equal(f.screens, 1);
  });
}

test("twenty-second fallback waits, renders once and switches to screen", () => {
  const f = fixture();
  assert.equal(f.timers.size, 1);
  f.control.update("");
  assert.equal(f.timers.size, 1, "an empty reset must not cancel the wait");
  assert.equal(f.runTimer(), 20000);
  assert.match(f.empty.innerHTML, /20 秒/);
  assert.equal(f.draws, 1);
  f.control.render();
  assert.equal(f.draws, 1);
  f.click();
  assert.equal(f.screens, 1);
});

test("messages cancel the fallback and an old timer cannot write a new watch", () => {
  const f = fixture();
  f.control.messages([{ kind: "assistant" }]);
  assert.equal(f.timers.size, 0);
  assert.equal(f.draws, 0);

  const g = fixture();
  const stale = g.control;
  const staleTimer = g.peekTimer();
  g.rewatch();
  assert.equal(g.timers.size, 1);
  stale.update("login");
  staleTimer();
  assert.equal(g.draws, 0, "the replaced watch must not redraw");
  assert.match(g.empty.innerHTML, /正在启动/);
  g.runTimer();
  assert.match(g.empty.innerHTML, /20 秒/);
});

test("clearing a diagnosis rearms the twenty-second fallback", () => {
  const f = fixture();
  f.control.update("login");
  assert.equal(f.timers.size, 0);
  f.control.update("");
  assert.equal(f.timers.size, 1);
  assert.equal(f.runTimer(), 20000);
  assert.match(f.empty.innerHTML, /20 秒/);
});

test("inactive panes create no timer", () => {
  const f = fixture(false);
  f.control.update("login");
  assert.equal(f.timers.size, 0);
  assert.equal(f.draws, 0);
});
