import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeClassList(initial = "") {
  const set = new Set(String(initial || "").split(/\s+/).filter(Boolean));
  return {
    add: (...cs) => cs.forEach((c) => c && set.add(c)),
    remove: (...cs) => cs.forEach((c) => set.delete(c)),
    toggle: (c, force) => (force === undefined ? (set.has(c) ? (set.delete(c), false) : (set.add(c), true)) : (force ? (set.add(c), true) : (set.delete(c), false))),
    contains: (c) => set.has(c),
    toString: () => [...set].join(" "),
    get [0]() { return [...set][0]; },
  };
}

const VOID_TAGS = new Set(["area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr"]);

function decodeEntities(s) {
  return String(s).replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
}

function parseHTMLInto(parent, html, doc) {
  const stack = [parent];
  const tokenRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)((?:\s+[^<>]*?)?)\s*(\/?)>|([^<]+)/g;
  let match;
  while ((match = tokenRe.exec(String(html || ""))) !== null) {
    if (match[0].startsWith("<!--")) continue;
    if (match[1]) {
      const closeTag = match[1].toUpperCase();
      for (let i = stack.length - 1; i >= 1; i--) {
        if (stack[i].tagName === closeTag) {
          stack.length = i;
          break;
        }
      }
      continue;
    }
    if (match[2]) {
      const tag = match[2].toLowerCase();
      const rawAttrs = match[3] || "";
      const selfClosing = !!match[4] || VOID_TAGS.has(tag);
      const el = createEl(tag, doc);
      const attrRe = /([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
      let am;
      while ((am = attrRe.exec(rawAttrs)) !== null) {
        const name = am[1];
        const val = am[2] ?? am[3] ?? am[4] ?? "";
        el.setAttribute(name, decodeEntities(val));
      }
      const cur = stack[stack.length - 1];
      cur._appendRaw(el);
      if (!selfClosing) stack.push(el);
      continue;
    }
    if (match[5]) {
      const cur = stack[stack.length - 1];
      const text = decodeEntities(match[5]);
      if (cur.tagName === "TEXTAREA") {
        cur._defaultValue = (cur._defaultValue || "") + text;
        cur.value = cur._defaultValue;
      }
      cur._textParts.push(text);
    }
  }
}

function matchSimple(el, part) {
  if (!el || !el.tagName) return false;
  let s = part.trim();
  if (!s) return false;
  // Tag
  const tagM = s.match(/^([a-zA-Z0-9-]+)/);
  if (tagM) {
    if (el.tagName !== tagM[1].toUpperCase()) return false;
    s = s.slice(tagM[0].length);
  }
  // ID
  const idM = s.match(/#([a-zA-Z0-9_-]+)/g);
  if (idM) {
    for (const m of idM) {
      if (el.id !== m.slice(1)) return false;
      s = s.replace(m, "");
    }
  }
  // Pseudo :not(...)
  let notM;
  while ((notM = s.match(/:not\(([^)]+)\)/))) {
    if (matchSimple(el, notM[1])) return false;
    s = s.replace(notM[0], "");
  }
  if (s.includes(":focus")) {
    if (el.ownerDocument.activeElement !== el) return false;
    s = s.replace(/:focus/g, "");
  }
  // Attributes [k] or [k="v"]
  const attrRe = /\[([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]+)))?\]/g;
  let am;
  while ((am = attrRe.exec(s)) !== null) {
    const k = am[1];
    const v = am[2] ?? am[3] ?? am[4];
    if (k === "open") {
      if (!el.open && !el.hasAttribute("open")) return false;
    } else if (k === "hidden") {
      if (!el.hidden && !el.hasAttribute("hidden")) return false;
    } else if (!el.hasAttribute(k)) {
      return false;
    }
    if (v !== undefined && el.getAttribute(k) !== v) return false;
  }
  s = s.replace(attrRe, "");
  // Classes
  const clsRe = /\.([a-zA-Z0-9_-]+)/g;
  let cm;
  while ((cm = clsRe.exec(s)) !== null) {
    if (!el.classList.contains(cm[1])) return false;
  }
  return true;
}

function matchesSelector(el, selector) {
  return String(selector || "").split(",").some((branch) => {
    const tokens = branch.trim().split(/\s+/);
    if (!tokens.length) return false;
    // Handle `A > B` and descendant `A B`
    let cur = el;
    let i = tokens.length - 1;
    if (!matchSimple(cur, tokens[i])) return false;
    i--;
    while (i >= 0) {
      if (tokens[i] === ">") {
        i--;
        cur = cur.parentNode;
        if (!cur || !matchSimple(cur, tokens[i])) return false;
        i--;
      } else {
        let p = cur.parentNode;
        let found = null;
        while (p) {
          if (matchSimple(p, tokens[i])) { found = p; break; }
          p = p.parentNode;
        }
        if (!found) return false;
        cur = found;
        i--;
      }
    }
    return true;
  });
}

function createEl(tag, doc) {
  const attrs = new Map();
  const dataset = {};
  const listeners = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    ownerDocument: doc,
    parentNode: null,
    children: [],
    _textParts: [],
    _rawHTML: "",
    _defaultValue: "",
    _value: "",
    selectionStart: 0,
    selectionEnd: 0,
    selectionDirection: "none",
    scrollTop: 0,
    scrollLeft: 0,
    scrollHeight: 1200,
    clientHeight: 400,
    clientWidth: 360,
    disabled: false,
    hidden: false,
    open: false,
    id: "",
    classList: makeClassList(""),
    dataset,
    style: {},
    get value() { return this._value; },
    set value(v) {
      this._value = String(v ?? "");
      if (this.tagName === "TEXTAREA" || this.tagName === "INPUT") {
        this.selectionStart = this._value.length;
        this.selectionEnd = this._value.length;
      }
    },
    get defaultValue() { return this._defaultValue; },
    set defaultValue(v) { this._defaultValue = String(v ?? ""); },
    get parentElement() { return this.parentNode; },
    get isConnected() {
      let n = this;
      while (n) {
        if (n === doc.body || n._rootConnected) return true;
        n = n.parentNode;
      }
      return false;
    },
    get firstChild() { return this.children[0] || null; },
    get firstElementChild() { return this.children[0] || null; },
    get lastElementChild() { return this.children[this.children.length - 1] || null; },
    get nextSibling() {
      if (!this.parentNode) return null;
      const idx = this.parentNode.children.indexOf(this);
      return idx >= 0 ? (this.parentNode.children[idx + 1] || null) : null;
    },
    get nextElementSibling() { return this.nextSibling; },
    get previousElementSibling() {
      if (!this.parentNode) return null;
      const idx = this.parentNode.children.indexOf(this);
      return idx > 0 ? this.parentNode.children[idx - 1] : null;
    },
    get className() { return this.classList.toString(); },
    set className(v) {
      this.classList = makeClassList(v);
      attrs.set("class", String(v ?? ""));
    },
    get textContent() {
      if (!this.children.length) return this._textParts.join("");
      return this._textParts.join("") + this.children.map((c) => c.textContent).join("");
    },
    set textContent(v) {
      this.children = [];
      this._textParts = [String(v ?? "")];
      this._rawHTML = String(v ?? "");
    },
    get innerHTML() {
      if (!this.children.length) return this._rawHTML || this._textParts.join("");
      return this.children.map((c) => c.outerHTML).join("");
    },
    set innerHTML(v) {
      doc._stats.innerHTMLWrites++;
      if (this.id) doc._stats.writesById.set(this.id, (doc._stats.writesById.get(this.id) || 0) + 1);
      if (doc.activeElement && this.contains(doc.activeElement)) {
        doc.activeElement = doc.body;
      }
      for (const c of this.children) c.parentNode = null;
      this.children = [];
      this._textParts = [];
      this._rawHTML = String(v ?? "");
      parseHTMLInto(this, this._rawHTML, doc);
    },
    get outerHTML() {
      const t = this.tagName.toLowerCase();
      const attrStr = [...attrs.entries()].map(([k, v]) => (v === "" ? ` ${k}` : ` ${k}="${v}"`)).join("");
      if (VOID_TAGS.has(t)) return `<${t}${attrStr}>`;
      const body = this.children.length
        ? this._textParts.join("") + this.children.map((c) => c.outerHTML).join("")
        : (this.tagName === "TEXTAREA" ? this._defaultValue : this._textParts.join(""));
      return `<${t}${attrStr}>${body}</${t}>`;
    },
    _appendRaw(child) {
      child.parentNode = this;
      this.children.push(child);
    },
    setAttribute(k, v) {
      const s = String(v ?? "");
      attrs.set(k, s);
      if (k === "id") this.id = s;
      if (k === "class") this.classList = makeClassList(s);
      if (k === "hidden") this.hidden = true;
      if (k === "open") this.open = true;
      if (k === "disabled") this.disabled = true;
      if (k === "value") { this.value = s; this._defaultValue = s; }
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        dataset[camel] = s;
      }
    },
    getAttribute(k) {
      if (k === "class") return this.className;
      if (k === "id") return this.id || null;
      return attrs.has(k) ? attrs.get(k) : null;
    },
    hasAttribute(k) {
      if (k === "open") return this.open || attrs.has("open");
      if (k === "hidden") return this.hidden || attrs.has("hidden");
      return attrs.has(k);
    },
    removeAttribute(k) {
      attrs.delete(k);
      if (k === "hidden") this.hidden = false;
      if (k === "open") this.open = false;
      if (k === "disabled") this.disabled = false;
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        delete dataset[camel];
      }
    },
    append(...nodes) {
      for (const n of nodes) {
        if (!n) continue;
        if (n.parentNode) n.remove();
        n.parentNode = this;
        this.children.push(n);
      }
    },
    insertBefore(node, ref) {
      if (node.parentNode) node.remove();
      node.parentNode = this;
      const idx = ref ? this.children.indexOf(ref) : -1;
      if (idx >= 0) this.children.splice(idx, 0, node);
      else this.children.push(node);
      return node;
    },
    replaceChildren(...nodes) {
      if (doc.activeElement && this.contains(doc.activeElement)) {
        const kept = nodes.some((n) => n && (n === doc.activeElement || n.contains?.(doc.activeElement)));
        if (!kept) doc.activeElement = doc.body;
      }
      for (const c of this.children) c.parentNode = null;
      this.children = [];
      this._textParts = [];
      this._rawHTML = "";
      this.append(...nodes);
    },
    remove() {
      if (!this.parentNode) return;
      if (doc.activeElement && this.contains(doc.activeElement)) doc.activeElement = doc.body;
      const i = this.parentNode.children.indexOf(this);
      if (i >= 0) this.parentNode.children.splice(i, 1);
      this.parentNode = null;
    },
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    },
    matches(sel) { return matchesSelector(this, sel); },
    closest(sel) {
      let cur = this;
      while (cur) {
        if (cur.matches?.(sel)) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      const walk = (node) => {
        for (const c of node.children) {
          if (matchesSelector(c, sel)) out.push(c);
          walk(c);
        }
      };
      walk(this);
      return out;
    },
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
    addEventListener(type, fn, opts) {
      const capture = typeof opts === "boolean" ? opts : !!opts?.capture;
      const key = `${type}:${capture ? "c" : "b"}`;
      if (!listeners.has(key)) listeners.set(key, []);
      listeners.get(key).push(fn);
    },
    removeEventListener(type, fn, opts) {
      const capture = typeof opts === "boolean" ? opts : !!opts?.capture;
      const key = `${type}:${capture ? "c" : "b"}`;
      const list = listeners.get(key);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(ev) {
      ev.target ||= this;
      ev.defaultPrevented ||= false;
      let stopped = false;
      let stoppedImmediate = false;
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { stopped = true; };
      ev.stopImmediatePropagation ||= () => { stopped = true; stoppedImmediate = true; };
      const path = [];
      let cur = this;
      while (cur) { path.push(cur); cur = cur.parentNode; }
      // Capture phase (root -> target)
      for (let i = path.length - 1; i >= 0; i--) {
        const node = path[i];
        ev.currentTarget = node;
        for (const fn of [...(node._listeners.get(`${ev.type}:c`) || [])]) {
          fn(ev);
          if (stoppedImmediate) return !ev.defaultPrevented;
        }
        if (stopped) return !ev.defaultPrevented;
      }
      // Bubble phase (target -> root)
      for (let i = 0; i < path.length; i++) {
        const node = path[i];
        ev.currentTarget = node;
        for (const fn of [...(node._listeners.get(`${ev.type}:b`) || [])]) {
          fn(ev);
          if (stoppedImmediate) return !ev.defaultPrevented;
        }
        if (stopped || ev.bubbles === false) return !ev.defaultPrevented;
      }
      return !ev.defaultPrevented;
    },
    _listeners: listeners,
    focus() {
      doc.activeElement = this;
      doc._stats.focusCalls++;
    },
    blur() {
      if (doc.activeElement === this) doc.activeElement = doc.body;
    },
    setSelectionRange(start, end, dir = "none") {
      this.selectionStart = start;
      this.selectionEnd = end;
      this.selectionDirection = dir;
    },
    scrollIntoView() {},
    showModal() { this.open = true; },
    show() { this.open = true; },
    close() { this.open = false; },
    getBoundingClientRect() {
      if (typeof doc._rectFor === "function") return doc._rectFor(this);
      return { top: 0, bottom: 40, height: 40, left: 0, right: 360, width: 360 };
    },
  };
  return el;
}

