// Manual topic close: pure markup (topics.js) and controller behavior
// (app-topic-close.js): close/reopen actions, blocker confirmation, and the
// five-second undo wired to a real rollback endpoint.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function pureTopics() {
  const ctx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
  for (const file of ["icons.js", "topics.js"]) vm.runInNewContext(readWeb(file), ctx);
  return ctx.window.duomuTopics;
}

const sampleTopics = (T) => T.buildTopics([
  { name: "评审", color: 1, state: "pending", count: 3, latest: "2026-12-10T09:00:00Z" },
  { name: "改版", color: 2, state: "doing", count: 5, latest: "2026-12-10T08:00:00Z" },
  { name: "旧案", color: 3, state: "done", manual_closed: true, count: 2, latest: "2026-12-08T08:00:00Z", done_at: "2026-12-08T09:00:00Z" },
], []);

// A topic that reached done on its own (no manual marker) gets no action button.
const naturalDoneTopics = (T) => T.buildTopics([
  { name: "自然完", color: 4, state: "done", count: 2, latest: "2026-12-08T08:00:00Z", done_at: "2026-12-08T09:00:00Z" },
], []);

test("topic rows expose close on active topics and reopen only on manually closed ones", () => {
  const T = pureTopics();
  const html = T.topicsTabHTML(sampleTopics(T), {}, esc);
  const wraps = html.split('<div class="pt-row-wrap">').slice(1);
  assert.ok(wraps.length >= 3, "every row gets a wrap");
  for (const wrap of wraps) {
    const head = wrap.slice(0, wrap.indexOf("</div>") + 6);
    const buttons = [...head.matchAll(/<button[\s\S]*?<\/button>/g)].map((m) => m[0]);
    assert.equal(buttons.length, 3, "wrap holds the row button, state action button, and topic config button as siblings");
    assert.ok(!/<button[^>]*>[\s\S]*<button/.test(buttons[0]), "the row button never nests another button");
    assert.match(buttons[1], /class="pt-row-act"/, "state action precedes config in DOM order to match visual and Tab order");
    assert.match(buttons[2], /class="btn small pt-row-cfg"/, "config button sits last in every row");
  }
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-close="评审"[^>]*aria-label="标记已完成 评审">[\s\S]*<circle cx="12" cy="12" r="10"\/>/);
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-close="改版"[^>]*aria-label="标记已完成 改版">/);
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-reopen="旧案"[^>]*aria-label="重新打开 旧案">[\s\S]*M9 14 4 9l5-5/);

  // Naturally completed topics expose neither close nor reopen.
  const naturalHtml = T.topicsTabHTML(naturalDoneTopics(T), {}, esc);
  assert.doesNotMatch(naturalHtml, /data-pt-close|data-pt-reopen/);
  const naturalWrap = naturalHtml.split('<div class="pt-row-wrap">').slice(1)[0];
  const naturalHead = naturalWrap.slice(0, naturalWrap.indexOf("</div>") + 6);
  assert.equal([...naturalHead.matchAll(/<button[\s\S]*?<\/button>/g)].length, 2, "natural-done row keeps its reader and config buttons without close/reopen");
});

test("selected topic note shows the close button while active and reopen only when manually closed", () => {
  const T = pureTopics();
  const active = T.barHTML(sampleTopics(T), { filter: "改版", open: false, shown: 5 }, esc);
  assert.match(active, /<button type="button" class="pt-link pt-close-link" data-pt-close="改版"[^>]*>[\s\S]*?<span>标记已完成<\/span>/);
  const done = T.barHTML(sampleTopics(T), { filter: "旧案", open: false, shown: 2 }, esc);
  assert.match(done, /<button type="button" class="pt-link pt-close-link" data-pt-reopen="旧案"[^>]*>[\s\S]*?<span>重新打开<\/span>/);
  const natural = T.barHTML(naturalDoneTopics(T), { filter: "自然完", open: false, shown: 2 }, esc);
  assert.doesNotMatch(natural, /pt-close-link/);
});

test("manual_closed flag from the hub survives buildTopics onto the topic view", () => {
  const T = pureTopics();
  const topics = T.buildTopics([
    { name: "挂起", color: 1, state: "done", manual_closed: true, count: 4, latest: "2026-12-10T09:00:00Z" },
  ], []);
  assert.equal(topics.get("挂起").manual_closed, true);
});

