import fs from "node:fs";
import path from "node:path";
import vm from "./page-vm.mjs";
import { mainChatScrollStub } from "./main-chat-stubs.mjs";

export const ROOT = path.resolve(import.meta.dirname, "../..");
export const readWeb = (name) => fs.readFileSync(path.join(ROOT, "web", name), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;" }[c]));

function loadPureModules() {
  const ctx = { window: {}, TextEncoder };
  ctx.window = ctx;
  vm.runInNewContext(readWeb("icons.js"), ctx);
  vm.runInNewContext(readWeb("topics.js"), ctx);
  return ctx;
}

export class FakeEl {
  constructor(tag = "div") {
    this.tagName = tag.toUpperCase();
    this.id = "";
    this.children = [];
    this.parentElement = null;
    this.dataset = {};
    this.hidden = false;
    this.disabled = false;
    this.value = "";
    this.placeholder = "";
    this.title = "";
    this.scrollTop = 0;
    this.scrollHeight = 500;
    this.clientHeight = 200;
    this.clientWidth = 360;
    this.offsetTop = 0;
    this.offsetHeight = 32;
    this.offsetParent = {};
    this.textContent = "";
    this._innerHTML = "";
    this._attrs = new Map();
    this._styles = new Map();
    this._listeners = new Map();
    this._classes = new Set();
    this.classList = {
      add: (...cs) => cs.forEach((c) => c && this._classes.add(c)),
      remove: (...cs) => cs.forEach((c) => this._classes.delete(c)),
      toggle: (c, f) => {
        const on = f === undefined ? !this._classes.has(c) : !!f;
        on ? this._classes.add(c) : this._classes.delete(c);
        return on;
      },
      contains: (c) => this._classes.has(c),
    };
    this.style = {
      setProperty: (k, v) => this._styles.set(k, v),
      getPropertyValue: (k) => this._styles.get(k) || "",
      removeProperty: (k) => this._styles.delete(k),
    };
  }
  get isConnected() { return this.tagName === "BODY" || !!this.parentElement?.isConnected; }
  get className() { return [...this._classes].join(" "); }
  set className(v) { this._classes = new Set(String(v || "").split(/\s+/).filter(Boolean)); }
  get innerHTML() { return this._innerHTML; }
  set innerHTML(v) { this._innerHTML = String(v); }
  get previousElementSibling() {
    if (!this.parentElement) return null;
    const i = this.parentElement.children.indexOf(this);
    return i > 0 ? this.parentElement.children[i - 1] : null;
  }
  append(...nodes) {
    for (const n of nodes) {
      if (n.parentElement) n.remove();
      n.parentElement = this;
      this.children.push(n);
    }
  }
  insertBefore(node, ref) {
    if (node.parentElement) node.remove();
    node.parentElement = this;
    const i = ref ? this.children.indexOf(ref) : -1;
    if (i < 0) this.children.push(node);
    else this.children.splice(i, 0, node);
  }
  before(node) { this.parentElement?.insertBefore(node, this); }
  remove() {
    if (!this.parentElement) return;
    const i = this.parentElement.children.indexOf(this);
    if (i >= 0) this.parentElement.children.splice(i, 1);
    this.parentElement = null;
  }
  replaceChildren(...nodes) {
    for (const c of [...this.children]) c.parentElement = null;
    this.children = [];
    this.append(...nodes);
  }
  setAttribute(k, v) { this._attrs.set(k, String(v)); }
  getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null; }
  removeAttribute(k) { this._attrs.delete(k); }
  getBoundingClientRect() { return { top: this.offsetTop, bottom: this.offsetTop + this.offsetHeight, left: 0, right: 320, width: 320, height: this.offsetHeight }; }
  contains(node) {
    let cur = node;
    while (cur) { if (cur === this) return true; cur = cur.parentElement; }
    return false;
  }
  closest(sel) {
    let cur = this;
    while (cur) {
      if (sel === ".pt-hide" && cur.classList?.contains("pt-hide")) return cur;
      if (sel === "#super-thread > [data-pt-topic]" && cur.parentElement?.id === "super-thread" && cur.dataset?.ptTopic) return cur;
      if (sel === "#ptx-bar" && cur.id === "ptx-bar") return cur;
      if (sel === "#run-thread" && cur.id === "run-thread") return cur;
      if (sel === "#super-thread" && cur.id === "super-thread") return cur;
      cur = cur.parentElement;
    }
    return null;
  }
  querySelector(s) {
    if (s === ".cbox") return this._cbox || null;
    if (s === ".send") return this._sendBtn || (this._sendBtn = new FakeEl("button"));
    if (s === ".msg[data-id]") return this._msg || null;
    if (s === ".re-who") return this._reWho || (this._reWho = new FakeEl("span"));
    if (s === ".re-t") return this._reT || (this._reT = new FakeEl("span"));
    if (s === ".t") return this._t || (this._t = new FakeEl("span"));
    if (s === "button") return this._btn || (this._btn = new FakeEl("button"));
    if (s.startsWith('.msg[data-id="')) {
      const m = s.match(/data-id="([^"]+)"/);
      if (m && this._innerHTML.includes(`data-id="${m[1]}"`)) {
        const el = new FakeEl("div");
        el.id = m[1]; el.dataset.id = m[1];
        return el;
      }
      return null;
    }
    return null;
  }
  querySelectorAll() { return []; }
  focus() { this._focused = true; }
  blur() { this._focused = false; }
  setSelectionRange() {}
  addEventListener(type, fn) {
    if (!this._listeners.has(type)) this._listeners.set(type, []);
    this._listeners.get(type).push(fn);
  }
  dispatch(type, ev) {
    for (const fn of this._listeners.get(type) || []) fn(ev);
  }
}