function createMockDocument() {
  const doc = {
    hidden: false,
    activeElement: null,
    _stats: { innerHTMLWrites: 0, writesById: new Map(), focusCalls: 0 },
    _rectFor: null,
    createElement(tag) { return createEl(tag, doc); },
    addEventListener() {},
    removeEventListener() {},
  };
  doc.body = createEl("body", doc);
  doc.body._rootConnected = true;
  doc.activeElement = doc.body;
  doc.querySelector = (s) => doc.body.querySelector(s);
  doc.querySelectorAll = (s) => doc.body.querySelectorAll(s);
  return doc;
}

function mountTodayHarness({ nowMs, intlSpy }) {
  const doc = createMockDocument();
  const main = doc.createElement("div");
  main.id = "wb-main";
  doc.body.append(main);

  let currentNow = nowMs;
  const FakeDate = class extends Date {
    constructor(...args) {
      if (args.length === 0) super(currentNow);
      else super(...args);
    }
    static now() { return currentNow; }
  };

  let clockCallback = null;
  const RealDTF = Intl.DateTimeFormat;
  const SpyIntl = {
    ...Intl,
    DateTimeFormat: function (...args) {
      intlSpy?.onConstruct?.(...args);
      return new RealDTF(...args);
    },
  };

  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    Date: FakeDate,
    Intl: SpyIntl,
    CSS: { escape: (s) => String(s) },
    AbortController,
    URL,
    URLSearchParams,
    setInterval(fn) { clockCallback = fn; return 1; },
    clearInterval() { clockCallback = null; },
    setTimeout,
    clearTimeout,
    console,
  });
  ctx.globalThis = ctx;
  for (const file of ["list-fold.js", "workbench-shell.js", "workbench-text.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  return {
    ctx, doc, main,
    setNow(ms) { currentNow = ms; },
    tickClock() { clockCallback?.(); },
  };
}

