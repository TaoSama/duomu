import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const coreURL = new URL("../../web/prompt-library.js", import.meta.url);
const indexURL = new URL("../../web/index.html", import.meta.url);
const context = vm.createContext({ console });
vm.runInContext(readFileSync(coreURL, "utf8"), context);
const core = vm.runInContext("duomuPromptLibrary", context);
const esc = (value) => String(value).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

function bootStore({ get, post } = {}) {
  const calls = [];
  const store = core.createStore(async (path, opts) => {
    calls.push({ path, opts });
    return opts.body ? (post ?? (async () => ({ items: [] })))(path, opts.body) : (get ?? (async () => ({ items: [] })))(path);
  });
  return { store, calls };
}

test("index loads the dictionary, styles and both modules for the offline shell", () => {
  const page = readFileSync(indexURL, "utf8");
  for (const asset of ["app-prompt-library.css", "i18n-prompt-library.js", "prompt-library.js", "app-prompt-library.js"]) {
    assert.ok(page.includes(asset), asset);
  }
  assert.ok(page.indexOf('src="/prompt-library.js"') < page.indexOf('src="/app-prompt-library.js"'));
});

test("field discovery trims and deduplicates names without touching plain variables", () => {
  const found = core.fields("{{? environment }} / {{?environment}} / {{?功能}} / {{variable}} / {{?}} / {{?bad\nname}}");
  assert.deepEqual(Array.from(found), ["environment", "功能"]);
  assert.deepEqual(Array.from(core.fields("{{?" + "x".repeat(49) + "}}")), []);
});

test("field insertion rejects invalid labels and keeps deduplicated names parseable", () => {
  assert.equal(core.uniqueFieldName(" 环境 ", new Set()), "环境");
  for (const invalid of ["", "two\nlines", "bad{name}", "x".repeat(49)]) {
    assert.equal(core.uniqueFieldName(invalid, new Set()), null, JSON.stringify(invalid));
  }
  const base = "界".repeat(48);
  const unique = core.uniqueFieldName(base, new Set([base]));
  assert.notEqual(unique, base);
  assert.equal([...unique].length, 48);
  assert.deepEqual(Array.from(core.fields(`{{?${unique}}}`)), [unique]);
});

test("filled output replaces each field once and never reparses field values", () => {
  const values = new Map([["环境", "staging"], ["值", "{{?环境}} <b>literal</b>"]]);
  const text = "在 {{?环境}} 验证 {{?值}}；再次 {{?环境}}；保留 {{变量}} 与 {{?缺失}}";
  assert.equal(core.fill(text, values), "在 staging 验证 {{?环境}} <b>literal</b>；再次 staging；保留 {{变量}} 与 {{?缺失}}");
  assert.equal(core.fill("原文 {{?环境}}", new Map()), "原文 {{?环境}}");
});

test("preview highlights fields as escaped text, including user-supplied markup", () => {
  const html = core.highlight("<script>{{?字段}}</script>", esc, new Map([["字段", "<img src=x>"]]));
  assert.equal(html, "&lt;script&gt;<mark class=\"prompt-field filled\">&lt;img src=x&gt;</mark>&lt;/script&gt;");
  assert.ok(!html.includes("<script>"));
  const missing = core.highlight("{{?字段}}", esc, new Map());
  assert.equal(missing, '<mark class="prompt-field">字段</mark>');
});

test("append preserves every original character and adds only missing boundary newlines", () => {
  const cases = [
    ["existing draft\n\n", "new prompt", "existing draft\n\nnew prompt"],
    ["existing draft\n", "new prompt", "existing draft\n\nnew prompt"],
    ["existing draft  ", "new prompt", "existing draft  \n\nnew prompt"],
    ["existing draft\t", "new prompt", "existing draft\t\n\nnew prompt"],
    [" \n\t", "new prompt", " \n\t\n\nnew prompt"],
    ["", "new prompt", "new prompt"],
    ["  keep leading", "x", "  keep leading\n\nx"],
  ];
  for (const [before, text, expected] of cases) {
    const actual = core.append(before, text);
    assert.equal(actual, expected, JSON.stringify(before));
    assert.ok(actual.startsWith(before), "the original draft must remain a verbatim prefix");
  }
});