// ───────── controller harness
const camel = (k) => k.replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
// The controller crosses an async ask/api chain before the call lands.
const flushAsync = () => new Promise((resolve) => setImmediate(resolve));

function miniEl(tag = "div") {
  return {
    tag, tagName: tag.toUpperCase(), children: [], className: "", attrs: new Map(),
    dataset: {}, _html: "",
    set innerHTML(v) { this._html = String(v); },
    get innerHTML() { return this._html; },
    setAttribute(k, v) { this.attrs.set(k, v); if (k.startsWith("data-")) this.dataset[camel(k)] = v; },
    getAttribute(k) { return this.attrs.get(k); },
    hasAttribute(k) { return this.attrs.has(k); },
    matches(sel) {
      const cls = sel.replace(/^\./, "");
      return sel.startsWith(".") ? this.className.split(/\s+/).includes(cls) : false;
    },
    closest(sel) {
      if (sel.startsWith("[")) {
        const m = sel.match(/^\[([^\]=]+)(?:="([^"]*)")?\]$/);
        if (!m) return null;
        const key = camel(m[1]);
        if (!(key in this.dataset)) return null;
        if (m[2] !== undefined && this.dataset[key] !== m[2]) return null;
        return this;
      }
      return this.matches(sel) ? this : null;
    },
    querySelector(sel) { return this.children.find((c) => c.matches?.(sel)) || null; },
    prepend(el) { this.children.unshift(el); },
    remove() { this.removed = true; },
  };
}

