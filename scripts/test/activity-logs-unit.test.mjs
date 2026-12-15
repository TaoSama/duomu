// web/app-activity-logs.js regression: route parsing, query serialization,
// stale-response generation guards, cursor reset/pagination, escaping,
// category counts, and filter/clear/toggle interactions.
// node --test scripts/test/activity-logs-unit.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const logsSource = readWeb("app-activity-logs.js");
const viewStateSource = readWeb("view-state.js");
const markdownSource = readWeb("markdown.js");
const machinesSource = readWeb("machines.js");

// Use the production escaper itself for escaping assertions.
const escSandbox = vm.createContext({});
escSandbox.window = escSandbox;
vm.runInContext(markdownSource, escSandbox);
const realEsc = escSandbox.collieMarkdown.esc;

function makeHarness(options = {}) {
  const store = new Map();
  const handlers = {};
  const apiCalls = [];
  const timers = [];
  let timerSeq = 0;
  let lastHash = null;
  const focus = { search: 0, logIds: [] };
  const searchInput = { value: "", focus() { focus.search++; }, setSelectionRange() {} };
  const body = {
    innerHTML: "",
    _sig: "",
    contains: () => true,
    addEventListener(type, fn) { handlers[type] = fn; },
    querySelector(selector) {
      if (selector === "[data-log-search]") return searchInput;
      const toggle = /^\[data-log-toggle="(.+)"\]$/.exec(selector);
      if (toggle) return { focus() { focus.logIds.push(toggle[1]); } };
      return null;
    },
  };
  const apiImpl = options.api || (async () => ({ items: [], counts: {}, machines: [], next_before: "" }));
  const shared = {
    $: (selector) => (selector === "#auto-body" ? body : null),
    tx: (key, zh, vars) => String(zh ?? "").replace(/\{(\w+)\}/g, (_, name) => vars?.[name] ?? ""),
    esc: realEsc,
    ico: () => "<svg></svg>",
    hhmm: () => "10:00",
    fullTime: () => "2026-12-09 10:00",
    calendarDate: () => "12月9日",
    workerHref: options.workerHref || (() => ""),
    replaceHash: (hash) => { lastHash = hash; },
    restoreSimpleScroll() {},
    view: options.view ?? "auto",
    autoTab: options.autoTab ?? "events",
    eventsSub: options.eventsSub ?? "logs",
    store: {
      get: (key, fallback) => (store.has(key) ? store.get(key) : fallback),
      set: (key, value) => store.set(key, value),
    },
    state: { machines: options.machines ?? [] },
    sup: { workers: options.workers ?? [] },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      return apiImpl(url, opts);
    },
  };
  let iterator;
  const sandbox = {
    console,
    URLSearchParams,
    AbortController,
    CSS: { escape: (value) => String(value).replace(/[^a-zA-Z0-9_-]/g, (c) => "\\" + c) },
    document: { activeElement: options.activeElement ?? null },
    setTimeout: (fn, ms) => {
      const id = ++timerSeq;
      timers.push({ id, fn, ms });
      return id;
    },
    clearTimeout: (id) => {
      const i = timers.findIndex((t) => t.id === id);
      if (i >= 0) timers.splice(i, 1);
    },
    collieApp: { register: (gen) => { iterator = gen(shared); } },
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(viewStateSource, sandbox);
  vm.runInContext(markdownSource, sandbox);
  vm.runInContext(machinesSource, sandbox);
  sandbox.collieMachines.init({ esc: realEsc });
  vm.runInContext(logsSource, sandbox);
  const exported = iterator.next().value;
  iterator.next();

  const flush = async () => {
    await new Promise((resolve) => setImmediate(resolve));
    await new Promise((resolve) => setImmediate(resolve));
  };
  const click = (target) => handlers.click({ target, preventDefault() {}, stopPropagation() {} });
  const input = (target) => handlers.input({ target });
  return {
    exported, shared, body, handlers, apiCalls, timers, store, focus, searchInput,
    get lastHash() { return lastHash; },
    flush, click, input,
    catTarget: (cat) => ({ closest: (sel) => (sel === "[data-log-cat]" ? { dataset: { logCat: cat } } : null) }),
    toggleTarget: (id) => ({ closest: (sel) => (sel === "[data-log-toggle]" ? { dataset: { logToggle: id } } : null) }),
    clearTarget: () => ({ closest: (sel) => (sel === "[data-log-clear]" ? {} : null) }),
    resetTarget: () => ({ closest: (sel) => (sel === "[data-log-reset]" ? {} : null) }),
    moreTarget: () => ({ closest: (sel) => (sel === "[data-log-more]" ? {} : null) }),
  };
}

