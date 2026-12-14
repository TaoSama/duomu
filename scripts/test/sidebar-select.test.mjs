import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";

const source = readFileSync(new URL("../../web/app-sidebar-select.js", import.meta.url), "utf8");

// Loads the multi-select module with one visible session row. The fake bar
// records its HTML and click listener so a test can drive batch actions.
function loadSelect(row, overrides = {}) {
  const listeners = {};
  const on = (name) => (type, fn) => { (listeners[`${name}:${type}`] ||= []).push(fn); };
  const item = {
    dataset: { row: row.id },
    closest: () => null,
    setAttribute() {}, removeAttribute() {},
  };
  const bar = { hidden: true, innerHTML: "", addEventListener: on("bar") };
  const els = {
    "#side-select-btn": { addEventListener: on("btn"), setAttribute() {} },
    "#side-select-bar": bar,
    ".side-scroll": { addEventListener: on("scroll") },
    "#side-groups": { querySelectorAll: () => [item], closest: () => null },
  };
  const toasts = [], calls = [];
  const shared = {
    $: (sel) => els[sel],
    esc: (s) => String(s ?? ""),
    ico: () => "",
    busy() {},
    toast: (msg) => toasts.push(msg),
    renderSessions: () => api.syncSideSelect(),
    isRowUnread: (r) => !!r.mark?.unread,
    sideVisibleRows: [row],
    setMark: async (key, change) => { calls.push([key, change]); },
    pinRow: async (r, pinned) => { calls.push([r.id, pinned]); },
    ...overrides,
  };
  let register;
  vm.runInNewContext(source, {
    collieApp: { register: (fn) => { register = fn; } },
    globalThis: {}, addEventListener() {}, document: { querySelector: () => null },
  });
  const gen = register(shared);
  const api = gen.next().value;
  gen.next();
  const click = (target) => listeners["bar:click"][0]({ target: { closest: () => target } });
  const pick = () => listeners["scroll:click"][0]({
    target: { closest: () => item }, preventDefault() {}, stopPropagation() {},
  });
  listeners["btn:click"][0]();
  pick();
  return { bar, toasts, calls, click, pick, shared };
}

const actButton = (act) => ({ dataset: { selAct: act }, disabled: false });

test("C14-04: a second batch click while one is running is ignored", async () => {
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  const env = loadSelect({ id: "r1", key: "k1", mark: {} }, {
    pinRow: async (r, pinned) => { env.calls.push([r.id, pinned]); await gate; },
  });
  const first = env.click(actButton("pin"));
  await Promise.resolve();
  env.shared.renderSessions();
  assert.match(env.bar.innerHTML, /data-sel-act="pin" disabled/, "the re-rendered bar keeps actions disabled mid-batch");
  const second = env.click(actButton("pin"));
  release();
  await Promise.all([first, second]);
  assert.deepEqual(env.calls, [["r1", true]], "the pin must not run twice and flip back");
  assert.equal(env.toasts.length, 1);
});

test("C14-04: an unread batch with nothing to change shows no zero-count toast", async () => {
  const env = loadSelect({ id: "r1", key: "k1", mark: { unread: true } });
  await env.click(actButton("unread"));
  assert.deepEqual(env.calls, []);
  assert.deepEqual(env.toasts, []);
});

test("C14-04: a pin batch with nothing to change shows no zero-count toast", async () => {
  const env = loadSelect({ id: "r1", key: "k1", mark: {}, pinned: true });
  env.shared.sideVisibleRows = [];
  env.shared.renderSessions();
  await env.click(actButton("pin"));
  assert.deepEqual(env.calls, []);
  assert.deepEqual(env.toasts, []);
});
