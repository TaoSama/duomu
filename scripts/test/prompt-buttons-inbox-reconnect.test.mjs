import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const root = new URL("../../", import.meta.url);
const readWeb = (file) => readFileSync(new URL("web/" + file, root), "utf8");

// Minimal DOM model supporting tree queries, closest(), isConnected, dialog modal state,
// and DOM replacement to exercise web/app-prompt-buttons.js inbox preview lifecycle.
class FakeElement {
  constructor(tag, attrs = {}) {
    this.tagName = tag.toUpperCase();
    this.attrs = { ...attrs };
    this.dataset = {};
    this.children = [];
    this.parentElement = null;
    this.hidden = false;
    this.open = false;
    this.disabled = false;
    this.readOnly = false;
    this.value = "";
    this.textContent = "";
    this._innerHTML = "";
    this.listeners = new Map();
    this.classList = {
      set: new Set(String(attrs.class || "").split(/\s+/).filter(Boolean)),
      add: (...cs) => cs.forEach((c) => this.classList.set.add(c)),
      remove: (...cs) => cs.forEach((c) => this.classList.set.delete(c)),
      toggle: (c, force) => {
        if (force === undefined) {
          if (this.classList.set.has(c)) this.classList.set.delete(c);
          else this.classList.set.add(c);
        } else if (force) this.classList.set.add(c);
        else this.classList.set.delete(c);
      },
      contains: (c) => this.classList.set.has(c),
    };
    for (const [k, v] of Object.entries(attrs)) {
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        this.dataset[camel] = String(v);
      }
    }
  }
  get isConnected() {
    let cur = this;
    while (cur) {
      if (cur._isRoot) return true;
      cur = cur.parentElement;
    }
    return false;
  }
  get innerHTML() { return this._innerHTML; }
  set innerHTML(val) {
    this._innerHTML = String(val ?? "");
    this.children = [];
    // Parse preview footer buttons with data-preview-action for click testing.
    for (const m of this._innerHTML.matchAll(/data-preview-action="([^"]+)"/g)) {
      const btn = new FakeElement("button", { "data-preview-action": m[1] });
      this.append(btn);
    }
  }
  append(...nodes) {
    for (const n of nodes) {
      if (!n) continue;
      if (n.parentElement) {
        n.parentElement.children = n.parentElement.children.filter((c) => c !== n);
      }
      n.parentElement = this;
      this.children.push(n);
    }
  }
  remove() {
    if (!this.parentElement) return;
    this.parentElement.children = this.parentElement.children.filter((c) => c !== this);
    this.parentElement = null;
  }
  replaceChildren(...nodes) {
    for (const c of this.children) c.parentElement = null;
    this.children = [];
    this.append(...nodes);
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "hidden") this.hidden = true;
    if (k.startsWith("data-")) {
      const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[camel] = String(v);
    }
  }
  removeAttribute(k) {
    delete this.attrs[k];
    if (k === "hidden") this.hidden = false;
  }
  getAttribute(k) {
    return Object.hasOwn(this.attrs, k) ? this.attrs[k] : null;
  }
  hasAttribute(k) {
    if (k === "hidden") return !!this.hidden || Object.hasOwn(this.attrs, "hidden");
    return Object.hasOwn(this.attrs, k);
  }
  addEventListener(type, fn) {
    if (!this.listeners.has(type)) this.listeners.set(type, []);
    this.listeners.get(type).push(fn);
  }
  dispatchEvent(ev) {
    const list = this.listeners.get(ev.type) || [];
    for (const fn of list) fn(ev);
    return true;
  }
  focus() { this._focused = true; }
  setSelectionRange() {}
  showModal() { this.open = true; }
  close() { this.open = false; }
  matches(selector) {
    for (const raw of selector.split(",").map((s) => s.trim()).filter(Boolean)) {
      if (this._matchesSimple(raw)) return true;
    }
    return false;
  }
  _matchesSimple(sel) {
    let rest = sel;
    const tagMatch = rest.match(/^([a-zA-Z0-9_-]+)/);
    if (tagMatch) {
      if (this.tagName !== tagMatch[1].toUpperCase()) return false;
      rest = rest.slice(tagMatch[1].length);
    }
    for (const m of rest.matchAll(/#([a-zA-Z0-9_-]+)/g)) {
      if (this.attrs.id !== m[1]) return false;
    }
    for (const m of rest.matchAll(/\.([a-zA-Z0-9_-]+)/g)) {
      if (!this.classList.contains(m[1])) return false;
    }
    for (const m of rest.matchAll(/\[([^=\]]+)(?:="([^"]*)")?\]/g)) {
      const [, attr, want] = m;
      if (!this.hasAttribute(attr)) return false;
      if (want !== undefined && String(this.attrs[attr]) !== want) return false;
    }
    return true;
  }
  closest(selector) {
    let cur = this;
    while (cur) {
      if (cur.matches(selector)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }
  querySelector(selector) {
    for (const part of selector.split(",").map((s) => s.trim()).filter(Boolean)) {
      const found = this._queryDescendant(part);
      if (found) return found;
    }
    return null;
  }
  _queryDescendant(sel) {
    for (const child of this.children) {
      if (child.matches(sel)) return child;
      const deep = child._queryDescendant(sel);
      if (deep) return deep;
    }
    return null;
  }
  querySelectorAll(selector) {
    const out = [];
    const walk = (node) => {
      for (const child of node.children) {
        if (child.matches(selector)) out.push(child);
        walk(child);
      }
    };
    walk(this);
    return out;
  }
}

function createHarness() {
  const rootEl = new FakeElement("body");
  rootEl._isRoot = true;
  const inboxDetail = new FakeElement("div", { id: "inbox-detail" });
  rootEl.append(inboxDetail);

  const docListeners = new Map();
  let previewDialog = null;
  let dialogCount = 0;
  const document = {
    body: rootEl,
    documentElement: new FakeElement("html"),
    createElement(tag) {
      const el = new FakeElement(tag);
      if (tag === "dialog") {
        const idx = dialogCount++;
        if (idx === 0) {
          previewDialog = el;
          const head = new FakeElement("header", { class: "sheet-head" });
          const heading = new FakeElement("h3", { id: "prompt-result-sheet-title" });
          const badge = new FakeElement("span", { class: "prompt-result-meta muted" });
          const closeBtn = new FakeElement("button", { "data-preview-action": "close" });
          head.append(heading, badge, closeBtn);
          const body = new FakeElement("div", { class: "sheet-body session-markdown msg" });
          const lark = new FakeElement("div", { class: "pb-lark-panel" });
          const foot = new FakeElement("footer", { class: "sheet-foot" });
          Object.defineProperty(el, "innerHTML", {
            get() { return ""; },
            set() { el.replaceChildren(head, body, lark, foot); },
          });
        } else {
          const head = new FakeElement("header", { class: "sheet-head" });
          const title = new FakeElement("h3", { id: "prompt-finder-title" });
          const closeBtn = new FakeElement("button", { "data-finder-close": "" });
          head.append(title, closeBtn);
          const search = new FakeElement("input", { "data-finder-query": "" });
          const list = new FakeElement("div", { class: "sheet-body prompt-finder-list" });
          const foot = new FakeElement("footer", { class: "sheet-foot prompt-finder-foot" });
          Object.defineProperty(el, "innerHTML", {
            get() { return ""; },
            set() { el.replaceChildren(head, search, list, foot); },
          });
        }
      }
      return el;
    },
    querySelector: (sel) => {
      if (sel === "#inbox-detail") return inboxDetail;
      return rootEl.querySelector(sel);
    },
    querySelectorAll: (sel) => rootEl.querySelectorAll(sel),
    addEventListener: (type, fn) => {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
  };

  let pendingFetchResolve = null;
  const abortedSignals = [];
  const fetch = (_url, opts) => new Promise((resolve, reject) => {
    opts?.signal?.addEventListener?.("abort", () => {
      abortedSignals.push(true);
      reject(Object.assign(new Error("aborted"), { name: "AbortError" }));
    });
    pendingFetchResolve = (reply) => resolve({
      ok: true,
      headers: { get: () => "application/json" },
      json: async () => ({ reply, engine: "router", model: "test-model" }),
    });
  });

  const shared = {
    $: (sel) => document.querySelector(sel),
    ico: (n) => `<svg>${n}</svg>`,
    signOutVersion: 1,
    view: "auto",
    inboxCur: "larkx:oc_1",
    inboxTopicContext: "",
    topicReaderName: "",
    asideOwner: () => "super",
    asideCarryTarget: () => ({ toDuomu: true }),
    asideErrorMessage: (err) => err?.message || "err",
    trackOverlay() {},
    untrackOverlay() {},
    md: (s) => `<p>${s}</p>`,
    esc: (s) => String(s ?? ""),
    toast() {},
    api: async () => ({ items: [] }),
    githubInbox: { current: () => undefined },
  };

  const win = {
    duomuRichText: { replaceThread: (el, html) => { el.textContent = html; } },
    duomuPromptLibrary: {
      fields: () => [],
      append: (cur, next) => (cur ? cur + "\n" + next : next),
    },
    duomuIcons: { svg: (n) => `<svg>${n}</svg>` },
  };
  vm.runInNewContext(readWeb("prompt-buttons-presets.js"), { window: win });
  vm.runInNewContext(readWeb("prompt-buttons.js"), { window: win });

  // Register a preview-mode item mounted on inbox for testing.
  win.duomuPromptButtons.applyConfig({
    revision: 1,
    items: [
      ...win.duomuPromptButtons.DEFAULT_PRESETS,
      {
        id: "inbox-preview-test",
        builtin: false,
        enabled: true,
        rank: 500,
        label: "拟草稿预览",
        prompt: "起草回复",
        icon: "sparkles",
        tone: "language",
        mode: "preview",
        mounts: { dock: "none", inbox: "duomu", selection: true },
      },
    ],
  });

  let mod;
  const ctx = {
    window: win,
    globalThis: {},
    document,
    fetch,
    AbortController,
    Event: class FakeEvent { constructor(type) { this.type = type; } },
    CSS: { escape: (s) => String(s) },
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuPromptLibrary: win.duomuPromptLibrary,
    duomuIcons: win.duomuIcons,
    addEventListener() {},
    requestAnimationFrame: (fn) => fn(),
    setTimeout,
    clearTimeout,
    setInterval: () => 1,
    clearInterval: () => {},
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb("app-prompt-buttons.js"), ctx);
  const gen = mod(shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
  gen.next();

  return {
    shared,
    inboxDetail,
    get dialog() { return previewDialog; },
    resolvePreview: (reply) => pendingFetchResolve(reply),
    abortedSignals,
  };
}

function mountConvCard(inboxDetail, convId, { alertWatch = false } = {}) {
  const card = new FakeElement("div", { class: "card conv-card", "data-conv-id": convId });
  const dock = new FakeElement("div", { class: "conv-dock", "data-mode": "collie" });
  const cbox = new FakeElement("div", { class: "cbox conv-cbox" });
  const textarea = new FakeElement("textarea", { "data-conv-input": "" });
  if (alertWatch) {
    const details = new FakeElement("details", { class: "wb-conv-watch-options" });
    details.open = false;
    details.append(textarea);
    cbox.append(details);
    dock.append(cbox);
    card.append(dock);
    inboxDetail.replaceChildren(card);
    return { card, textarea, details };
  }
  cbox.append(textarea);
  dock.append(cbox);
  card.append(dock);
  inboxDetail.replaceChildren(card);
  return { card, textarea, details: null };
}

test("inbox shortcut preview reconnects to live textarea after background poll replaces DOM", async () => {
  const h = createHarness();
  const first = mountConvCard(h.inboxDetail, "larkx:oc_1", { alertWatch: true });

  // Open preview while bound to the first textarea.
  const actPromise = h.shared.promptAction("inbox-preview-test", "收到消息正文", "super", first.textarea);
  assert.equal(h.dialog.open, true);

  // Background poll replaces the entire card/dock for the SAME conversation while preview is loading.
  const redrawn = mountConvCard(h.inboxDetail, "larkx:oc_1", { alertWatch: true });
  assert.equal(first.textarea.isConnected, false);
  assert.equal(redrawn.textarea.isConnected, true);

  // syncPromptButtons during same-conversation poll redraw must keep preview open.
  h.shared.syncPromptButtons();
  assert.equal(h.dialog.open, true);

  // Preview finishes -> footer must still include the "draft" (塞回输入框) button!
  h.resolvePreview("建议回复：已收到，马上跟进。");
  await actPromise;
  const draftBtn = h.dialog.querySelector('[data-preview-action="draft"]');
  assert.ok(draftBtn, "Add-to-composer button must remain present after background DOM replacement");

  // Even if another background poll replaces the DOM again before clicking draft, clicking reconnects!
  const redrawnAgain = mountConvCard(h.inboxDetail, "larkx:oc_1", { alertWatch: true });
  assert.equal(redrawnAgain.details.open, false);
  for (const fn of h.dialog.listeners.get("click") || []) {
    await fn({ target: draftBtn });
  }
  assert.equal(h.dialog.open, false);
  assert.equal(redrawnAgain.details.open, true, "closed alert details must expand when writing draft");
  assert.equal(redrawnAgain.textarea.value, "建议回复：已收到，马上跟进。");
});

test("switching or closing inbox conversation closes stale shortcut preview and aborts request", async () => {
  const h = createHarness();
  const conv1 = mountConvCard(h.inboxDetail, "larkx:oc_1");

  const actPromise = h.shared.promptAction("inbox-preview-test", "会话 1 正文", "super", conv1.textarea);
  assert.equal(h.dialog.open, true);

  // Switch to a different conversation -> syncPromptButtons closes the old preview and aborts fetch.
  h.shared.inboxCur = "larkx:oc_2";
  mountConvCard(h.inboxDetail, "larkx:oc_2");
  h.shared.syncPromptButtons();
  await actPromise;
  assert.equal(h.dialog.open, false, "switching conversation must close previous preview");
  assert.equal(h.abortedSignals.length, 1, "in-flight preview request must be aborted on switch");
});

test("doc card and GitHub card previews also reconnect on poll redraw and close on item switch", async () => {
  const h = createHarness();
  const mountDoc = (docId, draftKey = "comment_1:collie") => {
    const card = new FakeElement("article", { class: "card conv-card doc-card", "data-doc-card": docId });
    const cbox = new FakeElement("div", { class: "doc-editor cbox" });
    const textarea = new FakeElement("textarea", { "data-doc-input": "", "data-doc-draft": draftKey });
    cbox.append(textarea);
    card.append(cbox);
    h.inboxDetail.replaceChildren(card);
    return { card, textarea };
  };

  h.shared.inboxCur = "larkx:doc_1";
  const doc1 = mountDoc("larkx:doc_1", "comment_1:collie");
  const docPromise = h.shared.promptAction("inbox-preview-test", "文档评论正文", "super", doc1.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);

  // Simulate patchDocumentCard -> replaceDocumentCard replacing the doc card node for the SAME draft key.
  const doc1Redrawn = mountDoc("larkx:doc_1", "comment_1:collie");
  assert.equal(doc1.textarea.isConnected, false);
  h.shared.syncPromptButtons();
  assert.equal(h.dialog.open, true);
  h.resolvePreview("文档回复草稿");
  await docPromise;
  const draftBtn = h.dialog.querySelector('[data-preview-action="draft"]');
  assert.ok(draftBtn, "doc card preview must retain draft button after replaceDocumentCard");
  for (const fn of h.dialog.listeners.get("click") || []) {
    await fn({ target: draftBtn });
  }
  assert.equal(doc1Redrawn.textarea.value, "文档回复草稿");

  // GitHub item reconnects on same-item poll redraw and closes on item switch (including when DOM redraw is skipped).
  let ghCur = { id: "gh:101" };
  h.shared.githubInbox = { current: () => ghCur };
  const mountGh = (id) => {
    const card = new FakeElement("div", { class: "card conv-card gh-card", "data-gh-current": id });
    const cbox = new FakeElement("div", { class: "cbox conv-cbox" });
    const textarea = new FakeElement("textarea", { "data-gh-input": "" });
    cbox.append(textarea);
    card.append(cbox);
    h.inboxDetail.replaceChildren(card);
    return { card, textarea };
  };
  const gh1 = mountGh("gh:101");
  const ghSamePromise = h.shared.promptAction("inbox-preview-test", "PR 101 正文", "super", gh1.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);
  // Same item redrawn during poll -> preview stays open and reconnects to live textarea.
  const gh1Redrawn = mountGh("gh:101");
  assert.equal(gh1.textarea.isConnected, false);
  h.shared.syncPromptButtons();
  assert.equal(h.dialog.open, true);
  h.resolvePreview("PR 101 评论草稿");
  await ghSamePromise;
  const ghDraftBtn = h.dialog.querySelector('[data-preview-action="draft"]');
  assert.ok(ghDraftBtn, "same GitHub item poll redraw must retain draft button");
  for (const fn of h.dialog.listeners.get("click") || []) {
    await fn({ target: ghDraftBtn });
  }
  assert.equal(gh1Redrawn.textarea.value, "PR 101 评论草稿");

  // Background poll switches githubInbox.current() to another item object while skipping DOM redraw (stale card still in DOM).
  const gh1Again = mountGh("gh:101");
  const ghSwitchPromise = h.shared.promptAction("inbox-preview-test", "PR 101 正文", "super", gh1Again.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);
  ghCur = { id: "gh:202" };
  // Deliberately do NOT replace DOM card to mirror githubInbox.draw() skipping redraw on poll.
  h.shared.syncPromptButtons();
  await ghSwitchPromise;
  assert.equal(h.dialog.open, false, "switching GitHub item object must close stale preview even when DOM redraw is skipped");

  // Background poll clears githubInbox.current() to undefined while skipping DOM redraw.
  ghCur = { id: "gh:202" };
  const gh2 = mountGh("gh:202");
  const ghClearPromise = h.shared.promptAction("inbox-preview-test", "PR 202 正文", "super", gh2.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);
  ghCur = undefined;
  h.shared.syncPromptButtons();
  await ghClearPromise;
  assert.equal(h.dialog.open, false, "clearing GitHub item (undefined) must close stale preview even when DOM redraw is skipped");

  // Already-resolved preview refuses to fill textarea if current GitHub item switched without DOM redraw.
  ghCur = { id: "gh:303" };
  const gh3 = mountGh("gh:303");
  const ghResolvedPromise = h.shared.promptAction("inbox-preview-test", "PR 303 正文", "super", gh3.textarea, null, null, { surface: "selection" });
  h.resolvePreview("PR 303 过期结果");
  await ghResolvedPromise;
  assert.equal(h.dialog.open, true);
  const staleGhDraftBtn = h.dialog.querySelector('[data-preview-action="draft"]');
  ghCur = { id: "gh:404" };
  for (const fn of h.dialog.listeners.get("click") || []) {
    await fn({ target: staleGhDraftBtn });
  }
  assert.equal(h.dialog.open, false, "clicking draft after GitHub item switch must close stale preview");
  assert.equal(gh3.textarea.value, "", "stale GitHub preview must never write into input after item switch");
});

test("doc comment refresh downgrading to a notification closes stale preview and never fills another notice draft", async () => {
  const h = createHarness();
  const mountDoc = (docId, draftKey) => {
    const card = new FakeElement("article", { class: "card conv-card doc-card", "data-doc-card": docId });
    const cbox = new FakeElement("div", { class: "doc-editor cbox" });
    const textarea = new FakeElement("textarea", { "data-doc-input": "", "data-doc-draft": draftKey });
    cbox.append(textarea);
    card.append(cbox);
    h.inboxDetail.replaceChildren(card);
    return { card, textarea };
  };

  // Case 1: In-flight preview on comment_1:collie; background refresh downgrades card to notice:msg_2:collie.
  h.shared.inboxCur = "larkx:doc_1";
  const commentDoc = mountDoc("larkx:doc_1", "comment_1:collie");
  const p1 = h.shared.promptAction("inbox-preview-test", "评论 1 正文", "super", commentDoc.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);

  const downgradedNotice = mountDoc("larkx:doc_1", "notice:msg_2:collie");
  h.shared.syncPromptButtons();
  await p1;
  assert.equal(h.dialog.open, false, "downgrading comment draft to notification draft must close stale preview");
  assert.equal(h.abortedSignals.length, 1, "in-flight preview request must abort on doc draft target change");
  assert.equal(downgradedNotice.textarea.value, "", "notification draft must stay untouched");

  // Case 2: Preview already rendered for notice:msg_1:collie; card switches to notice:msg_2:collie before click.
  const notice1 = mountDoc("larkx:doc_1", "notice:msg_1:collie");
  const p2 = h.shared.promptAction("inbox-preview-test", "通知 1 正文", "super", notice1.textarea, null, null, { surface: "selection" });
  h.resolvePreview("发给通知 1 的交办草稿");
  await p2;
  assert.equal(h.dialog.open, true);
  const draftBtn = h.dialog.querySelector('[data-preview-action="draft"]');
  assert.ok(draftBtn, "preview for notice 1 should render draft button before target switch");

  // Replace DOM with another notice draft without calling syncPromptButtons first -> clicking draft must refuse and close.
  const notice2 = mountDoc("larkx:doc_1", "notice:msg_2:collie");
  for (const fn of h.dialog.listeners.get("click") || []) {
    await fn({ target: draftBtn });
  }
  assert.equal(h.dialog.open, false, "clicking draft after notice change must close stale preview");
  assert.equal(notice2.textarea.value, "", "stale preview must NEVER write into another notice draft");

  // Case 3: In-flight preview finishes AFTER card downgraded without syncPromptButtons -> requestPreview closes it.
  const commentDoc2 = mountDoc("larkx:doc_1", "comment_2:collie");
  const p3 = h.shared.promptAction("inbox-preview-test", "评论 2 正文", "super", commentDoc2.textarea, null, null, { surface: "selection" });
  assert.equal(h.dialog.open, true);
  const notice3 = mountDoc("larkx:doc_1", "notice:msg_3:collie");
  h.resolvePreview("评论 2 过期草稿");
  await p3;
  assert.equal(h.dialog.open, false, "completed preview whose doc draft target changed must close immediately");
  assert.equal(notice3.textarea.value, "");
});
