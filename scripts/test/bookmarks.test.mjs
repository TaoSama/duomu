import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { findDesktopTouchSizes } from "../check-design-system.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

const ctx = { window: {}, globalThis: null, TextEncoder, AbortController, AbortSignal, URLSearchParams };
ctx.globalThis = ctx;
for (const file of ["icons.js", "tasks.js", "bookmarks.js"]) {
  vm.runInNewContext(readWeb(file), ctx);
}
const B = ctx.duomuBookmarks;
const tasks = ctx.window.duomuTasks;
const icons = ctx.window.duomuIcons;

test("bookmarks icons are registered in web/icons.js", () => {
  for (const name of ["bookmark", "bookmark-check", "bookmark-plus", "pencil", "arrow-up-to-line", "list-checks", "message-square-text"]) {
    const svg = icons.svg(name);
    assert.ok(svg.startsWith("<svg "), `missing icon ${name}`);
  }
});

const plain = (v) => JSON.parse(JSON.stringify(v));

test("bookmarks pure helpers: plain, extractTitle, parseTagsInput, sort", () => {
  assert.equal(B.plain("**结论**：`id DESC` [文档](https://example.com) [image:~/images/a.png]"), "结论：id DESC 文档");
  assert.equal(B.extractTitle("结论：订单分页加 id DESC 排序\n第二行"), "订单分页加 id DESC 排序");
  assert.equal(B.extractTitle(""), "未命名书签");
  assert.deepEqual(plain(B.parseTagsInput("#SQL, 排查  SQL，发布")), ["SQL", "排查", "发布"]);

  const sorted = B.sort([
    { id: "a", pinned: false, created_at: 300 },
    { id: "b", pinned: true, created_at: 100 },
    { id: "c", pinned: true, created_at: 200 },
    { id: "d", pinned: false, created_at: 400 },
  ]);
  assert.deepEqual(plain(sorted.map((x) => x.id)), ["c", "b", "d", "a"]);
});

test("bookmarks search query parsing and filtering", () => {
  assert.deepEqual(plain(B.parseSearchQuery("is:bookmark 分页 SQL")), {
    onlyBookmark: true,
    cleanQ: "分页 SQL",
    terms: ["分页", "sql"],
  });
  assert.deepEqual(plain(B.parseSearchQuery("type:书签")), {
    onlyBookmark: true,
    cleanQ: "",
    terms: [],
  });
  assert.deepEqual(plain(B.parseSearchQuery("排序")), {
    onlyBookmark: false,
    cleanQ: "排序",
    terms: ["排序"],
  });

  const sample = [
    { id: "1", title: "SQL 稳定排序", content: "ORDER BY id DESC", note: "", tags: ["sql"], source_topic: "订单分页", source_entry_id: "e1", source_query: "分页挂了", pinned: true, created_at: 10 },
    { id: "2", title: "图片懒加载", content: "loading=lazy", note: "性能", tags: ["性能"], source_topic: "首页优化", source_entry_id: "e2", source_query: "", pinned: false, created_at: 20 },
  ];
  assert.deepEqual(plain(B.filter(sample, { pinned: true }).map((x) => x.id)), ["1"]);
  assert.deepEqual(plain(B.filter(sample, { topic: "首页优化" }).map((x) => x.id)), ["2"]);
  assert.deepEqual(plain(B.filter(sample, { tag: "sql" }).map((x) => x.id)), ["1"]);
  assert.deepEqual(plain(B.filter(sample, { entry: "e1" }).map((x) => x.id)), ["1"]);
  assert.deepEqual(plain(B.filter(sample, { q: "分页 稳定" }).map((x) => x.id)), ["1"]);
  assert.deepEqual(plain(B.matchSearch(sample, "is:bookmark lazy").map((x) => x.id)), ["2"]);
});

test("bookmarks findSourceQuery resolves preceding user prompt for assistant entries only", () => {
  const entries = [
    { id: "e1", role: "user", topic: "A", text: "问题 A" },
    { id: "e2", role: "user", topic: "B", text: "问题 B" },
    { id: "e3", role: "collie", topic: "A", text: "回答 A" },
    { id: "e4", role: "collie", topic: "B", text: "引用回答", re: { entry: "e1" } },
  ];
  assert.deepEqual(plain(B.findSourceQuery(entries[0], entries, "你")), { text: "", id: "", who: "" });
  assert.deepEqual(plain(B.findSourceQuery(entries[2], entries, "你")), { text: "问题 A", id: "e1", who: "你" });
  assert.deepEqual(plain(B.findSourceQuery(entries[3], entries, "你")), { text: "问题 A", id: "e1", who: "你" });
});

