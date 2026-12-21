import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeClassList(initial = "") {
  const set = new Set(String(initial || "").split(/\s+/).filter(Boolean));
  return {
    add: (...cs) => cs.forEach((c) => c && set.add(c)),
    remove: (...cs) => cs.forEach((c) => set.delete(c)),
    toggle: (c, force) => (force === undefined ? (set.has(c) ? (set.delete(c), false) : (set.add(c), true)) : (force ? (set.add(c), true) : (set.delete(c), false))),
    contains: (c) => set.has(c),
    toString: () => [...set].join(" "),
  };
}

function makeMockElement(tag, ownerDocument, attrs = {}, inner = "") {
  const attrMap = new Map();
  const dataset = {};
  const stats = ownerDocument._stats;
  const el = {
    tagName: tag.toUpperCase(),
    ownerDocument,
    parentNode: null,
    children: [],
    classList: makeClassList(attrs.class || ""),
    open: "open" in attrs,
    _inner: inner,
    _attrs: attrMap,
    _dataset: dataset,
    get className() { return this.classList.toString(); },
    set className(v) { this.classList = makeClassList(v); },
    get firstChild() { return this.children[0] || null; },
    get firstElementChild() { return this.children[0] || null; },
    get childElementCount() { return this.children.length; },
    get nextSibling() {
      if (!this.parentNode) return null;
      const i = this.parentNode.children.indexOf(this);
      return i >= 0 ? (this.parentNode.children[i + 1] || null) : null;
    },
    get dataset() { return this._datasetProxy; },
    get innerHTML() { return this._inner; },
    set innerHTML(v) {
      this._inner = String(v ?? "");
      this.children = [];
      if (this.tagName === "TEMPLATE") {
        stats.templateCalls++;
        stats.templateBytes += this._inner.length;
        this.content = { children: parseSimpleNodes(this._inner, ownerDocument) };
        Object.defineProperty(this.content, "firstElementChild", { get() { return this.children[0] || null; } });
      } else {
        stats.innerHTMLCalls++;
        for (const c of parseSimpleNodes(this._inner, ownerDocument)) {
          c.parentNode = this;
          this.children.push(c);
        }
      }
    },
    getAttribute(k) { return attrMap.has(k) ? attrMap.get(k) : null; },
    hasAttribute(k) { return attrMap.has(k); },
    setAttribute(k, v) {
      stats.attrWrites++;
      const s = String(v);
      attrMap.set(k, s);
      if (k === "class") this.classList = makeClassList(s);
      if (k === "open") this.open = true;
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        dataset[camel] = s;
      }
    },
    removeAttribute(k) {
      stats.attrWrites++;
      attrMap.delete(k);
      if (k === "open") this.open = false;
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        delete dataset[camel];
      }
    },
    append(...nodes) {
      for (const n of nodes) {
        if (!n) continue;
        if (n.parentNode) {
          const i = n.parentNode.children.indexOf(n);
          if (i >= 0) n.parentNode.children.splice(i, 1);
        }
        n.parentNode = this;
        this.children.push(n);
      }
    },
    insertBefore(node, ref) {
      if (node.parentNode) {
        const oldIdx = node.parentNode.children.indexOf(node);
        if (oldIdx >= 0) node.parentNode.children.splice(oldIdx, 1);
      }
      node.parentNode = this;
      const idx = ref ? this.children.indexOf(ref) : -1;
      if (idx >= 0) this.children.splice(idx, 0, node);
      else this.children.push(node);
      return node;
    },
    remove() {
      if (!this.parentNode) return;
      const i = this.parentNode.children.indexOf(this);
      if (i >= 0) this.parentNode.children.splice(i, 1);
      this.parentNode = null;
    },
    replaceWith(next) {
      if (!this.parentNode) return;
      const p = this.parentNode;
      const i = p.children.indexOf(this);
      if (i >= 0) {
        this.parentNode = null;
        if (next.parentNode) {
          const old = next.parentNode.children.indexOf(next);
          if (old >= 0) next.parentNode.children.splice(old, 1);
        }
        next.parentNode = p;
        p.children[i] = next;
      }
    },
    contains(target) {
      let cur = target;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    },
    querySelectorAll(sel) {
      const out = [];
      const visit = (node) => {
        for (const c of node.children) {
          if (matchesSimple(c, sel)) out.push(c);
          visit(c);
        }
      };
      visit(this);
      return out;
    },
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
  };
  for (const [k, v] of Object.entries(attrs)) {
    attrMap.set(k, v);
    if (k.startsWith("data-")) {
      const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      dataset[camel] = v;
    }
  }
  el._datasetProxy = new Proxy(dataset, {
    get(t, prop) { return t[prop]; },
    set(t, prop, val) {
      stats.attrWrites++;
      const s = String(val);
      t[prop] = s;
      const attr = "data-" + String(prop).replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());
      attrMap.set(attr, s);
      return true;
    },
    deleteProperty(t, prop) {
      stats.attrWrites++;
      delete t[prop];
      const attr = "data-" + String(prop).replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());
      attrMap.delete(attr);
      return true;
    },
  });
  return el;
}