const sampleItem = (over = {}) => ({
  id: "al-1", kind: "res_warn", severity: "warn", category: "alert",
  machine: "hub", session: "", summary: "hub 资源预警", surfaced: "今天 10:00",
  at: "2026-12-09T10:00:00.000Z", merged_count: 1, detail: {}, ...over,
});

test("parseRoute normalizes sub/cat/days and rejects unknown shapes", () => {
  const { exported } = makeHarness();
  const parse = (id) => {
    const route = exported.activityLogsParseRoute(id);
    return route ? { ...route } : null;
  };
  assert.equal(parse(null), null);
  assert.equal(parse(42), null);
  assert.equal(parse("other"), null);
  assert.equal(parse("events/nope"), null);
  assert.equal(parse("events/logs/extra"), null);

  assert.deepEqual(parse("events/logs"), { sub: "logs", cat: "all", machine: "", q: "", days: 30 });
  assert.deepEqual(parse("events/events"), { sub: "events", cat: "all", machine: "", q: "", days: 30 });
  assert.deepEqual(parse("events/threads"), { sub: "threads", cat: "all", machine: "", q: "", days: 30 });

  const full = parse("events/logs?cat=saved&days=7&machine=mb&q=" + encodeURIComponent("内存 50%"));
  assert.deepEqual(full, { sub: "logs", cat: "saved", machine: "mb", q: "内存 50%", days: 7 });

  // Invalid enum/number fall back to defaults.
  assert.deepEqual(parse("events/logs?cat=bogus&days=14"), { sub: "logs", cat: "all", machine: "", q: "", days: 30 });
  assert.deepEqual(parse("events/logs?days=abc"), { sub: "logs", cat: "all", machine: "", q: "", days: 30 });
  assert.deepEqual(parse("events/logs?days="), { sub: "logs", cat: "all", machine: "", q: "", days: 30 });
  assert.equal(parse("events/logs?cat=alert").cat, "alert");
});

test("applyRoute persists sub and reports whether anything changed", () => {
  const h = makeHarness();
  assert.equal(h.exported.activityLogsApplyRoute(null), false);
  const first = { sub: "logs", cat: "alert", machine: "hub", q: "oom", days: 7 };
  assert.equal(h.exported.activityLogsApplyRoute(first), true);
  assert.equal(h.store.get("eventsSub"), "logs");
  assert.equal(h.exported.activityLogsApplyRoute({ ...first }), false);

  // Switching to a non-logs sub changes eventsSub but leaves log filters untouched.
  assert.equal(h.exported.activityLogsApplyRoute({ sub: "threads", cat: "alert", machine: "hub", q: "oom", days: 7 }), true);
  assert.equal(h.shared.eventsSub, "threads");
});

test("load serializes cat/limit/days/machine/q in a stable order with encoding", async () => {
  const h = makeHarness();
  await h.exported.activityLogsLoad();
  assert.equal(h.apiCalls[0].url, "/api/super/activity-logs?cat=all&limit=50&days=30");

  h.exported.activityLogsApplyRoute({ sub: "logs", cat: "saved", machine: "mb pro", q: "a&b=c d", days: 7 });
  await h.exported.activityLogsLoad();
  const url = new URL("http://x" + h.apiCalls[1].url);
  assert.equal(url.pathname, "/api/super/activity-logs");
  assert.equal(url.searchParams.get("cat"), "saved");
  assert.equal(url.searchParams.get("limit"), "50");
  assert.equal(url.searchParams.get("days"), "7");
  assert.equal(url.searchParams.get("machine"), "mb pro");
  assert.equal(url.searchParams.get("q"), "a&b=c d");
  // Raw serialization keeps the fixed parameter order; URLSearchParams encodes spaces as '+'.
  assert.match(h.apiCalls[1].url, /cat=saved&limit=50&days=7&machine=mb\+pro&q=a%26b%3Dc\+d/);
});