function controllerHarness({ topic = null, askResult = true, readerName = "", apiChanged = true } = {}) {
  const calls = { api: [], toasts: [], asks: [] };
  const clickHandlers = [];
  let observerCb = null;
  const fvActions = miniEl("div");
  const readerPane = {
    hidden: false,
    querySelector: (sel) => (sel === ".fv-actions" ? fvActions : null),
  };
  const ctx = {
    console,
    setTimeout: () => 0,
    clearTimeout() {},
    MutationObserver: class { constructor(cb) { observerCb = cb; } observe() {} disconnect() {} },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  ctx.duomuIcons = { svg: (n) => `<svg data-icon="${n}"/>` };
  ctx.DuomuI18n = undefined;
  let registered = null;
  ctx.duomuApp = { register: (gen) => { registered = gen; } };
  ctx.document = {
    addEventListener: (type, fn) => clickHandlers.push([type, fn]),
    querySelector: (sel) => (sel === "#run-view" ? readerPane : null),
    createElement: (tag) => miniEl(tag),
  };
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-topic-close.js"), ctx);

  // Mirrors the real module: topicReaderName is a live getter (a string).
  const filterCalls = [];
  let currentFilter = "";
  const shared = {
    topicByName: (name) => (topic && topic.name === name ? topic : null),
    get topicReaderName() { return readerName; },
    get topicFilter() { return currentFilter; },
    selectTopicFilter: (n) => { filterCalls.push("set:" + n); currentFilter = n; },
    clearTopicFilter: () => { filterCalls.push("clear"); currentFilter = ""; },
    // Reopen/undo report changed=true by default; individual tests override.
    api: async (path, opts) => { calls.api.push([path, opts]); return { ok: true, changed: apiChanged }; },
    ask: async (payload) => { calls.asks.push(payload); return askResult; },
    toast: (msg, kind, opts) => { calls.toasts.push([msg, kind, opts]); return () => {}; },
  };
  const gen = registered(shared);
  gen.next(); // publish bindings (none)
  gen.next(); // run the module body

  const click = (el) => {
    for (const [, fn] of clickHandlers) {
      fn({ target: el, preventDefault() {}, stopPropagation() {} });
    }
  };
  return {
    calls, click, fvActions, filterCalls,
    setFilter: (f) => { currentFilter = f; },
    pulseReader: () => observerCb?.(),
    closeBtn: (name) => Object.assign(miniEl("button"), { dataset: { ptClose: name } }),
    reopenBtn: (name) => Object.assign(miniEl("button"), { dataset: { ptReopen: name } }),
  };
}

test("closing a clean topic posts immediately, clears a matching filter, and offers a real undo", async () => {
  const h = controllerHarness({ topic: { name: "改版", state: "doing" } });
  h.setFilter("改版");
  h.click(h.closeBtn("改版"));
  await flushAsync();
  assert.equal(h.calls.asks.length, 0, "no blocker, no confirmation");
  assert.equal(h.calls.api[0][0], "/api/super/topic/close");
  assert.equal(h.calls.api[0][1].body.name, "改版");
  assert.equal(h.calls.toasts[0][0], "已将「改版」标记为已完成");
  // P1-8: closing the filtered topic returns to the all-messages view.
  assert.ok(h.filterCalls.includes("clear"), "filter cleared on close");
  const undo = h.calls.toasts[0][2].action;
  assert.equal(undo.label, "撤销");
  await undo.onClick();
  assert.equal(h.calls.api[1][0], "/api/super/topic/undo-close");
  assert.equal(h.calls.api[1][1].body.name, "改版");
  // Undo restores the previous filter.
  assert.ok(h.filterCalls.includes("set:改版"), "filter restored on undo");
});

test("closing a topic that is not filtered leaves the filter untouched", async () => {
  const h = controllerHarness({ topic: { name: "改版", state: "doing" } });
  h.setFilter("别的话题");
  h.click(h.closeBtn("改版"));
  await flushAsync();
  assert.ok(!h.filterCalls.includes("clear"), "unrelated filter must stay");
});

test("a pending topic requires confirmation; cancelling skips the API, confirming closes", async () => {
  const cancelled = controllerHarness({ topic: { name: "评审", state: "pending", pendingIds: ["e1"] }, askResult: false });
  cancelled.click(cancelled.closeBtn("评审"));
  await flushAsync();
  assert.equal(cancelled.calls.asks.length, 1);
  assert.equal(cancelled.calls.api.length, 0);

  const confirmed = controllerHarness({ topic: { name: "评审", state: "pending", pendingIds: ["e1"] }, askResult: true });
  confirmed.click(confirmed.closeBtn("评审"));
  await flushAsync();
  assert.equal(confirmed.calls.asks.length, 1);
  assert.equal(confirmed.calls.api[0][0], "/api/super/topic/close");
});

test("a running worker also blocks the one-tap close behind confirmation", async () => {
  const h = controllerHarness({ topic: { name: "构建", state: "doing", hasBusyWorker: true, busy_since: "2026-12-10T09:00:00Z" } });
  h.click(h.closeBtn("构建"));
  await flushAsync();
  assert.equal(h.calls.asks.length, 1);
  assert.match(h.calls.asks[0].text, /正在运行的任务/);
});

test("reopen posts the reopen endpoint and its undo closes the topic again", async () => {
  const h = controllerHarness({ topic: { name: "旧案", state: "done", manual_closed: true } });
  h.click(h.reopenBtn("旧案"));
  await flushAsync();
  assert.equal(h.calls.api[0][0], "/api/super/topic/reopen");
  assert.equal(h.calls.toasts.length, 1, "changed=true shows the success toast");
  await h.calls.toasts[0][2].action.onClick();
  assert.equal(h.calls.api[1][0], "/api/super/topic/close");
});

test("reopen on a naturally completed topic (changed=false) shows no fake success", async () => {
  const h = controllerHarness({ topic: { name: "自然完", state: "done" }, apiChanged: false });
  h.click(h.reopenBtn("自然完"));
  await flushAsync();
  assert.equal(h.calls.api[0][0], "/api/super/topic/reopen");
  assert.equal(h.calls.toasts.length, 0, "changed=false must not toast a fake reopen");
});

test("the topic reader header gets a state action that flips with the topic state", async () => {
  const active = controllerHarness({ topic: { name: "改版", state: "doing" }, readerName: "改版" });
  active.pulseReader();
  let btn = active.fvActions.children[0];
  assert.ok(btn.className.includes("pt-topic-state"));
  assert.equal(btn.dataset.ptClose, "改版");
  assert.match(btn.innerHTML, /data-icon="circle-check"/);
  assert.match(btn.innerHTML, /标记已完成/);

  const done = controllerHarness({ topic: { name: "改版", state: "done", manual_closed: true }, readerName: "改版" });
  done.pulseReader();
  btn = done.fvActions.children[0];
  assert.ok(btn.className.includes("ghost"));
  assert.equal(btn.dataset.ptReopen, "改版");
  assert.match(btn.innerHTML, /data-icon="undo-2"/);
  assert.match(btn.innerHTML, /重新打开/);

  // A naturally completed topic shows no state action in the reader.
  const natural = controllerHarness({ topic: { name: "自然完", state: "done" }, readerName: "自然完" });
  natural.pulseReader();
  assert.equal(natural.fvActions.children.length, 0, "natural-done topic gets no reader state button");
});

// The placeholder helper is the single decision used by openReader,
// renderTopicReader and syncTopicReaderPlaceholder, so unlinking an opt draft
// can never fall back to the ordinary reply placeholder on a closed topic.
function readerHelperHarness() {
  const mods = [];
  const ctx = { console, setTimeout: () => 0, clearTimeout() {} };
  ctx.window = ctx;
  ctx.duomuTopics = {};
  ctx.duomuIcons = { svg: () => "" };
  ctx.duomuRichText = { replaceThread() {} };
  ctx.duomuApp = { register: (gen) => mods.push(gen) };
  ctx.document = { addEventListener() {}, querySelector: () => null };
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-topic-reader.js"), ctx);
  const shared = {
    esc: (s) => s,
    $: () => null,
    lendRunPane: () => ({ yieldRun() {} }),
  };
  const gen = mods[0](shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value || {}));
  gen.next();
  return shared;
}