// ═══════════════════════════════════════════════════════════════════════
// #8 s12#1: Today triage draft IME / textarea identity & scroll anchor
// ═══════════════════════════════════════════════════════════════════════
test("#8 s12#1: minute tick and SSE refresh keep #wb-triage-draft DOM node, IME state, focus, and scroll anchor intact", async () => {
  const baseNow = new Date(2026, 11, 21, 10, 15, 0).getTime();
  const h = mountTodayHarness({ nowMs: baseNow });
  const stamp = new Date(baseNow - 600_000).toISOString();
  let state = {
    pending: [{ id: "d1", summary: "确认发布方案", at: stamp, options: ["方案 A", "方案 B"] }],
    entries: [{ id: "d1", role: "collie", text: "确认发布方案", options: ["方案 A", "方案 B"], at: stamp }],
    workers: [],
    activity: [{ title: "任务甲", detail: "运行中", statusLabel: "工作中", at: stamp, href: "#/p/p1" }],
    inboxAttention: [],
    inboxState: "ready",
    inbox: { unread: 1 },
    metrics: {},
    moduleSummaries: {},
    triageReview: {},
  };
  const cfg = { groups: [{ id: "collie", title: "Duomu" }], modules: [] };
  const agenda = h.ctx.window.duomuWorkbenchToday.mount({
    api: async () => ({ timers: [], files: [] }),
    esc: (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });

  agenda.show(h.main, cfg, "d1");
  await new Promise(setImmediate);

  const draftBefore = h.main.querySelector("#wb-triage-draft[data-item=\"d1\"]");
  assert.ok(draftBefore, "expected triage draft textarea to be mounted");
  draftBefore.focus();
  draftBefore.value = "请先核对回归报告中的中文拼";
  draftBefore.setSelectionRange(12, 12);
  draftBefore.dispatchEvent({ type: "compositionstart", bubbles: true });

  const focusCallsBefore = h.doc._stats.focusCalls;
  const scrollEl = h.main.querySelector(".wb-agenda-scroll");
  assert.ok(scrollEl, "expected .wb-agenda-scroll");
  scrollEl.scrollTop = 240;

  // 1) Minute clock tick advances "现在 10:15" -> "现在 10:16"
  h.setNow(baseNow + 60_000);
  const writesBeforeTick = h.doc._stats.innerHTMLWrites;
  h.tickClock();
  const draftAfterTick = h.main.querySelector("#wb-triage-draft[data-item=\"d1\"]");
  assert.ok(draftAfterTick === draftBefore, "minute tick must NOT destroy and recreate #wb-triage-draft textarea");
  assert.ok(h.doc.activeElement === draftBefore, "minute tick must keep active focus on the same textarea");
  assert.equal(h.doc._stats.focusCalls, focusCallsBefore, "minute tick must NOT call focus() on a replacement node");
  assert.equal(draftAfterTick.value, "请先核对回归报告中的中文拼");
  assert.equal(draftAfterTick.selectionStart, 12);
  assert.match(h.main.querySelector(".wb-agenda-now-line").textContent, /10:16/);
  assert.equal(h.doc._stats.innerHTMLWrites, writesBeforeTick, "minute-only tick should update .wb-agenda-now-line in place without innerHTML rewrite");

  // 2) SSE refresh updates activity + timeline + triage item metadata while still composing
  state = {
    ...state,
    activity: [
      ...state.activity,
      { title: "任务乙", detail: "新增活跃任务", statusLabel: "工作中", at: new Date(baseNow + 60_000).toISOString(), href: "#/p/p2" },
    ],
    triageReview: { d1: { state: "snoozed", at: baseNow + 3_600_000 } },
  };
  agenda.refresh();

  const draftAfterSSE = h.main.querySelector("#wb-triage-draft[data-item=\"d1\"]");
  assert.ok(draftAfterSSE === draftBefore, "SSE refresh (even updating triage metadata) must NOT destroy #wb-triage-draft");
  assert.ok(h.doc.activeElement === draftBefore, "SSE refresh must preserve activeElement identity");
  assert.equal(draftAfterSSE.value, "请先核对回归报告中的中文拼");
  assert.equal(draftAfterSSE.selectionStart, 12);
  assert.ok(h.main.querySelector(".wb-agenda-scroll") === scrollEl, "SSE refresh must keep .wb-agenda-scroll node mounted");
});

test("#8 s12#1: Today scroll anchor compensates when cards above timeline grow during SSE refresh", async () => {
  const baseNow = new Date(2026, 11, 21, 10, 15, 0).getTime();
  const h = mountTodayHarness({ nowMs: baseNow });
  const stamp = new Date(baseNow - 600_000).toISOString();
  let extraHeaderHeight = 0;
  let state = {
    pending: [{ id: "d1", summary: "待确认项", at: stamp }],
    entries: [
      { id: "e1", role: "event", tone: "error", text: "告警一", at: new Date(baseNow - 300_000).toISOString() },
      { id: "e2", role: "event", tone: "error", text: "告警二", at: new Date(baseNow - 120_000).toISOString() },
    ],
    workers: [],
    activity: [],
    inboxAttention: [],
    inboxState: "ready",
    inbox: { unread: 0 },
    metrics: {},
    moduleSummaries: {},
    triageReview: {},
  };
  // Simulate real browser geometry where activity items above the timeline push rows down by 120px each
  h.doc._rectFor = (el) => {
    const scroll = h.main.querySelector(".wb-agenda-scroll");
    if (el === scroll) return { top: 0, bottom: 400, height: 400 };
    if (el.classList.contains("wb-agenda-row")) {
      const activityHeight = scroll.querySelectorAll("#wb-today-activity li.wb-today-item").length * 120;
      const idx = scroll.querySelectorAll(".wb-agenda-row").indexOf(el);
      const docY = 300 + activityHeight + idx * 80;
      const top = docY - scroll.scrollTop;
      return { top, bottom: top + 60, height: 60 };
    }
    return { top: 0, bottom: 40, height: 40 };
  };
  const cfg = { groups: [{ id: "collie", title: "Duomu" }], modules: [] };
  const agenda = h.ctx.window.duomuWorkbenchToday.mount({
    api: async () => ({ timers: [], files: [] }),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });
  agenda.show(h.main, cfg, "");
  await new Promise(setImmediate);

  const scroll = h.main.querySelector(".wb-agenda-scroll");
  // Scroll down so row index 1 (docY=380) is right near top (viewport top = 20)
  scroll.scrollTop = 360;

  // Now an SSE update adds an activity card above the timeline, pushing rows down by +120px
  state = {
    ...state,
    activity: [{ title: "新任务", detail: "撑高卡片", statusLabel: "工作中", at: stamp, href: "#/p/p9" }],
  };
  agenda.refresh();

  assert.equal(scroll.scrollTop, 480, "scrollTop should advance by +120px to keep the anchored timeline row fixed in viewport");
});

// ═══════════════════════════════════════════════════════════════════════
// #9 s12#3: Intl.DateTimeFormat reuse, memoized SSE refresh, lazy details, rAF coalescing
// ═══════════════════════════════════════════════════════════════════════
test("#9 s12#3: Today reuses Intl.DateTimeFormat, skips unchanged SSE recompute, and lazily renders collapsed details", async () => {
  const baseNow = new Date(2026, 11, 21, 10, 15, 0).getTime();
  let intlFormatters = 0;
  let intlProbes = 0;
  const h = mountTodayHarness({
    nowMs: baseNow,
    intlSpy: {
      onConstruct(...args) {
        if (args.length === 0) intlProbes++;
        else intlFormatters++;
      },
    },
  });
  const stamp = new Date(baseNow - 600_000).toISOString();
  const timers = Array.from({ length: 150 }, (_, i) => ({
    id: `t-${i}`, enabled: true, paused: false, title: `定时任务 ${i}`,
    next_run: new Date(baseNow + (i + 1) * 60_000).toISOString(),
  }));
  const inboxAttention = Array.from({ length: 80 }, (_, i) => ({
    id: `c-${i}`, title: `群聊 ${i}`, detail: `消息摘要 ${i}`, tag: "待回",
    at: new Date(baseNow - (i + 1) * 30_000).toISOString(), href: `#/inbox/larkx/${i}`,
  }));
  const makeState = () => ({
    pending: [{ id: "d1", summary: "待确认事项", at: stamp }],
    entries: [{ id: "d1", role: "collie", text: "待确认事项", at: stamp }],
    workers: [],
    timers,
    activity: [],
    inboxAttention,
    inboxState: "ready",
    inbox: { unread: 80 },
    metrics: {},
    moduleSummaries: {},
    triageReview: {},
  });

  let titleCalls = 0;
  const origTitle = h.ctx.window.duomuWorkbenchText.title;
  h.ctx.window.duomuWorkbenchText.title = (...args) => { titleCalls++; return origTitle(...args); };

  const cfg = { groups: [{ id: "collie", title: "Duomu" }], modules: [] };
  const agenda = h.ctx.window.duomuWorkbenchToday.mount({
    api: async (path) => (path === "/api/super/timers" ? { timers } : { files: [] }),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: makeState,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });

  agenda.show(h.main, cfg, "");
  await new Promise(setImmediate);

  assert.ok(intlFormatters <= 4, `initial render should reuse cached Intl.DateTimeFormat formatters (got ${intlFormatters}, expected <= 4)`);
  assert.ok(intlProbes <= 4, `initial render should perform O(1) timezone probes instead of per-row probes (got ${intlProbes}, expected <= 4)`);

  // Collapsed attention-1 panel (80 items, max 2 visible -> 78 in details) should NOT render 78 hidden <li> until expanded
  const collapsedDetails = h.main.querySelector('[data-wb-agenda-panel="attention-1"]');
  assert.ok(collapsedDetails, "expected collapsed attention-1 details element");
  assert.equal(collapsedDetails.querySelectorAll("li.wb-today-item").length, 0, "collapsed details should lazily omit hidden rows until opened");

  // 4 unchanged SSE frames
  const formattersBefore = intlFormatters;
  const probesBefore = intlProbes;
  const writesBefore = h.doc._stats.innerHTMLWrites;
  titleCalls = 0;
  for (let i = 0; i < 4; i++) {
    agenda.refresh();
  }
  assert.equal(intlFormatters - formattersBefore, 0, "unchanged SSE frames must construct 0 new Intl.DateTimeFormat formatters");
  assert.ok(intlProbes - probesBefore <= 4, `unchanged SSE frames should probe timezone at most once per refresh (got ${intlProbes - probesBefore})`);
  assert.equal(titleCalls, 0, "unchanged SSE frames must NOT recompute/re-sort agenda items");
  assert.equal(h.doc._stats.innerHTMLWrites, writesBefore, "unchanged SSE frames must do 0 DOM writes");

  // Expanding collapsed panel lazily renders the 78 hidden rows
  const moreToggle = collapsedDetails.querySelector('[data-wb-more-toggle="attention-1"]');
  assert.ok(moreToggle, "expected attention-1 toggle button");
  moreToggle.dispatchEvent({ type: "click", bubbles: true, button: 0 });
  const expandedDetails = h.main.querySelector('[data-wb-agenda-panel="attention-1"]');
  assert.equal(expandedDetails.querySelectorAll("li.wb-today-item").length, 78, "expanding panel should render the 78 remaining items");
});

function populateWorkbenchShell(doc) {
  const ids = [
    "v-wb", "wb-name", "wb-meta", "wb-acts", "wb-nav", "wb-main", "wb-edit", "wb-side-foot", "wb-tabs",
    "wb-switcher", "wb-assistant", "wb-assistant-close",
    "wb-assistant-question", "wb-assistant-send", "wb-assistant-suggestions", "wb-assistant-questions", "wb-assistant-retry",
    "wb-assistant-source", "wb-assistant-preview", "wb-assistant-sharing", "wb-assistant-sent",
    "wb-assistant-turns", "wb-assistant-time", "wb-assistant-read-mark",
    "wb-confirm", "wb-extensions", "wb-snooze", "wb-snooze-options",
  ];
  for (const id of ids) {
    const el = doc.createElement("div");
    el.id = id;
    if (id === "wb-switcher") {
      const btn = doc.createElement("button");
      btn.setAttribute("data-wb-close-switcher", "");
      const q = doc.createElement("input");
      q.id = "wb-module-query";
      const nav = doc.createElement("nav");
      nav.id = "wb-mobile-nav";
      el.append(btn, q, nav);
    }
    if (id === "wb-edit") {
      const form = doc.createElement("form");
      const url = doc.createElement("input"); url.setAttribute("name", "url");
      const hub = doc.createElement("input"); hub.setAttribute("name", "hub-login");
      form.append(url, hub);
      el.append(form);
    }
    doc.body.append(el);
  }
}

test("#9 s12#3: workbench.refreshAgenda coalesces multiple SSE calls within one animation frame", async () => {
  const doc = createMockDocument();
  populateWorkbenchShell(doc);
  const rafQueue = [];
  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    URL,
    AbortController,
    CSS: { escape: (s) => String(s) },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    requestAnimationFrame(fn) { rafQueue.push(fn); return rafQueue.length; },
    cancelAnimationFrame(id) { rafQueue[id - 1] = null; },
    location: { hash: "#/wb", replace() {} },
    history: { state: { duomuIdx: 1 } },
    console,
  });
  ctx.globalThis = ctx;
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-edit.js", "workbench.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  let agendaCalls = 0;
  const wb = ctx.window.duomuWorkbench.mount({
    narrowViewport: { addEventListener() {} },
    api: async (path) => {
      if (path === "/api/wb") return { groups: [{ id: "collie", title: "Duomu" }], modules: [] };
      return { timers: [], files: [], summaries: {}, workers: {} };
    },
    toast() {}, esc: (s) => String(s ?? ""), ask: async () => false, openLink() {},
    agenda: () => {
      agendaCalls++;
      return { entries: [], workers: [], pending: [], inbox: { convs: [] } };
    },
    inbox: () => ({ convs: [] }),
    review: { read: () => null, write() {} },
  });
  await wb.open("");
  await new Promise(setImmediate);

  agendaCalls = 0;
  for (let i = 0; i < 5; i++) wb.refreshAgenda();
  assert.equal(agendaCalls, 0, "5 same-frame refreshAgenda calls should defer to rAF instead of running 5x synchronously");
  assert.equal(rafQueue.filter(Boolean).length, 1, "5 same-frame refreshAgenda calls should schedule only 1 rAF");
  rafQueue.shift()();
  assert.equal(agendaCalls, 1, "flushing the single rAF should run agenda refresh exactly once");
});