function matchesSimple(el, sel) {
  if (sel === "details.session-prs[open]") return el.tagName === "DETAILS" && el.classList.contains("session-prs") && el.open;
  if (sel === "details.session-prs") return el.tagName === "DETAILS" && el.classList.contains("session-prs");
  if (sel === "details") return el.tagName === "DETAILS";
  if (sel === "iframe[data-sandbox-doc]") return el.tagName === "IFRAME" && el.hasAttribute("data-sandbox-doc");
  if (sel === ".msg.show-time") return el.classList.contains("msg") && el.classList.contains("show-time");
  if (sel.startsWith(".")) return el.classList.contains(sel.slice(1));
  return el.tagName === sel.toUpperCase();
}

// Minimal balanced-tag HTML parser for test fixtures (<div ...>, <li ...>, <details ...>, <summary>, <ul ...>, <span ...>).
function parseSimpleNodes(html, doc) {
  const roots = [];
  const stack = [];
  const re = /<\/([a-zA-Z0-9-]+)>|<([a-zA-Z0-9-]+)([^>]*)>/g;
  let m;
  while ((m = re.exec(html))) {
    if (m[1]) {
      const tag = m[1].toUpperCase();
      while (stack.length) {
        const top = stack.pop();
        if (top.tagName === tag) break;
      }
      continue;
    }
    const tag = m[2];
    const rawAttrs = m[3] || "";
    const selfClose = rawAttrs.trim().endsWith("/") || /^(img|br|hr|input)$/i.test(tag);
    const attrs = {};
    for (const am of rawAttrs.matchAll(/([a-zA-Z0-9:-]+)(?:\s*=\s*"([^"]*)")?/g)) {
      if (am[1] && am[1] !== "/") attrs[am[1]] = am[2] ?? "";
    }
    const node = makeMockElement(tag, doc, attrs);
    if (stack.length) {
      node.parentNode = stack[stack.length - 1];
      stack[stack.length - 1].children.push(node);
    } else {
      roots.push(node);
    }
    if (!selfClose) stack.push(node);
  }
  return roots;
}

function makeMockDocument() {
  const stats = { templateCalls: 0, templateBytes: 0, innerHTMLCalls: 0, attrWrites: 0 };
  const doc = {
    _stats: stats,
    activeElement: null,
    createElement(tag) { return makeMockElement(tag, doc); },
  };
  return doc;
}

// ─── 1. patchThreadRows dirty-only parsing & zero unchanged attribute writes ───
test("patchThreadRows parses only dirty rows into <template> and avoids touching unchanged rows", () => {
  const doc = makeMockDocument();
  const shared = {};
  const ctx = {
    document: doc,
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  };
  vm.runInNewContext(readWeb("app-main-chat-rows.js"), ctx);

  const box = doc.createElement("div");
  const makeRows = (count, overrideIdx = -1, overrideText = "") => Array.from({ length: count }, (_, i) => ({
    key: `msg:m-${i}`,
    sig: i === overrideIdx ? `sig-${i}-${overrideText}` : `sig-${i}`,
    html: `<div class="say" data-id="m-${i}"><div class="msg">message ${i === overrideIdx ? overrideText : i}</div></div>`,
    ptTopic: i % 10 === 0 ? "topic-a" : null,
    ptSeg: null,
    ptEnd: i % 10 === 9 ? "topic-a" : null,
  }));

  // Initial seed: 40 rows
  const initialRows = makeRows(40);
  shared.patchThreadRows(box, initialRows);
  assert.equal(box.children.length, 40);
  const snapshotNodes = [...box.children];

  // Re-patch with 0 changes: 0 template parses, 0 attribute writes
  doc._stats.templateCalls = 0;
  doc._stats.templateBytes = 0;
  doc._stats.attrWrites = 0;
  shared.patchThreadRows(box, initialRows);
  assert.equal(doc._stats.templateCalls, 0, "no-op redraw must not parse any template HTML");
  assert.equal(doc._stats.templateBytes, 0);
  assert.equal(doc._stats.attrWrites, 0, "no-op redraw must not write attributes on unchanged rows");

  // Append 1 tail row (41 total): only 1 row enters <template>, all 40 prior nodes keep identity and 0 attr writes
  const appendedRows = makeRows(41);
  doc._stats.templateCalls = 0;
  doc._stats.templateBytes = 0;
  doc._stats.attrWrites = 0;
  shared.patchThreadRows(box, appendedRows);
  assert.equal(box.children.length, 41);
  assert.equal(doc._stats.templateCalls, 1, "single tail append should parse exactly one dirty batch");
  assert.equal(doc._stats.templateBytes, appendedRows[40].html.length, "only the single new row HTML may be parsed");
  for (let i = 0; i < 40; i++) {
    assert.strictEqual(box.children[i], snapshotNodes[i], `unchanged row ${i} must keep DOM node identity`);
  }
  assert.ok(doc._stats.attrWrites <= 4, `only the new row should receive attribute writes, got ${doc._stats.attrWrites}`);

  // Mutate 1 middle row: only that 1 row is parsed, neighbors keep identity
  const editedRows = makeRows(41, 15, "updated");
  const prevTail = box.children[40];
  doc._stats.templateCalls = 0;
  doc._stats.templateBytes = 0;
  shared.patchThreadRows(box, editedRows);
  assert.equal(doc._stats.templateCalls, 1);
  assert.equal(doc._stats.templateBytes, editedRows[15].html.length);
  assert.notStrictEqual(box.children[15], snapshotNodes[15], "dirty row should be replaced");
  assert.strictEqual(box.children[14], snapshotNodes[14], "previous neighbor must stay untouched");
  assert.strictEqual(box.children[16], snapshotNodes[16], "next neighbor must stay untouched");
  assert.strictEqual(box.children[40], prevTail, "tail row must stay untouched");
});