test("offline and historical machines remain selectable log filters", async () => {
  const h = makeHarness({
    machines: [
      { id: "offline-live", name: "offline-live", online: false },
      { id: "offline-unused", name: "offline-unused", online: false },
    ],
    api: async () => ({ items: [], counts: {}, machines: ["offline-history", "offline-live"], next_before: "" }),
  });
  await h.exported.activityLogsLoad();
  await h.flush();
  assert.match(h.body.innerHTML, /<option value="offline-history"[^>]*data-sub="离线"/);
  assert.match(h.body.innerHTML, /<option value="offline-live"[^>]*data-sub="离线"/);
  assert.doesNotMatch(h.body.innerHTML, /offline-unused/);

  h.handlers.change({ target: { matches: (selector) => selector === "[data-log-machine]", value: "offline-history" } });
  await h.flush();
  assert.match(h.apiCalls.at(-1).url, /machine=offline-history/);
});

test("stale responses from superseded generations are discarded", async () => {
  const deferreds = [];
  const h = makeHarness({
    api: () => {
      const d = {};
      d.promise = new Promise((resolve) => { d.resolve = resolve; });
      deferreds.push(d);
      return d.promise;
    },
  });
  const firstLoad = h.exported.activityLogsLoad(); // generation 1
  const secondLoad = h.exported.activityLogsLoad(); // generation 2 aborts the first
  deferreds[0].resolve({ items: [sampleItem({ id: "stale" })], counts: {}, next_before: "" });
  await firstLoad;
  await h.flush();
  assert.equal(h.body.innerHTML.includes("stale"), false, "stale page must not be drawn");

  deferreds[1].resolve({ items: [sampleItem({ id: "fresh" })], counts: { all: 1 }, next_before: "" });
  await secondLoad;
  await h.flush();
  assert.match(h.body.innerHTML, /data-log-id="fresh"/);
  assert.doesNotMatch(h.body.innerHTML, /data-log-id="stale"/);
});

test("stale failed responses do not surface an error", async () => {
  const deferreds = [];
  const h = makeHarness({
    api: () => {
      const d = {};
      d.promise = new Promise((_, reject) => { d.reject = reject; });
      deferreds.push(d);
      return d.promise;
    },
  });
  const first = h.exported.activityLogsLoad();
  h.exported.activityLogsLoad();
  deferreds[0].reject(new Error("old network failure"));
  await first.catch(() => {});
  await h.flush();
  assert.doesNotMatch(h.body.innerHTML, /role="alert"/);
  assert.doesNotMatch(h.body.innerHTML, /old network failure/);
});