// ═══════════════════════════════════════════════════════════════════════
// #10 s12#7: Workbench subpage scroll memory & Today state restoration
// ═══════════════════════════════════════════════════════════════════════
test("#10 s12#7: workbench remembers and restores scroll positions for modules, async extensions, and Today state", async () => {
  const doc = createMockDocument();
  populateWorkbenchShell(doc);
  const history = { state: { duomuIdx: 1 } };
  let finishExtRender;
  let delayExtRender = false;
  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    URL,
    URLSearchParams,
    AbortController,
    CSS: { escape: (s) => String(s) },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    requestAnimationFrame: (fn) => { fn(); return 1; },
    cancelAnimationFrame() {},
    location: { hash: "#/wb/_/modules", replace() {} },
    history,
    console,
  });
  ctx.globalThis = ctx;
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-edit.js", "workbench.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const wbMain = doc.querySelector("#wb-main");
  const extId = "ext-0123456789abcdef0123456789ab";
  const wbCfg = {
    groups: [{ id: "life", title: "生活" }],
    modules: [
      { id: extId, title: "居家状态", group: "life", kind: "extension", share: "off", ext_view: { state: "ready", capabilities: ["render"] } },
      { id: "books", title: "读书", group: "life", kind: "web", url: "https://books.example.com", embed: "tab", share: "off" },
    ],
  };
  let finishDateAgenda;
  const wb = ctx.window.duomuWorkbench.mount({
    narrowViewport: { addEventListener() {} },
    api: async (path) => {
      if (path === "/api/wb") return wbCfg;
      if (path === `/api/wb/${extId}/render`) {
        if (delayExtRender) {
          return new Promise((resolve) => { finishExtRender = () => resolve({ state: "ready", view: { summary: "异步刷新完成", sections: [{ title: "设备", rows: [{ label: "灯", value: "开" }] }] } }); });
        }
        return { state: "ready", view: { summary: "初次加载", sections: [{ title: "设备", rows: [{ label: "灯", value: "开" }] }] } };
      }
      if (path.startsWith("/api/wb/agenda?")) {
        return new Promise((resolve) => { finishDateAgenda = () => resolve({ rows: [{ at: new Date(Date.now() - 86400_000).toISOString(), title: "昨日事项", kind: "done" }] }); });
      }
      return { timers: [], files: [], summaries: {}, workers: {} };
    },
    toast() {}, esc: (s) => String(s ?? ""), ask: async () => false, openLink() {},
    agenda: () => ({ entries: [], workers: [], pending: [], inbox: { convs: [] } }),
    inbox: () => ({ convs: [] }),
    review: { read: () => null, write() {} },
  });

  // 1) Module list scroll -> enter module -> Back restores module list scroll
  history.state = { duomuIdx: 1 };
  await wb.open("_/modules");
  wbMain.scrollTop = 360;

  history.state = { duomuIdx: 2 };
  await wb.open("books");
  assert.equal(wbMain.scrollTop, 0, "freshly visited module should start at scrollTop 0");

  history.state = { duomuIdx: 1 };
  await wb.open("_/modules");
  assert.equal(wbMain.scrollTop, 360, "returning to module list must restore saved scrollTop 360");

  // 2) Extension view scroll -> close() leaving workbench -> Back restores scrollTop even after async /render
  history.state = { duomuIdx: 3 };
  await wb.open(extId);
  await new Promise(setImmediate);
  wbMain.scrollTop = 520;

  // Simulate app-navigation.js advancing history.state.duomuIdx BEFORE workbench.close()
  history.state = { duomuIdx: 4 };
  wb.close();

  // Now Back returns to duomuIdx 3 (extension view) while background refresh is delayed
  delayExtRender = true;
  history.state = { duomuIdx: 3 };
  await wb.open(extId);
  assert.equal(wbMain.scrollTop, 520, "returning to extension view should restore scrollTop immediately from cache/state");
  finishExtRender?.();
  await new Promise(setImmediate);
  assert.equal(wbMain.scrollTop, 520, "async extension /render completion must keep restored scrollTop 520");

  // 3) Today inner scroll + Yesterday + expanded done -> leave to books -> Back restores Today state & scroll
  history.state = { duomuIdx: 5 };
  await wb.open("");
  const yesterdayBtn = wbMain.querySelector('[data-wb-agenda-day="-1"]');
  yesterdayBtn.dispatchEvent({ type: "click", bubbles: true, button: 0 });
  finishDateAgenda?.();
  await new Promise(setImmediate);
  const todayScroll = wbMain.querySelector(".wb-agenda-scroll");
  todayScroll.scrollTop = 440;

  history.state = { duomuIdx: 6 };
  await wb.open("books");

  history.state = { duomuIdx: 5 };
  await wb.open("");
  assert.equal(wbMain.querySelector('[data-wb-agenda-day="-1"]').getAttribute("aria-pressed"), "true", "returning to Today must restore selected day (-1 Yesterday)");
  finishDateAgenda?.();
  await new Promise(setImmediate);
  assert.equal(wbMain.querySelector(".wb-agenda-scroll").scrollTop, 440, "returning to Today must restore inner .wb-agenda-scroll position after date agenda loads");
});

// ═══════════════════════════════════════════════════════════════════════
// #21 s12#2: Workbench messages search IME guard, debounce, windowing, CSS content-visibility
// ═══════════════════════════════════════════════════════════════════════
test("#21 s12#2: workbench-messages.css keeps virtual content-visibility culling on narrow screens", () => {
  const css = readWeb("workbench-messages.css");
  assert.doesNotMatch(css, /content-visibility\s*:\s*visible/i, "narrow screen must NOT disable row content-visibility");
  assert.match(css, /\.wb-messages-page\s+\.inbox-item\s*\{[^}]*content-visibility\s*:\s*auto/i, "workbench messages rows must enable content-visibility: auto");
});

test("#21 s12#2: workbench messages renders bounded window for 3000 matches while keeping full count", () => {
  const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (char) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;",
  }[char]));
  const ctx = vm.createContext({
    window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
    document: { addEventListener() {} },
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
  });
  ctx.globalThis = ctx;
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const ext = ctx.window.duomuExt;
  const messages = ctx.window.duomuWorkbenchMessages;
  ext.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });

  const convs = Array.from({ length: 3000 }, (_, i) => ({
    id: `larkx:chat-${i}`, ext: "larkx", kind: "group", chat: `chat-${i}`,
    name: `研发群 ${i}`, preview: `讨论性能优化方案 ${i}`, label: "飞书",
    unread: i % 3 === 0 ? 1 : 0, last_at: "2026-12-21T02:00:00Z",
  }));
  const data = { convs };

  // Full count remains exact (3000)
  const shown = ext.inboxShown(data, messages.channel, "all", "研发群", undefined, true);
  assert.equal(shown.length, 3000);

  // Rendered HTML for workbench is windowed (<= 100 rows instead of 3000 rows!)
  const rowsHTML = ext.inboxListRowsHTML(data, "", messages.channel, "all", "研发群", undefined, true);
  const renderedRows = (rowsHTML.match(/<li class="inbox-item">/g) || []).length;
  assert.ok(renderedRows > 0 && renderedRows <= 100, `workbench rows should be windowed (got ${renderedRows}, expected <= 100 for 3000 matches)`);
  assert.ok(rowsHTML.length < 200_000, `windowed HTML should be compact (got ${rowsHTML.length} bytes vs ~2.78MB)`);
  assert.match(rowsHTML, /data-wb-messages-more/, "windowed list should expose load-more sentinel for remaining rows");

  const pageHTML = ext.inboxHTML(data, "", null, messages.channel, "all", { query: "研发群", workbench: true });
  const pageRows = (pageHTML.match(/<li class="inbox-item">/g) || []).length;
  assert.equal(pageRows, renderedRows, "workbench inboxHTML should also render the bounded window");
});

