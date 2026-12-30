// Unit tests for topic bar filtering and expanded panel behavior:
// no permanent 全部 pill, active chip trailing ×, merged active group with
// task-panel .tp-st pills + tally + check mark, note bar with only 在面板里读,
// droplet/droplet-off tint toggle, pending decision jump & live transition,
// horizontal scroll/focus preservation, bilingual zh/en copy, and 44x44px touch CSS.
// node --test scripts/test/topic-bar-toggle.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function loadTopicsWithI18n(lang = "zh") {
  const storage = new Map([["collie.lang", JSON.stringify(lang)]]);
  const ctx = {
    window: null, globalThis: null,
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: { getItem: (k) => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)), removeItem: (k) => storage.delete(k) },
    Intl: { DateTimeFormat: () => ({ resolvedOptions: () => ({ locale: lang === "en" ? "en-US" : "zh-CN" }) }) },
    TextEncoder, AbortController, AbortSignal, URLSearchParams, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, RegExp, Date, console,
  };
  ctx.window = ctx; ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const file of ["i18n.js", "i18n-core.js", "i18n-chat.js", "icons.js", "topics.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  return ctx.duomuTopics;
}

const sampleTopics = (T) => T.buildTopics([
  { name: "新版话题排查", color: 1, state: "pending", count: 4, latest: "2026-12-07T18:55:00+08:00" },
  { name: "上游合入投递重试", color: 2, state: "doing", count: 6, latest: "2026-12-07T18:52:00+08:00" },
  { name: "决策选项交互", color: 5, state: "done", manual_closed: true, count: 8, latest: "2026-12-07T18:40:00+08:00", done_at: "2026-12-07T18:23:00+08:00" },
], [
  { id: "e1", topic: "新版话题排查", text: "收到，立刻派工定位。", at: "2026-12-07T18:55:00+08:00" },
  { id: "e2", topic: "上游合入投递重试", text: "已补齐投递重试单测。", at: "2026-12-07T18:52:00+08:00" },
]);

test("topic bar default all state omits permanent 全部 pill, × badge, and panel return row", () => {
  const T = loadTopicsWithI18n("zh");
  const topics = sampleTopics(T);
  const html = T.barHTML(topics, { filter: "", open: true, washes: true, shown: 0 }, esc);

  assert.doesNotMatch(html, /ptx-all/);
  assert.doesNotMatch(html, /class="ptx-bar-row has-filter"/);
  assert.doesNotMatch(html, /ptx-chip-x/);
  assert.doesNotMatch(html, /pt-row-all/);
  assert.doesNotMatch(html, /pt-row-check/);
  assert.match(html, /<div class="ptx-bar-row"><div class="ptx-chips"><button type="button" class="ptx-chip"/);
  assert.match(html, /aria-pressed="false" aria-label="新版话题排查"/);
  assert.match(html, /role="region" aria-label="全部话题"/);
  assert.match(html, /aria-label="全部话题（共 3 个）"/);
});

