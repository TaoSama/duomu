// Runtime DOM tests for app-topics.js & app-reply-thread.js:
// wash layer stability, short-thread row resize alignment, clamping, outside-click,
// and layered Escape priority (topic list vs topic reader, IME composing, dialog).
// node --test scripts/test/topics-ui.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

const pureCtx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "topics.js"]) vm.runInNewContext(readWeb(file), pureCtx);
const T = pureCtx.window.duomuTopics;
// With duomuTime present, buildTopics' worker busy/busy_since branch becomes active.
const timedCtx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "time.js", "topics.js"]) vm.runInNewContext(readWeb(file), timedCtx);

function topicsRuntimeFixture({ paddingLeft = 90, paddingRight = 90, boxWidth = 800, boxHeight = 900, withReplyThread = false, withTime = false, liveWorkerStatus = null } = {}) {
  const stats = { washCreated: 0, washRemoved: 0, washStyleSet: 0 };
  const listeners = new Map(), roInstances = [], moInstances = [], mqListeners = [];
  let openDialog = null, narrowReader = false;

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
      this.hidden = false; this.offsetTop = 0; this.offsetLeft = 0; this.offsetHeight = 60;
      this.clientWidth = boxWidth; this.clientHeight = 500; this.scrollHeight = boxHeight; this.scrollTop = 0;
      this._rect = { top: 0, left: 0, bottom: 60, right: boxWidth, width: boxWidth, height: 60 };
      this._innerHTML = ""; this.classList = makeClassList(this); this.focused = false;
      this.style = { _p: new Map(), setProperty(k, v) { this._p.set(k, String(v)); }, getPropertyValue(k) { return this._p.get(k) || ""; } };
    }
    set className(v) {
      this.classList = makeClassList(this);
      for (const c of String(v || "").split(/\s+/).filter(Boolean)) this.classList.add(c);
      if (this.classList.contains("pt-wash")) stats.washCreated++;
    }
    get className() { return this._cls || ""; }
    get isConnected() { for (let c = this; c; c = c.parentElement) if (c === root) return true; return false; }
    get offsetParent() {
      if (!this.isConnected) return null;
      for (let c = this; c; c = c.parentElement) if (c.hidden || c.classList.contains("pt-hide")) return null;
      return this.parentElement || root;
    }
    get previousElementSibling() { const p = this.parentElement, i = p ? p.children.indexOf(this) : -1; return i > 0 ? p.children[i - 1] : null; }
    set innerHTML(v) { this._innerHTML = String(v); }
    get innerHTML() { return this._innerHTML; }
    setAttribute(k, v) { if (k === "style" && this.classList.contains("pt-wash")) stats.washStyleSet++; this.attrs.set(k, String(v)); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    hasAttribute(k) { return this.attrs.has(k); }
    removeAttribute(k) { if (k === "data-pt-topic") delete this.dataset.ptTopic; this.attrs.delete(k); }
    append(...nodes) { for (const n of nodes) { if (n.parentElement) n.remove(); n.parentElement = this; this.children.push(n); } }
    insertBefore(node, ref) {
      if (node.parentElement) node.remove();
      node.parentElement = this;
      const i = ref ? this.children.indexOf(ref) : -1;
      if (i >= 0) this.children.splice(i, 0, node); else this.children.push(node);
    }
    before(node) { this.parentElement?.insertBefore(node, this); }
    remove() {
      const p = this.parentElement;
      if (!p) return;
      const i = p.children.indexOf(this);
      if (i >= 0) p.children.splice(i, 1);
      this.parentElement = null;
      if (this.classList.contains("pt-wash")) stats.washRemoved++;
    }
    replaceChildren(...nodes) { for (const c of [...this.children]) c.remove(); this.append(...nodes); }
    getBoundingClientRect() { return this._rect; }
    focus() { this.focused = true; }
    addEventListener() {}
    matches(sel) {
      return sel === "#ptx-bar" ? this.id === "ptx-bar"
        : /^\[data-(ptx-bar-toggle|ptx-eye|ptx-filter|pt-open)\]$/.test(sel) ? this.attrs.has(sel.slice(1, -1)) : false;
    }
    closest(sel) { for (let c = this; c; c = c.parentElement) if (c.matches(sel)) return c; return null; }
    querySelector(sel) {
      if (sel === "[data-ptx-bar-toggle]") return toggleBtn;
      if (sel === ".msg-acts") return this.children.find((c) => c.classList.contains("msg-acts")) || null;
      return null;
    }
    querySelectorAll() { return []; }
  }

  class FakeResizeObserver {
    constructor(cb) { this.cb = cb; this.targets = new Set(); this.disconnects = 0; roInstances.push(this); }
    observe(el) { this.targets.add(el); }
    unobserve(el) { this.targets.delete(el); }
    disconnect() { this.disconnects++; this.targets.clear(); }
    trigger(el) { if (!el || this.targets.has(el)) this.cb(el ? [{ target: el }] : []); }
  }
  class FakeMutationObserver {
    constructor(cb) { this.cb = cb; this.target = null; moInstances.push(this); }
    observe(el) { this.target = el; }
    disconnect() { this.target = null; }
    trigger() { if (this.target) this.cb([]); }
  }

  const root = new El("body"), appEl = new El("div"), vDuomu = new El("section"), viewer = new El("div"), thread = new El("div");
  const composer = new El("form"), pendingWrap = new El("div"), runView = new El("aside"), runThread = new El("div");
  const runBody = new El("div"), runTitle = new El("div"), runComposer = new El("form"), runInput = new El("textarea");
  const runGrip = new El("div"), taskPanel = new El("div"), blankOutside = new El("div");
  appEl.id = "app"; vDuomu.id = "v-duomu"; viewer.className = "viewer chatbg"; thread.id = "super-thread";
  thread.offsetHeight = boxHeight; thread.clientWidth = boxWidth;
  pendingWrap.id = "pending-wrap"; runView.id = "run-view"; runView.hidden = true; taskPanel.hidden = true;
  viewer.append(thread); composer.append(pendingWrap); vDuomu.append(viewer, composer);
  root.append(appEl, vDuomu, runView, taskPanel, blankOutside);

  const toggleBtn = new El("button"), eyeBtn = new El("button"), panelInner = new El("div");
  toggleBtn.setAttribute("data-ptx-bar-toggle", ""); eyeBtn.setAttribute("data-ptx-eye", ""); panelInner.className = "ptx-bar-panel";

  const idMap = {
    "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap, "#run-view": runView, "#run-thread": runThread,
    "#run-body": runBody, "#run-title": runTitle, "#run-composer": runComposer, "#run-input": runInput,
    "#run-grip": runGrip, "#app": appEl, "#task-panel": taskPanel,
  };
  const allSel = (s, el) => {
    const sc = el || root;
    if (s === ":scope > .pt-seg") return sc.children.filter((c) => c.classList.contains("pt-seg"));
    if (s.includes("[data-pt-topic]")) return sc.children.filter((c) => c.dataset.ptTopic || c.getAttribute("data-pt-end") !== null || c.classList.contains("pt-hide"));
    if (s === "#super-thread > [data-pt-topic]") return thread.children.filter((c) => c.dataset.ptTopic);
    return [];
  };

  const doc = {
    body: root,
    createElement: (tag) => new El(tag),
    querySelector: (s) => {
      if (s.includes("dialog[open]") && openDialog) return openDialog;
      if (s.includes(".ptx-bar-panel")) {
        const b = composer.children.find((c) => c.id === "ptx-bar");
        if (b && !b.hidden && b.innerHTML.includes("ptx-bar-panel")) return panelInner;
      }
      return null;
    },
    addEventListener(type, fn, capture = false) {
      const k = `${type}:${!!capture}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };

  const shared = {

    ...withMainChatStubs(),
    $: (s) => idMap[s] || null, $$: allSel, esc, view: "collie", AT_BOTTOM_PX: 40, navCur: 1,
    runOpen: null, pendingOpen: false, taskPanel, taskDock: { pinned: false }, hdrStatus: { openId: "" },
    composing: (e) => !!(e.isComposing || e.keyCode === 229),
    store: { get: (_, d) => d, set() {} },
    roomFor: () => true, closeFilePane() {}, toggleTaskPanel() {}, setBesideW() {}, dragGrip() {}, bindComposer() {},
    createRenderer: () => () => "",
    layerStep(st) { win.history.state = st; },
    sup: {
      topics: [
        { name: "话题甲", color: 1, state: "doing", count: 1, latest: "2026-12-07T10:00:00Z" },
        { name: "话题乙", color: 2, state: "pending", count: 1, latest: "2026-12-07T10:05:00Z" },
        { name: "话题丙", color: 3, state: "doing", count: 1, latest: "2026-12-07T10:08:00Z" },
      ],
      entries: [
        { id: "e1", role: "collie", topic: "话题甲", text: "一", at: "2026-12-07T10:00:00Z" },
        { id: "e2", role: "event", text: "间隔", at: "2026-12-07T10:02:00Z" },
        { id: "e3", role: "collie", topic: "话题乙", text: "二", at: "2026-12-07T10:05:00Z" },
        { id: "e4", role: "collie", topic: "话题丙", text: "三", at: "2026-12-07T10:08:00Z" },
      ],
    },
    drawn: null, api: async () => ({ files: [], entries: [] }), renderTaskPanel() {}, markProgrammaticScroll() {},
  };
  if (withTime) {
    // Mirrors the production state-only channel: workerStatus reads live pane
    // state while supFreshness and the super payload never change.
    shared.supFreshness = 1;
    shared.state = { agents: [] };
    shared.sup.workers = [
      { name: "w1", pane_id: "p1", topic: "话题甲", status: "done", ended: false, busy_since: "2026-12-09T08:00:00Z" },
    ];
    shared.workerStatus = (w) => (liveWorkerStatus?.has(w.name) ? liveWorkerStatus.get(w.name) : w.status);
  }

  const modules = [];
  const win = {
    duomuTopics: withTime ? timedCtx.window.duomuTopics : T, duomuIcons: pureCtx.window.duomuIcons,
    duomuRichText: { replaceThread(el, html) { el.innerHTML = html; } },
    duomuApp: { register: (fn) => { modules.push(fn); } },
    ResizeObserver: FakeResizeObserver, MutationObserver: FakeMutationObserver, document: doc,
    matchMedia: (q) => ({
      media: q,
      get matches() { return q === "(max-width: 1000px)" && narrowReader; },
      addEventListener(type, fn) { if (type === "change") mqListeners.push(fn); },
    }),
    history: {
      state: {},
      replaceState(st) { this.state = st; },
      back() { this.state = {}; if (withReplyThread && shared.syncRun) shared.syncRun(this.state); },
    },
    getComputedStyle: () => ({ paddingLeft: `${paddingLeft}px`, paddingRight: `${paddingRight}px` }),
    requestAnimationFrame: (fn) => { fn(); return 1; }, cancelAnimationFrame() {}, setTimeout, clearTimeout, AbortSignal,
  };
  win.window = win;
  if (withTime) win.duomuTime = timedCtx.window.duomuTime;

  if (withReplyThread) vm.runInNewContext(readWeb("app-reply-thread.js"), win);
  else shared.lendRunPane = () => ({ yieldRun() {} });
  vm.runInNewContext(readWeb("app-topics.js"), win);
  vm.runInNewContext(readWeb("app-topic-reader.js"), win);

  const gens = modules.map((fn) => fn(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  // In the unified architecture topic header rows are produced by the main
  // renderer as ordinary keyed rows; the fixture mirrors that output here so
  // placeWashes can collect lanes straight from the rendered DOM.
  const populateThread = (rows) => {
    const topicById = new Map((shared.sup.entries || []).filter((e) => e.topic).map((e) => [e.id, e.topic]));
    const out = [];
    let prevTopic = "";
    let lastTopicEl = null;
    for (const r of rows) {
      const topic = topicById.get(r.id) || "";
      if (topic && topic !== prevTopic) {
        const seg = new El("div");
        seg.className = "pt-seg";
        seg.dataset.ptSeg = topic;
        out.push(seg);
      }
      const el = new El("div");
      el.dataset.id = r.id; el.offsetTop = r.top; el.offsetHeight = r.h;
      el._rect = { top: r.top, bottom: r.top + r.h, left: 0, right: boxWidth, width: boxWidth, height: r.h };
      if (topic) {
        el.dataset.ptTopic = topic;
        if (lastTopicEl && prevTopic && lastTopicEl.dataset.ptTopic !== topic) {
          lastTopicEl.setAttribute("data-pt-end", "");
        }
        lastTopicEl = el;
      }
      if (r.actsOverflow) {
        const acts = new El("div");
        acts.className = "msg-acts";
        acts._rect = { top: r.top + r.h + 2, bottom: r.top + r.h + r.actsOverflow, left: 0, right: boxWidth, width: boxWidth, height: 24 };
        el.append(acts);
      }
      out.push(el);
      if (topic) prevTopic = topic;
    }
    if (lastTopicEl) lastTopicEl.setAttribute("data-pt-end", "");
    thread.replaceChildren(...out);
  };
  const syncBadgePositions = () => {
    for (const c of thread.children) {
      if (!c.classList.contains("pt-seg")) continue;
      const next = thread.children[thread.children.indexOf(c) + 1];
      c.offsetTop = Math.max(0, (next?.offsetTop || 0) - 25);
      c.offsetHeight = 17;
    }
  };
  const dispatchClick = (target) => {
    const ev = { target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} };
    for (const fn of listeners.get("click:true") || []) fn(ev);
    for (const fn of listeners.get("click:false") || []) fn(ev);
  };
  const dispatchKey = (key, extra = {}) => {
    let stopped = false;
    const ev = {
      key, isComposing: false, keyCode: 0, defaultPrevented: false,
      preventDefault() { this.defaultPrevented = true; }, stopImmediatePropagation() { stopped = true; }, ...extra,
    };
    for (const fn of listeners.get("keydown:false") || []) { if (stopped) break; fn(ev); }
    return ev;
  };
  return {
    El, shared, vDuomu, viewer, thread, composer, appEl, blankOutside, toggleBtn, eyeBtn, panelInner,
    stats, roInstances, moInstances, setOpenDialog: (v) => { openDialog = v; },
    setNarrowReader: (v, fire = true) => { narrowReader = !!v; if (fire) for (const fn of mqListeners) fn({ matches: narrowReader }); },
    populateThread, syncBadgePositions, dispatchClick, dispatchKey,
  };
}

const px = (el, prop) => Number(new RegExp(`${prop}:(-?\\d+)px`).exec(el.getAttribute("style"))[1]);

test("topic washes live outside #super-thread and reuse DOM nodes with zero churn across SSE ticks", () => {
  const f = topicsRuntimeFixture();
  const rows = [
    { id: "e1", top: 60, h: 80 }, { id: "e2", top: 180, h: 24 },
    { id: "e3", top: 260, h: 90 }, { id: "e4", top: 410, h: 70 },
  ];
  f.populateThread(rows);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();

  const washLayer = f.viewer.children.find((c) => c.classList.contains("pt-washes"));
  assert.ok(washLayer);
  assert.equal(f.thread.children.filter((c) => c.classList.contains("pt-wash")).length, 0);
  assert.equal(washLayer.children.length, 3);
  const initialNodes = [...washLayer.children], initialStyles = initialNodes.map((w) => w.getAttribute("style"));
  f.stats.washCreated = f.stats.washRemoved = f.stats.washStyleSet = 0;
  for (let i = 0; i < 6; i++) f.shared.paintTopics();
  assert.deepEqual([f.stats.washCreated, f.stats.washRemoved, f.stats.washStyleSet], [0, 0, 0]);
  assert.deepEqual([...washLayer.children], initialNodes);
  f.shared.sup.entries.push({ id: "e5", role: "event", text: "tick", at: "2026-12-07T10:09:00Z" });
  f.populateThread([...rows, { id: "e5", top: 520, h: 24 }]);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();
  assert.deepEqual([f.stats.washCreated, f.stats.washRemoved], [0, 0]);
  assert.deepEqual([...washLayer.children], initialNodes);
  assert.deepEqual(washLayer.children.map((w) => w.getAttribute("style")), initialStyles);
});

test("short 390px thread realigns all washes on child row expand/collapse with zero DOM churn", () => {
  const f = topicsRuntimeFixture({ paddingLeft: 16, paddingRight: 16, boxWidth: 390, boxHeight: 635 });
  f.populateThread([{ id: "e1", top: 50, h: 70 }, { id: "e2", top: 150, h: 24 }, { id: "e3", top: 220, h: 70 }, { id: "e4", top: 340, h: 70 }]);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();
  const washLayer = f.viewer.children.find((c) => c.classList.contains("pt-washes")), ro = f.roInstances[0];
  const [row1, row2, row3, row4] = f.thread.children.filter((c) => !c.classList.contains("pt-seg"));
  assert.ok(ro.targets.has(f.thread) && ro.targets.has(row1) && ro.targets.has(row3));
  const initialTops = washLayer.children.map((w) => px(w, "top")), initialHeights = washLayer.children.map((w) => px(w, "height"));
  // Expand row 1 by +28px while thread.offsetHeight stays 635px (min-height: 100%).
  f.stats.washCreated = f.stats.washRemoved = 0;
  row1.offsetHeight += 28; row2.offsetTop += 28; row3.offsetTop += 28; row4.offsetTop += 28;
  f.syncBadgePositions(); ro.trigger(row1);
  assert.deepEqual([f.stats.washCreated, f.stats.washRemoved], [0, 0]);
  assert.equal(px(washLayer.children[0], "height"), initialHeights[0] + 28);
  assert.deepEqual([px(washLayer.children[1], "top"), px(washLayer.children[2], "top")], [initialTops[1] + 28, initialTops[2] + 28]);
  // Identical SSE frame while expanded causes zero style churn.
  f.stats.washStyleSet = 0; f.shared.paintTopics();
  assert.equal(f.stats.washStyleSet, 0);
  // Collapse row 1 back by -28px: washes realign back to exact initial geometry.
  row1.offsetHeight -= 28; row2.offsetTop -= 28; row3.offsetTop -= 28; row4.offsetTop -= 28;
  f.syncBadgePositions(); ro.trigger(row1);
  assert.deepEqual([f.stats.washCreated, f.stats.washRemoved], [0, 0]);
  assert.deepEqual(washLayer.children.map((w) => px(w, "top")), initialTops);
  assert.deepEqual(washLayer.children.map((w) => px(w, "height")), initialHeights);

  // Turning washes off disconnects ResizeObserver.
  const bar = f.composer.children.find((c) => c.id === "ptx-bar");
  bar.append(f.eyeBtn);
  f.dispatchClick(f.eyeBtn);
  assert.equal(ro.targets.size, 0);
});

test("topic wash coordinates clamp to container bounds on narrow padding (zero overflow)", () => {
  const f = topicsRuntimeFixture({ paddingLeft: 6, paddingRight: 6, boxWidth: 320, boxHeight: 355 });
  f.populateThread([{ id: "e1", top: 60, h: 80 }, { id: "e2", top: 180, h: 24 }, { id: "e3", top: 260, h: 90 }]);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();
  const washLayer = f.viewer.children.find((c) => c.classList.contains("pt-washes"));
  assert.equal(washLayer.children.length, 2);
  for (const w of washLayer.children) {
    assert.ok(px(w, "left") >= 0 && px(w, "left") + px(w, "width") <= 320);
    assert.ok(px(w, "top") >= 0 && px(w, "top") + px(w, "height") <= 355);
  }
});

test("expanded topic panel closes on outside click and layers Escape with reader, IME composing, and dialogs", () => {
  const f = topicsRuntimeFixture({ withReplyThread: true });
  f.populateThread([{ id: "e1", top: 60, h: 80 }, { id: "e3", top: 200, h: 80 }]);
  f.shared.paintTopics();
  const bar = f.composer.children.find((c) => c.id === "ptx-bar");
  bar.append(f.toggleBtn, f.panelInner);

  const panelOpen = () => bar.innerHTML.includes("ptx-bar-panel");
  f.dispatchClick(f.toggleBtn);
  assert.equal(panelOpen(), true);
  f.dispatchClick(f.panelInner);
  assert.equal(panelOpen(), true);
  f.dispatchClick(f.blankOutside);
  assert.equal(panelOpen(), false);

  // Open topic reader drawer, then open topic list panel so both layers are visible.
  const badge = f.thread.children.find((c) => c.classList.contains("pt-seg"));
  const openBtn = new f.El("button");
  openBtn.setAttribute("data-pt-open", "话题甲");
  openBtn.dataset.ptOpen = "话题甲";
  badge.append(openBtn);
  f.dispatchClick(openBtn);
  assert.equal(f.appEl.classList.contains("has-run"), true);

  f.dispatchClick(f.toggleBtn);
  assert.equal(panelOpen(), true);

  // IME composing Escape must not close either layer or steal focus.
  f.toggleBtn.focused = false;
  assert.equal(f.dispatchKey("Escape", { isComposing: true }).defaultPrevented, false);
  assert.equal(panelOpen(), true);
  assert.equal(f.appEl.classList.contains("has-run"), true);
  assert.equal(f.toggleBtn.focused, false);

  // Open <dialog open> prevents Escape from closing topic list or reader.
  f.setOpenDialog({});
  assert.equal(f.dispatchKey("Escape").defaultPrevented, false);
  assert.equal(panelOpen(), true);
  assert.equal(f.appEl.classList.contains("has-run"), true);
  f.setOpenDialog(null);

  // 1st Escape: closes ONLY the topic list; reader stays open and focus returns to toggle.
  assert.equal(f.dispatchKey("Escape").defaultPrevented, true);
  assert.equal(panelOpen(), false);
  assert.equal(f.appEl.classList.contains("has-run"), true);
  assert.equal(f.toggleBtn.focused, true);

  // 2nd Escape: closes the topic reader drawer.
  f.dispatchKey("Escape");
  assert.equal(f.appEl.classList.contains("has-run"), false);
});

test("segment end marks data-pt-end and wash bottom encloses overhanging desktop msg-acts", () => {
  const f = topicsRuntimeFixture({ boxWidth: 800, boxHeight: 600 });
  f.shared.sup.entries = [
    { id: "e1", role: "collie", topic: "话题甲", text: "一", at: "2026-12-07T10:00:00Z" },
    { id: "e1u", role: "user", topic: "话题甲", text: "回复", at: "2026-12-07T10:01:00Z" },
    { id: "e3", role: "user", topic: "话题乙", text: "末条", at: "2026-12-07T10:05:00Z" },
  ];
  f.populateThread([
    { id: "e1", top: 40, h: 60 },
    { id: "e1u", top: 128, h: 50, actsOverflow: 26 },
    { id: "e3", top: 530, h: 50, actsOverflow: 26 },
  ]);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();

  const rows = f.thread.children.filter((c) => !c.classList.contains("pt-seg"));
  assert.equal(rows[0].getAttribute("data-pt-end"), null);
  assert.equal(rows[1].getAttribute("data-pt-end"), "");
  assert.equal(rows[2].getAttribute("data-pt-end"), "");

  const washLayer = f.viewer.children.find((c) => c.classList.contains("pt-washes"));
  const w0Bottom = px(washLayer.children[0], "top") + px(washLayer.children[0], "height");
  const w1Bottom = px(washLayer.children[1], "top") + px(washLayer.children[1], "height");
  // Wash 0 encloses acts bottom (128 + 50 + 26 = 204) + 12px bottom pad = 216.
  assert.equal(w0Bottom, 216);
  // Wash 1 clamps cleanly to container maxBottom (600) with zero overflow.
  assert.equal(w1Bottom, 600);
});

test("narrow full-screen reader covers topic list: shrinking dismisses list, Esc closes drawer first, covered toggle is blocked", () => {
  const f = topicsRuntimeFixture({ withReplyThread: true });
  f.populateThread([{ id: "e1", top: 60, h: 80 }, { id: "e3", top: 200, h: 80 }]);
  f.shared.paintTopics();
  const bar = f.composer.children.find((c) => c.id === "ptx-bar");
  bar.append(f.toggleBtn, f.panelInner);
  const panelOpen = () => bar.innerHTML.includes("ptx-bar-panel");

  const badge = f.thread.children.find((c) => c.classList.contains("pt-seg"));
  const openBtn = new f.El("button");
  openBtn.setAttribute("data-pt-open", "话题甲");
  openBtn.dataset.ptOpen = "话题甲";
  badge.append(openBtn);

  // Open both layers at wide width, then shrink to <= 1000px.
  f.dispatchClick(openBtn);
  f.dispatchClick(f.toggleBtn);
  assert.equal(f.appEl.classList.contains("has-run"), true);
  assert.equal(panelOpen(), true);

  f.toggleBtn.focused = false;
  f.setNarrowReader(true, true);
  assert.equal(panelOpen(), false);
  assert.equal(f.toggleBtn.focused, false);

  // Covered toggle cannot reopen the hidden list behind the full-screen drawer.
  f.dispatchClick(f.toggleBtn);
  assert.equal(panelOpen(), false);

  // First Escape closes the visible full-screen drawer.
  assert.equal(f.dispatchKey("Escape").defaultPrevented, true);
  assert.equal(f.appEl.classList.contains("has-run"), false);

  // Even if both layers were open on narrow without a media change event, 1st Esc closes drawer ONLY.
  f.setNarrowReader(false, false);
  f.dispatchClick(openBtn);
  f.dispatchClick(f.toggleBtn);
  f.setNarrowReader(true, false);
  f.toggleBtn.focused = false;
  assert.equal(f.dispatchKey("Escape").defaultPrevented, true);
  assert.equal(f.appEl.classList.contains("has-run"), false);
  assert.equal(panelOpen(), true);
  assert.equal(f.toggleBtn.focused, false);
  // 2nd Escape closes the now-visible list and restores focus.
  assert.equal(f.dispatchKey("Escape").defaultPrevented, true);
  assert.equal(panelOpen(), false);
  assert.equal(f.toggleBtn.focused, true);
});

test("ResizeObserver releases all targets when leaving chat or when zero washes remain, reusing wash DOM on return", () => {
  const f = topicsRuntimeFixture();
  f.populateThread([{ id: "e1", top: 60, h: 70 }, { id: "e3", top: 200, h: 70 }]);
  f.shared.paintTopics(); f.syncBadgePositions(); f.shared.paintTopics();
  const ro = f.roInstances[0], mo = f.moInstances[0];
  const washLayer = f.viewer.children.find((c) => c.classList.contains("pt-washes"));
  assert.ok(ro.targets.size > 0);
  assert.equal(washLayer.children.length, 2);

  // Leaving chat view disconnects ResizeObserver while preserving wash DOM for reuse.
  f.vDuomu.hidden = true;
  f.shared.view = "prefs";
  mo.trigger();
  assert.equal(ro.targets.size, 0);
  assert.equal(washLayer.children.length, 2);

  // Returning to chat re-attaches observer and reuses existing wash nodes with 0 churn.
  f.stats.washCreated = f.stats.washRemoved = 0;
  f.vDuomu.hidden = false;
  f.shared.view = "collie";
  f.shared.paintTopics();
  assert.ok(ro.targets.size > 0);
  assert.equal(f.stats.washCreated, 0);
  assert.equal(f.stats.washRemoved, 0);

  // Empty-topics snapshot clears washes and drops observed targets to 0.
  f.shared.sup.topics = [];
  f.shared.sup.entries = [{ id: "e1", role: "collie", text: "无话题", at: "2026-12-07T10:00:00Z" }];
  f.shared.paintTopics();
  const emptyBar = f.composer.children.find((c) => c.id === "ptx-bar");
  assert.equal(emptyBar.hidden, true);
  assert.equal(emptyBar.innerHTML, "", "zero topics leaves no empty bar controls or panel");
  assert.equal(washLayer.children.length, 0);
  assert.equal(ro.targets.size, 0);
});

test("one paint cycle reuses the built topics map until state inputs actually change", () => {
  const f = topicsRuntimeFixture();
  f.shared.paintTopics();
  const first = f.shared.topicRuntime.topics;
  assert.ok(first && typeof first.get === "function" && typeof first.size === "number");

  // paintTopics, taskGoals and taskTopics all refresh within the same SSE tick:
  // unchanged inputs must reuse the same built map instead of rebuilding.
  f.shared.paintTopics();
  f.shared.taskGoals();
  f.shared.taskTopics();
  assert.equal(f.shared.topicRuntime.topics, first);

  // A new chat entry changes the signature, forcing a rebuild.
  f.shared.sup.entries.push({ id: "e-fresh", role: "collie", text: "新进展", topic: "登录改版", at: "2026-12-09T02:00:00Z" });
  f.shared.paintTopics();
  assert.notEqual(f.shared.topicRuntime.topics, first);
});

test("state-only worker working -> done refreshes topic busy state without a new super snapshot", () => {
  const live = new Map([["w1", "working"]]);
  const f = topicsRuntimeFixture({ withTime: true, liveWorkerStatus: live });
  const freshnessBefore = f.shared.supFreshness;
  f.shared.paintTopics();
  const first = f.shared.topicRuntime.topics.get("话题甲");
  assert.equal(first.hasBusyWorker, true);
  assert.equal(first.busy_since, "2026-12-09T08:00:00Z");

  // The live pane flips to done while supFreshness, workers, entries and pending stay identical.
  live.set("w1", "done");
  f.shared.paintTopics();
  assert.equal(f.shared.supFreshness, freshnessBefore, "no super snapshot arrived");
  const updated = f.shared.topicRuntime.topics.get("话题甲");
  assert.notEqual(updated, first, "the live workerStatus channel must invalidate the memo");
  assert.equal(updated.hasBusyWorker, false);
  assert.equal(updated.busy_since, "");

  // Unchanged inputs still reuse the rebuilt map.
  f.shared.paintTopics();
  assert.equal(f.shared.topicRuntime.topics.get("话题甲"), updated);
});