test("#21 s12#2: workbench messages search controller skips Chinese IME composition, debounces typing, and reuses unchanged row DOM nodes", () => {
  const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (char) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;",
  }[char]));
  const doc = createMockDocument();
  const timers = [];
  const ctx = vm.createContext({
    window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
    document: doc,
    AbortController,
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
    setTimeout(fn, ms) { const t = { fn, ms, cleared: false }; timers.push(t); return t; },
    clearTimeout(t) { if (t) t.cleared = true; },
    requestAnimationFrame(fn) { fn(); return 1; },
    cancelAnimationFrame() {},
  });
  ctx.globalThis = ctx;
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const messages = ctx.window.duomuWorkbenchMessages;
  assert.equal(typeof messages.createSearchController, "function", "expected duomuWorkbenchMessages.createSearchController");
  assert.equal(typeof messages.patchRows, "function", "expected duomuWorkbenchMessages.patchRows");

  const committed = [];
  const ctrl = messages.createSearchController({
    delayMs: 100,
    onCommit(q) { committed.push(q); },
  });

  // 1) Chinese IME composition emits 3 intermediate inputs -> 0 commits until compositionend
  ctrl.onCompositionStart();
  ctrl.onInput("y", { isComposing: true });
  ctrl.onInput("ya", { isComposing: true });
  ctrl.onInput("yan", { isComposing: true });
  for (const t of timers) if (!t.cleared) t.fn();
  assert.deepEqual(committed, [], "must NOT filter or render during Chinese IME composition");

  ctrl.onCompositionEnd("研发");
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  assert.deepEqual(committed, ["研发"], "compositionend should commit finalized Chinese text once");

  // 2) Rapid non-IME typing coalesces 4 keystrokes into 1 commit
  committed.length = 0;
  ctrl.onInput("a");
  ctrl.onInput("al");
  ctrl.onInput("ale");
  ctrl.onInput("alert");
  assert.deepEqual(committed, [], "typing should debounce instead of synchronously rewriting on every keystroke");
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  assert.deepEqual(committed, ["alert"], "debounced typing should emit only the final query once");

  // 3) patchRows reuses unchanged <li class="inbox-item"> DOM nodes by data-conv key
  const ul = doc.createElement("ul");
  const makeRow = (id, label) => `<li class="inbox-item"><div class="row inbox-row" data-conv="${id}">${label}</div></li>`;
  messages.patchRows(ul, [
    { key: "c1", html: makeRow("c1", "群一") },
    { key: "c2", html: makeRow("c2", "群二") },
    { key: "c3", html: makeRow("c3", "群三") },
  ]);
  const nodeC1 = ul.children[0];
  const nodeC3 = ul.children[2];
  // Update removes c2, keeps c1 and c3 identical
  messages.patchRows(ul, [
    { key: "c1", html: makeRow("c1", "群一") },
    { key: "c3", html: makeRow("c3", "群三") },
  ]);
  assert.equal(ul.children.length, 2);
  assert.ok(ul.children[0] === nodeC1, "unchanged row c1 must keep its exact DOM node");
  assert.ok(ul.children[1] === nodeC3, "unchanged row c3 must keep its exact DOM node");

  // 4) appendMoreRows progressively expands the window without rewriting already-mounted rows
  const ext = ctx.window.duomuExt;
  ext.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });
  const bigData = {
    convs: Array.from({ length: 200 }, (_, i) => ({
      id: `larkx:g-${i}`, ext: "larkx", kind: "group", chat: `g-${i}`,
      name: `项目群 ${i}`, preview: `进度 ${i}`, label: "飞书", unread: 0, last_at: "2026-12-21T02:00:00Z",
    })),
  };
  messages.resetWindow();
  const listUl = doc.createElement("ul");
  messages.renderPatchedRows(listUl, bigData, "", messages.channel, "all", "项目群");
  const firstRowNode = listUl.children[0];
  assert.equal(listUl.querySelectorAll("li.inbox-item").length, messages.DEFAULT_WINDOW_SIZE);
  assert.ok(listUl.querySelector("[data-wb-messages-more]"), "expected load-more sentinel");
  const expanded = messages.appendMoreRows(listUl, bigData, "", messages.channel, "all", "项目群");
  assert.equal(expanded, true);
  assert.equal(listUl.querySelectorAll("li.inbox-item").length, messages.DEFAULT_WINDOW_SIZE * 2);
  assert.ok(listUl.children[0] === firstRowNode, "expanding window must append without recreating existing rows");
});

// ═══════════════════════════════════════════════════════════════════════
// R1 Review 7 P1 Regression Tests (RED -> GREEN)
// ═══════════════════════════════════════════════════════════════════════

test("R1 P1#1 (#8): focused unmodified default draft preserves selection [2,7] when item options update", () => {
  const nowMs = Date.parse("2026-12-21T09:10:00Z");
  let state = {
    entries: [{ id: "d1", role: "collie", text: "请确认是否合并", at: "2026-12-21T09:00:00Z" }],
    workers: [],
    pending: [{ id: "d1", at: "2026-12-21T09:00:00Z", summary: "请确认是否合并", options: [] }],
    inbox: { unread: 0 },
  };
  const h = mountTodayHarness({ nowMs });
  const agenda = h.ctx.window.duomuWorkbenchToday.mount({
    api: async () => ({ timers: [], files: [] }),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });
  agenda.show(h.main, { groups: [{ id: "collie", title: "Duomu" }], modules: [] }, "d1", false);

  const draft = h.main.querySelector('#wb-triage-draft[data-item="d1"]');
  assert.ok(draft, "expected #wb-triage-draft");
  draft.focus();
  draft.setSelectionRange(2, 7, "forward");
  assert.equal(draft.selectionStart, 2);
  assert.equal(draft.selectionEnd, 7);

  // Same item updates from 0 options -> 2 options while user is focused & selecting [2,7]
  state = {
    ...state,
    pending: [{ id: "d1", at: "2026-12-21T09:00:00Z", summary: "请确认是否合并", options: ["合并", "暂缓"] }],
  };
  agenda.refresh();

  const draftAfter = h.main.querySelector('#wb-triage-draft[data-item="d1"]');
  assert.ok(draftAfter === draft, "same item update must keep textarea DOM node");
  assert.ok(h.doc.activeElement === draft, "focus must remain on #wb-triage-draft");
  assert.equal(draftAfter.selectionStart, 2, "selectionStart must stay 2 instead of collapsing to end");
  assert.equal(draftAfter.selectionEnd, 7, "selectionEnd must stay 7 instead of collapsing to end");

  // Once user blurs without editing, deferred default draft updates cleanly
  h.doc.activeElement = h.doc.body;
  draftAfter.dispatchEvent({ type: "blur", bubbles: false });
  assert.match(draftAfter.value, /2 个选项/, "unmodified draft should adopt deferred default text on blur");
});

test("R1 P1#2 (#9): Today updates when same-shape history rows or completed tasks change middle item title", async () => {
  const nowMs = Date.now();
  const yestBase = new Date(nowMs - 86400_000);
  const iso = (minOffset) => new Date(yestBase.getFullYear(), yestBase.getMonth(), yestBase.getDate(), 9, minOffset, 0).toISOString();
  let histVersion = 1;
  let completedVersion = 1;
  const completedTasks = () => ({
    tasks: [
      { path: "t1.md", title: "首项任务", at: new Date(nowMs).toISOString(), projects: ["alpha"] },
      { path: "t2.md", title: completedVersion === 1 ? "旧的中间标题" : "新的中间标题", at: new Date(nowMs).toISOString(), projects: ["alpha"] },
      { path: "t3.md", title: "末项任务", at: new Date(nowMs).toISOString(), projects: ["alpha"] },
    ],
  });
  const state = { entries: [], workers: [], pending: [], inbox: { unread: 0 } };
  const h = mountTodayHarness({ nowMs });
  h.ctx.window.duomuTasks = { projectLabels: () => (p) => p };
  const agenda = h.ctx.window.duomuWorkbenchToday.mount({
    api: async (path) => {
      if (path.startsWith("/api/wb/agenda?")) {
        return {
          rows: [
            { at: iso(0), title: "历史第一条", kind: "done" },
            { at: iso(15), title: histVersion === 1 ? "旧历史中间项" : "新历史中间项", kind: "done" },
            { at: iso(30), title: "历史最后一条", kind: "done" },
          ],
        };
      }
      return { timers: [], files: [] };
    },
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
    completedTasks,
  });

  // 1) Completed tasks: same count + same first/last path, only middle title changes
  agenda.show(h.main, { groups: [{ id: "collie", title: "Duomu" }], modules: [] }, "", true);
  assert.match(h.main.innerHTML, /旧的中间标题/);
  completedVersion = 2;
  agenda.refresh();
  assert.match(h.main.innerHTML, /新的中间标题/, "completed tasks signature must detect middle item title change");

  // 2) History rows (Yesterday): same count + same first/last timestamp, only middle title changes
  const yestBtn = h.main.querySelector('[data-wb-agenda-day="-1"]');
  yestBtn.dispatchEvent({ type: "click", bubbles: true, button: 0 });
  await new Promise(setImmediate);
  h.main.querySelector("[data-wb-agenda-done]").dispatchEvent({ type: "click", bubbles: true, button: 0 });
  assert.match(h.main.innerHTML, /旧历史中间项/);
  histVersion = 2;
  agenda.reloadTimers();
  await new Promise(setImmediate);
  assert.match(h.main.innerHTML, /新历史中间项/, "history agenda signature must detect middle row title change");
});