test("display title falls back to the first line with a Unicode-safe cap", () => {
  assert.equal(core.title({ title: "  周报  ", text: "body" }), "周报");
  assert.equal(core.title({ title: "", text: "第一行\n第二行" }), "第一行");
  assert.equal([...core.title({ title: "", text: "界".repeat(30) })].length, 24);
});

test("store creation is silent and every request stays on the current hub", async () => {
  const { store, calls } = bootStore({
    get: async () => ({ items: [{ id: "a", title: "A", text: "hello !otherHub" }] }),
    post: async (_path, body) => ({ items: [{ id: "b", title: body.title, text: body.text }] }),
  });
  assert.equal(calls.length, 0);
  await store.load();
  await store.mutate({ action: "save", title: "B", text: "hello !otherHub" });
  assert.ok(calls.every((call) => call.opts.hub === false));
  assert.equal(calls[1].opts.body.expected[0].text, "hello !otherHub");
  assert.equal(calls[1].opts.body.text, "hello !otherHub");
});

test("save and delete reconcile complete snapshots and clear resets the mirror", async () => {
  let server = [];
  const { store } = bootStore({
    get: async () => ({ items: server }),
    post: async (_path, body) => {
      assert.deepEqual(JSON.parse(JSON.stringify(body.expected)), server);
      server = body.action === "delete" ? [] : [{ id: "new", title: body.title, text: body.text }];
      return { items: server };
    },
  });
  await store.load();
  await store.mutate({ action: "save", title: "A", text: "one" });
  assert.equal(store.items[0].id, "new");
  await store.mutate({ action: "delete", id: "new" });
  assert.equal(store.items.length, 0);
  store.clear();
  assert.equal(store.items.length, 0);
});

test("a stale load cannot overwrite a fresher mutation", async () => {
  let resolveGet;
  const { store } = bootStore({
    get: () => new Promise((resolve) => { resolveGet = () => resolve({ items: [{ id: "old" }] }); }),
    post: async () => ({ items: [{ id: "fresh" }] }),
  });
  const loading = store.load();
  await store.mutate({ action: "save", text: "fresh" });
  resolveGet();
  await loading;
  assert.equal(store.items[0].id, "fresh");
});

test("out-of-order mutation responses apply only the newest snapshot", async () => {
  const pending = [];
  const { store } = bootStore({
    post: () => new Promise((resolve) => pending.push(resolve)),
  });
  const first = store.mutate({ action: "save", title: "first" });
  const second = store.mutate({ action: "save", title: "second" });
  pending[1]({ items: [{ id: "second" }] });
  await second;
  pending[0]({ items: [{ id: "first" }] });
  await first;
  assert.equal(store.items[0].id, "second");
});

test("a conflict rejects without replacing the current snapshot", async () => {
  const { store } = bootStore({
    get: async () => ({ items: [{ id: "current" }] }),
    post: async () => { const error = new Error("conflict"); error.status = 409; throw error; },
  });
  await store.load();
  await assert.rejects(store.mutate({ action: "save", text: "replacement" }), (error) => error.status === 409);
  assert.equal(store.items[0].id, "current");
});

test("malformed successful responses normalize to an empty list without null", async () => {
  const { store } = bootStore({ get: async () => ({}) });
  await store.load();
  assert.equal(Array.isArray(store.items), true);
  assert.equal(store.items.length, 0);
});

