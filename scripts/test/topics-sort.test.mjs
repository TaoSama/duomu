// Stable topic sorting, fixed topic colors, selected-filter retention,
// pagination max-timestamp merging, and bar/panel scroll preservation.
// node --test scripts/test/topics-sort.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

const pureCtx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "time.js", "topics.js"]) vm.runInNewContext(readWeb(file), pureCtx);
const T = pureCtx.window.duomuTopics;
const Time = pureCtx.window.duomuTime;

test("background worker events never raise last_chat_at or reorder active and done topics", () => {
  const views = [
    { name: "alpha", color: 1, state: "doing", count: 2, last_chat_at: "2026-12-08T10:00:00Z" },
    { name: "beta", color: 2, state: "doing", count: 1, last_chat_at: "2026-12-08T10:05:00Z" },
    { name: "gamma", color: 3, state: "done", count: 1, last_chat_at: "2026-12-08T09:00:00Z" },
    { name: "delta", color: 4, state: "done", count: 1, last_chat_at: "2026-12-08T09:30:00Z" },
  ];
  const entries = [
    { id: "e1", role: "user", topic: "alpha", text: "你好", at: "2026-12-08T10:00:00Z" },
    { id: "e2", role: "collie", topic: "beta", text: "收到", at: "2026-12-08T10:05:00Z" },
    // Newer background events must not push alpha ahead of beta or gamma ahead of delta.
    { id: "e3", role: "event", topic: "alpha", text: "w-1 回报完成", at: "2026-12-08T10:20:00Z" },
    { id: "e4", role: "event", topic: "gamma", text: "w-2 已退出", at: "2026-12-08T10:25:00Z" },
  ];
  const topics = T.buildTopics(views, entries);
  assert.deepEqual(Array.from(T.activeTopics(topics), (t) => t.name), ["beta", "alpha"]);
  assert.deepEqual(Array.from(T.doneTopics(topics), (t) => t.name), ["delta", "gamma"]);
  assert.equal(topics.get("alpha").last_chat_at, "2026-12-08T10:00:00Z");
  assert.equal(topics.get("gamma").last_chat_at, "2026-12-08T09:00:00Z");
});

test("pagination merging older messages keeps the maximum last_chat_at and never regresses", () => {
  const initialEntries = [
    { id: "e10", role: "collie", topic: "old-a", text: "较新回复", at: "2026-12-08T09:30:00Z" },
    { id: "e11", role: "user", topic: "old-b", text: "更早话题", at: "2026-12-08T09:00:00Z" },
  ];
  const before = T.buildTopics([], initialEntries);
  assert.deepEqual(Array.from(T.doneTopics(before), (t) => t.name), ["old-a", "old-b"]);

  // Loading an older page prepends an earlier message of old-a before e10.
  const pagedEntries = [
    { id: "e1", role: "user", topic: "old-a", text: "最初提问", at: "2026-12-08T08:00:00Z" },
    { id: "e2", role: "event", topic: "old-b", text: "后台事件", at: "2026-12-08T09:45:00Z" },
    ...initialEntries,
  ];
  const after = T.buildTopics([], pagedEntries);
  assert.equal(after.get("old-a").last_chat_at, "2026-12-08T09:30:00Z");
  assert.equal(after.get("old-a").latestEntry.id, "e10");
  assert.equal(after.get("old-b").last_chat_at, "2026-12-08T09:00:00Z");
  assert.deepEqual(Array.from(T.doneTopics(after), (t) => t.name), ["old-a", "old-b"]);
});

test("active and done topics sort by state, last_chat_at desc, then deterministic name asc", () => {
  const sameAt = "2026-12-08T10:00:00Z";
  const topics = T.buildTopics([
    { name: "doing-z", state: "doing", count: 1, last_chat_at: sameAt },
    { name: "doing-a", state: "doing", count: 1, last_chat_at: sameAt },
    { name: "pending-b", state: "pending", count: 1, last_chat_at: sameAt },
    { name: "pending-a", state: "pending", count: 1, last_chat_at: sameAt },
    { name: "done-z", state: "done", count: 1, last_chat_at: sameAt },
    { name: "done-a", state: "done", count: 1, last_chat_at: sameAt },
    { name: "done-no-chat", state: "done", count: 1 },
  ], []);
  assert.deepEqual(
    Array.from(T.activeTopics(topics), (t) => t.name),
    ["pending-a", "pending-b", "doing-a", "doing-z"],
  );
  assert.deepEqual(
    Array.from(T.doneTopics(topics), (t) => t.name),
    ["done-a", "done-z", "done-no-chat"],
  );
});