test("R1 P1#3 (#9): runtime timezone change invalidates cached Intl.DateTimeFormat pools and re-renders updated times", () => {
  let activeTz = "Asia/Shanghai";
  let fakeOffset = -480;
  let fakeDateStr = "Thu Jan 01 1970 08:00:00 GMT+0800 (China Standard Time)";
  const RealDate = Date;
  const RealDTF = Intl.DateTimeFormat;

  class TzDate extends RealDate {
    getTimezoneOffset() { return fakeOffset; }
    toString() { return this.getTime() === 0 ? fakeDateStr : super.toString(); }
  }
  class TzDTF extends RealDTF {
    constructor(loc, opts) {
      super(loc, { ...opts, timeZone: activeTz });
    }
  }

  const doc = createMockDocument();
  const main = doc.createElement("div");
  main.id = "wb-main";
  doc.body.append(main);
  let lang = "en";
  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    Date: TzDate,
    Intl: { DateTimeFormat: TzDTF, NumberFormat: Intl.NumberFormat },
    DuomuI18n: {
      locale: () => (lang === "en" ? "en-US" : "zh-CN"),
      getLang: () => lang,
      isEn: () => lang === "en",
      t: (k, vars, zh) => {
        if (k === "wb.nowMarker") return (lang === "en" ? "Now " : "现在 ") + (vars?.time || "");
        return vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh;
      },
    },
    URL, URLSearchParams, AbortController,
    CSS: { escape: (s) => String(s) },
    setInterval: () => 0, clearInterval() {},
    console,
  });
  ctx.globalThis = ctx;
  for (const file of ["workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const fixedNowMs = RealDate.parse("2026-12-21T10:00:00Z"); // 18:00 Asia/Shanghai, 10:00 UTC
  ctx.Date = class FixedTzDate extends TzDate {
    constructor(...args) { super(...(args.length ? args : [fixedNowMs])); }
    static now() { return fixedNowMs; }
  };

  const state = { entries: [], workers: [], pending: [], inbox: { unread: 0 } };
  const agenda = ctx.window.duomuWorkbenchToday.mount({
    api: async () => ({ timers: [], files: [] }),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });
  agenda.show(main, { groups: [{ id: "collie", title: "Duomu" }], modules: [] }, "", false);
  assert.match(main.querySelector(".wb-agenda-now-line").textContent, /Now 18:00/);

  // Switch runtime timezone Asia/Shanghai -> UTC
  activeTz = "UTC";
  fakeOffset = 0;
  fakeDateStr = "Thu Jan 01 1970 00:00:00 GMT+0000 (Coordinated Universal Time)";
  agenda.refresh();
  assert.match(main.querySelector(".wb-agenda-now-line").textContent, /Now 10:00/, "timezone switch to UTC must invalidate formatter cache and display 10:00");

  // Switch en -> zh -> en must NOT resurrect stale 18:00 en-US formatter
  lang = "zh";
  agenda.refresh();
  assert.match(main.querySelector(".wb-agenda-now-line").textContent, /现在 10:00/);
  lang = "en";
  agenda.refresh();
  assert.match(main.querySelector(".wb-agenda-now-line").textContent, /Now 10:00/, "switching back to en must keep UTC 10:00");
});

test("R1 P1#4 (#10): interrupted async extension load keeps 650px snapshot, async scroll event does not cancel restore, and Today same-shell Back restores day (-1)", async () => {
  const doc = createMockDocument();
  populateWorkbenchShell(doc);
  const history = { state: { duomuIdx: 1 } };
  const pendingExtResolvers = [];
  let finishDateAgenda;
  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    URL, URLSearchParams, AbortController,
    CSS: { escape: (s) => String(s) },
    setInterval: () => 0, clearInterval() {}, setTimeout: () => 0, clearTimeout() {},
    requestAnimationFrame: (fn) => { fn(); return 1; },
    cancelAnimationFrame() {},
    location: { hash: "#/wb", replace() {} },
    history,
    console,
  });
  ctx.globalThis = ctx;
  ctx.window.duomuTasks = { projectLabels: () => (p) => p };
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-edit.js", "workbench.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const wbMain = doc.querySelector("#wb-main");
  const extId = "ext-abcdef0123456789abcdef012345";
  const wbCfg = {
    groups: [{ id: "life", title: "生活" }],
    modules: [
      { id: extId, title: "居家", group: "life", kind: "extension", share: "off", sensitive: true, ext_view: { state: "ready", capabilities: ["render"] } },
      { id: "books", title: "读书", group: "life", kind: "web", url: "https://books.example.com", embed: "tab", share: "off" },
    ],
  };
  const wb = ctx.window.duomuWorkbench.mount({
    narrowViewport: { addEventListener() {} },
    api: async (path) => {
      if (path === "/api/wb") return wbCfg;
      if (path === `/api/wb/${extId}/render`) {
        return new Promise((resolve) => {
          pendingExtResolvers.push(() => resolve({ state: "ready", view: { summary: "完成", sections: [{ title: "状态", rows: [{ label: "灯", value: "开" }] }] } }));
        });
      }
      if (path.startsWith("/api/wb/agenda?")) {
        return new Promise((resolve) => {
          finishDateAgenda = () => resolve({ rows: [{ at: new Date(Date.now() - 86400_000).toISOString(), title: "昨日任务", kind: "done" }] });
        });
      }
      return { timers: [], files: [], summaries: {}, workers: {} };
    },
    toast() {}, esc: (s) => String(s ?? ""), ask: async () => false, openLink() {},
    agenda: () => ({ entries: [], workers: [], pending: [], inbox: { convs: [] } }),
    completedTasks: () => ({ tasks: [] }),
    loadCompletedTasks() {},
    inbox: () => ({ convs: [] }),
    review: { read: () => null, write() {} },
  });

  // Part A: Extension loads -> scroll 650 -> leave to modules -> Back (keep response pending!) -> leave again -> Back & resolve -> must still restore 650!
  history.state = { duomuIdx: 1 };
  await wb.open(extId);
  pendingExtResolvers.shift()();
  await new Promise(setImmediate);
  wbMain.scrollTop = 650;

  history.state = { duomuIdx: 2 };
  await wb.open("_/modules");

  // Back to extId while response stays pending (loading placeholder clamps scrollTop to 0 in browser)
  history.state = { duomuIdx: 1 };
  await wb.open(extId);
  wbMain.scrollTop = 0; // browser clamps scrollTop to 0 on short loading placeholder
  // Leave BEFORE extId finishes loading!
  history.state = { duomuIdx: 2 };
  await wb.open("_/modules");

  // Back to extId again and NOW let /render resolve
  history.state = { duomuIdx: 1 };
  await wb.open(extId);
  // Simulate async browser scroll event from programmatic scrollTop assignment
  wbMain.scrollTop = 0;
  wbMain.dispatchEvent({ type: "scroll", bubbles: false });
  pendingExtResolvers.pop()();
  await new Promise(setImmediate);
  assert.equal(wbMain.scrollTop, 650, "interrupted loading placeholder must NOT overwrite saved 650px snapshot");

  // Part B: Today same-shell route switch: Yesterday (-1) -> Completed tasks (_/completed -> 0) -> Back ("" -> -1)
  history.state = { duomuIdx: 10 };
  await wb.open("");
  wbMain.querySelector('[data-wb-agenda-day="-1"]').dispatchEvent({ type: "click", bubbles: true, button: 0 });
  finishDateAgenda?.();
  await new Promise(setImmediate);
  assert.equal(wbMain.querySelector('[data-wb-agenda-day="-1"]').getAttribute("aria-pressed"), "true");

  history.state = { duomuIdx: 11 };
  await wb.open("_/completed/all");
  assert.equal(wbMain.querySelector('[data-wb-agenda-day="0"]').getAttribute("aria-pressed"), "true");

  history.state = { duomuIdx: 10 };
  await wb.open("");
  assert.equal(wbMain.querySelector('[data-wb-agenda-day="-1"]').getAttribute("aria-pressed"), "true", "Back from _/completed/all within Today shell must restore Yesterday (-1)");
});

