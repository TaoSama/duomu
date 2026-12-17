// Regression tests for authoritative done_at, out-of-window pending decision jumps,
// multi-pending optimistic resolution, and topic reader focus management.
// node --test scripts/test/topic-expand-behavior.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function loadTopics() {
  const ctx = { window: {}, globalThis: null, TextEncoder, AbortController, AbortSignal, URLSearchParams };
  ctx.globalThis = ctx;
  for (const f of ["icons.js", "time.js", "topics.js"]) vm.runInNewContext(readWeb(f), ctx);
  return ctx.window.duomuTopics;
}

test("done row renders only authoritative done_at and ignores later chat activity", () => {
  const T = loadTopics();
  const baseViews = [
    { name: "已结束任务", state: "done", count: 2, last_chat_at: "2026-12-08T01:01:00Z", done_at: "2026-12-08T02:01:00Z" },
    { name: "纯聊话题", state: "done", count: 2, last_chat_at: "2026-12-08T03:01:00Z" },
  ];
  const afterChatViews = [
    { name: "已结束任务", state: "done", count: 3, last_chat_at: "2026-12-08T04:47:00Z", done_at: "2026-12-08T02:01:00Z" },
    { name: "纯聊话题", state: "done", count: 3, last_chat_at: "2026-12-08T04:47:00Z" },
  ];
  const entries = [
    { id: "e9", role: "user", topic: "已结束任务", text: "补充一句", at: "2026-12-08T04:47:00Z" },
    { id: "e10", role: "user", topic: "纯聊话题", text: "普通消息", at: "2026-12-08T04:47:00Z" },
  ];
  const h1 = T.barHTML(T.buildTopics(baseViews, []), { open: true, formatTime: (s) => s.slice(11, 16) }, esc);
  const h2 = T.barHTML(T.buildTopics(afterChatViews, entries), { open: true, formatTime: (s) => s.slice(11, 16) }, esc);
  assert.match(h1, /data-pt-open="已结束任务"[\s\S]*datetime="2026-12-08T02:01:00Z">02:01<\/time>/);
  assert.match(h2, /data-pt-open="已结束任务"[\s\S]*datetime="2026-12-08T02:01:00Z">02:01<\/time>/);
  const chatOnlyRow = h2.match(/<button type="button" class="pt-row" data-pt-open="纯聊话题"[\s\S]*?<\/button>/)?.[0] || "";
  assert.ok(chatOnlyRow);
  assert.doesNotMatch(chatOnlyRow, /<time|pt-row-tail/);
});

test("multi-pending topic stays pending on partial resolve and transitions to doing once all resolve", () => {
  const T = loadTopics();
  const views = [
    { name: "双决策", state: "pending", count: 2, pending_id: "e2", pending_ids: ["e1", "e2"], last_chat_at: "2026-12-08T10:00:00Z" },
  ];
  const serverPending = [{ id: "e1" }, { id: "e2" }];
  // Resolving e2 leaves e1 active: topic must stay pending pointing at e1.
  const partial = T.buildTopics(views, [], { pending: serverPending, activePending: [{ id: "e1" }] }).get("双决策");
  assert.equal(partial.state, "pending");
  assert.equal(partial.pendingId, "e1");
  assert.deepEqual([...partial.pendingIds], ["e1"]);

  // Resolving both e1 and e2 transitions optimistically to doing.
  const resolved = T.buildTopics(views, [], { pending: serverPending, activePending: [] }).get("双决策");
  assert.equal(resolved.state, "doing");
  assert.equal(resolved.pendingId, "");
  assert.deepEqual([...resolved.pendingIds], []);
});