test("topic reader placeholder warns about reopening only on manually closed topics", () => {
  const shared = readerHelperHarness();
  const r = {
    topics: new Map([
      ["手动", { name: "手动", state: "done", manual_closed: true }],
      ["自然", { name: "自然", state: "done" }],
      ["活跃", { name: "活跃", state: "doing" }],
    ]),
    tx: (key, fallback, vars) => fallback.replace(/\{(\w+)\}/g, (_, k) => vars?.[k] ?? ""),
  };
  assert.equal(shared.topicReaderPlaceholder(r, "手动"), "发送消息将重新打开此话题…");
  assert.match(shared.topicReaderPlaceholder(r, "自然"), /回复「自然」/);
  assert.match(shared.topicReaderPlaceholder(r, "活跃"), /回复「活跃」/);
  assert.match(shared.topicReaderPlaceholder(r, "未知话题"), /回复「未知话题」/);

  // Structural lock: the closed-topic decision exists once, and openReader,
  // renderTopicReader and syncTopicReaderPlaceholder all delegate to the helper
  // (sync used to inline the ordinary reply placeholder and miss manual closes).
  const readerSrc = readWeb("app-topic-reader.js");
  assert.equal((readerSrc.match(/topic\.closedReplyPlaceholder/g) || []).length, 1);
  const syncBody = readerSrc.match(/function syncTopicReaderPlaceholder\(\)\s*\{[\s\S]*?\n  \}/)[0];
  assert.match(syncBody, /topicReaderPlaceholder\(r, reading\.name\)/);
  assert.equal((readerSrc.match(/= topicReaderPlaceholder\(r,/g) || []).length, 3);
});

// Transparent touch hit areas extend vertically only, so they never reach into
// the horizontal gap or overshoot neighbouring controls.
test("mobile close-link touch areas use vertical-only inset", () => {
  const css = readWeb("app-topics.css");
  const closeHitAreas = css.match(/\.ptx-bar-note \.pt-link\.pt-close-link::before\s*\{[^}]*\}/g) || [];
  assert.equal(closeHitAreas.length, 2, "one rule per responsive block");
  for (const rule of closeHitAreas) {
    assert.match(rule, /inset:\s*-6px 0/);
    assert.doesNotMatch(rule, /inset:\s*-6px;/);
  }
  const readerHitAreas = css.match(/#run-view \.fv-actions \.pt-topic-state::before\s*\{[^}]*\}/g) || [];
  assert.equal(readerHitAreas.length, 2, "one rule per responsive block");
  for (const rule of readerHitAreas) {
    assert.match(rule, /inset:\s*-6px 0/);
    assert.doesNotMatch(rule, /inset:\s*-6px;/);
  }
});