test("topic bar filtered state adds has-filter, trailing ×, clear aria-label, active check and top 全部对话 row", () => {
  const T = loadTopicsWithI18n("zh");
  const topics = sampleTopics(T);
  const html = T.barHTML(topics, { filter: "新版话题排查", open: true, washes: true, shown: 4 }, esc);

  assert.match(html, /class="ptx-bar-row has-filter"/);
  assert.match(html, /class="ptx-chip on" data-ptx-filter="新版话题排查"[^>]*aria-pressed="true" aria-label="新版话题排查，再次点击返回全部"><span class="ptx-pill"><span class="pt-dot" aria-hidden="true"><\/span><span>新版话题排查<\/span><span class="ptx-chip-x" aria-hidden="true"><svg[^>]*>[\s\S]*?M18 6 6 18/);
  const unselectedChip = html.match(/<button type="button" class="ptx-chip" data-ptx-filter="上游合入投递重试"[\s\S]*?<\/button>/)?.[0] || "";
  assert.ok(unselectedChip.length > 0);
  assert.doesNotMatch(unselectedChip, /ptx-chip-x/);
  assert.match(html, /<div class="pt-row-all"><button type="button" class="pt-row" data-ptx-filter="">[\s\S]*全部对话[\s\S]*显示主聊天里的全部消息与话题色卡[\s\S]*返回全量/);
  assert.match(html, /class="ptx-bar-sh"><span>进行中<\/span><small>2<\/small><span class="ptx-bar-tally"><span class="wait">1 等你<\/span><span>1 在做<\/span><\/span><\/div>/);
  assert.doesNotMatch(html, /class="ptx-bar-sh"><span>待拍板/);
  assert.match(html, /class="pt-row is-active" data-ptx-filter="新版话题排查"[\s\S]*class="pt-row-tail"><span class="tp-st wait"><span class="dot blocked"><\/span>等你<\/span><span class="pt-row-check" aria-hidden="true"><svg[^>]*>[\s\S]*?M20 6 9 17l-5-5/);
  assert.match(html, /class="pt-row" data-ptx-filter="上游合入投递重试"[\s\S]*class="pt-row-tail"><span class="tp-st work"><span class="dot working"><\/span>在做<\/span><\/span>/);
  const doneRow = html.match(/<button type="button" class="pt-row" data-pt-open="决策选项交互"[\s\S]*?<\/button>/)?.[0] || "";
  assert.match(doneRow, /<span class="pt-row-tail"><time class="tp-time pt-row-time" datetime="2026-12-07T18:23:00\+08:00">[^<]+<\/time><\/span>/);
  assert.doesNotMatch(doneRow, /pt-cue|已完成/, "done row shows completion time instead of redundant 已完成 label");
  assert.match(html, /class="ptx-bar-note-acts"><button type="button" class="pt-link" data-pt-open="新版话题排查">在面板里读<\/button><button type="button" class="pt-link" data-scope-sheet-open="topic:新版话题排查">配置<\/button><button type="button" class="pt-link pt-close-link" data-pt-close="新版话题排查">[\s\S]*?标记已完成[\s\S]*?<\/button><\/span>/);
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-close="新版话题排查"[^>]*aria-label="标记已完成 新版话题排查">/);
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-reopen="决策选项交互"[^>]*aria-label="重新打开 决策选项交互">/);
  assert.doesNotMatch(html, /看全部/);

  // Done topic without authoritative done_at omits empty tail (never falls back to latest/latestEntry.at); selected done topic keeps time + check.
  const edgeTopics = T.buildTopics([
    { name: "无时间归档", color: 4, state: "done", count: 1, latest: "2026-12-07T19:00:00+08:00" },
    { name: "零值归档", color: 3, state: "done", count: 1, done_at: "0001-01-01T00:00:00Z" },
    { name: "已选归档", color: 5, state: "done", count: 1, latest: "2026-12-07T19:30:00+08:00", done_at: "2026-12-07T18:23:00+08:00" },
  ], [
    { id: "e-no-done", topic: "无时间归档", text: "普通消息", at: "2026-12-07T19:00:00+08:00" },
  ]);
  const edgeHtml = T.barHTML(edgeTopics, { filter: "已选归档", open: true, formatTime: () => "18:23" }, esc);
  for (const name of ["无时间归档", "零值归档"]) {
    const r = edgeHtml.match(new RegExp(`<button type="button" class="pt-row" data-pt-open="${name}"[\\s\\S]*?<\\/button>`))?.[0] || "";
    assert.ok(r, `missing row ${name}`);
    assert.doesNotMatch(r, /pt-row-tail|pt-row-time|已完成/);
  }
  const selDoneRow = edgeHtml.match(/<button type="button" class="pt-row is-active" data-pt-open="已选归档"[\s\S]*?<\/button>/)?.[0] || "";
  assert.match(selDoneRow, /class="pt-row-tail"><time class="tp-time pt-row-time" datetime="2026-12-07T18:23:00\+08:00">18:23<\/time><span class="pt-row-check"/);
});

test("topic bar English locale renders complete bilingual copy with zero CJK residue", () => {
  const T = loadTopicsWithI18n("en");
  const topics = T.buildTopics([
    { name: "Alpha", color: 1, state: "pending", count: 2, latest: "2026-12-07T18:55:00Z" },
    { name: "Beta", color: 2, state: "doing", count: 3, latest: "2026-12-07T18:50:00Z" },
    { name: "Gamma", color: 3, state: "done", manual_closed: true, count: 1, latest: "2026-12-07T18:59:00Z", done_at: "2026-12-07T18:10:00Z" },
  ], [{ id: "e1", topic: "Alpha", text: "Ready to review", at: "2026-12-07T18:55:00Z" }]);

  const html = T.barHTML(topics, { filter: "Alpha", open: true, washes: true, shown: 2 }, esc);
  assert.match(html, /All messages/);
  assert.match(html, /Show all chat messages and topic cards/);
  assert.match(html, /Alpha, click again to show all/);
  assert.match(html, /All topics \(3 total\)/);
  assert.match(html, /Topics 3/);
  assert.match(html, /class="ptx-bar-sh"><span>Active<\/span><small>2<\/small><span class="ptx-bar-tally"><span class="wait">1 Needs you<\/span><span>1 Working<\/span><\/span><\/div>/);
  assert.match(html, /<span class="tp-st wait"><span class="dot blocked"><\/span>Needs you<\/span>/);
  assert.match(html, /<span class="tp-st work"><span class="dot working"><\/span>Working<\/span>/);
  const doneRowEn = html.match(/<button type="button" class="pt-row" data-pt-open="Gamma"[\s\S]*?<\/button>/)?.[0] || "";
  assert.match(doneRowEn, /<time class="tp-time pt-row-time" datetime="2026-12-07T18:10:00Z">[^<]+<\/time>/);
  assert.doesNotMatch(doneRowEn, />Done</, "English done row omits redundant Done status label");
  assert.match(html, /class="ptx-bar-note-acts"><button type="button" class="pt-link" data-pt-open="Alpha">Read in panel<\/button><button type="button" class="pt-link" data-scope-sheet-open="topic:Alpha">Config<\/button><button type="button" class="pt-link pt-close-link" data-pt-close="Alpha">[\s\S]*?Mark done[\s\S]*?<\/button><\/span>/);
  assert.match(html, /<button type="button" class="pt-row-act" data-pt-reopen="Gamma"[^>]*aria-label="Reopen Gamma">/);
  assert.doesNotMatch(html, /[\u4e00-\u9fff]/, "English barHTML must contain zero CJK characters");
});