test("R1 P1#5 (#21): clicking filter/channel before search debounce fires preserves latest non-composing query", () => {
  const esc = (s) => String(s ?? "");
  const doc = createMockDocument();
  const timers = [];
  const overview = doc.createElement("div");
  overview.id = "wb-messages-overview";
  const page = doc.createElement("div");
  page.id = "wb-messages";
  const rowsUl = doc.createElement("ul");
  rowsUl.id = "inbox-rows";
  overview.innerHTML = `<input data-inbox-search value="验证会话"><span class="inbox-search-meta"><span class="inbox-search-cnt">0</span></span><button data-wb-inbox-filter="all">全部</button><button data-inbox-read-all>已读</button>`;
  page.append(overview, rowsUl);
  doc.body.append(page);

  const ctx = vm.createContext({
    window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
    document: doc,
    AbortController,
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
    duomuApp: { _regs: [], register(fn) { this._regs.push(fn); } },
    setTimeout(fn, ms) { const t = { fn, ms, cleared: false }; timers.push(t); return t; },
    clearTimeout(t) { if (t) t.cleared = true; },
    requestAnimationFrame(fn) { fn(); return 1; },
    cancelAnimationFrame() {},
    location: { hash: "#/wb/_/messages" },
    console,
  });
  ctx.globalThis = ctx;
  ctx.window.duomuWorkbench = { mount: () => ({}) };
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js", "workbench-snooze.js", "app-workbench.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  ctx.window.duomuExt.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });

  const convs = [
    { id: "larkx:c00", ext: "larkx", kind: "group", chat: "c00", name: "验证会话 00", preview: "p", label: "飞书", unread: 1, last_at: "2026-12-21T02:00:00Z" },
    { id: "larkx:c01", ext: "larkx", kind: "group", chat: "c01", name: "验证会话 01", preview: "p", label: "飞书", unread: 1, last_at: "2026-12-21T02:00:00Z" },
  ];
  let queryObservedByFilterClick = "";
  const shared = {
    $: (s) => doc.querySelector(s),
    store: { get: (_k, d) => d, set() {} },
    bindTabs() {},
    wbMessages: ctx.window.duomuWorkbenchMessages,
    workbenchInbox: () => true,
    inboxQuery: "验证会话",
    inboxCur: "",
    inboxSearchRequest: null,
    inboxSearchTimer: null,
    inboxSearchMatches: new Set(),
    autoData: { inbox: { convs } },
    inboxList: { present: (x) => x },
    selectedInboxChannel: () => ctx.window.duomuWorkbenchMessages.channel,
    selectedInboxFilter: () => "all",
    refreshInboxSearch() {},
    api: async () => ({}), toast() {}, esc, ask: async () => false, openLink() {},
    narrow: () => false, narrowViewport: {}, trackOverlay() {}, untrackOverlay() {},
    sup: { workers: [], entries: [], pending: [] },
  };
  // Register app-workbench
  for (const reg of ctx.duomuApp._regs) {
    const gen = reg(shared);
    gen.next();
    gen.next();
  }
  // Attach bubble-phase filter click handler simulating app-inbox-conversation.js
  overview.addEventListener("click", (e) => {
    if (e.target.closest("[data-wb-inbox-filter]")) {
      queryObservedByFilterClick = shared.inboxQuery;
    }
  });

  // Type "验证会话 00" and IMMEDIATELY click filter before 120ms debounce fires
  const input = overview.querySelector("[data-inbox-search]");
  input.value = "验证会话 00";
  input.dispatchEvent({ type: "input", bubbles: true, isComposing: false });
  const filterBtn = overview.querySelector('[data-wb-inbox-filter="all"]');
  filterBtn.dispatchEvent({ type: "click", bubbles: true });

  // Flush any timers
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  assert.equal(shared.inboxQuery, "验证会话 00", "clicking filter must NOT swallow pending typed search query");
  assert.equal(queryObservedByFilterClick, "验证会话 00", "filter redraw must immediately use the latest typed search query");
});

test("R1 P1#6 (#21): distant selected conversation keeps list bounded and does not shrink after load-more + redraw", () => {
  const esc = (s) => String(s ?? "");
  const doc = createMockDocument();
  const ctx = vm.createContext({
    window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
    document: doc,
    AbortController,
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
  });
  ctx.globalThis = ctx;
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const ext = ctx.window.duomuExt;
  const messages = ctx.window.duomuWorkbenchMessages;
  ext.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });

  const convs = Array.from({ length: 3000 }, (_, i) => ({
    id: `larkx:chat-${i}`, ext: "larkx", kind: "group", chat: `chat-${i}`,
    name: `研发群 ${i}`, preview: `讨论 ${i}`, label: "飞书", unread: 0, last_at: "2026-12-21T02:00:00Z",
  }));
  const data = { convs };
  const distantCur = "larkx:chat-2890";
  messages.resetWindow();

  const ul = doc.createElement("ul");
  ul.innerHTML = ext.inboxListRowsHTML(data, distantCur, messages.channel, "all", "研发群", undefined, true);
  const initialCount = ul.querySelectorAll("li.inbox-item").length;
  assert.ok(initialCount <= messages.DEFAULT_WINDOW_SIZE + 1, `first paint with distant selected row must stay bounded (got ${initialCount}, expected <= ${messages.DEFAULT_WINDOW_SIZE + 1})`);
  assert.ok(ul.querySelector(`[data-conv="${distantCur}"]`), "distant selected row must remain visible in the list");

  // Load more adds 80 rows
  assert.equal(messages.appendMoreRows(ul, data, distantCur, messages.channel, "all", "研发群"), true);
  const afterMoreCount = ul.querySelectorAll("li.inbox-item").length;
  assert.equal(afterMoreCount, initialCount + messages.WINDOW_STEP);

  // Same-query redraw must preserve the expanded window count (no shrink!)
  const redrawHTML = ext.inboxListRowsHTML(data, distantCur, messages.channel, "all", "研发群", undefined, true);
  const redrawCount = (redrawHTML.match(/<li class="inbox-item"/g) || []).length;
  assert.equal(redrawCount, afterMoreCount, "same-query redraw must NOT shrink newly loaded rows");
});

test("R1 P1#7 (#21): keyboard load-more preserves focus (in-place button or first new row) and mobile CSS gives 44px touch target", () => {
  const esc = (s) => String(s ?? "");
  const doc = createMockDocument();
  const ctx = vm.createContext({
    window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
    document: doc,
    AbortController,
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
  });
  ctx.globalThis = ctx;
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  const ext = ctx.window.duomuExt;
  const messages = ctx.window.duomuWorkbenchMessages;
  ext.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });

  const convs = Array.from({ length: 180 }, (_, i) => ({
    id: `larkx:k-${i}`, ext: "larkx", kind: "group", chat: `k-${i}`,
    name: `焦点群 ${i}`, preview: `内容 ${i}`, label: "飞书", unread: 0, last_at: "2026-12-21T02:00:00Z",
  }));
  const data = { convs };
  messages.resetWindow();
  const ul = doc.createElement("ul");
  doc.body.append(ul);
  messages.renderPatchedRows(ul, data, "", messages.channel, "all", "焦点群");

  // 1) Focus load-more button -> activate (80 -> 160, still has more) -> button node & focus stay intact!
  const btn = ul.querySelector("[data-wb-messages-load-more]");
  assert.ok(btn);
  btn.focus();
  assert.ok(doc.activeElement === btn);
  messages.appendMoreRows(ul, data, "", messages.channel, "all", "焦点群");
  assert.equal(ul.querySelectorAll("li.inbox-item").length, 160);
  const btnAfter = ul.querySelector("[data-wb-messages-load-more]");
  assert.ok(btnAfter === btn, "load-more button node must stay in place when more rows remain");
  assert.ok(doc.activeElement === btn, "focus must NOT drop to BODY after keyboard load-more");
  assert.match(btnAfter.textContent, /160\/180/);

  // 2) Final activation (160 -> 180, button removed) -> focus moves to first newly loaded row, NOT BODY!
  messages.appendMoreRows(ul, data, "", messages.channel, "all", "焦点群");
  assert.equal(ul.querySelectorAll("li.inbox-item").length, 180);
  assert.equal(ul.querySelector("[data-wb-messages-more]"), null);
  assert.ok(doc.activeElement !== doc.body, "when load-more finishes, focus must move to first new row instead of BODY");

  // 3) Mobile load-more button inherits unified .btn visual height + shared coarse ::after 44px hit target
  const css = readWeb("workbench-messages.css");
  const appCss = readWeb("app.css");
  const mobileBlock = css.slice(css.indexOf("@media (max-width: 599.98px)"));
  assert.doesNotMatch(mobileBlock, /\.wb-messages-more\s+\.btn[^{]*\{[^}]*min-height\s*:\s*44px/i, "load-more button must not bloat visible box to 44px");
  assert.match(appCss, /@media\s*\(pointer:\s*coarse\)[\s\S]*?\.btn[\s\S]*?::after/, "load-more .btn inherits shared coarse ::after 44px hit target");
});

// ═══════════════════════════════════════════════════════════════════════
// R2 Review 2 P1 Regression Tests (RED -> GREEN)
// ═══════════════════════════════════════════════════════════════════════