test("out-of-window pending row jumps to historical decision instead of opening reader, and reader manages focus", async () => {
  const T = loadTopics();
  const listeners = new Map();
  let activeEl = null, openedTopic = "";

  class El {
    constructor(tag = "div") {
      this.tagName = tag.toUpperCase();
      this.id = ""; this.dataset = {}; this.attrs = new Map(); this.children = []; this.parentElement = null;
      this.hidden = false; this.scrollTop = 0; this.scrollHeight = 300; this.clientHeight = 300;
      this.offsetTop = 0; this.offsetHeight = 50; this._html = ""; this.focused = false;
      this._cls = new Set();
      this.classList = {
        add: (...cs) => cs.forEach((c) => c && this._cls.add(c)),
        remove: (...cs) => cs.forEach((c) => this._cls.delete(c)),
        toggle: (c, f) => { const on = f === undefined ? !this._cls.has(c) : !!f; on ? this._cls.add(c) : this._cls.delete(c); return on; },
        contains: (c) => this._cls.has(c),
      };
      this.style = { setProperty() {}, getPropertyValue: () => "" };
    }
    set className(v) { this._cls = new Set(String(v || "").split(/\s+/).filter(Boolean)); }
    get className() { return [...this._cls].join(" "); }
    get isConnected() { for (let c = this; c; c = c.parentElement) if (c === body) return true; return false; }
    get offsetParent() { return this.isConnected && !this.hidden && !this._cls.has("pt-hide") ? (this.parentElement || body) : null; }
    get previousElementSibling() { const p = this.parentElement, i = p ? p.children.indexOf(this) : -1; return i > 0 ? p.children[i - 1] : null; }
    set innerHTML(v) { this._html = String(v); if (this.id === "ptx-bar") syncBar(this); }
    get innerHTML() { return this._html; }
    setAttribute(k, v) { this.attrs.set(k, String(v)); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    hasAttribute(k) { return this.attrs.has(k); }
    removeAttribute(k) { if (k === "data-pt-topic") delete this.dataset.ptTopic; this.attrs.delete(k); }
    append(...ns) { for (const n of ns) { if (n.parentElement) n.remove(); n.parentElement = this; this.children.push(n); } }
    insertBefore(n, r) { if (n.parentElement) n.remove(); n.parentElement = this; const i = r ? this.children.indexOf(r) : -1; if (i >= 0) this.children.splice(i, 0, n); else this.children.push(n); }
    before(n) { this.parentElement?.insertBefore(n, this); }
    remove() { const p = this.parentElement; if (!p) return; const i = p.children.indexOf(this); if (i >= 0) p.children.splice(i, 1); this.parentElement = null; }
    replaceChildren(...ns) { for (const c of [...this.children]) c.remove(); this.append(...ns); }
    contains(n) { for (let c = n; c; c = c.parentElement) if (c === this) return true; return false; }
    getBoundingClientRect() { return { top: 0, left: 0, bottom: 40, right: 300, width: 300, height: 40 }; }
    focus() { this.focused = true; activeEl = this; }
    addEventListener() {}
    matches(s) {
      if (s === "#ptx-bar") return this.id === "ptx-bar";
      if (s === ".ptx-bar-panel") return this._cls.has("ptx-bar-panel");
      if (/^\[data-[a-z-]+\]$/.test(s)) return this.attrs.has(s.slice(1, -1));
      return false;
    }
    closest(s) { for (let c = this; c; c = c.parentElement) if (c.matches(s)) return c; return null; }
    querySelector(s) { return this._q?.(s) || null; }
    querySelectorAll(s) { return this._qa?.(s) || []; }
  }

  let toggleBtn = null, noteOpenBtn = null, panelRows = new Map();
  function syncBar(barEl) {
    barEl.children = [];
    toggleBtn = new El("button"); toggleBtn.setAttribute("data-ptx-bar-toggle", "");
    noteOpenBtn = null; panelRows = new Map();
    if (barEl._html.includes("ptx-bar-panel")) {
      const p = new El("div"); p.className = "ptx-bar-panel";
      for (const m of barEl._html.matchAll(/<button type="button" class="(pt-row[^"]*)" data-ptx-filter="([^"]+)"/g)) {
        const b = new El("button"); b.className = m[1]; b.setAttribute("data-ptx-filter", m[2]); b.dataset.ptxFilter = m[2];
        p.append(b); panelRows.set(m[2], b);
      }
      barEl.append(p);
    }
    const openMatch = /class="pt-link" data-pt-open="([^"]+)"/.exec(barEl._html);
    if (openMatch) {
      noteOpenBtn = new El("button"); noteOpenBtn.setAttribute("data-pt-open", openMatch[1]); noteOpenBtn.dataset.ptOpen = openMatch[1];
      barEl.append(noteOpenBtn);
    }
    barEl.append(toggleBtn);
    barEl._q = (s) => s === "[data-ptx-bar-toggle]" ? toggleBtn : null;
  }

  const body = new El("body"), appEl = new El("div"), vDuomu = new El("section"), viewer = new El("div"), thread = new El("div");
  const composer = new El("form"), pendingWrap = new El("div"), runView = new El("aside"), runThread = new El("div");
  const runBody = new El("div"), runTitle = new El("div"), runComposer = new El("form"), taskPanel = new El("div");
  const runCloseBtn = new El("button"); runCloseBtn.setAttribute("data-run-close", "");
  appEl.id = "app"; vDuomu.id = "v-duomu"; thread.id = "super-thread"; pendingWrap.id = "pending-wrap";
  runView.id = "run-view"; runView.hidden = true; taskPanel.hidden = true;
  runView.append(runCloseBtn);
  runView._q = (s) => s === "[data-run-close]" ? runCloseBtn : null;
  runView._qa = (s) => s === "[data-run-close]" ? [runCloseBtn] : [];
  viewer.append(thread); composer.append(pendingWrap); vDuomu.append(viewer, composer);
  body.append(appEl, vDuomu, runView, taskPanel);

  const byId = {
    "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap, "#run-view": runView,
    "#run-thread": runThread, "#run-body": runBody, "#run-title": runTitle, "#run-composer": runComposer,
    "#app": appEl, "#task-panel": taskPanel,
  };
  let jumpedIds = [], histLoadedOpt = null, lenderCb = null;
  const doc = {
    body, get activeElement() { return activeEl; },
    createElement: (tag) => new El(tag),
    querySelector: (sel) => {
      const m = /data-id="([^"]+)"/.exec(sel);
      if (!m) return null;
      if (sel.includes("#run-thread")) return runThread.children.find((c) => c.dataset.id === m[1]) || null;
      return thread.children.find((c) => c.dataset.id === m[1]) || null;
    },
    addEventListener(type, fn, cap = false) {
      const k = `${type}:${!!cap}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };
  let activePendingList = [{ id: "e-old-1", summary: "窗外旧决策1" }, { id: "e-old-2", summary: "窗外旧决策2" }];
  let foldTarget = "", runOpt = null;
  const readerLender = {
    yieldRun() {},
    setWidth() {},
    isBorrowed: () => false,
    stepReader(reader) { win.history.state = { reader }; },
  };
  const shared = {
    ...withMainChatStubs(),
    $: (s) => byId[s] || null,
    $$: (s) => s === "#super-thread > [data-pt-topic]" ? thread.children.filter((c) => c.dataset.ptTopic)
      : s === ":scope > .pt-seg" ? thread.children.filter((c) => c.classList.contains("pt-seg")) : [],
    esc, view: "collie", AT_BOTTOM_PX: 40, navCur: 1, runOpen: null, pendingOpen: false,
    taskPanel, taskDock: { pinned: false }, hdrStatus: { openId: "" }, composing: () => false,
    store: { get: (_, d) => d, set() {} }, roomFor: () => true, closeFilePane() {}, toggleTaskPanel() {},
    lendRunPane: (cb) => { lenderCb = cb; return readerLender; },
    activePending: () => activePendingList,
    renderPendingBar() {}, renderTaskPanel() {}, markProgrammaticScroll() {},
    jumpToEntry: async (id) => {
      jumpedIds.push(id);
      if (id === foldTarget) {
        // Simulate jumpToEntry opening a folded reply run into #run-thread instead of #super-thread.
        shared.runOpen = { root: "e-root", anchor: id };
        runView.hidden = false;
        const runMsg = new El("div"); runMsg.dataset.id = id;
        runOpt = new El("button");
        runMsg._q = (sel) => sel.includes(".reply-opt") ? runOpt : null;
        runThread.replaceChildren(runMsg);
        return;
      }
      const row = new El("div"); row.dataset.id = id;
      row.dataset.ptTopic = "窗外待拍板";
      histLoadedOpt = new El("button");
      row._q = (sel) => sel.includes(".reply-opt") ? histLoadedOpt : null;
      shared.sup.entries.unshift({ id, role: "collie", topic: "窗外待拍板", text: "请拍板", at: "2026-12-08T01:00:00Z" });
      thread.replaceChildren(row, ...thread.children);
      shared.paintTopics();
    },
    sup: {
      pending: [{ id: "e-old-1", summary: "窗外旧决策1" }, { id: "e-old-2", summary: "窗外旧决策2" }],
      topics: [
        { name: "窗外待拍板", state: "pending", count: 2, pending_id: "e-old-2", pending_ids: ["e-old-1", "e-old-2"], last_chat_at: "2026-12-08T01:00:00Z" },
        { name: "当前话题", state: "doing", count: 1, last_chat_at: "2026-12-08T10:00:00Z" },
      ],
      entries: [{ id: "e-cur", role: "collie", topic: "当前话题", text: "最新", at: "2026-12-08T10:00:00Z" }],
    },
    drawn: null,
    api: async (url) => { const m = /name=([^&]+)/.exec(url); if (m) openedTopic = decodeURIComponent(m[1]); return { files: [], entries: [] }; },
  };

  const mods = [];
  const win = {
    duomuTopics: T, duomuIcons: { svg: () => "" },
    duomuRichText: { replaceThread(el, html) { el.innerHTML = html; } },
    duomuApp: { register: (fn) => { mods.push(fn); } },
    document: doc, history: { state: {}, replaceState(st) { this.state = st; }, back() {} },
    getComputedStyle: () => ({ paddingLeft: "16px", paddingRight: "16px" }),
    requestAnimationFrame: (fn) => { fn(); return 1; }, cancelAnimationFrame() {}, setTimeout, clearTimeout, AbortSignal,
  };
  win.window = win;
  vm.runInNewContext(readWeb("app-topics.js"), win);
  vm.runInNewContext(readWeb("app-topic-reader.js"), win);
  const gens = mods.map((fn) => fn(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  const curRow = new El("div"); curRow.dataset.id = "e-cur";
  thread.replaceChildren(curRow);
  shared.paintTopics();

  const click = (target) => {
    const ev = { target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} };
    for (const fn of listeners.get("click:true") || []) fn(ev);
    for (const fn of listeners.get("click:false") || []) fn(ev);
  };

  // 1. Expand topic panel and click out-of-window pending topic row -> jumps to e-old-2 (not reader).
  click(toggleBtn);
  click(panelRows.get("窗外待拍板"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(openedTopic, "", "out-of-window pending row must NOT open topic reader");
  assert.deepEqual(jumpedIds, ["e-old-2"], "out-of-window pending row must jump to its latest pending_id");
  assert.equal(histLoadedOpt?.focused, true, "loaded historical decision option must receive focus");
  assert.equal(curRow.classList.contains("pt-hide"), true, "other topics are filtered out");

  // 2. Resolve e-old-2 while topic stays selected; clicking the SAME already-selected pending row in panel
  // must jump directly to remaining e-old-1 (folded inside #run-thread) instead of clearing filter!
  activePendingList = [{ id: "e-old-1", summary: "窗外旧决策1" }];
  foldTarget = "e-old-1";
  shared.paintTopics();
  click(toggleBtn);
  click(panelRows.get("窗外待拍板"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(openedTopic, "", "remaining pending jump must NOT open topic reader");
  assert.deepEqual(jumpedIds, ["e-old-2", "e-old-1"], "re-clicking selected pending row must jump to remaining pending decision");
  assert.equal(runOpt?.focused, true, "decision option inside folded #run-thread must receive focus");
  shared.runOpen = null; runView.hidden = true;

  // 3. Open reader from note bar's "在面板里读" -> focus moves into reader close button, then restores on close.
  noteOpenBtn.focus();
  assert.equal(activeEl, noteOpenBtn);
  click(noteOpenBtn);
  assert.equal(openedTopic, "窗外待拍板");
  assert.equal(activeEl, runCloseBtn, "opening reader must move focus to close button");
  lenderCb.close(false);
  assert.equal(activeEl, noteOpenBtn, "closing reader must restore focus to triggering link");
});