function barRuntimeFixture() {
  const T = loadTopicsWithI18n("zh");
  const listeners = new Map(), winListeners = new Map();
  let activeEl = null, openedTopic = "";

  const makeClassList = (el) => {
    const set = new Set(), sync = () => { el._cls = [...set].join(" "); };
    return {
      add(...cs) { cs.forEach((c) => c && set.add(c)); sync(); },
      remove(...cs) { cs.forEach((c) => set.delete(c)); sync(); },
      toggle(c, f) { const on = f === undefined ? !set.has(c) : !!f; on ? set.add(c) : set.delete(c); sync(); return on; },
      contains(c) { return set.has(c); },
    };
  };

  class El {
    constructor(tag = "div") {
      this.tagName = tag.toUpperCase();
      this.id = ""; this.dataset = {}; this.attrs = new Map(); this.children = []; this.parentElement = null;
      this.hidden = false; this.scrollLeft = 0; this.scrollWidth = 300; this.clientWidth = 300;
      this.scrollTop = 0; this.scrollHeight = 400; this.clientHeight = 300; this.offsetTop = 0; this.offsetHeight = 60;
      this._rect = { left: 0, right: 300, top: 0, bottom: 44, width: 300, height: 44 };
      this._innerHTML = ""; this.classList = makeClassList(this); this.focused = false;
      this.focusVisible = false; this._scrollListeners = [];
      this.style = { _p: new Map(), setProperty(k, v) { this._p.set(k, String(v)); }, getPropertyValue(k) { return this._p.get(k) || ""; } };
    }
    set className(v) { this.classList = makeClassList(this); for (const c of String(v || "").split(/\s+/).filter(Boolean)) this.classList.add(c); }
    get className() { return this._cls || ""; }
    get isConnected() { for (let c = this; c; c = c.parentElement) if (c === root) return true; return false; }
    get offsetParent() { return this.isConnected && !this.hidden && !this.classList.contains("pt-hide") ? (this.parentElement || root) : null; }
    get previousElementSibling() { const p = this.parentElement, i = p ? p.children.indexOf(this) : -1; return i > 0 ? p.children[i - 1] : null; }
    set innerHTML(v) { this._innerHTML = String(v); if (this.id === "ptx-bar") syncBarDOM(this); }
    get innerHTML() { return this._innerHTML; }
    setAttribute(k, v) { this.attrs.set(k, String(v)); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    hasAttribute(k) { return this.attrs.has(k); }
    removeAttribute(k) { if (k === "data-pt-topic") delete this.dataset.ptTopic; this.attrs.delete(k); }
    append(...nodes) { for (const n of nodes) { if (n.parentElement) n.remove(); n.parentElement = this; this.children.push(n); } }
    insertBefore(node, ref) { if (node.parentElement) node.remove(); node.parentElement = this; const i = ref ? this.children.indexOf(ref) : -1; if (i >= 0) this.children.splice(i, 0, node); else this.children.push(node); }
    before(node) { this.parentElement?.insertBefore(node, this); }
    remove() { const p = this.parentElement; if (!p) return; const i = p.children.indexOf(this); if (i >= 0) p.children.splice(i, 1); this.parentElement = null; }
    replaceChildren(...nodes) { for (const c of [...this.children]) c.remove(); this.append(...nodes); }
    contains(node) { for (let c = node; c; c = c.parentElement) if (c === this) return true; return false; }
    getBoundingClientRect() { return this._rectFn ? this._rectFn() : this._rect; }
    focus() { this.focused = true; activeEl = this; }
    addEventListener(type, fn) { if (type === "scroll") this._scrollListeners.push(fn); }
    fireScroll() { for (const fn of this._scrollListeners) fn(); }
    matches(sel) {
      if (sel === ":focus-visible") return this.focusVisible;
      if (sel === "#ptx-bar") return this.id === "ptx-bar";
      if (sel === ".ptx-bar-panel") return this.classList.contains("ptx-bar-panel");
      if (sel === ".ptx-chip-x") return this.classList.contains("ptx-chip-x");
      if (/^\[data-[a-z-]+\]$/.test(sel)) return this.attrs.has(sel.slice(1, -1));
      return false;
    }
    closest(sel) { for (let c = this; c; c = c.parentElement) if (c.matches(sel)) return c; return null; }
    querySelector(sel) { return this._q?.(sel) || null; }
    querySelectorAll() { return []; }
  }

  let chipsEl = null, chipMap = new Map(), eyeEl = null, toggleEl = null, panelEl = null, panelAllEl = null, panelRows = new Map();
  const chipLayout = { scrollWidth: 520, clientWidth: 240, slotOffsets: [[0, 80], [260, 340], [420, 500]] };
  function syncBarDOM(barEl) {
    barEl.children = [];
    chipsEl = new El("div"); chipsEl.className = "ptx-chips";
    chipsEl.scrollWidth = chipLayout.scrollWidth; chipsEl.clientWidth = chipLayout.clientWidth;
    chipsEl._rect = { left: 0, right: chipLayout.clientWidth, top: 0, bottom: 44, width: chipLayout.clientWidth, height: 44 };
    chipMap = new Map();
    let idx = 0;
    for (const m of barEl._innerHTML.matchAll(/<button type="button" class="(ptx-chip[^"]*)" data-ptx-filter="([^"]*)"/g)) {
      const btn = new El("button"); btn.className = m[1]; btn.setAttribute("data-ptx-filter", m[2]); btn.dataset.ptxFilter = m[2];
      const [l, r] = chipLayout.slotOffsets[idx++] || [0, 80];
      btn._rectFn = () => ({ left: l - chipsEl.scrollLeft, right: r - chipsEl.scrollLeft, top: 0, bottom: 44, width: r - l, height: 44 });
      if (btn.classList.contains("on")) {
        const xSpan = new El("span"); xSpan.className = "ptx-chip-x";
        btn.append(xSpan); btn._xSpan = xSpan;
      }
      chipsEl.append(btn); chipMap.set(m[2], btn);
    }
    chipsEl._q = (sel) => sel === ".ptx-chip.on" ? [...chipMap.values()].find((b) => b.classList.contains("on")) || null : null;
    eyeEl = new El("button"); eyeEl.setAttribute("data-ptx-eye", "");
    toggleEl = new El("button"); toggleEl.setAttribute("data-ptx-bar-toggle", "");
    panelEl = null; panelAllEl = null; panelRows = new Map();
    if (barEl._innerHTML.includes("ptx-bar-panel")) {
      panelEl = new El("div"); panelEl.className = "ptx-bar-panel";
      if (barEl._innerHTML.includes("pt-row-all")) {
        panelAllEl = new El("button"); panelAllEl.setAttribute("data-ptx-filter", ""); panelAllEl.dataset.ptxFilter = "";
        panelEl.append(panelAllEl);
      }
      for (const m of barEl._innerHTML.matchAll(/<button type="button" class="(pt-row[^"]*)" data-ptx-filter="([^"]+)"/g)) {
        const btn = new El("button"); btn.className = m[1]; btn.setAttribute("data-ptx-filter", m[2]); btn.dataset.ptxFilter = m[2];
        panelEl.append(btn); panelRows.set(m[2], btn);
      }
      barEl.append(panelEl);
    }
    barEl.append(chipsEl, eyeEl, toggleEl);
    barEl._q = (sel) => {
      if (sel === ".ptx-chips") return chipsEl;
      if (sel === "[data-ptx-eye]") return eyeEl;
      if (sel === "[data-ptx-bar-toggle]") return toggleEl;
      if (sel === ".ptx-chip") return [...chipMap.values()][0] || null;
      const m = /^\.ptx-chip\[data-ptx-filter="(.+)"\]$/.exec(sel);
      return m ? chipMap.get(m[1]) || null : null;
    };
  }

  const root = new El("body"), appEl = new El("div"), vDuomu = new El("section"), viewer = new El("div"), thread = new El("div");
  const composer = new El("form"), pendingWrap = new El("div"), runView = new El("aside"), runThread = new El("div");
  const runBody = new El("div"), runTitle = new El("div"), runComposer = new El("form"), taskPanel = new El("div");
  appEl.id = "app"; vDuomu.id = "v-duomu"; viewer.className = "viewer chatbg"; thread.id = "super-thread";
  pendingWrap.id = "pending-wrap"; runView.id = "run-view"; runView.hidden = true; taskPanel.hidden = true;
  viewer.append(thread); composer.append(pendingWrap); vDuomu.append(viewer, composer);
  root.append(appEl, vDuomu, runView, taskPanel);

  const idMap = {
    "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap, "#run-view": runView,
    "#run-thread": runThread, "#run-body": runBody, "#run-title": runTitle, "#run-composer": runComposer,
    "#app": appEl, "#task-panel": taskPanel,
  };
  const doc = {
    body: root,
    get activeElement() { return activeEl; },
    createElement: (tag) => new El(tag),
    querySelector: () => null,
    addEventListener(type, fn, capture = false) {
      const k = `${type}:${!!capture}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };
  let jumpedId = "", activePendingList = [{ id: "e1", summary: "待拍板" }];
  const readerLender = {
    yieldRun() {},
    setWidth() {},
    isBorrowed: () => false,
    stepReader(reader) { win.history.state = { reader }; },
  };
  const shared = {
    ...withMainChatStubs(),
    $: (s) => idMap[s] || null,
    $$: (s) => s === "#super-thread > [data-pt-topic]" ? thread.children.filter((c) => c.dataset.ptTopic)
      : s === ":scope > .pt-seg" ? thread.children.filter((c) => c.classList.contains("pt-seg")) : [],
    esc, view: "collie", AT_BOTTOM_PX: 40, navCur: 1, runOpen: null, pendingOpen: false,
    taskPanel, taskDock: { pinned: false }, hdrStatus: { openId: "" }, composing: () => false,
    store: { get: (_, d) => d, set() {} }, roomFor: () => true, closeFilePane() {}, toggleTaskPanel() {},
    lendRunPane: () => readerLender,
    activePending: () => activePendingList,
    jumpToEntry: (id) => { jumpedId = id; },
    renderPendingBar() {},
    sup: {
      pending: [{ id: "e1", summary: "待拍板" }],
      topics: [
        { name: "话题甲", color: 1, state: "pending", count: 1, latest: "2026-12-07T10:10:00Z" },
        { name: "话题乙", color: 2, state: "doing", count: 1, latest: "2026-12-07T10:05:00Z" },
        { name: "远端话题", color: 3, state: "doing", count: 1, latest: "2026-12-07T09:00:00Z" },
      ],
      entries: [
        { id: "e1", role: "collie", topic: "话题甲", text: "一", at: "2026-12-07T10:10:00Z" },
        { id: "e2", role: "collie", topic: "话题乙", text: "二", at: "2026-12-07T10:05:00Z" },
      ],
    },
    drawn: null,
    api: async (url) => { const m = /name=([^&]+)/.exec(url); if (m) openedTopic = decodeURIComponent(m[1]); return { files: [], entries: [] }; },
    renderTaskPanel() {}, markProgrammaticScroll() {},
  };

  const mods = [];
  const win = {
    duomuTopics: T, duomuIcons: { svg: () => "" },
    duomuRichText: { replaceThread(el, html) { el.innerHTML = html; } },
    duomuApp: { register: (fn) => { mods.push(fn); } },
    document: doc, history: { state: {}, replaceState(st) { this.state = st; }, back() {} },
    getComputedStyle: () => ({ paddingLeft: "20px", paddingRight: "20px" }),
    addEventListener(type, fn) { if (!winListeners.has(type)) winListeners.set(type, []); winListeners.get(type).push(fn); },
    requestAnimationFrame: (fn) => { fn(); return 1; }, cancelAnimationFrame() {}, setTimeout, clearTimeout, AbortSignal,
  };
  win.window = win;
  vm.runInNewContext(readWeb("app-topics.js"), win);
  vm.runInNewContext(readWeb("app-topic-reader.js"), win);
  const gens = mods.map((fn) => fn(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  const row1 = new El("div"), opt1 = new El("button"); row1.dataset.id = "e1";
  row1.dataset.ptTopic = "话题甲";
  row1._q = (sel) => sel.includes(".reply-opt") ? opt1 : null;
  const row2 = new El("div"); row2.dataset.id = "e2";
  row2.dataset.ptTopic = "话题乙";
  thread.replaceChildren(row1, row2);
  shared.paintTopics();

  const bar = composer.children.find((c) => c.id === "ptx-bar");
  const click = (target, extra = {}) => {
    const ev = { target, detail: 0, clientX: 0, clientY: 0, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {}, ...extra };
    for (const fn of listeners.get("click:true") || []) fn(ev);
    for (const fn of listeners.get("click:false") || []) fn(ev);
    return ev;
  };
  return {
    El, bar, row1, row2, opt1, chipLayout, shared, click,
    get chips() { return chipsEl; },
    get chipMap() { return chipMap; },
    get eyeEl() { return eyeEl; },
    get toggleEl() { return toggleEl; },
    get panelAllEl() { return panelAllEl; },
    get panelRows() { return panelRows; },
    get activeEl() { return activeEl; },
    get openedTopic() { return openedTopic; },
    get jumpedId() { return jumpedId; },
    setActivePending: (list) => { activePendingList = list; },
    setActive: (el, visible = true) => { activeEl = el; if (el) el.focusVisible = visible; },
    resize: () => { for (const fn of winListeners.get("resize") || []) fn(); },
  };
}

test("topic bar runtime: exit paths clear filter, pending row jumps/focuses decision, live resolves to doing, out-of-window opens reader", async () => {
  const f = barRuntimeFixture();
  assert.equal(f.bar.classList.contains("has-filter"), false);

  // Path 1: click chip to filter, note omits 看全部, click same chip again to clear.
  f.click(f.chipMap.get("话题甲"));
  assert.equal(f.bar.classList.contains("has-filter"), true);
  assert.equal(f.row1.classList.contains("pt-hide"), false);
  assert.equal(f.row2.classList.contains("pt-hide"), true);
  assert.match(f.bar.innerHTML, /ptx-chip-x/);
  assert.doesNotMatch(f.bar.innerHTML, /看全部/);

  f.click(f.chipMap.get("话题甲"));
  assert.equal(f.bar.classList.contains("has-filter"), false);
  assert.equal(f.row1.classList.contains("pt-hide"), false);
  assert.equal(f.row2.classList.contains("pt-hide"), false);
  assert.doesNotMatch(f.bar.innerHTML, /ptx-chip-x/);

  // Path 2: open panel, click pending row -> filters topic, jumps to decision card and focuses option.
  f.click(f.toggleEl);
  assert.match(f.bar.innerHTML, /<span class="tp-st wait"><span class="dot blocked"><\/span>等你<\/span>/);
  f.click(f.panelRows.get("话题甲"));
  await Promise.resolve();
  assert.equal(f.bar.classList.contains("has-filter"), true);
  assert.equal(f.jumpedId, "e1");
  assert.equal(f.opt1.focused, true);

  // Live transition: resolving pending optimistically turns 等你 into 在做 immediately.
  f.setActivePending([]);
  f.shared.paintTopics();
  f.click(f.toggleEl);
  assert.doesNotMatch(f.bar.innerHTML, /<span class="tp-st wait">/);
  assert.match(f.bar.innerHTML, /3 在做/);

  // Path 3: click top "全部对话" return row clears filter.
  assert.match(f.bar.innerHTML, /pt-row-all[\s\S]*全部对话/);
  f.click(f.panelAllEl);
  assert.equal(f.bar.classList.contains("has-filter"), false);
  assert.doesNotMatch(f.bar.innerHTML, /ptx-bar-panel/);

  // Out-of-window topic opens in the reader drawer and closes pending list.
  f.shared.pendingOpen = true;
  f.click(f.chipMap.get("远端话题"));
  assert.equal(f.openedTopic, "远端话题");
  assert.equal(f.shared.pendingOpen, false);
});

test("topic bar runtime: panel toggle and wash toggle preserve scrollLeft even when active chip is scrolled off-screen", () => {
  const f = barRuntimeFixture();
  // Select first chip (at 0..80), then scroll all the way to the right (scrollLeft=280, chip 1 is off-screen at -280..-200).
  f.click(f.chipMap.get("话题甲"));
  f.chips.scrollLeft = 280;
  f.chips.fireScroll();
  assert.equal(f.chips.classList.contains("at-end"), true);

  // Opening/closing topic panel must NOT snap scrollLeft back to 0.
  f.click(f.toggleEl);
  assert.equal(f.chips.scrollLeft, 280);
  assert.equal(f.chips.classList.contains("at-end"), true);
  f.click(f.toggleEl);
  assert.equal(f.chips.scrollLeft, 280);
  assert.equal(f.chips.classList.contains("at-end"), true);

  // Toggling topic washes must NOT snap scrollLeft back to 0.
  f.click(f.eyeEl);
  assert.equal(f.chips.scrollLeft, 280);
  assert.equal(f.chips.classList.contains("at-end"), true);
  f.click(f.eyeEl);
  assert.equal(f.chips.scrollLeft, 280);
  assert.equal(f.chips.classList.contains("at-end"), true);
});

test("topic bar runtime: keyboard exit from panel or note focuses visible original chip, falls back to toggle when off-screen, and preserves scrollLeft", () => {
  const f = barRuntimeFixture();
  // 1. Default scrollLeft=0: select 话题甲 (fully visible at 0..80), open panel, keyboard Enter on top "全部对话" -> returns focus to visible 话题甲.
  f.click(f.chipMap.get("话题甲"));
  f.click(f.toggleEl);
  f.setActive(f.panelAllEl, true);
  f.click(f.panelAllEl);
  assert.equal(f.chips.scrollLeft, 0);
  assert.equal(f.activeEl, f.chipMap.get("话题甲"), "keyboard exit from panel top row must focus original chip when fully visible");

  // 2. Scroll right so 话题乙 (slot 1: 260..340) is visible (at 60..140); keyboard Enter promotes it to slot 0, resets scrollLeft to 0, and keeps focus on 话题乙.
  f.chips.scrollLeft = 200;
  f.chips.fireScroll();
  const chipB = f.chipMap.get("话题乙");
  f.setActive(chipB, true);
  f.click(chipB);
  assert.equal(f.chips.scrollLeft, 0, "selecting a scrolled-right topic must scroll bar back to reveal leftmost selected chip");
  assert.equal([...f.chipMap.keys()][0], "话题乙");
  assert.equal(f.activeEl, f.chipMap.get("话题乙"), "keyboard focus must follow selected chip to leftmost position");

  // Scroll right to 200 so 话题乙's original slot (260..340) will be visible on exit, then clear via panel top "全部对话".
  f.chips.scrollLeft = 200;
  f.chips.fireScroll();
  f.click(f.toggleEl);
  f.setActive(f.panelAllEl, true);
  f.click(f.panelAllEl);
  assert.equal(f.chips.scrollLeft, 200);
  assert.equal([...f.chipMap.keys()][1], "话题乙");
  assert.equal(f.activeEl, f.chipMap.get("话题乙"), "keyboard exit from panel top row must focus scrolled-right visible original chip");

  // 3. Select 话题甲, scroll right so 话题甲 is off-screen (-280..-200), keyboard Enter on panel top "全部对话" -> falls back to fixed-visible toggle.
  f.click(f.chipMap.get("话题甲"));
  f.chips.scrollLeft = 280;
  f.chips.fireScroll();
  f.click(f.toggleEl);
  f.setActive(f.panelAllEl, true);
  f.click(f.panelAllEl);
  assert.equal(f.chips.scrollLeft, 280);
  assert.equal(f.activeEl, f.toggleEl, "panel top row exit must fall back to toggle when original chip is off-screen");

  // 4. Partially clipped original chip (scrollLeft=20 -> 话题甲 at -20..60) -> falls back to toggle.
  f.click(f.chipMap.get("话题甲"));
  f.chips.scrollLeft = 20;
  f.chips.fireScroll();
  f.click(f.toggleEl);
  f.setActive(f.panelAllEl, true);
  f.click(f.panelAllEl);
  assert.equal(f.chips.scrollLeft, 20);
  assert.equal(f.activeEl, f.toggleEl, "panel top row exit must fall back to toggle when original chip is clipped");

  // Resize when chips fit without overflow toggles .at-end on.
  f.chips.scrollLeft = 0;
  f.chips.scrollWidth = 220;
  f.chips.clientWidth = 240;
  f.resize();
  assert.equal(f.chips.classList.contains("at-end"), true);
});

test("topic bar runtime: double-click and rapid clicks after chip shift never trigger the newly shifted-in chip", () => {
  const f = barRuntimeFixture();
  // Click 话题乙 at slot 1 (x=290, y=22): it promotes to slot 0 and 话题甲 shifts into slot 1.
  f.click(f.chipMap.get("话题乙"), { detail: 1, clientX: 290, clientY: 22 });
  assert.equal(f.shared.topicFilter, "话题乙");
  assert.deepEqual([...f.chipMap.keys()].slice(0, 2), ["话题乙", "话题甲"]);

  // Immediate 2nd click at same pointer spot hits 话题甲 (shifted into slot 1) -> must be ignored.
  const ev2 = f.click(f.chipMap.get("话题甲"), { detail: 2, clientX: 292, clientY: 23 });
  assert.equal(ev2.defaultPrevented, true);
  assert.equal(f.shared.topicFilter, "话题乙");

  // Moving >8px onto another chip (even just 12px away, adjacent chip) succeeds immediately.
  f.click(f.chipMap.get("话题甲"), { detail: 1, clientX: 304, clientY: 22 });
  assert.equal(f.shared.topicFilter, "话题甲");

  // Select 话题乙 again, then double-click 话题乙 at slot 0 (x=40) to clear: 话题甲 slides into slot 0 and must not be triggered by click 2.
  f.click(f.chipMap.get("话题乙"), { detail: 1, clientX: 290, clientY: 22 });
  assert.equal(f.shared.topicFilter, "话题乙");
  f.click(f.chipMap.get("话题乙"), { detail: 1, clientX: 40, clientY: 22 });
  assert.equal(f.shared.topicFilter, "");
  const evClear2 = f.click(f.chipMap.get("话题甲"), { detail: 2, clientX: 42, clientY: 22 });
  assert.equal(evClear2.defaultPrevented, true);
  assert.equal(f.shared.topicFilter, "");

  // When a scrolled chip shifts left and its new box still overlaps the tap point, rapid second tap in place on chip body is blocked,
  // while explicitly clicking .ptx-chip-x (×) always passes through.
  const f2 = barRuntimeFixture();
  f2.chips.scrollLeft = 220;
  f2.chips.fireScroll();
  f2.click(f2.chipMap.get("话题乙"), { detail: 1, clientX: 65, clientY: 22 });
  assert.equal(f2.shared.topicFilter, "话题乙");
  const evOverlap2 = f2.click(f2.chipMap.get("话题乙"), { detail: 1, clientX: 66, clientY: 22 });
  assert.equal(evOverlap2.defaultPrevented, true);
  assert.equal(f2.shared.topicFilter, "话题乙");
  const evX = f2.click(f2.chipMap.get("话题乙")._xSpan, { detail: 1, clientX: 66, clientY: 22 });
  assert.equal(evX.defaultPrevented, false);
  assert.equal(f2.shared.topicFilter, "");
});

test("topic bar CSS: matches target tokens, restores droplet fill, caps panel height at 300px, and enforces 44x44px touch targets", () => {
  const css = readWeb("app-topics.css");
  assert.doesNotMatch(css, /\.ptx-all\b/);
  assert.match(css, /\.ptx-eye:not\(\.off\) \.ico path\s*\{[^}]*fill:\s*color-mix\(in srgb,\s*currentColor 18%,\s*transparent\)/, "active droplet icon keeps subtle tint fill");
  assert.match(css, /\.ptx-bar-sh\s*\{[^}]*display:\s*flex/);
  assert.match(css, /\.ptx-bar-tally \.wait\s*\{[^}]*color:\s*var\(--attn\)/);
  assert.match(css, /\.pt-row-title\s*\{[^}]*white-space:\s*nowrap;[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis/);
  assert.match(css, /\.pt-row-tail\s*\{[^}]*display:\s*inline-flex/);
  assert.match(css, /\.pt-row-time\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);
  assert.match(css, /\.ptx-bar-panel\s*\{[^}]*margin-bottom:\s*8px;[^}]*max-height:\s*min\(300px,\s*calc\(var\(--vh,\s*100vh\) \* \.46\)(?:,\s*var\(--composer-overlay-max,\s*46vh\))?\)/);
  assert.match(css, /@media \(max-width:\s*760px\)[\s\S]*?\.ptx-bar-panel\s*\{\s*max-height:\s*min\(334px,\s*calc\(var\(--vh,\s*100dvh\) \* \.42\),\s*var\(--composer-overlay-max,\s*42vh\)\)/);
  assert.doesNotMatch(css, /\.ptx-bar-panel\s*\{[^}]*position:\s*absolute/, "expanded panel stays in normal document flow");
  assert.match(css, /\.ptx-bar-note-acts\s*\{[^}]*gap:\s*6px/, "the read-in-panel and close buttons keep a 6px gap");
  assert.match(css, /\.ptx-bar-row\.has-filter \.ptx-chip:not\(\.on\) \.ptx-pill\s*\{[^}]*--topic-pill-bg-dim[^}]*color:\s*var\(--t-meta\)/);
  assert.match(css, /\.ptx-chip\.on \.ptx-pill\s*\{[^}]*padding-right:\s*8px[^}]*--topic-pill-bg-on[^}]*1\.5px/);
  assert.match(css, /\.ptx-chip\.is-done \.ptx-pill\s*\{[^}]*border:\s*var\(--bw\) dashed[^}]*--topic-pill-border[^}]*box-shadow:\s*none/);
  assert.match(css, /\.ptx-chip\.is-done\.on \.ptx-pill\s*\{[^}]*--topic-pill-border-on[^}]*box-shadow:\s*none/);
  assert.match(css, /\.ptx-bar-row\.has-filter \.ptx-chip\.is-done:not\(\.on\):hover \.ptx-pill\s*\{[^}]*--topic-pill-border[^}]*box-shadow:\s*none/);
  assert.match(css, /@media \(min-width:\s*761px\) and \(pointer:\s*fine\)\s*\{[\s\S]*?\.ptx-bar-row\.done-only, \.ptx-bar-row\.done-only \.ptx-chips\s*\{\s*min-height:\s*var\(--btn-h\)/);
  assert.match(css, /\.ptx-bar-row\.done-only :is\(\.ptx-chip, \.ptx-eye, \.ptx-more\)\s*\{\s*min-height:\s*var\(--btn-h\);\s*min-width:\s*var\(--btn-h\)/);
  assert.match(css, /\.ptx-chip-x\s*\{[^}]*width:\s*15px[^}]*height:\s*15px[^}]*border-radius:\s*50%/);
  assert.match(css, /\.ptx-chips\.at-end\s*\{[^}]*mask-image:\s*none/);
  assert.match(css, /\.ptx-chip, \.ptx-eye, \.ptx-more\s*\{[^}]*min-height:\s*44px;\s*min-width:\s*44px/);
  assert.doesNotMatch(css, /inset:\s*-8px 0/, "touch targets must not rely on overlapping negative-margin ::after hacks");
});