test("R2 P1#1 (#9): switching same-winter-offset timezones (America/Chicago -> America/Mexico_City) updates historical summer times in existing DOM", () => {
  // On 2026-12-21 (winter), America/Chicago and America/Mexico_City BOTH report
  // getTimezoneOffset() === 360 and identical Date(0).toString() ("GMT-0600 (Central Standard Time)"),
  // yet 2026-07-01T12:00:00Z formats as 07:00 in America/Chicago (CDT) vs 06:00 in America/Mexico_City (no DST).
  let activeTz = "America/Chicago";
  const winterNowMs = Date.parse("2026-12-21T18:00:00Z");
  const summerAt = "2026-07-01T12:00:00Z";
  const RealDate = Date;
  const RealDTF = Intl.DateTimeFormat;

  class SameOffsetTzDate extends RealDate {
    constructor(...args) { super(...(args.length ? args : [winterNowMs])); }
    static now() { return winterNowMs; }
    getTimezoneOffset() {
      // Both America/Chicago and America/Mexico_City are UTC-6 (360) on Dec 21 and Jan 1 1970;
      // only July differs (300 vs 360) and IANA resolvedOptions().timeZone always differs.
      const m = this.getUTCMonth();
      if (activeTz === "America/Chicago" && m >= 3 && m <= 9) return 300;
      return 360;
    }
    toString() {
      if (this.getTime() === 0) return "Wed Dec 31 1969 18:00:00 GMT-0600 (Central Standard Time)";
      return super.toString();
    }
  }
  class SameOffsetDTF extends RealDTF {
    constructor(loc, opts) {
      super(loc, { ...opts, timeZone: activeTz });
    }
  }

  const doc = createMockDocument();
  const main = doc.createElement("div");
  main.id = "wb-main";
  doc.body.append(main);
  const ctx = vm.createContext({
    window: { addEventListener() {}, removeEventListener() {} },
    document: doc,
    Date: SameOffsetTzDate,
    Intl: { DateTimeFormat: SameOffsetDTF, NumberFormat: Intl.NumberFormat },
    DuomuI18n: {
      locale: () => "en-US",
      getLang: () => "en",
      isEn: () => true,
      t: (_k, vars, zh) => (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh),
    },
    URL, URLSearchParams, AbortController,
    CSS: { escape: (s) => String(s) },
    setInterval: () => 0, clearInterval() {},
    console,
  });
  ctx.globalThis = ctx;
  for (const file of ["workbench-text.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }

  let state = {
    entries: [{ id: "d-summer", role: "collie", text: "夏季历史决策", at: summerAt }],
    workers: [],
    pending: [{ id: "d-summer", at: summerAt, summary: "夏季历史决策", options: ["同意"] }],
    inbox: { unread: 0 },
  };
  const agenda = ctx.window.duomuWorkbenchToday.mount({
    api: async () => ({ timers: [], files: [] }),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => state,
    arrange: (c) => (c?.groups || []).map((g) => ({ ...g, modules: [] })),
  });
  agenda.show(main, { groups: [{ id: "collie", title: "Duomu" }], modules: [] }, "d-summer", false);
  assert.equal(main.querySelector(".wb-triage time").textContent, "07:00", "America/Chicago should display 07:00 for 2026-07-01T12:00:00Z");

  // Switch timezone from America/Chicago -> America/Mexico_City (same winter offset & Date(0) string!)
  activeTz = "America/Mexico_City";
  // First verify even an unchanged-title refresh updates the existing DOM timestamp
  agenda.refresh();
  assert.equal(main.querySelector(".wb-triage time").textContent, "06:00", "America/Mexico_City must invalidate formatter cache and update triage historical time to 06:00");

  // Also verify direct triage.patch on title change formats as 06:00
  state = {
    ...state,
    pending: [{ id: "d-summer", at: summerAt, summary: "夏季历史决策（已改标题）", options: ["同意"] }],
  };
  agenda.refresh();
  assert.equal(main.querySelector(".wb-triage time").textContent, "06:00", "patched triage card after timezone switch must keep 06:00");
});

test("R2 P1#2 (#21): delayed server search response before or after keyboard load-more preserves load-more button focus", async () => {
  const esc = (s) => String(s ?? "");
  const doc = createMockDocument();
  const timers = [];
  const overview = doc.createElement("div");
  overview.id = "wb-messages-overview";
  const page = doc.createElement("div");
  page.id = "wb-messages";
  const rowsUl = doc.createElement("ul");
  rowsUl.id = "inbox-rows";
  overview.innerHTML = `<input data-inbox-search value=""><span class="inbox-search-meta" hidden><span class="inbox-search-cnt">0</span></span><button data-inbox-read-all>已读</button>`;
  page.append(overview, rowsUl);
  doc.body.append(page);

  const searchResolvers = [];
  const ctx = vm.createContext({
    duomuIcons: { svg: () => "" },
    addEventListener() {},
    document: doc,
    AbortController,
    duomuInboxMessage: { legacyPreview: (s) => s || "" },
    duomuApp: {
      _regs: [],
      register(fn) { this._regs.push(fn); },
    },
    setTimeout(fn, ms) { const t = { fn, ms, cleared: false }; timers.push(t); return t; },
    clearTimeout(t) { if (t) t.cleared = true; },
    requestAnimationFrame(fn) { fn(); return 1; },
    cancelAnimationFrame() {},
    location: { hash: "#/wb/_/messages" },
    console,
  });
  ctx.window = ctx;
  ctx.globalThis = ctx;
  ctx.duomuWorkbench = { mount: () => ({}) };
  for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js", "workbench-snooze.js", "app-inbox-search-settings.js", "app-workbench.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  ctx.window.duomuExt.init({ esc, hhmm: () => "10:00", calendarDate: () => "12-21", fullTime: () => "2026-12-21 10:00", md: esc, workerHref: () => "" });

  const convs = Array.from({ length: 220 }, (_, i) => ({
    id: `wechat:w-${i}`, ext: "wechat", kind: "group", chat: `w-${i}`,
    name: `微信同步群 ${i}`, preview: `内容 ${i}`, label: "微信", unread: 0, last_at: "2026-12-21T02:00:00Z",
  }));

  const autoBody = doc.createElement("div");
  autoBody.id = "auto-body";
  doc.body.append(autoBody);

  const shared = {
    $: (s) => doc.querySelector(s),
    store: { get: (_k, d) => d, set() {} },
    bindTabs() {},
    wbMessages: ctx.window.duomuWorkbenchMessages,
    workbenchInbox: () => true,
    inboxOpen: () => true,
    showGitHubInbox: () => false,
    inboxControls: () => overview,
    shownInboxConvs: (r) => ctx.window.duomuExt.inboxShown(r, "wechat", "all", shared.inboxQuery, shared.inboxSearchMatches, true),
    inboxQuery: "",
    inboxCur: "",
    inboxSearchRequest: null,
    inboxSearchTimer: null,
    inboxSearchMatches: new Set(),
    autoData: { inbox: { convs } },
    inboxList: { present: (x) => x },
    selectedInboxChannel: () => "wechat",
    selectedInboxFilter: () => "all",
    api: async (path) => {
      if (path.startsWith("/api/inbox/search?")) {
        return new Promise((resolve) => { searchResolvers.push(resolve); });
      }
      return {};
    },
    toast(msg) { throw new Error("unexpected toast: " + msg); }, esc, ask: async () => false, openLink() {},
    narrow: () => false, narrowViewport: {}, trackOverlay() {}, untrackOverlay() {},
    sup: { workers: [], entries: [], pending: [] },
  };
  // Simulate app-modules.js two-phase generator startup (app-inbox-search-settings -> app-workbench)
  const gens = ctx.duomuApp._regs.map((reg) => reg(shared));
  for (const gen of gens) {
    const { value } = gen.next();
    if (value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(value));
  }
  for (const gen of gens) gen.next();

  // Order A: Type query -> Enter load-more (80 -> 160) -> delayed server search returns already-listed match ID
  const input = overview.querySelector("[data-inbox-search]");
  input.value = "微信同步群";
  input.dispatchEvent({ type: "input", bubbles: true, isComposing: false });
  // Flush 120ms debounce -> renders 80 rows & schedules 200ms server search
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  assert.equal(rowsUl.querySelectorAll("li.inbox-item").length, 80);
  // Flush 200ms server search timer -> /api/inbox/search is now in-flight (pending)
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  assert.equal(searchResolvers.length, 1, "expected in-flight server search request");

  // Focus Load more (80/220) and activate it -> 80 -> 160
  const btnA = rowsUl.querySelector("[data-wb-messages-load-more]");
  btnA.focus();
  assert.ok(doc.activeElement === btnA);
  btnA.dispatchEvent({ type: "click", bubbles: true });
  assert.equal(rowsUl.querySelectorAll("li.inbox-item").length, 160);
  assert.ok(doc.activeElement === btnA, "focus must remain on load-more button immediately after Enter");

  // Now release delayed server response with an already-matched conversation ID
  searchResolvers.shift()({ matches: ["wechat:w-5"] });
  await new Promise(setImmediate);
  assert.equal(rowsUl.querySelectorAll("li.inbox-item").length, 160, "delayed server search response must keep 160 loaded rows");
  assert.ok(rowsUl.querySelector("[data-wb-messages-load-more]") === btnA, "delayed server search response must reuse existing load-more button DOM node");
  assert.ok(doc.activeElement === btnA, "delayed server search response must NOT drop focus to BODY");

  // Order B: Type a new query -> focus Load more (80/220) -> server search resolves BEFORE Enter -> Enter loads 160
  input.value = "微信同步";
  input.dispatchEvent({ type: "input", bubbles: true, isComposing: false });
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  for (const t of timers.splice(0)) if (!t.cleared) t.fn();
  const btnB = rowsUl.querySelector("[data-wb-messages-load-more]");
  btnB.focus();
  assert.ok(doc.activeElement === btnB);
  searchResolvers.shift()({ matches: ["wechat:w-12"] });
  await new Promise(setImmediate);
  assert.ok(doc.activeElement === btnB, "server search arriving before Enter must keep focus on load-more button");
  btnB.dispatchEvent({ type: "click", bubbles: true });
  assert.equal(rowsUl.querySelectorAll("li.inbox-item").length, 160);
  assert.ok(doc.activeElement === btnB, "Enter after server search must keep focus on load-more button");
});