export function createTopicReplyHarness({ withWorkerAtPane = true } = {}) {
  const pure = loadPureModules();
  const body = new FakeEl("body"), app = new FakeEl("div"), vDuomu = new FakeEl("section"), viewer = new FakeEl("div");
  const thread = new FakeEl("div"), superComposer = new FakeEl("form"), pendingWrap = new FakeEl("div");
  const superCbox = new FakeEl("div"), runCbox = new FakeEl("div");
  const superInput = new FakeEl("textarea"), superTopicDraft = new FakeEl("div");
  const reDraft = new FakeEl("div"), reDraftTopic = new FakeEl("span");
  const optLinkBar = new FakeEl("div"), optLinkTarget = new FakeEl("button"), optLinkText = new FakeEl("span"), optLinkClose = new FakeEl("button");
  const runOptLinkBar = new FakeEl("div"), runOptLinkTarget = new FakeEl("button"), runOptLinkText = new FakeEl("span"), runOptLinkClose = new FakeEl("button");
  const paneReDraft = new FakeEl("div"), xReDraft = new FakeEl("div"), runReDraft = new FakeEl("div");
  const receiptDialog = new FakeEl("dialog"), receiptBanner = new FakeEl("div"), decidedBar = new FakeEl("div");
  const runView = new FakeEl("aside"), runThread = new FakeEl("div"), runBody = new FakeEl("div");
  const runTitle = new FakeEl("div"), runComposer = new FakeEl("form"), runInput = new FakeEl("textarea");
  const runGrip = new FakeEl("div"), taskPanel = new FakeEl("div"), collapsePad = new FakeEl("div");

  app.id = "app"; vDuomu.id = "v-duomu"; thread.id = "super-thread"; pendingWrap.id = "pending-wrap";
  superComposer.id = "super-composer"; superComposer._cbox = superCbox;
  superTopicDraft.id = "super-topic-draft"; superTopicDraft.hidden = true;
  reDraft.id = "re-draft"; reDraft.hidden = true; reDraftTopic.id = "re-draft-topic"; reDraftTopic.hidden = true;
  optLinkBar.id = "opt-link-bar"; optLinkBar.hidden = true;
  runOptLinkBar.id = "run-opt-link-bar"; runOptLinkBar.hidden = true;
  runView.id = "run-view"; runView.hidden = true; runThread.id = "run-thread"; runBody.id = "run-body";
  runComposer.id = "run-composer"; runComposer._cbox = runCbox; runInput.id = "run-input"; taskPanel.hidden = true;

  viewer.append(thread);
  superComposer.append(pendingWrap);
  vDuomu.append(viewer, superComposer);
  body.append(app, vDuomu, runView, taskPanel);

  const ids = {
    "#app": app, "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap,
    "#super-composer": superComposer, "#super-input": superInput, "#super-topic-draft": superTopicDraft,
    "#re-draft": reDraft, "#re-draft-topic": reDraftTopic,
    "#opt-link-bar": optLinkBar, "#opt-link-target": optLinkTarget, "#opt-link-text": optLinkText, "#opt-link-close": optLinkClose,
    "#run-opt-link-bar": runOptLinkBar, "#run-opt-link-target": runOptLinkTarget, "#run-opt-link-text": runOptLinkText, "#run-opt-link-close": runOptLinkClose,
    "#pane-re-draft": paneReDraft, "#x-re-draft": xReDraft, "#run-re-draft": runReDraft,
    "#receipt-dialog": receiptDialog, "#receipt-banner": receiptBanner, "#decided": decidedBar,
    "#run-view": runView, "#run-thread": runThread, "#run-body": runBody, "#run-title": runTitle,
    "#run-composer": runComposer, "#run-input": runInput, "#run-grip": runGrip, "#task-panel": taskPanel,
    "#thread-collapse-pad": collapsePad,
  };

  const listeners = new Map();
  const doc = {
    body, activeElement: body,
    createElement: (tag) => new FakeEl(tag),
    querySelector(sel) {
      const m = sel.match(/#super-thread .*\data-id="([^"]+)"/);
      if (m) {
        for (const row of thread.children) {
          if (row.dataset.id === m[1]) return row;
          if (row._msg?.dataset.id === m[1]) return row._msg;
        }
      }
      return null;
    },
    addEventListener(type, fn, capture = false) {
      const k = `${type}:${!!capture}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };

  const allEntries = [
    { id: "e1", role: "collie", text: "登录改版方案确认？", options: ["选A", "选B"], topic: "登录改版", at: "2026-12-08T01:00:00Z" },
    { id: "e2", role: "user", text: "选A", re: { entry: "e1", who: "Duomu", text: "登录改版方案确认？" }, topic: "登录改版", at: "2026-12-08T01:01:00Z" },
    { id: "e3", role: "collie", text: "数据迁移需要确认表名", options: ["users_v2"], topic: "数据迁移", at: "2026-12-08T01:02:00Z" },
    { id: "e4", role: "collie", text: "无话题选项确认", options: ["继续"], at: "2026-12-08T01:03:00Z" },
  ];
  const topicBodies = {
    "登录改版": [
      { id: "e0", role: "collie", text: "登录改版背景", topic: "登录改版", at: "2026-12-07T23:00:00Z" },
      allEntries[0], allEntries[1],
    ],
    "数据迁移": [allEntries[2]],
  };
  const apiCalls = [], openRunCalls = [], composerBindings = new Map(), workerAtPaneCalls = [];
  let nextSeq = 100;

  function fakeBindComposer(form, input, send, machine, _onEmpty, _slashOf, scope = () => "", onSelect) {
    const map = new Map();
    let active = null;
    const selectDraft = form._selectDraft = () => {
      const k = String(scope() || "");
      if (!map.has(k)) map.set(k, { key: k, text: "", reply: null, machine: machine?.() || "" });
      const next = map.get(k);
      if (active === next) return active;
      if (active) active.text = input.value;
      active = next;
      input.value = active.text;
      onSelect?.(active);
      return active;
    };
    form._saveDraft = () => { const d = selectDraft(); d.text = input.value; };
    form._redrawNormalDraft = () => { const d = selectDraft(); input.value = d.text; onSelect?.(d); };
    composerBindings.set(form.id, { form, input, send, scope, selectDraft });
  }

  const mods = [];
  const shared = {
    mainChatScroll: mainChatScrollStub(),
    olderPagerHTML: () => "", newerPagerHTML: () => "", syncTopicDecor() {},
    $: (s, el) => (el ? el.querySelector(s) : s.includes(" ") ? ids[s.split(" ")[0]]?.querySelector(s.split(" ")[1]) : ids[s]) || null,
    $$: (s, el) => {
      const sc = el || body;
      if (s === ":scope > .pt-seg") return sc.children.filter((c) => c.classList.contains("pt-seg"));
      if (s === "#super-thread > [data-pt-topic]") return thread.children.filter((c) => c.dataset.ptTopic);
      return [];
    },
    esc, plainLine: (t) => String(t || "").trim(), view: "collie", AT_BOTTOM_PX: 40, navCur: 1, readPlacement: 1,
    jumpSeq: 0, flashEntry: { id: "", until: 0 }, runOpen: null,
    runs: { folded: new Set(), member: new Map(), threads: new Map(), lastOf: new Map() },
    pendingSays: [], pendingOpen: false, quietChatReveal: "", activeDuomuRestore: null, readOpenPending: false,
    touchMQ: { matches: false }, taskPanel, taskDock: { pinned: false }, hdrStatus: { openId: "" },
    store: { get: (_, d) => d, set() {} }, roomFor: () => true, closeFilePane() {}, toggleTaskPanel() {},
    setBesideW() {}, besideMax: () => 500, besideW: () => 420, dragGrip() {}, createRenderer: () => () => "",
    bindComposerLinkPreview() {}, bindComposer: fakeBindComposer, grow() {}, closeAttach() {}, onDraftChange() {},
    suspendSuperSearch: () => null, restoreSuperSearch() {},
    targetNow: () => ({ machine: "local", kind: "codex", alias: "" }), modelNow: () => ({ model: "", effort: "" }),
    target: {}, slashCtx: () => null, viewScroller: () => viewer, superAtBottom: () => true,
    rememberSuperJumpBack() {}, markSuperRead() {}, markProgrammaticScroll() {},
    scrollToAsync: async (sc, top) => { sc.scrollTop = top; }, captureViewScroll() {}, updateSuperJump() {},
    renderPendingBar() {}, renderSide() {}, renderTaskPanel() {}, toast() {}, composing: () => false,
    talkKey: (e) => e.id || e._k, clientPinSummary: (e) => e.text, hhmm: () => "01:02",
    quoteLine: (q, attr = "") => `<${attr ? "a" : "div"} class="re" ${attr}>${esc(q.who)}:${esc(q.text)}</${attr ? "a" : "div"}>`,
    talkHTML: (e, opts = {}) => `<div class="msg" data-id="${esc(e.id || "")}">${opts.quote || ""}<span>${esc(e.text)}</span></div>`,
    centerTop: (_sc, m) => m.offsetTop || 42, replayClass(el, cls) { el._flashed = cls; },
    layerStep(st) { win.history.state = st; },
    paneURL: (pane, sub) => `/api/panes/${encodeURIComponent(pane)}/${sub}`,
    replaceHash(h) { win.location.hash = h; }, route() {}, find: () => null, title: () => "", sleep: async () => {},
    ...(withWorkerAtPane ? {
      workerAtPane: (paneId) => {
        workerAtPaneCalls.push(paneId);
        return shared.sup.workers.find((w) => !w.ended && w.pane_id === paneId) || null;
      },
    } : {}),
    sup: {
      topics_goals: true, hasPending: true, livePending: true,
      pending: [{ id: "e1" }, { id: "e3" }, { id: "e4" }],
      topics: [
        { name: "登录改版", color: 2, state: "pending", pending_id: "e1", pending_ids: ["e1"], count: 3, latest: "2026-12-08T01:01:00Z" },
        { name: "数据迁移", color: 4, state: "pending", pending_id: "e3", pending_ids: ["e3"], count: 1, latest: "2026-12-08T01:02:00Z" },
      ],
      entries: allEntries,
      workers: [
        { name: "auth-w", pane_id: "p-auth", topic: "登录改版", ended: false },
        { name: "mig-w", pane_id: "p-mig@node1", topic: "数据迁移", ended: false },
        { name: "ended-w", pane_id: "p-ended-mig", topic: "数据迁移", ended: true },
        { name: "misc-w", pane_id: "p-misc", topic: "", ended: false },
      ],
    },
    drawn: { get allEntries() { return shared.chatEntries(); }, pinIds: new Set(), replyOpts: null, workerLinks: () => [] },
    async api(url, opts = {}) {
      apiCalls.push({ url, body: opts.body });
      if (url.startsWith("/api/super/topic?")) {
        const name = new URLSearchParams(url.split("?")[1]).get("name");
        return { entries: topicBodies[name] || [] };
      }
      if (url === "/api/super/say") {
        const id = "e" + (++nextSeq);
        return { entry: id, ...(opts.body?.topic ? { topic: opts.body.topic } : {}) };
      }
      if (url.startsWith("/api/super/earlier?around=")) {
        return { entries: [{ id: "e-old-mig", role: "collie", text: "历史迁移钉住", topic: "数据迁移", at: "2026-12-06T00:00:00Z" }], more: false, newer: true, before: "e-old-mig", after: "e-old-mig" };
      }
      if (url.startsWith("/api/super/decision?")) return { kind: "dialog", status: "done", pane: new URLSearchParams(url.split("?")[1]).get("pane") || "" };
      if (url.endsWith("/ask")) return { asking: false };
      return { files: [] };
    },
    renderSuper() { drawThread(); shared.paintTopics(); },
  };

  function drawThread() {
    const entries = shared.chatEntries();
    const eff = win.duomuTopics.effectiveTopics(entries);
    thread.replaceChildren();
    let y = 0;
    for (const e of entries) {
      const row = new FakeEl("div");
      row.className = e.role === "user" ? "mine" : "say";
      row.offsetTop = (y += 40);
      // The unified renderer stamps topic attributes while producing keyed rows.
      if (eff.get(e)) row.dataset.ptTopic = eff.get(e);
      const msg = new FakeEl("div");
      msg.className = "msg"; msg.dataset.id = e.id || "";
      msg.parentElement = row; msg.offsetTop = row.offsetTop;
      row._msg = msg;
      thread.append(row);
    }
  }

  const win = {
    duomuTopics: pure.window.duomuTopics, duomuIcons: pure.window.duomuIcons,
    duomuRichText: { replaceThread(el, html) { el.innerHTML = html; } },
    duomuApp: { register(fn) { mods.push(fn); } },
    duomuChatUnread: { atOrAfter: () => false },
    document: doc, location: { hash: "#/duomu" },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    history: { state: {}, replaceState(s) { this.state = s; }, pushState(_a, _b, h) { win.location.hash = h; }, back() {} },
    getComputedStyle: () => ({ paddingLeft: "20px", paddingRight: "20px" }),
    CSS: { escape: (s) => String(s) }, crypto: globalThis.crypto,
    requestAnimationFrame: (cb) => { cb(); return 1; }, cancelAnimationFrame() {},
    addEventListener() {}, URLSearchParams, AbortSignal, setTimeout, clearTimeout,
  };
  win.window = win;

  for (const file of [
    "app-reply-thread.js", "app-topics.js", "app-topic-reader.js",
    "app-main-chat-receipts.js", "app-main-chat-pagination.js",
    "app-main-chat-composer.js", "app-opt-compose.js", "app-decisions.js",
  ]) {
    vm.runInNewContext(readWeb(file), win);
  }
  const gens = mods.map((fn) => fn(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  const origOpenRun = shared.openRun;
  Object.defineProperty(shared, "openRun", {
    get: () => (root, focus) => { openRunCalls.push({ root, focus }); return origOpenRun(root, focus); },
  });

  const fireClick = (target, capture = false) => {
    const ev = { target, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} };
    for (const fn of listeners.get(`click:${capture}`) || []) fn(ev);
    return ev;
  };
  const selectChip = (name) => {
    const bar = superComposer.children.find((c) => c.id === "ptx-bar");
    const chip = {
      dataset: { ptxFilter: name },
      closest: (s) => (s === "#ptx-bar" || s.includes("#ptx-bar")) ? bar : s === "[data-ptx-filter]" ? chip : null,
    };
    fireClick(chip, false);
  };
  const openTopicBtn = (name) => {
    const btn = { dataset: { ptOpen: name }, closest: (s) => s === "[data-pt-open]" ? btn : null };
    fireClick(btn, true);
  };
  const openGoalBtn = () => {
    const btn = { dataset: { ptOkr: "1" }, closest: (s) => s === "[data-pt-okr]" ? btn : null };
    fireClick(btn, true);
  };

  shared.renderSuper();
  return {
    shared, ids, apiCalls, allEntries, openRunCalls, composerBindings, workerAtPaneCalls,
    fireClick, selectChip, openTopicBtn, openGoalBtn, win,
  };
}