test("task tabsHTML appends 5th Bookmarks tab wrapped in .inbox-filter-rail.bm-tab-rail", () => {
  const html = tasks.tabsHTML("bookmarks", 3, 1, { count: 2 }, { count: 4 }, { count: 5 });
  const labels = [...html.matchAll(/data-task-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(labels, [
    ["goals", "目标 2"],
    ["topics", "话题 4"],
    ["active", "进行中 3"],
    ["done", "今日完成 1"],
    ["bookmarks", "书签 5"],
  ]);
  assert.match(html, /class="inbox-filter-rail bm-tab-rail"/);
  assert.match(html, /data-bm-tabs-arrow="-1"/);
  assert.match(html, /data-bm-tabs-arrow="1"/);
  assert.match(html, /id="tp-tab-bookmarks"[^>]*aria-selected="true"/);
});

test("quote bar places Bookmark button before Side chat on main chat and omits it on side sessions", () => {
  const src = readWeb("app-chat-quotes.js");

  // Execute app-chat-quotes.js against a lightweight DOM to verify rendered button order per surface.
  const bar = {
    className: "", hidden: true, style: {}, innerHTML: "",
    offsetWidth: 200, offsetHeight: 30,
    classList: { toggle() {} },
    attrs: new Map(),
    setAttribute(k, v) { this.attrs.set(k, v); },
    addEventListener() {},
  };
  let active = "super";
  const makeThread = (id) => ({
    id,
    classList: { toggle() {}, contains: () => false },
    closest: (sel) => (sel === "[hidden]" ? ((id === "super-thread" && active !== "super") || (id === "x-thread" && active !== "ext") || (id === "thread" && active !== "pane") ? {} : null) : null),
    contains: (node) => node?._thread === id,
    addEventListener() {},
  });
  const threads = { "#super-thread": makeThread("super-thread"), "#x-thread": makeThread("x-thread"), "#thread": makeThread("thread") };
  const bodyNode = { _thread: "super-thread", dataset: { id: "e1" }, nodeType: 1, isConnected: true, contains: () => true, querySelectorAll: () => [], closest(sel) { return sel === ".msg" || sel === ".chat-quote-body" ? bodyNode : null; } };
  let selRange = { startContainer: bodyNode, endContainer: bodyNode, cloneRange: () => selRange, getBoundingClientRect: () => ({ top: 200, bottom: 220, left: 400, right: 500, height: 20 }), intersectsNode: () => false };
  const docListeners = {};
  const qCtx = {
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    innerHeight: 900,
    performance: { now: () => 1000 },
    requestAnimationFrame: () => {},
    MutationObserver: class { observe() {} },
    ResizeObserver: class { observe() {} },
    setTimeout: (fn) => { fn(); return 1; },
    clearTimeout: () => {},
    addEventListener: () => {},
    getSelection: () => ({ rangeCount: 1, isCollapsed: false, anchorNode: bodyNode, focusNode: bodyNode, getRangeAt: () => selRange, toString: () => "selected text", removeAllRanges() {} }),
    document: {
      hidden: false,
      body: { append() {} },
      createElement: () => bar,
      querySelector: (sel) => threads[sel] || { classList: { contains: () => false, toggle() {} }, querySelector: () => null },
      addEventListener: (t, fn) => { (docListeners[t] ||= []).push(fn); },
    },
    window: { visualViewport: null, addEventListener() {} },
    duomuApp: {
      register(gen) {
        const shared = {
          ico: (name) => `<svg data-ico="${name}"></svg>`,
          esc: (s) => String(s),
          narrow: () => false,
          scroller: () => ({ addEventListener() {}, getBoundingClientRect: () => ({ top: 0, bottom: 900, left: 0, right: 1440, width: 1440, height: 900 }) }),
          chatEntries: () => [{ id: "e1", role: "collie", at: "2026-12-16T00:00:00Z" }],
        };
        const it = gen(shared);
        it.next();
        it.next();
      },
    },
  };
  qCtx.globalThis = qCtx;
  vm.runInNewContext(src, qCtx);

  const buttonOrder = (html) => [...html.matchAll(/<button[^>]*>/g)].map((m) => m[0]);
  // Main chat (super): Copy -> Quote -> Bookmark -> Side chat.
  active = "super";
  bodyNode._thread = "super-thread";
  for (const fn of docListeners.selectionchange || []) fn();
  const superBtns = buttonOrder(bar.innerHTML);
  const bmIdx = superBtns.findIndex((b) => b.includes("data-bm-selection"));
  const asideIdx = superBtns.findIndex((b) => b.includes("data-aside"));
  assert.ok(bmIdx >= 0 && asideIdx === bmIdx + 1, `super quote bar order: bm=${bmIdx}, aside=${asideIdx}`);

  // External & managed pane side sessions: NO Bookmark button.
  for (const [kind, tid] of [["ext", "x-thread"], ["pane", "thread"]]) {
    active = kind;
    bodyNode._thread = tid;
    for (const fn of docListeners.selectionchange || []) fn();
    const sideBtns = buttonOrder(bar.innerHTML);
    assert.ok(!sideBtns.some((b) => b.includes("data-bm-selection")), `${kind} session must omit data-bm-selection`);
    assert.ok(sideBtns.some((b) => b.includes("data-aside")), `${kind} session keeps data-aside`);
  }
});

test("message actions render bookmark button in main chat (assistant & user) but not in side sessions", () => {
  const src = readWeb("app-file-feedback-message-actions.js");
  const msgActsMatch = src.match(/const msgActs =[\s\S]*?const sideMsgActs =/);
  const sideActsMatch = src.match(/const sideMsgActs =[\s\S]*?const mineActs =/);
  const mineActsMatch = src.match(/const mineActs =[\s\S]*?const quoteLine =/);
  assert.ok(msgActsMatch && sideActsMatch && mineActsMatch);
  assert.match(msgActsMatch[0], /pinActBtn\(e\.id, pinned\)\}\s*\$\{typeof shared\.bookmarkActBtn/);
  assert.doesNotMatch(sideActsMatch[0], /bookmarkActBtn/);
  assert.match(mineActsMatch[0], /pinActBtn\(e\.id, pinned\)\}\$\{typeof shared\.bookmarkActBtn/);
});

test("Cmd+K search renders consistent .pill.plain icons for bookmarks, tasks, and chat sessions", () => {
  const src = readWeb("app-main-chat-search.js");
  assert.match(src, /ico\)\("list-checks"\)/);
  assert.match(src, /ico\)\("message-square-text"\)/);
  assert.match(src, /class="ss-item is-task"/);
  assert.match(src, /class="ss-item is-chat/);
  assert.match(src, /bookmarkSearchItemHTML/);
});

test("bookmarks keep the mobile short label and scope 44px to touch breakpoints", () => {
  const css = readWeb("app-bookmarks.css");
  const violations = findDesktopTouchSizes(css, "web/app-bookmarks.css");
  assert.deepEqual(violations, []);
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(|\bhsla?\s*\(/, "no color literals in app-bookmarks.css");
  assert.doesNotMatch(css, /\.qbar\.chat-quote-bar\b/, "must not override native quote bar container or sibling buttons");
  // Short bookmark label applies whenever the selection bar is docked (any touch width).
  assert.match(css, /\.chat-quote-bar\.is-docked button\[data-bm-selection\] \.bm-sel-long \{ display: none; \}/);
  assert.match(css, /\.chat-quote-bar\.is-docked button\[data-bm-selection\] \.bm-sel-short \{ display: inline; \}/);
  // Ensure mobile topic pill height: 28px is not overwritten by a duplicate 24px rule inside mobile media query.
  const mobileBlock = css.slice(css.indexOf("@media (max-width: 760px)"));
  assert.match(mobileBlock, /button\.ptx-pill\.bm-topic-btn \{ max-width: 148px; height: var\(--chip-compact-h\); position: relative; \}/);
  assert.doesNotMatch(mobileBlock, /height:\s*24px/);
});

test("bookmark reload toggles both copies of a message action", async () => {
  const makeButton = () => {
    const attrs = new Map([["aria-label", "存为书签"]]);
    return {
      attrs,
      dataset: { bmEntry: "e1", bmSaved: "false", tip: "存为书签" },
      classList: { toggle: (name, on) => attrs.set(name, on) },
      getAttribute: (name) => attrs.get(name) ?? null,
      setAttribute: (name, value) => attrs.set(name, value),
      removeAttribute: (name) => attrs.delete(name),
    };
  };
  const main = makeButton(), topic = makeButton();
  let items = [{ id: "b1", source_entry_id: "e1" }];
  let bindings;
  const shared = {
    $: () => null,
    ico: (name) => name,
    api: async () => ({ items }),
  };
  vm.runInNewContext(readWeb("app-bookmarks.js"), {
    duomuBookmarks: B,
    document: {
      addEventListener() {},
      querySelectorAll(selector) {
        assert.match(selector, /\.bm-btn\[data-bm-entry\]/);
        return [["#super-thread", main], ["#run-thread", topic]]
          .filter(([thread]) => selector.includes(thread))
          .map(([, button]) => button);
      },
    },
    duomuApp: { register(init) {
      const module = init(shared);
      bindings = module.next().value;
      module.next();
    } },
  });
  await bindings.loadBookmarks();
  for (const button of [main, topic]) {
    assert.equal(button.attrs.get("aria-pressed"), "true");
    assert.equal(button.attrs.get("on"), true);
    assert.equal(button.dataset.tip, "已存书签");
    assert.equal(button.attrs.get("aria-label"), "已存书签");
    assert.equal(button.title, undefined);
    assert.equal(button.innerHTML, "bookmark-check");
  }
  items = [];
  await bindings.loadBookmarks();
  for (const button of [main, topic]) {
    assert.equal(button.attrs.get("aria-pressed"), "false");
    assert.equal(button.attrs.get("on"), false);
    assert.equal(button.dataset.tip, "存为书签");
    assert.equal(button.attrs.get("aria-label"), "存为书签");
    assert.equal(button.title, undefined);
    assert.equal(button.innerHTML, "bookmark");
  }
});

test("archived topic reader message menu 'save-full' forwards topicHint to createBookmark", async () => {
  const docListeners = {};
  const created = [];
  let appendedMenu = null;
  const makeMenuEl = () => {
    const listeners = {};
    return {
      className: "",
      style: {},
      innerHTML: "",
      offsetWidth: 180,
      offsetHeight: 140,
      setAttribute() {},
      querySelector: () => null,
      remove() {},
      contains: () => false,
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      emit(type, ev) { return Promise.all((listeners[type] || []).map((fn) => fn(ev))); },
    };
  };
  let bindings;
  const shared = {
    $: () => null,
    ico: (name) => name,
    esc: (s) => String(s ?? ""),
    toast: () => {},
    topicReaderName: "归档话题Alpha",
    topicReaderEntries: [{ id: "e-arch", role: "collie", text: "归档消息正文" }],
    chatEntries: () => [],
    api: async (path, opts) => {
      if (opts?.body) {
        created.push({ path, body: opts.body });
        return { item: { id: "b-full", source_entry_id: opts.body.source_entry_id, source_topic: opts.body.source_topic, selection_mode: opts.body.selection_mode } };
      }
      return {
        items: [{ id: "b-ex", source_entry_id: "e-arch", source_topic: "归档话题Alpha", selection_mode: "excerpt", content: "摘录" }],
      };
    },
  };
  vm.runInNewContext(readWeb("app-bookmarks.js"), {
    duomuBookmarks: B,
    innerWidth: 1200,
    innerHeight: 800,
    window: { getSelection: () => null },
    document: {
      body: { append(el) { appendedMenu = el; } },
      createElement: () => makeMenuEl(),
      addEventListener(type, fn) { (docListeners[type] ||= []).push(fn); },
      querySelectorAll: () => [],
    },
    duomuApp: { register(init) {
      const module = init(shared);
      bindings = module.next().value;
      module.next();
    } },
  });

  await bindings.loadBookmarks();

  const btn = {
    dataset: { bmEntry: "e-arch" },
    getBoundingClientRect: () => ({ left: 100, right: 120, top: 200, bottom: 224 }),
    closest(sel) {
      if (sel === ".bm-btn[data-bm-entry]") return btn;
      if (sel === "#run-thread") return {};
      return null;
    },
  };
  for (const fn of docListeners.click || []) {
    fn({ target: btn, detail: 1, preventDefault() {}, stopPropagation() {} });
  }
  assert.ok(appendedMenu, "clicking bookmark button on entry with excerpt opens popover menu");
  assert.match(appendedMenu.innerHTML, /data-pop="save-full"/);

  const saveFullBtn = { dataset: { pop: "save-full" } };
  await appendedMenu.emit("click", {
    target: { closest: (sel) => (sel === "button[data-pop]" ? saveFullBtn : null) },
  });
  assert.equal(created.length, 1);
  assert.equal(created[0].path, "/api/super/bookmarks");
  assert.equal(created[0].body.selection_mode, "full");
  assert.equal(created[0].body.source_topic, "归档话题Alpha");
});