// ─── 2. SSE super/state coalescing & dirty-domain gating ───
test("SSE connect coalesces bursty super+state frames to 1 rAF and gates cross-domain redraws", () => {
  let stream = null;
  const listeners = new Map();
  let rafQueue = [];
  const sideCalls = [];
  const chatCalls = [];

  const shared = {
    $: () => ({ className: "", hidden: true, addEventListener() {}, querySelectorAll: () => [] }),
    openES: () => { throw new Error("unexpected remote openES"); },
    remote: new Map(),
    hubs: [],
    draftStorage: { clear: async () => {} },
    store: { del() {} },
    workbench: { clearAnswers() {}, refreshAgenda() {} },
    normSup: (s) => ({ router: { status: "idle" }, entries: [], workers: [], pending: [], other_pending: [], leaders: [], ...s }),
    renderResourceAlerts() {},
    applyWorkbench() {},
    notifyPending() {},
    renderTaskPanel() {},
    renderSide() { sideCalls.push(Date.now()); },
    drawBehindFile(fn) { fn(); },
    renderBackgroundChat(opts) { chatCalls.push(opts); },
    superAtBottom: () => true,
    saveSuperRead() {},
    checkUpdates() {},
    jumpPinned: false,
    renderHead() {},
    bootGeneration: 1,
    reconcileClearPendingLocal() {},
    pruneSuperAsks() {},
    lifecycleChanged() {},
    dropPush: async () => {},
    dropSnap: async () => {},
    notifyDraftChange() {},
    title: (a) => a?.name || "",
    toast() {},
    isLocalRouter: () => false,
    isWorker: () => false,
    mutedAsksLocal: new Set(),
    pushOn: () => false,
  };

  class FakeES {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 2;
    constructor() { this.readyState = 1; stream = this; }
    addEventListener(type, fn) { listeners.set(type, fn); }
    close() { this.readyState = 2; }
  }

  const ctx = {
    EventSource: FakeES,
    document: { hidden: false, addEventListener() {} },
    window: { addEventListener() {} },
    navigator: { userAgent: "Linux Chrome/120" },
    location: { reload() {} },
    localStorage: {},
    console,
    setTimeout, clearTimeout, setInterval() {},
    requestAnimationFrame(fn) { rafQueue.push(fn); return rafQueue.length; },
    duomuChatUnread: {
      create: () => ({
        read: { id: "e1", latest: "e1" },
        receive(r) { if (r) this.read = r; },
        follow: () => true,
        seeLatest() {},
      }),
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  };
  vm.runInNewContext(readWeb("app-auth-state.js"), ctx);
  shared.view = "collie";
  shared.connect();
  const flushRAF = () => {
    const q = rafQueue;
    rafQueue = [];
    for (const fn of q) fn();
  };
  const emit = (kind, data) => listeners.get(kind)({ data: JSON.stringify(data) });

  const baseState = {
    ok: true,
    machines: [{ id: "", name: "hub", online: true, local: true }],
    agents: [
      { pane_id: "p1", name: "a1", status: "running", kind: "codex", cwd: "/w/1", machine: "" },
      { pane_id: "p2", name: "worker-1", status: "running", kind: "codex", cwd: "/w/2", machine: "" },
    ],
    shells: [],
  };
  const baseSup = {
    router: { status: "idle", replied: "2026-12-21T00:00:00Z" },
    entries: [{ id: "e1", role: "user", text: "hi" }],
    read: { id: "e1", latest: "e1" },
    workers: [{ name: "worker-1", status: "running", pane_id: "p2", created_at: "2026-12-21T00:00:00Z" }],
    pending: [],
    other_pending: [],
    leaders: [],
    queued: 0,
  };

  // Burst 12 interleaved super + state frames before rAF fires -> coalesced to 1 side + 1 chat render
  for (let i = 0; i < 12; i++) {
    emit("state", { ...baseState, agents: [{ ...baseState.agents[0], status: i % 2 ? "idle" : "running" }, baseState.agents[1]] });
    emit("super", { ...baseSup, entries: [...baseSup.entries, { id: "e" + (i + 2), role: "collie", text: "msg " + i }] });
  }
  assert.equal(sideCalls.length, 0, "renders must be coalesced into rAF, not synchronous per frame");
  assert.equal(chatCalls.length, 0);
  flushRAF();
  assert.equal(sideCalls.length, 1, "24 interleaved SSE frames must coalesce to 1 renderSide");
  assert.equal(chatCalls.length, 1, "24 interleaved SSE frames must coalesce to 1 renderBackgroundChat");

  // Chat-only super update (new message, same router/workers/pending) -> skips renderSide!
  sideCalls.length = 0;
  chatCalls.length = 0;
  emit("super", { ...baseSup, entries: [...baseSup.entries, { id: "e99", role: "collie", text: "tail only" }] });
  flushRAF();
  assert.equal(sideCalls.length, 0, "chat-only super frame must NOT trigger renderSide");
  assert.equal(chatCalls.length, 1, "chat-only super frame must update main chat");

  // Unrelated non-worker non-blocked agent status flip -> updates sidebar, skips main chat!
  sideCalls.length = 0;
  chatCalls.length = 0;
  emit("state", { ...baseState, agents: [{ ...baseState.agents[0], status: "done" }, baseState.agents[1]] });
  flushRAF();
  assert.equal(sideCalls.length, 1, "state update must refresh sidebar");
  assert.equal(chatCalls.length, 0, "unrelated non-worker/non-blocked agent flip must NOT redraw main chat");

  // Tracked worker status change or blocked dialog -> DOES refresh main chat!
  sideCalls.length = 0;
  chatCalls.length = 0;
  emit("state", { ...baseState, agents: [{ ...baseState.agents[0], status: "blocked", ask_sig: "ask-1" }, baseState.agents[1]] });
  flushRAF();
  assert.equal(sideCalls.length, 1);
  assert.equal(chatCalls.length, 1, "blocked agent transition must still redraw main chat");
});

// ─── 3. patchSessionGroups 2-level keyed DOM patching & .session-prs[open] survival ───
test("patchSessionGroups touches only dirty project groups/rows and preserves open .session-prs menus", () => {
  const dummyEl = () => ({
    classList: makeClassList(),
    style: { setProperty() {}, removeProperty() {} },
    addEventListener() {},
    setAttribute() {},
    removeAttribute() {},
    getAttribute: () => null,
    hasAttribute: () => false,
    querySelector: () => null,
    querySelectorAll: () => [],
    innerHTML: "",
    textContent: "",
    hidden: false,
  });
  const shared = {
    esc: (s) => String(s ?? ""),
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    ICON_PIN: "<svg></svg>",
    CTX_ICONS: { archive: "<svg></svg>" },
    $: () => dummyEl(),
    $$: () => [],
    store: { get: (_, d) => d, set() {} },
    narrow: () => false,
    state: { agents: [], shells: [], machines: [] },
    sup: { router: { status: "idle" }, workers: [] },
    sideQuery: "",
    sessionGitHTML: () => "",
    sessionWorktreeHTML: () => "",
    highlightSide: (s) => s,
    navCur: "",
    view: "collie",
  };
  let gitCalls = 0;
  shared.sessionGitHTML = (g) => { gitCalls++; return `<span class="git">${g.branch}</span>`; };

  const ctx = {
    document: { body: { classList: makeClassList() }, documentElement: { style: { setProperty() {}, removeProperty() {} } }, addEventListener() {}, title: "Duomu", activeElement: null },
    window: { addEventListener() {}, innerWidth: 1440 },
    addEventListener() {},
    innerWidth: 1440,
    ResizeObserver: class { observe() {} disconnect() {} },
    duomuMachines: { init() {}, choices: () => [], options: () => "" },
    duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  };
  vm.runInNewContext(readWeb("app-sidebar.js"), ctx);

  // Verify sideSessionHTML row memoization
  const pres = { name: "alpha", sub: "Codex", glyph: "C", dot: '<span class="dot running"></span>', git: { branch: "main" } };
  const opts = { id: "p1", key: "k1", pinned: false, archived: false, href: "#/p/p1", attrs: ' data-row="p1"', active: false };
  const h1 = shared.sideSessionHTML(pres, opts);
  const h2 = shared.sideSessionHTML(pres, opts);
  assert.equal(h1, h2);
  assert.equal(gitCalls, 1, "memoized sideSessionHTML must skip sessionGitHTML on identical inputs");
  const h3 = shared.sideSessionHTML({ ...pres, dot: '<span class="dot done"></span>' }, opts);
  assert.notEqual(h3, h1);
  assert.equal(gitCalls, 2, "changed dot status must invalidate sideSessionHTML cache");

  // Verify 2-level keyed patchSessionGroups
  const doc = makeMockDocument();
  const box = doc.createElement("div");
  const buildDescriptors = (dirtyGroup = -1, dirtyRowText = "") => Array.from({ length: 8 }, (_, g) => {
    const items = Array.from({ length: 3 }, (_, r) => {
      const id = `p-${g}-${r}`;
      const status = (g === dirtyGroup && r === 1) ? dirtyRowText : "running";
      const prMenu = (g === 0 && r === 0)
        ? `<details class="session-prs"><summary>2 PR</summary></details>`
        : "";
      const html = `<li class="srow"><a class="item" data-row="${id}">${status}</a>${prMenu}</li>`;
      return { key: "row:" + id, sig: shared.sideHashSig(html), html };
    });
    const summaryHTML = `<h2>proj-${g}</h2>`;
    const summarySig = shared.sideHashSig(summaryHTML);
    const listSig = shared.sideHashSig(items.map((it) => it.key + ":" + it.sig).join("\0"));
    return {
      kind: "group",
      fold: "p:proj-" + g,
      open: true,
      dflt: "0",
      cls: "group proj",
      offline: "",
      summaryTitle: "",
      summaryHTML,
      summarySig,
      archiveActionHTML: "",
      listClass: "list",
      listItems: items,
      listSig,
      derived: null,
      projects: null,
      sig: `p:proj-${g}|1|${summarySig}|${listSig}`,
      html: () => `<details class="group proj" data-fold="p:proj-${g}" data-dflt="0" open><summary>${summaryHTML}</summary><ul class="list">${items.map((it) => it.html).join("")}</ul></details>`,
    };
  });

  // Initial mount
  shared.patchSessionGroups(box, buildDescriptors());
  assert.equal(box.children.length, 8);
  const groupNodes = [...box.children];
  const prDetails = box.querySelector("details.session-prs");
  assert.ok(prDetails, "fixture must contain .session-prs");
  prDetails.open = true;

  // No-op patch: 0 template calls
  doc._stats.templateCalls = 0;
  doc._stats.templateBytes = 0;
  shared.patchSessionGroups(box, buildDescriptors());
  assert.equal(doc._stats.templateCalls, 0);

  // Dirty 1 row in group 5: only 1 <li> parsed, all 8 <details class="group"> keep identity, group 0's .session-prs stays open!
  const dirtyDescs = buildDescriptors(5, "done");
  doc._stats.templateCalls = 0;
  doc._stats.templateBytes = 0;
  shared.patchSessionGroups(box, dirtyDescs);
  assert.equal(doc._stats.templateCalls, 1, "only the 1 dirty row should be parsed");
  assert.equal(doc._stats.templateBytes, dirtyDescs[5].listItems[1].html.length, "only the 1 dirty <li> HTML may enter <template>");
  for (let g = 0; g < 8; g++) {
    assert.strictEqual(box.children[g], groupNodes[g], `group ${g} container must retain DOM identity`);
  }
  assert.equal(box.querySelector("details.session-prs").open, true, "open .session-prs menu must survive unrelated row updates");
});

// ─── 4. Static regression guards for polling/filter/rail/CSS optimizations ───
test("polling no-op guards, washRO rAF coalescing, incremental rail scrub bar, and narrowed :has() stay intact", () => {
  const extHist = readWeb("app-external-session-history.js");
  assert.match(extHist, /lastExtSig/, "loadExternal must skip no-op redraws when snapshot signature is unchanged");
  assert.match(extHist, /lastHistSig/, "loadHistory must skip no-op redraws when snapshot signature is unchanged");

  const topics = readWeb("app-topics.js");
  assert.match(topics, /new ResizeObserver\(\(\) => \{ if \(ready && washes\) scheduleWashes\(\); \}\)/, "washRO must coalesce through scheduleWashes");
  assert.match(topics, /if \(filter \|\| lastAppliedFilter\)/, "applyFilter must skip full child scans when filter is empty");

  const rail = readWeb("app-thread-rail.js");
  assert.match(rail, /function patchScrubBar\(/, "thread rail must incrementally patch #mts-bar instead of innerHTML rebuild");
  assert.doesNotMatch(rail, /scrubBar\.innerHTML\s*=/, "thread rail must not rebuild #mts-bar with innerHTML");

  const devCSS = readWeb("app-devices.css");
  assert.match(devCSS, /body\.show-main:has\(>\s*#app\s*>\s*\.main\s*>\s*#v-duomu:not\(\[hidden\]\)\)\s*>\s*#update-bar/, "mobile update-bar rule must use direct-child :has() chain");
});

// ─── 5. R1 P1-1: PR CI state/counts and diff additions/deletions invalidate sideSessionHTML cache ───
test("R1 P1-1: sideSessionHTML invalidates cache when only PR CI or additions/deletions change", () => {
  const dummyEl = () => ({
    classList: makeClassList(),
    style: { setProperty() {}, removeProperty() {} },
    addEventListener() {}, setAttribute() {}, removeAttribute() {},
    getAttribute: () => null, hasAttribute: () => false,
    querySelector: () => null, querySelectorAll: () => [],
    innerHTML: "", textContent: "", hidden: false,
  });
  const shared = {
    esc: (s) => String(s ?? ""),
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    ICON_PIN: "<svg></svg>",
    CTX_ICONS: { archive: "<svg></svg>" },
    $: () => dummyEl(),
    $$: () => [],
    store: { get: (_, d) => d, set() {} },
    narrow: () => false,
    state: { agents: [], shells: [], machines: [] },
    sup: { router: { status: "idle" }, workers: [] },
    sideQuery: "",
    highlightSide: (s) => s,
    navCur: "",
    view: "collie",
  };
  const ctx = {
    document: { body: { classList: makeClassList() }, documentElement: { style: { setProperty() {}, removeProperty() {} } }, addEventListener() {}, title: "Duomu", activeElement: null },
    window: { addEventListener() {}, innerWidth: 1440 },
    addEventListener() {},
    innerWidth: 1440,
    ResizeObserver: class { observe() {} disconnect() {} },
    duomuMachines: { init() {}, choices: () => [], options: () => "" },
    duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  };
  vm.runInNewContext(readWeb("app-sidebar-git.js"), ctx);
  vm.runInNewContext(readWeb("app-sidebar.js"), ctx);

  const makeRow = (prOverrides = {}) => ({
    name: "feat-row", sub: "Codex", glyph: "C", dot: '<span class="dot running"></span>',
    git: {
      branch: "feat/ci", worktree: "repo-a", main_worktree: false,
      prs: [
        {
          number: 101, state: "open", url: "https://github.com/org/repo/pull/101", title: "Fix CI",
          additions: 3, deletions: 1, ci: { state: "running", passed: 2, total: 4 },
          ...prOverrides,
        },
        {
          number: 102, state: "open", url: "https://github.com/org/repo/pull/102", title: "Other PR",
          additions: 10, deletions: 2, ci: { state: "ok", passed: 4, total: 4 },
        },
      ],
    },
  });
  const opts = { id: "p-ci", key: "k-ci", pinned: false, archived: false, href: "#/p/p-ci", attrs: ' data-row="p-ci"', active: false };

  const h0 = shared.sideSessionHTML(makeRow(), opts);
  assert.match(h0, /pr-ci-dot running/);
  assert.match(h0, /\+3<\/span>/);

  // Only ci.state changes (running -> fail) + additions changes (3 -> 42)
  const h1 = shared.sideSessionHTML(makeRow({ ci: { state: "fail", failed: 1, passed: 2, total: 4 }, additions: 42 }), opts);
  assert.notEqual(h1, h0, "PR CI state and additions change must invalidate sideSessionHTML cache");
  assert.match(h1, /pr-ci-dot fail/);
  assert.match(h1, /\+42<\/span>/);

  // Only ci.failed count changes (1 -> 3)
  const h2 = shared.sideSessionHTML(makeRow({ ci: { state: "fail", failed: 3, passed: 2, total: 4 }, additions: 42 }), opts);
  assert.notEqual(h2, h1, "PR CI failed count change must invalidate sideSessionHTML cache");
  assert.match(h2, /CI 3 失败/);

  // Only deletions changes (1 -> 19)
  const h3 = shared.sideSessionHTML(makeRow({ ci: { state: "fail", failed: 3, passed: 2, total: 4 }, additions: 42, deletions: 19 }), opts);
  assert.notEqual(h3, h2, "PR deletions change must invalidate sideSessionHTML cache");
  assert.match(h3, /-19<\/span>/);
});

// ─── Helper for SSE connect() domain-gating & scroll-intent tests ───
function createSSEFixture() {
  const listeners = new Map();
  let rafQueue = [];
  const sideCalls = [];
  const chatCalls = [];
  const state = { atBottom: true, seeLatestCalls: 0 };

  const shared = {
    $: () => ({ className: "", hidden: true, addEventListener() {}, querySelectorAll: () => [] }),
    openES: () => { throw new Error("unexpected remote openES"); },
    remote: new Map(),
    hubs: [],
    draftStorage: { clear: async () => {} },
    store: { del() {} },
    workbench: { clearAnswers() {}, refreshAgenda() {} },
    normSup: (s) => ({ router: { status: "idle" }, entries: [], workers: [], pending: [], other_pending: [], leaders: [], ...s }),
    renderResourceAlerts() {},
    applyWorkbench() {},
    notifyPending() {},
    renderTaskPanel() {},
    renderSide() { sideCalls.push(1); },
    drawBehindFile(fn) { fn(); },
    renderBackgroundChat(opts) { chatCalls.push(opts); },
    superAtBottom: () => state.atBottom,
    saveSuperRead() {},
    checkUpdates() {},
    jumpPinned: false,
    readingHistory: false,
    renderHead() {},
    bootGeneration: 1,
    reconcileClearPendingLocal() {},
    pruneSuperAsks() {},
    lifecycleChanged() {},
    dropPush: async () => {},
    dropSnap: async () => {},
    notifyDraftChange() {},
    title: (a) => a?.name || "",
    toast() {},
    isLocalRouter: () => false,
    isWorker: () => false,
    mutedAsksLocal: new Set(),
    pushOn: () => false,
  };

  class FakeES {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 2;
    constructor() { this.readyState = 1; }
    addEventListener(type, fn) { listeners.set(type, fn); }
    close() { this.readyState = 2; }
  }

  const unreadCtx = { window: {} };
  vm.runInNewContext(readWeb("chat-unread.js"), unreadCtx);
  const realCreate = unreadCtx.window.duomuChatUnread.create;

  const ctx = {
    EventSource: FakeES,
    document: { hidden: false, addEventListener() {} },
    window: { addEventListener() {} },
    navigator: { userAgent: "Linux Chrome/120" },
    location: { reload() {} },
    localStorage: {},
    console,
    setTimeout, clearTimeout, setInterval() {},
    requestAnimationFrame(fn) { rafQueue.push(fn); return rafQueue.length; },
    duomuChatUnread: {
      create() {
        const inst = realCreate();
        const origSeeLatest = inst.seeLatest.bind(inst);
        return {
          ...inst,
          get read() { return inst.read; },
          get unread() { return inst.unread; },
          seeLatest() { state.seeLatestCalls++; return origSeeLatest(); },
        };
      },
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  };
  vm.runInNewContext(readWeb("app-auth-state.js"), ctx);
  shared.view = "collie";
  shared.connect();
  const flushRAF = () => {
    const q = rafQueue;
    rafQueue = [];
    for (const fn of q) fn();
  };
  const emit = (kind, data) => listeners.get(kind)({ data: JSON.stringify(data) });
  return { shared, sideCalls, chatCalls, state, flushRAF, emit };
}

// ─── 6. R1 P1-2: supSideSig tracks router.human_turn, sup.worker_title, and worker recovery/ask flags ───
test("R1 P1-2: changing only router.human_turn, sup.worker_title, or worker recovery refreshes sidebar", () => {
  const { sideCalls, flushRAF, emit } = createSSEFixture();
  const baseSup = {
    quiet_chat: true,
    worker_title: "topic",
    router: { status: "working", replied: false, human_turn: false },
    entries: [{ id: "e1", role: "user", text: "hi" }],
    read: { id: "e1", latest: "e1", first_unread: "", unread: 0 },
    workers: [{ name: "w0", status: "working", pane_id: "p0", session: "s0", created_at: "2026-12-21T00:00:00Z" }],
    pending: [], other_pending: [], leaders: [], queued: 0,
  };
  emit("super", baseSup);
  flushRAF();

  sideCalls.length = 0;
  emit("super", { ...baseSup, router: { ...baseSup.router, human_turn: true } });
  flushRAF();
  assert.equal(sideCalls.length, 1, "P1-2: changing only router.human_turn must trigger renderSide");

  sideCalls.length = 0;
  emit("super", { ...baseSup, router: { ...baseSup.router, human_turn: true }, worker_title: "name" });
  flushRAF();
  assert.equal(sideCalls.length, 1, "P1-2: changing only sup.worker_title must trigger renderSide");

  sideCalls.length = 0;
  emit("super", {
    ...baseSup,
    router: { ...baseSup.router, human_turn: true },
    worker_title: "name",
    workers: [{ ...baseSup.workers[0], recovery: "retrying" }],
  });
  flushRAF();
  assert.equal(sideCalls.length, 1, "P1-2: changing only worker.recovery must trigger renderSide");
});

// ─── 7. R1 P1-3: stateChatSig tracks pane session and hub for workerOwnsPane/crew links ───
test("R1 P1-3: changing only a tracked worker pane session or hub refreshes main chat", () => {
  const { chatCalls, flushRAF, emit } = createSSEFixture();
  const baseSup = {
    router: { status: "idle" },
    entries: [{ id: "e1", role: "user", text: "hi" }],
    read: { id: "e1", latest: "e1", first_unread: "", unread: 0 },
    workers: [{ name: "w0", status: "working", pane_id: "p0", session: "s0", created_at: "2026-12-21T00:00:00Z" }],
    pending: [], other_pending: [], leaders: [], queued: 0,
  };
  const baseState = {
    ok: true,
    machines: [{ id: "", name: "hub", online: true, local: true }],
    agents: [{ pane_id: "p0", name: "w0", status: "working", kind: "codex", cwd: "/w/0", machine: "", session: "s0" }],
    shells: [],
  };
  emit("super", baseSup);
  emit("state", baseState);
  flushRAF();

  chatCalls.length = 0;
  emit("state", { ...baseState, agents: [{ ...baseState.agents[0], session: "s1" }] });
  flushRAF();
  assert.equal(chatCalls.length, 1, "P1-3: changing only tracked pane session must trigger renderBackgroundChat");

  chatCalls.length = 0;
  emit("state", { ...baseState, agents: [{ ...baseState.agents[0], session: "s1", hub: "remote-1" }] });
  flushRAF();
  assert.equal(chatCalls.length, 1, "P1-3: changing only tracked pane hub must trigger renderBackgroundChat");
});

// ─── 8. R1 P1-4: scrolling up before rAF flush cancels deferred scrollBottom and preserves anchor ───
test("R1 P1-4: scrolling up between SSE arrival and rAF flush never forces scrollBottom", () => {
  const { chatCalls, state, flushRAF, emit } = createSSEFixture();
  const baseSup = {
    router: { status: "idle" },
    entries: [{ id: "e1", role: "user", text: "hi" }],
    read: { id: "e1", latest: "e1", first_unread: "", unread: 0 },
    workers: [], pending: [], other_pending: [], leaders: [], queued: 0,
  };
  emit("super", baseSup);
  flushRAF();

  // Tail message arrives while at bottom, then user scrolls up 650px before rAF executes
  chatCalls.length = 0;
  state.seeLatestCalls = 0;
  state.atBottom = true;
  emit("super", {
    ...baseSup,
    entries: [...baseSup.entries, { id: "e2", role: "collie", text: "new tail" }],
    read: { id: "e1", latest: "e2", first_unread: "e2", unread: 1 },
  });
  state.atBottom = false;
  flushRAF();
  assert.equal(chatCalls.length, 1, "P1-4: queued tail message still renders");
  assert.notEqual(chatCalls[0]?.scrollBottom, true, "P1-4: up-scrolled viewport must NEVER be forced to scrollBottom");
  assert.equal(chatCalls[0]?.preserve, true, "P1-4: up-scrolled viewport must preserve reading anchor");
  assert.equal(state.seeLatestCalls, 0, "P1-4: unread tail must not be marked seen after user scrolled up");

  // Caught-up user staying at bottom through rAF still follows and marks latest seen
  chatCalls.length = 0;
  state.seeLatestCalls = 0;
  state.atBottom = true;
  emit("super", {
    ...baseSup,
    entries: [...baseSup.entries, { id: "e2", role: "collie", text: "new tail" }, { id: "e3", role: "collie", text: "tail 3" }],
    read: { id: "e2", latest: "e3", first_unread: "e3", unread: 1 },
  });
  flushRAF();
  assert.equal(chatCalls.length, 1);
  assert.equal(chatCalls[0]?.scrollBottom, true, "caught-up user still at bottom must auto-follow");
  assert.equal(state.seeLatestCalls, 1, "caught-up user still at bottom must mark latest seen");
});

// ─── 9. R2 P1: same-frame cross-device read receipt keeps live-at-bottom auto-follow ───
test("R2 P1: same-frame tail message + cross-device read receipt preserves bottom follow without breaking up-scroll guard", () => {
  const { chatCalls, state, flushRAF, emit } = createSSEFixture();
  const baseSup = {
    router: { status: "idle" },
    entries: [{ id: "e44", role: "user", text: "hi" }],
    read: { id: "e44", latest: "e44", first_unread: "", unread: 0 },
    workers: [], pending: [], other_pending: [], leaders: [], queued: 0,
  };
  emit("super", baseSup);
  flushRAF();

  // Case A: Tail message arrives while at bottom, then another device marks it
  // read in the SAME rAF frame while this viewport stays at bottom.
  chatCalls.length = 0;
  state.seeLatestCalls = 0;
  state.atBottom = true;
  const withTail = [...baseSup.entries, { id: "e45", role: "collie", text: "tail reply" }];
  emit("super", {
    ...baseSup,
    entries: withTail,
    read: { id: "e44", latest: "e45", first_unread: "e45", unread: 1 },
  });
  emit("super", {
    ...baseSup,
    entries: withTail,
    read: { id: "e45", latest: "e45", first_unread: "", unread: 0 },
  });
  flushRAF();
  assert.equal(chatCalls.length, 1, "R2 P1: two same-frame super events coalesce into one chat render");
  assert.notEqual(chatCalls[0]?.preserve, true, "R2 P1: same-frame cross-device read must NOT force preserve=true when viewport stays at bottom");
  assert.equal(chatCalls[0]?.scrollBottom, true, "R2 P1: live-at-bottom viewport must still stick to bottom");
  assert.equal(state.seeLatestCalls, 0, "R2 P1: already-read tail needs no redundant seeLatest()");

  // Case B: Same two frames arrive while at bottom, THEN user scrolls up 650px
  // before rAF fires -> must STILL preserve anchor and never pull back to bottom.
  chatCalls.length = 0;
  state.seeLatestCalls = 0;
  state.atBottom = true;
  const withTail2 = [...withTail, { id: "e46", role: "collie", text: "tail reply 2" }];
  emit("super", {
    ...baseSup,
    entries: withTail2,
    read: { id: "e45", latest: "e46", first_unread: "e46", unread: 1 },
  });
  emit("super", {
    ...baseSup,
    entries: withTail2,
    read: { id: "e46", latest: "e46", first_unread: "", unread: 0 },
  });
  state.atBottom = false;
  flushRAF();
  assert.equal(chatCalls.length, 1);
  assert.notEqual(chatCalls[0]?.scrollBottom, true, "R2 P1 + P1-4: up-scrolled viewport must NEVER be pulled to bottom");
  assert.equal(chatCalls[0]?.preserve, true, "R2 P1 + P1-4: up-scrolled viewport must preserve anchor");
});