test("load-more sends the cursor, appends and de-duplicates; filter change resets it", async () => {
  const pages = {
    first: { items: [sampleItem({ id: "a" }), sampleItem({ id: "b" })], counts: { all: 2 }, next_before: "1700000000:al-b" },
    more: { items: [sampleItem({ id: "b" }), sampleItem({ id: "c" })], counts: { all: 3 }, next_before: "" },
  };
  const h = makeHarness({
    api: async (url) => (url.includes("before=") ? pages.more : pages.first),
  });
  await h.exported.activityLogsLoad();
  await h.flush();
  assert.match(h.body.innerHTML, /data-log-id="a"/);
  assert.match(h.body.innerHTML, /data-log-id="b"/);
  assert.ok(h.body.innerHTML.includes("log-more"), "load-more button rendered");

  await h.exported.activityLogsLoad(true);
  await h.flush();
  const moreUrl = h.apiCalls.at(-1).url;
  assert.match(moreUrl, /before=1700000000%3Aal-b/);
  const ids = [...h.body.innerHTML.matchAll(/data-log-id="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(ids, ["a", "b", "c"], "duplicate cursor item is not appended twice");

  // Changing category invalidates the cursor: the next request has no before.
  h.click(h.catTarget("alert"));
  await h.flush();
  assert.equal(h.apiCalls.at(-1).url.includes("before="), false);
});

test("background refresh preserves the expanded pagination window and oldest cursor", async () => {
  const pages = {
    first: { items: [sampleItem({ id: "a" }), sampleItem({ id: "b" })], counts: { all: 3 }, next_before: "cursor-b" },
    more: { items: [sampleItem({ id: "c" })], counts: { all: 3 }, next_before: "cursor-c" },
    refresh: { items: [sampleItem({ id: "new" }), sampleItem({ id: "a" })], counts: { all: 4 }, next_before: "ignored-new-cursor" },
  };
  let firstPageLoads = 0;
  const h = makeHarness({
    api: async (url) => {
      if (url.includes("before=")) return pages.more;
      firstPageLoads++;
      return firstPageLoads === 1 ? pages.first : pages.refresh;
    },
  });
  await h.exported.activityLogsLoad();
  await h.exported.activityLogsLoad(true);
  await h.exported.activityLogsLoad();
  await h.flush();
  const ids = [...h.body.innerHTML.matchAll(/data-log-id="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(ids, ["new", "a", "b", "c"], "polling does not collapse older loaded pages");

  await h.exported.activityLogsLoad(true);
  assert.match(h.apiCalls.at(-1).url, /before=cursor-c/, "the oldest cursor survives a first-page refresh");
});

test("counts render as category chips and drive aria-pressed", async () => {
  const h = makeHarness({
    api: async () => ({
      items: [sampleItem()],
      counts: { all: 12, alert: 3, saved: 6, auto: 3 },
      machines: ["hub"],
      next_before: "",
    }),
  });
  await h.exported.activityLogsLoad();
  await h.flush();
  for (const [cat, n] of [["all", 12], ["alert", 3], ["saved", 6], ["auto", 3]]) {
    const re = new RegExp(`data-log-cat="${cat}"[^]*?chip-n">${n}<`);
    assert.ok(re.test(h.body.innerHTML), `chip ${cat} shows count ${n}`);
  }
  assert.match(h.body.innerHTML, /data-log-cat="all"[^>]*aria-pressed="true"/);
  assert.match(h.body.innerHTML, /data-log-cat="alert"[^>]*aria-pressed="false"/);
});

test("all server-derived strings are escaped before innerHTML insertion", async () => {
  const evil = '"><img src=x onerror=alert(1)>';
  const h = makeHarness({
    api: async () => ({
      items: [sampleItem({
        id: evil, summary: "<script>alert(1)</script> & \"q\"",
        machine: "<b>pc</b>", surfaced: "<i>when</i>",
        detail: { source: "<s>src</s>", action: "a", basis: "b", raw: "<raw>x</raw>" },
      })],
      counts: {}, next_before: "",
    }),
  });
  await h.exported.activityLogsLoad();
  await h.flush();
  const html = h.body.innerHTML;
  assert.doesNotMatch(html, /<script>alert\(1\)<\/script>/);
  assert.doesNotMatch(html, /<img src=x onerror=alert\(1\)>/);
  assert.doesNotMatch(html, /<b>pc<\/b>/);
  assert.doesNotMatch(html, /<i>when<\/i>/);
  assert.doesNotMatch(html, /<raw>x<\/raw>/);
  assert.match(html, /&lt;script&gt;/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.match(html, /&quot;q&quot;/);
  assert.match(html, /data-log-id="&quot;&gt;&lt;img/);
});

test("category click updates state, hash, and reloads with the category", async () => {
  const h = makeHarness();
  h.click(h.catTarget("saved"));
  await h.flush();
  assert.equal(h.lastHash, "#/auto/events/logs?cat=saved");
  assert.equal(h.apiCalls.at(-1).url.includes("cat=saved"), true);
  assert.match(h.body.innerHTML, /class="log-chip on" data-log-cat="saved"/);
  assert.match(h.body.innerHTML, /data-log-cat="saved" aria-pressed="true"/);
});

test("toggle expands/collapses details and exposes aria-expanded", async () => {
  const h = makeHarness({ api: async () => ({ items: [sampleItem({ id: "al-9" })], counts: {}, next_before: "" }) });
  await h.exported.activityLogsLoad();
  await h.flush();
  assert.equal(h.body.innerHTML.includes('<div class="log-detail"'), false);
  h.click(h.toggleTarget("al-9"));
  assert.match(h.body.innerHTML, /data-log-toggle="al-9" aria-expanded="true"/);
  assert.ok(h.body.innerHTML.includes('<div class="log-detail"'));
  h.click(h.toggleTarget("al-9"));
  assert.match(h.body.innerHTML, /aria-expanded="false"/);
  assert.equal(h.body.innerHTML.includes('<div class="log-detail"'), false);
});

test("session links stay outside the toggle and never collapse the row", async () => {
  const item = sampleItem({ id: "al-link", session: "worker-1" });
  const h = makeHarness({
    workers: [{ name: "worker-1" }],
    workerHref: (worker) => "#/p/" + worker.name,
    api: async () => ({ items: [item], counts: {}, machines: ["hub"], next_before: "" }),
  });
  await h.exported.activityLogsLoad();
  const toggleHTML = /<button type="button" class="log-toggle"[^>]*>[\s\S]*?<\/button>/.exec(h.body.innerHTML)?.[0];
  assert.ok(toggleHTML);
  assert.doesNotMatch(toggleHTML, /<a\s/);
  assert.match(toggleHTML, /<span class="mono">worker-1<\/span>/);

  h.click(h.toggleTarget("al-link"));
  assert.match(h.body.innerHTML, /<div class="log-detail-foot"[^>]*>[\s\S]*<a class="mono" href="#\/p\/worker-1">worker-1<\/a>/);
  const expanded = h.body.innerHTML;
  const anchor = {};
  h.click({ closest: (selector) => {
    if (selector === "a") return anchor;
    if (selector === "[data-log-toggle]") return { dataset: { logToggle: "al-link" } };
    return null;
  } });
  assert.equal(h.body.innerHTML, expanded, "link activation must not toggle or redraw the row");
  assert.match(h.body.innerHTML, /aria-expanded="true"/);
});

test("search input debounces a load and clear resets query and refocuses input", async () => {
  const h = makeHarness();
  h.input({ matches: (s) => s === "[data-log-search]", value: "hub" });
  assert.equal(h.timers.length, 1);
  h.timers[0].fn(); // fire the 200ms debounce
  await h.flush();
  assert.match(h.apiCalls.at(-1).url, /q=hub/);
  assert.match(h.lastHash || "", /q=hub/);

  h.click(h.clearTarget());
  await h.flush();
  assert.equal(h.searchInput.value, "");
  assert.equal(h.focus.search, 1, "clear click focuses the search input");
  assert.equal(h.lastHash, "#/auto/events/logs");
  assert.equal(h.apiCalls.at(-1).url.includes("q="), false);
});

test("reset button restores default filters and hash", async () => {
  const h = makeHarness();
  h.exported.activityLogsApplyRoute({ sub: "logs", cat: "alert", machine: "m1", q: "x", days: 7 });
  h.click(h.resetTarget());
  await h.flush();
  assert.equal(h.lastHash, "#/auto/events/logs");
  const url = h.apiCalls.at(-1).url;
  assert.match(url, /cat=all&limit=50&days=30/);
  assert.doesNotMatch(url, /machine|q=|days=7/);
});

test("clicking the row body (not a control) toggles the row", async () => {
  let toggled = 0;
  const row = {
    closest: (sel) => (sel === "[data-log-id]" ? row : null),
    querySelector: () => ({ click() { toggled++; } }),
  };
  const h = makeHarness();
  h.click({ closest: (sel) => (sel === "[data-log-id]" ? row : null) });
  assert.equal(toggled, 1);
});

test("draw restores focus to the previously toggled row after re-render", () => {
  const active = {
    matches: () => false,
    closest: (sel) => (sel === "[data-log-id]" ? { dataset: { logId: "al-7" } } : null),
  };
  const h = makeHarness({ activeElement: active });
  h.exported.activityLogsDraw();
  assert.deepEqual(h.focus.logIds, ["al-7"]);
});

test("identical polling responses do not rewrite the log DOM", async () => {
  const item = sampleItem();
  const h = makeHarness({
    api: async () => ({ items: [item], counts: { all: 1 }, machines: ["hub"], next_before: "" }),
  });
  let html = h.body.innerHTML, writes = 0;
  Object.defineProperty(h.body, "innerHTML", {
    configurable: true,
    get: () => html,
    set: (value) => { html = value; writes++; },
  });
  await h.exported.activityLogsLoad();
  const initialWrites = writes;
  assert.ok(initialWrites > 0);
  await h.exported.activityLogsLoad();
  assert.equal(writes, initialWrites, "unchanged data keeps the existing DOM and selection");
  h.click(h.toggleTarget("al-1"));
  assert.equal(writes, initialWrites + 1, "expanding a row still redraws");
  await h.exported.activityLogsLoad();
  assert.equal(writes, initialWrites + 1, "polling preserves the expanded DOM when data is unchanged");
});

test("version change reloads only while the logs view is open", async () => {
  const open = makeHarness();
  await open.exported.activityLogsVersionChanged();
  assert.equal(open.apiCalls.length, 1);

  const closed = makeHarness({ view: "collie" });
  await closed.exported.activityLogsVersionChanged();
  assert.equal(closed.apiCalls.length, 0);
});