test("the completed topic panel sorts by its displayed completion time", () => {
  const newest = "2026-12-13T19:48:00+08:00";
  const oldest = "2026-12-12T16:41:00+08:00";
  const topics = T.buildTopics([
    { name: "手动完结", state: "done", manual_closed: true, last_chat_at: "2026-12-13T19:52:00+08:00", done_at: oldest },
    { name: "旧话题", state: "done", last_chat_at: "2026-12-13T19:50:00+08:00" },
    { name: "自动完结", state: "done", last_chat_at: "2026-12-12T15:58:00+08:00", done_at: newest },
  ], []);

  const html = T.barHTML(topics, { open: true, formatTime: (at) => at }, esc);
  const rows = [...html.matchAll(/data-pt-open="([^"]+)"[^]*?<\/button>/g)];
  assert.deepEqual(rows.map((row) => [row[1], row[0].match(/datetime="([^"]+)"/)?.[1]]), [
    ["自动完结", newest],
    ["手动完结", oldest],
    ["旧话题", undefined],
  ]);
  assert.deepEqual(Array.from(T.doneTopics(topics), (t) => t.name), ["手动完结", "旧话题", "自动完结"]);
});

test("topic colors honor backend persisted color and fall back deterministically to hash when absent", () => {
  const setA = T.buildTopics([
    { name: "一", color: 5, state: "done", count: 1, last_chat_at: "2026-12-08T08:00:00Z" },
    { name: "二", color: 11, state: "done", count: 1, last_chat_at: "2026-12-08T09:00:00Z" },
    { name: "三", color: 9, state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
  ], []);
  const setB = T.buildTopics([
    { name: "三", color: 9, state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
  ], []);
  assert.equal(setA.get("二").color, 11);
  assert.equal(setA.get("三").color, 9);
  assert.equal(setB.get("三").color, 9);

  // Missing or invalid backend color falls back deterministically to FNV-1a mod COLORS + 1.
  const fallback = T.buildTopics([
    { name: "无色号", state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
    { name: "越界色号", color: 99, state: "doing", count: 1, last_chat_at: "2026-12-08T10:01:00Z" },
  ], []);
  assert.equal(fallback.get("无色号").color, T.colorOf("无色号"));
  assert.equal(fallback.get("越界色号").color, T.colorOf("越界色号"));
});

test("empty topic bar emits no container, controls, or expanded panel markup", () => {
  assert.equal(T.barHTML(new Map(), { open: true, washes: true }, esc), "");
});

test("done-only topic bar shows every completed topic with the dashed style hook", () => {
  const topics = T.buildTopics([
    { name: "旧话题甲", state: "done", count: 1, last_chat_at: "2026-12-08T08:00:00Z" },
    { name: "旧话题乙", state: "done", count: 2, last_chat_at: "2026-12-08T09:00:00Z" },
  ], []);
  const html = T.barHTML(topics, { filter: "旧话题乙", open: true, shown: 2 }, esc);
  const chips = html.match(/<div class="ptx-chips">([\s\S]*?)<\/div>/)?.[1] || "";
  const names = [...chips.matchAll(/data-ptx-filter="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(names, ["旧话题乙", "旧话题甲"]);
  assert.equal((chips.match(/class="ptx-chip is-done/g) || []).length, 2);
  assert.match(chips, /class="ptx-chip is-done on" data-ptx-filter="旧话题乙"/);
  assert.match(html, /class="ptx-bar-row done-only has-filter"/);
  assert.match(html, /class="ptx-bar-panel"/);
  assert.doesNotMatch(html, /class="ptx-bar-sh"><span>进行中/);
});

test("selected filter topic stays in bottom chips when its worker finishes, without moving into doing in the panel", () => {
  const topics = T.buildTopics([
    { name: "待拍板话题", state: "pending", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
    { name: "刚结束话题", state: "done", count: 2, last_chat_at: "2026-12-08T10:05:00Z" },
    { name: "进行中话题", state: "doing", count: 1, last_chat_at: "2026-12-08T10:02:00Z" },
  ], []);

  const filteredHTML = T.barHTML(topics, { filter: "刚结束话题", open: true, shown: 2 }, esc);
  const chipMatch = filteredHTML.match(/<div class="ptx-chips">([\s\S]*?)<\/div>/);
  assert.ok(chipMatch);
  const chipNames = [...chipMatch[1].matchAll(/data-ptx-filter="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(chipNames, ["刚结束话题", "待拍板话题", "进行中话题"]);
  assert.match(chipMatch[1], /class="ptx-chip on" data-ptx-filter="刚结束话题"/);

  // Inside the expanded panel, the finished topic remains under 已完成, not 进行中.
  const doingSec = filteredHTML.match(/进行中<\/span><small>(\d+)<\/small>[\s\S]*?<\/div>([\s\S]*?)<\/div>/);
  const doneSec = filteredHTML.match(/已完成<\/span><small>(\d+)<\/small><\/div>([\s\S]*?)<\/div>/);
  assert.equal(doingSec?.[1], "2");
  assert.doesNotMatch(doingSec?.[2] || "", /刚结束话题/);
  assert.equal(doneSec?.[1], "1");
  assert.match(doneSec?.[2] || "", /刚结束话题/);

  // Once filter is cleared, the finished topic leaves the bottom bar chips.
  const unfilteredHTML = T.barHTML(topics, { filter: "", open: false }, esc);
  const unfilteredChips = [...unfilteredHTML.match(/<div class="ptx-chips">([\s\S]*?)<\/div>/)[1]
    .matchAll(/data-ptx-filter="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(unfilteredChips, ["待拍板话题", "进行中话题"]);
});

test("redrawing #ptx-bar preserves .ptx-chips scrollLeft and .ptx-bar-panel scrollTop", () => {
  const listeners = new Map();
  let scrollIntoViewCalls = 0;

  class BarEl {
    constructor(tag = "div") {
      this.tagName = tag.toUpperCase();
      this.id = ""; this.dataset = {}; this.attrs = new Map(); this.children = []; this.parentElement = null;
      this.hidden = false; this.scrollLeft = 0; this.scrollTop = 0; this._html = "";
      this.classList = {
        _s: new Set(),
        add(...cs) { cs.forEach((c) => c && this._s.add(c)); },
        remove(...cs) { cs.forEach((c) => this._s.delete(c)); },
        toggle(c, f) { const on = f === undefined ? !this._s.has(c) : !!f; on ? this._s.add(c) : this._s.delete(c); return on; },
        contains(c) { return this._s.has(c); },
      };
      this.style = { setProperty() {}, getPropertyValue: () => "" };
    }
    set className(v) { this.classList._s = new Set(String(v || "").split(/\s+/).filter(Boolean)); }
    get className() { return [...this.classList._s].join(" "); }
    get isConnected() { return true; }
    get offsetParent() { return this.hidden ? null : this.parentElement || body; }
    set innerHTML(v) {
      this._html = String(v);
      this._chipsEl = this._html.includes("ptx-chips") ? Object.assign(new BarEl("div"), { className: "ptx-chips" }) : null;
      this._panelEl = this._html.includes("ptx-bar-panel") ? Object.assign(new BarEl("div"), { className: "ptx-bar-panel" }) : null;
      this._chosenEl = this._html.includes('class="ptx-chip on"')
        ? Object.assign(new BarEl("button"), { scrollIntoView() { scrollIntoViewCalls++; } })
        : null;
    }
    get innerHTML() { return this._html; }
    setAttribute(k, v) { this.attrs.set(k, String(v)); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    removeAttribute(k) { this.attrs.delete(k); }
    append(...nodes) { for (const n of nodes) { n.parentElement = this; this.children.push(n); } }
    insertBefore(node, ref) {
      node.parentElement = this;
      const i = ref ? this.children.indexOf(ref) : -1;
      if (i >= 0) this.children.splice(i, 0, node); else this.children.push(node);
    }
    before(node) { this.parentElement?.insertBefore(node, this); }
    remove() {}
    replaceChildren() { this.children = []; }
    getBoundingClientRect() { return { top: 0, left: 0, bottom: 0, right: 0, width: 400, height: 400 }; }
    addEventListener() {}
    matches(sel) {
      if (sel === "#ptx-bar") return this.id === "ptx-bar";
      if (sel === "[data-ptx-bar-toggle]") return this.attrs.has("data-ptx-bar-toggle");
      if (sel === "[data-ptx-filter]") return this.attrs.has("data-ptx-filter");
      return false;
    }
    closest(sel) { for (let c = this; c; c = c.parentElement) if (c.matches(sel)) return c; return null; }
    querySelector(sel) {
      if (sel === ".ptx-chips") return this._chipsEl || null;
      if (sel === ".ptx-bar-panel") return this._panelEl || null;
      if (sel === ".ptx-chips .ptx-chip.on") return this._chosenEl || null;
      return null;
    }
  }

  const body = new BarEl("body"), viewer = new BarEl("div"), thread = new BarEl("div");
  const composer = new BarEl("form"), pendingWrap = new BarEl("div"), vDuomu = new BarEl("section");
  const runView = new BarEl("aside"), runThread = new BarEl("div"), runBody = new BarEl("div");
  vDuomu.id = "v-duomu"; thread.id = "super-thread"; pendingWrap.id = "pending-wrap";
  viewer.append(thread); composer.append(pendingWrap); vDuomu.append(viewer, composer);
  body.append(vDuomu, runView);

  const byId = {
    "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap,
    "#run-view": runView, "#run-thread": runThread, "#run-body": runBody, "#app": new BarEl("div"),
  };
  const shared = {
    $: (s) => byId[s] || null,
    $$: (s) => (s === "#super-thread > [data-pt-topic]" ? thread.children.filter((c) => c.dataset.ptTopic) : []),
    esc, view: "collie", AT_BOTTOM_PX: 40, navCur: 1,
    store: { get: (_, d) => d, set() {} },
    lendRunPane: () => ({ yieldRun() {} }),
    api: async () => ({ files: [], entries: [] }),
    renderTaskPanel() {}, markProgrammaticScroll() {},
    sup: {
      topics: [
        { name: "话题甲", state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
        { name: "话题乙", state: "doing", count: 1, last_chat_at: "2026-12-08T10:05:00Z" },
      ],
      entries: [
        { id: "e1", role: "collie", topic: "话题甲", text: "一", at: "2026-12-08T10:00:00Z" },
        { id: "e2", role: "collie", topic: "话题乙", text: "二", at: "2026-12-08T10:05:00Z" },
      ],
    },
  };
  const doc = {
    body, createElement: (tag) => new BarEl(tag), querySelector: () => null,
    addEventListener(type, fn, capture = false) {
      const k = `${type}:${!!capture}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };
  const modules = [];
  const win = {
    duomuTopics: T, duomuIcons: pureCtx.window.duomuIcons,
    duomuApp: { register: (fn) => modules.push(fn) },
    document: doc, history: { state: {}, replaceState() {} },
    getComputedStyle: () => ({ paddingLeft: "16px", paddingRight: "16px" }),
    requestAnimationFrame: (fn) => { fn(); return 1; }, cancelAnimationFrame() {}, setTimeout, clearTimeout, AbortSignal,
  };
  win.window = win;
  vm.runInNewContext(readWeb("app-topics.js"), win);
  const g = modules[0](shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  g.next();

  // Initial paint and open the expanded topic panel.
  shared.paintTopics();
  const bar = composer.children.find((c) => c.id === "ptx-bar");
  const toggleBtn = new BarEl("button");
  toggleBtn.setAttribute("data-ptx-bar-toggle", "");
  bar.append(toggleBtn);
  for (const fn of listeners.get("click:false") || []) fn({ target: toggleBtn });

  // Simulate user scrolling both the horizontal chips row and vertical panel.
  bar.querySelector(".ptx-chips").scrollLeft = 148;
  bar.querySelector(".ptx-bar-panel").scrollTop = 212;

  // Trigger a redraw by changing topic count via a new SSE snapshot.
  shared.sup.topics.push({ name: "话题丙", state: "done", count: 1, last_chat_at: "2026-12-08T09:00:00Z" });
  shared.paintTopics();

  assert.equal(bar.querySelector(".ptx-chips").scrollLeft, 148);
  assert.equal(bar.querySelector(".ptx-bar-panel").scrollTop, 212);
  assert.equal(scrollIntoViewCalls, 0);
});

test("sub-millisecond RFC 3339 timestamps order topics and merge history max identically to Go", () => {
  const tEarly = "2026-12-08T10:00:00.001100Z";
  const tLate = "2026-12-08T10:00:00.001900Z";
  const topics = T.buildTopics([
    { name: "a", state: "doing", count: 1, last_chat_at: tEarly },
    { name: "z", state: "doing", count: 1, last_chat_at: tLate },
    { name: "done-a", state: "done", count: 1, last_chat_at: tEarly },
    { name: "done-z", state: "done", count: 1, last_chat_at: tLate },
  ], []);
  assert.deepEqual(Array.from(T.activeTopics(topics), (t) => t.name), ["z", "a"]);
  assert.deepEqual(Array.from(T.doneTopics(topics), (t) => t.name), ["done-z", "done-a"]);

  // Merging a sub-millisecond later chat message into a updates last_chat_at and latestEntry.
  const merged = T.buildTopics(
    [{ name: "a", state: "doing", count: 1, last_chat_at: tEarly }],
    [
      { id: "e1", role: "user", topic: "a", text: "old", at: tEarly },
      { id: "e2", role: "collie", topic: "a", text: "newer", at: tLate },
    ],
  );
  assert.equal(merged.get("a").last_chat_at, tLate);
  assert.equal(merged.get("a").latestEntry.id, "e2");
});

test("shared RFC 3339 comparator handles offsets, sub-ms precision, short fractions, and zero values", () => {
  assert.equal(Time.compareExact("2026-12-08T10:00:00.001000001Z", "2026-12-08T18:00:00.001000001+08:00"), 0);
  assert.ok(Time.compareExact("2026-12-08T10:00:00.001000002Z", "2026-12-08T10:00:00.001000001Z") > 0);
  assert.ok(Time.compareExact("2026-12-08T04:30:00.500000001-05:30", "2026-12-08T10:00:00.5Z") > 0);
  assert.equal(Time.parseExact("0001-01-01T00:00:00Z"), null);
  assert.equal(Time.parseExact("1970-01-01T00:00:00Z"), null);
  assert.equal(Time.parseExact(""), null);

  // Equivalent UTC and +08:00 instants tie deterministically by name ascending.
  const topics = T.buildTopics([
    { name: "z", state: "doing", count: 1, last_chat_at: "2026-12-08T18:00:00.001000001+08:00" },
    { name: "a", state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00.001000001Z" },
    { name: "zero", state: "doing", count: 1, last_chat_at: "0001-01-01T00:00:00Z" },
  ], []);
  assert.deepEqual(Array.from(T.activeTopics(topics), (t) => t.name), ["a", "z", "zero"]);
});

test("selected topic chip moves to leftmost while preserving relative order, switching restores previous slot, and SSE updates stay stable", () => {
  const baseViews = [
    { name: "待拍板甲", state: "pending", count: 1, last_chat_at: "2026-12-08T10:10:00Z" },
    { name: "进行中甲", state: "doing", count: 1, last_chat_at: "2026-12-08T10:08:00Z" },
    { name: "进行中乙", state: "doing", count: 1, last_chat_at: "2026-12-08T10:06:00Z" },
    { name: "进行中丙", state: "doing", count: 1, last_chat_at: "2026-12-08T10:04:00Z" },
    { name: "进行中丁", state: "doing", count: 1, last_chat_at: "2026-12-08T10:02:00Z" },
  ];
  const chipNamesOf = (html) => {
    const m = html.match(/<div class="ptx-chips">([\s\S]*?)<\/div>/);
    return m ? [...m[1].matchAll(/data-ptx-filter="([^"]+)"/g)].map((x) => x[1]) : [];
  };
  const topics = T.buildTopics(baseViews, []);

  // Unselected: original order (pending first, then last_chat_at desc).
  assert.deepEqual(chipNamesOf(T.barHTML(topics, { filter: "" }, esc)), [
    "待拍板甲", "进行中甲", "进行中乙", "进行中丙", "进行中丁",
  ]);

  // Selecting 进行中丙 moves it to index 0; others preserve exact relative order.
  assert.deepEqual(chipNamesOf(T.barHTML(topics, { filter: "进行中丙" }, esc)), [
    "进行中丙", "待拍板甲", "进行中甲", "进行中乙", "进行中丁",
  ]);

  // Switching to 进行中丁 moves 进行中丁 to index 0 and returns 进行中丙 to its original slot.
  assert.deepEqual(chipNamesOf(T.barHTML(topics, { filter: "进行中丁" }, esc)), [
    "进行中丁", "待拍板甲", "进行中甲", "进行中乙", "进行中丙",
  ]);

  // Clearing filter restores original order.
  assert.deepEqual(chipNamesOf(T.barHTML(topics, { filter: "" }, esc)), [
    "待拍板甲", "进行中甲", "进行中乙", "进行中丙", "进行中丁",
  ]);

  // While 进行中丙 is selected, a new message in another topic or adding/removing other topics keeps 进行中丙 first.
  const updatedTopics = T.buildTopics([
    ...baseViews.filter((v) => v.name !== "进行中乙"),
    { name: "新话题戊", state: "pending", count: 1, last_chat_at: "2026-12-08T10:20:00Z" },
  ], [
    { id: "e-new", role: "user", topic: "进行中丁", text: "最新消息", at: "2026-12-08T10:25:00Z" },
  ]);
  assert.deepEqual(chipNamesOf(T.barHTML(updatedTopics, { filter: "进行中丙" }, esc)), [
    "进行中丙", "新话题戊", "待拍板甲", "进行中丁", "进行中甲",
  ]);

  // Done-only bar also moves selected done topic to index 0.
  const doneOnly = T.buildTopics([
    { name: "已完成甲", state: "done", count: 1, last_chat_at: "2026-12-08T10:10:00Z" },
    { name: "已完成乙", state: "done", count: 1, last_chat_at: "2026-12-08T10:05:00Z" },
    { name: "已完成丙", state: "done", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
  ], []);
  assert.deepEqual(chipNamesOf(T.barHTML(doneOnly, { filter: "已完成丙" }, esc)), [
    "已完成丙", "已完成甲", "已完成乙",
  ]);
});

test("recurring topics share one section across states, sorted by latest conversation", () => {
  const topics = T.buildTopics([
    { name: "设备巡检", state: "doing", scheduled: true, last_chat_at: "2026-12-10T09:00:00Z" },
    { name: "发布检查", state: "pending" },
    { name: "每日简报", state: "done", scheduled: true, last_chat_at: "2026-12-11T09:00:00Z" },
    { name: "已结束的话题", state: "done" },
  ], []);
  const html = T.topicsTabHTML(topics, {}, esc);
  assert.match(html, /进行中[\s\S]*data-ptx-filter="发布检查"[\s\S]*周期任务[\s\S]*data-pt-open="每日简报"[\s\S]*data-pt-open="设备巡检"[\s\S]*已完成[\s\S]*data-pt-open="已结束的话题"/);
  assert.equal(html.match(/data-pt-open="设备巡检"/g).length, 1);
  assert.equal(html.match(/data-pt-open="每日简报"/g).length, 1);
});