test("public demo saved prompt API supports snapshots and CRUD in memory", async () => {
  const docsDemoSrc = readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8");
  const demoSrc = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  const storage = new Map();
  const win = {
    location: { href: "http://demo.local/", pathname: "/", search: "", hash: "" },
    localStorage: { getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, String(value)), removeItem: (key) => storage.delete(key) },
    fetch: async () => new Response("{}", { status: 404 }),
    addEventListener() {}, EventSource: class { close() {} }, WebSocket: class { close() {} },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
  };
  const context = vm.createContext({
    window: win, self: win, globalThis: win,
    addEventListener() {}, location: win.location, localStorage: win.localStorage,
    document: { documentElement: { dataset: {} }, addEventListener() {}, querySelector: () => null, querySelectorAll: () => [] },
    navigator: { serviceWorker: null, clipboard: { writeText: async () => {} } },
    Response, Headers, URL, URLSearchParams, Date, Math, JSON, Map, Set, Array, Object, String, Number, Promise,
    setTimeout: (fn) => { if (typeof fn === "function") queueMicrotask(fn); return 0; },
    clearTimeout() {}, setInterval: () => 0, clearInterval() {}, console,
  });
  vm.runInContext(docsDemoSrc, context, { filename: "scripts/demo/inbox-docs-demo.js" });
  vm.runInContext(demoSrc, context, { filename: "scripts/demo/demo.js" });
  const post = async (body) => {
    const response = await win.fetch("/api/super/saved-prompts", { method: "POST", body: JSON.stringify(body) });
    return { status: response.status, data: await response.json() };
  };
  const empty = await (await win.fetch("/api/super/saved-prompts")).json();
  assert.deepEqual(empty.items, []);
  const first = await post({ action: "save", expected: [], title: "A", text: "one" });
  assert.equal(first.status, 200);
  const firstID = first.data.items[0].id;
  const second = await post({ action: "save", expected: first.data.items, title: "B", text: "two" });
  assert.equal(second.data.items[0].title, "B");
  const updated = await post({ action: "save", expected: second.data.items, id: firstID, title: "A2", text: "changed" });
  assert.equal(updated.data.items[1].id, firstID);
  assert.equal(updated.data.items[1].text, "changed");
  const conflict = await post({ action: "save", expected: [], title: "stale", text: "no" });
  assert.equal(conflict.status, 409);
  assert.equal(conflict.data.items.length, 2);
  const removed = await post({ action: "delete", expected: updated.data.items, id: second.data.items[0].id });
  assert.deepEqual(removed.data.items.map((item) => item.id), [firstID]);
  const cleared = await post({ action: "delete", expected: removed.data.items, id: firstID });
  assert.deepEqual(cleared.data.items, []);
});

test("colonQuery matches leading and post-whitespace ASCII/fullwidth colons without URL/time false triggers", () => {
  assert.deepEqual({ ...core.colonQuery(":", 1) }, { start: 0, end: 1, sig: ":", q: "" });
  assert.deepEqual({ ...core.colonQuery("：", 1) }, { start: 0, end: 1, sig: "：", q: "" });
  assert.deepEqual({ ...core.colonQuery("前文 :定位", 6) }, { start: 3, end: 6, sig: ":", q: "定位" });
  assert.deepEqual({ ...core.colonQuery("前文 ：检查", 6) }, { start: 3, end: 6, sig: "：", q: "检查" });
  // Must NOT trigger inside URLs, timestamps, or double colons.
  assert.equal(core.colonQuery("https://example.com", 8), null);
  assert.equal(core.colonQuery("12:30", 5), null);
  assert.equal(core.colonQuery("foo:bar", 7), null);
  assert.equal(core.colonQuery("::", 2), null);
  assert.equal(core.colonQuery(":a:b", 4), null);
  // Selection range (non-collapsed) must not trigger.
  assert.equal(core.colonQuery(":foo", 1, 4), null);
});

test("fieldSpans, filterItems and replaceColonToken locate placeholders for auto-selection", () => {
  const items = [
    { id: "1", title: "自检并总结改动", text: "跑验证脚本并汇报。" },
    { id: "2", title: "定位报错根因", text: "现象：{{?报错现象}}\n复现：{{?复现步骤}}" },
  ];
  assert.deepEqual(core.filterItems(items, "根因").map((x) => x.id), ["2"]);
  assert.deepEqual(core.filterItems(items, "验证").map((x) => x.id), ["1"]);
  assert.equal(core.filterItems(items, "").length, 2);

  const res = core.replaceColonToken("先看看 :定位 后文", 4, 7, items[1].text);
  assert.equal(res.value, "先看看 现象：{{?报错现象}}\n复现：{{?复现步骤}} 后文");
  const spans = core.fieldSpans(res.value).map((s) => ({ ...s }));
  assert.equal(spans.length, 2);
  assert.equal(spans[0].name, "报错现象");
  assert.equal(res.value.slice(spans[0].start, spans[0].end), "{{?报错现象}}");
  assert.equal(spans[1].name, "复现步骤");
  assert.equal(res.value.slice(spans[1].start, spans[1].end), "{{?复现步骤}}");
});
