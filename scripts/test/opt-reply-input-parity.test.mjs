import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const shareStorageSrc = readFileSync(new URL("../../web/share-storage.js", import.meta.url), "utf8");
const markdownSrc = readFileSync(new URL("../../web/markdown.js", import.meta.url), "utf8");
const htmlSelSrc = readFileSync(new URL("../../web/html-selection.js", import.meta.url), "utf8");
const fileQuotesSrc = readFileSync(new URL("../../web/file-quotes.js", import.meta.url), "utf8");
const paneInputSrc = readFileSync(new URL("../../web/app-pane-input.js", import.meta.url), "utf8");
const composerDraftsSrc = readFileSync(new URL("../../web/app-composer-drafts.js", import.meta.url), "utf8");
const optComposeSrc = readFileSync(new URL("../../web/app-opt-compose.js", import.meta.url), "utf8");
const chatQuotesSrc = readFileSync(new URL("../../web/app-chat-quotes.js", import.meta.url), "utf8");
const fileFeedbackSrc = readFileSync(new URL("../../web/app-file-reader-feedback.js", import.meta.url), "utf8");

const flush = () => new Promise((r) => setImmediate(r));

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...c) => c.forEach((x) => set.add(x)),
    remove: (...c) => c.forEach((x) => set.delete(x)),
    toggle: (c, f) => (f === undefined ? (set.has(c) ? (set.delete(c), false) : (set.add(c), true)) : (f ? set.add(c) : set.delete(c), !!f)),
    contains: (c) => set.has(c),
  };
}

function makeEl(tag = "div", id = "", extra = {}) {
  const listeners = new Map();
  const attrs = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    id,
    hidden: false,
    disabled: false,
    value: "",
    textContent: "",
    innerHTML: "",
    placeholder: "",
    selectionStart: 0,
    selectionEnd: 0,
    scrollTop: 0,
    scrollHeight: 800,
    clientHeight: 500,
    style: {},
    dataset: {},
    className: "",
    classList: makeClassList(),
    isConnected: true,
    parentElement: null,
    _children: [],
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { ev.stopped = true; };
      ev.stopImmediatePropagation ||= () => { ev.immediateStopped = true; };
      ev.target ||= el;
      ev.currentTarget ||= el;
      ev.composedPath ||= () => [ev.target, el];
      for (const fn of listeners.get(type) || []) fn(ev);
      return ev;
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    focus() { el._focused = true; },
    blur() { el._blurred = true; },
    click() { el._clicked = true; },
    setSelectionRange(a, b) { el.selectionStart = a; el.selectionEnd = b; },
    append(...nodes) {
      for (const n of nodes) {
        if (n && typeof n === "object") {
          n.parentElement = el;
          el._children.push(n);
        }
      }
    },
    prepend(...nodes) {
      for (const n of [...nodes].reverse()) {
        if (n && typeof n === "object") {
          n.parentElement = el;
          el._children.unshift(n);
        }
      }
    },
    after(...nodes) {
      const parent = el.parentElement;
      if (!parent) return;
      const idx = parent._children.indexOf(el);
      const pos = idx >= 0 ? idx + 1 : parent._children.length;
      for (const n of nodes) {
        if (n && typeof n === "object") n.parentElement = parent;
      }
      parent._children.splice(pos, 0, ...nodes);
    },
    contains(t) { return t === el || el._children.some((c) => c === t || c?.contains?.(t)); },
    closest() { return null; },
    matches() { return false; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    getBoundingClientRect() { return { top: 0, bottom: el.clientHeight, left: 0, right: 600, width: 600, height: el.clientHeight }; },
    ...extra,
  };
  return el;
}

function createParityHarness({
  upload = async (url, { body }) => ({ ok: true, json: async () => ({ path: `/home/u/.collie/uploads/${body.name || "pasted.png"}` }) }),
  failSend = false,
  initialStorage = {},
  machine = "",
} = {}) {
  const storageMap = new Map(Object.entries(initialStorage));
  const sessionStorage = {
    getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
    setItem: (k, v) => storageMap.set(k, String(v)),
    removeItem: (k) => storageMap.delete(k),
  };

  const createdInputs = [];
  const docListeners = new Map();
  let quoteBarEl = null;
  let qdEl = null;
  const body = makeEl("body", "body");
  const appEl = makeEl("div", "app");
  const padEl = makeEl("div", "thread-collapse-pad");
  const scroller = makeEl("div", "scroller");
  const thread = makeEl("div", "super-thread", { parentElement: scroller });

  const topicDraft = makeEl("div", "super-topic-draft", { hidden: true });
  const optBar = makeEl("div", "opt-link-bar", { hidden: true });
  const optTarget = makeEl("button", "opt-link-target");
  const optText = makeEl("span", "opt-link-text");
  const optClose = makeEl("button", "opt-link-close");
  optBar.append(optTarget, optText, optClose);
  const filesBox = makeEl("div", "super-files", { hidden: true });
  const input = makeEl("textarea", "super-input", { placeholder: "告诉 Duomu 你要做什么…" });
  const attachBtn = makeEl("button", "super-attach");
  const sendBtn = makeEl("button", "super-send");
  const picker = makeEl("input", "super-picker", { files: [] });
  const cbox = makeEl("div", "super-cbox");
  cbox.append(topicDraft, optBar, filesBox, input, attachBtn, sendBtn);
  cbox.querySelector = (sel) => {
    if (sel === ".opt-link-bar") return optBar;
    if (sel === ".topic-draft") return topicDraft;
    return null;
  };

  const form = makeEl("form", "super-composer");
  form.append(cbox, picker);
  form.querySelector = (sel) => {
    if (sel === ".cbox") return cbox;
    if (sel === ".send") return sendBtn;
    if (sel === ".files") return filesBox;
    if (sel === 'input[type="file"]') return picker;
    if (sel === "textarea") return input;
    if (sel === ".attach") return attachBtn;
    if (sel.startsWith("[data-id=")) {
      const m = sel.match(/\[data-id="([^"]+)"\]/);
      if (m && qdEl?.innerHTML.includes(`data-id="${m[1]}"`)) {
        return makeEl("input", "note-" + m[1], { dataset: { id: m[1] } });
      }
      return null;
    }
    return null;
  };
  form.closest = (sel) => (sel === "[hidden]" ? null : null);
  form.requestSubmit = () => form.dispatch("submit");

  const bySel = {
    "#super-composer": form,
    "#super-input": input,
    "#opt-link-bar": optBar,
    "#opt-link-target": optTarget,
    "#opt-link-text": optText,
    "#opt-link-close": optClose,
    "#super-thread": thread,
    "#thread-collapse-pad": padEl,
    "#app": appEl,
  };

  const document = {
    activeElement: null,
    hidden: false,
    body,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { ev.stopped = true; };
      for (const fn of docListeners.get(type) || []) fn(ev);
      return ev;
    },
    createElement(tag) {
      const el = makeEl(tag);
      if (tag === "input") {
        el.files = [];
        createdInputs.push(el);
      }
      if (tag === "div") {
        const origAppend = el.append.bind(el);
        el.append = origAppend;
      }
      return el;
    },
    querySelector(sel) { return bySel[sel] || null; },
    querySelectorAll() { return []; },
  };

  let lastAttachMenu = null;
  const sends = [];
  const normalSends = [];
  const toasts = [];
  const revokedUrls = [];
  const uploads = [];
  let urlSeq = 0;

  const records = new Map();
  const shared = {
    $: (sel, root) => {
      if (root === form) return form.querySelector(sel);
      return bySel[sel] || null;
    },
    $$: () => [],
    esc: (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])),
    unesc: (s) => String(s),
    optWrite: null,
    pendingOpen: false,
    pendingSays: [],
    superScrollRAF: 0,
    duomuRestoreRAF: 0,
    activeDuomuRestore: null,
    view: "collie",
    localShareStateReady: false,
    thumbs: new Map(),
    thumbMeta: new Map(),
    LOCAL_PATH: "/collie-local/",
    IMG_EXT: /\.(png|jpe?g|gif|webp|svg)$/i,
    FILE_RE: /a^/,
    touchMQ: { matches: false, addEventListener() {} },
    narrowMQ: { matches: false, addEventListener() {} },
    narrow: () => false,
    scroller: (el) => el,
    ico: (n) => `<i data-ico="${n}"></i>`,
    chatEntries: () => [
      { id: "e0", role: "collie", at: "2026-12-09T08:15:00Z", text: "之前讨论过先走灰度和验包流程。" },
      { id: "e1", role: "collie", at: "2026-12-09T08:20:00Z", text: "旧的回滚脚本怎么处理？", options: ["留档", "删除"], topic: "发布" },
      { id: "e2", role: "collie", at: "2026-12-09T08:25:00Z", text: "发版窗口定什么时候？", options: ["今晚", "明早"] },
    ],
    plainLine: (s) => String(s).split("\n")[0],
    activePending: () => [{ id: "e1" }, { id: "e2" }],
    superDraft: () => form._selectDraft(),
    setReply() {},
    closeAttach() {},
    grow() {},
    composing: () => false,
    isSendKey: (e) => e.key === "Enter" && !e.shiftKey,
    markProgrammaticScroll() {},
    updateSuperJump() {},
    replayClass() {},
    jumpToEntry() { return Promise.resolve(); },
    toast(m, kind, opts) { toasts.push({ m, kind, opts }); },
    drawFeedback() { shared._feedbackDraws = (shared._feedbackDraws || 0) + 1; },
    describeFeedback: () => ({ name: "和 Duomu 对话" }),
    feedbackContext: () => "collie",
    openFile() {},
    onDraftChange(cb) { shared._draftChangeCbs.push(cb); },
    _draftChangeCbs: [],
    notifyDraftChange() {},
    renderSuper() {},
    seedImage() {},
    hubSuffix: () => "",
    hubOf: () => null,
    hubsLoaded: Promise.resolve(),
    routeReq: (path) => ({ url: path, hub: null }),
    untag: (m) => m,
    fmtSize: (n) => `${n}B`,
    shrinkImage: async (f) => f,
    openLightbox() {},
    copyText: async () => true,
    store: { get() {}, set() {}, del() {} },
    state: { machines: [] },
    async sendSuper(text, quote, ready, restore, flags) {
      const resolved = await ready;
      const entry = { text, resolved, quote, flags };
      sends.push(entry);
      if (failSend === "throw") throw new Error("network down");
      if (failSend === "receipt") {
        const mine = { re: { entry: quote?.entry }, answer: !!flags?.answer, text: resolved, receipt: { state: "failed" } };
        shared.pendingSays.push(mine);
        return mine;
      }
      const mine = { re: { entry: quote?.entry }, answer: !!flags?.answer, text: resolved, receipt: { state: "queued" } };
      shared.pendingSays.push(mine);
      return mine;
    },
  };

  let curSelectionText = "";
  const selectionObj = {
    isCollapsed: true,
    rangeCount: 0,
    anchorNode: null,
    toString: () => curSelectionText,
    removeAllRanges() { this.isCollapsed = true; this.rangeCount = 0; curSelectionText = ""; },
  };

  const windowObj = {
    sessionStorage,
    getSelection: () => selectionObj,
    addEventListener() {},
  };

  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document,
    window: windowObj,
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    navigator: { userAgent: "Desktop" },
    localStorage: {},
    crypto,
    AbortController,
    URL: {
      createObjectURL: () => `blob:mock-${++urlSeq}`,
      revokeObjectURL: (u) => revokedUrls.push(u),
    },
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    requestAnimationFrame: (fn) => fn(),
    cancelAnimationFrame() {},
    addEventListener() {},
    getSelection: () => selectionObj,
    MutationObserver: class { observe() {} },
    ResizeObserver: class { observe() {} },
    duomuIcons: { svg: (n) => `<svg data-icon="${n}"></svg>` },
    fetch: async (url, init) => {
      uploads.push({ url, body: init.body });
      return upload(url, init);
    },
    globalThis: {},
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        const exports = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        it.next();
      },
    },
  });
  ctx.window = ctx;
  ctx.globalThis = ctx;
  ctx.sessionStorage = sessionStorage;
  vm.runInContext(shareStorageSrc, ctx);
  ctx.duomuShareStorage.epoch = async () => 1;
  shared.openDrafts = () => ctx.duomuShareStorage.epoch();
  ctx.duomuShareStorage.draftIndex = async () => [];
  ctx.duomuShareStorage.getDraft = async (key) => records.get(key) || null;
  ctx.duomuShareStorage.writeDraft = async (key, _epoch, before, next, filesChanged) => {
    const rec = ctx.duomuShareStorage.patchDraft(records.get(key) || ctx.duomuShareStorage.emptyDraft(), before, next, filesChanged);
    if (ctx.duomuShareStorage.hasDraft(rec)) records.set(key, structuredClone(rec));
    else records.delete(key);
    return rec;
  };
  vm.runInContext(markdownSrc, ctx);
  vm.runInContext(htmlSelSrc, ctx);
  vm.runInContext(fileQuotesSrc, ctx);
  shared.fileQuotes = ctx.duomuFileQuotes;

  // Extract bindFiles from app-pane-input.js so we test the real attachment/paste/drop handler.
  const bfStart = paneInputSrc.indexOf("  function bindFiles(");
  const bfEnd = paneInputSrc.indexOf("  // Until its files are up,", bfStart);
  assert.ok(bfStart >= 0 && bfEnd > bfStart);
  const bindFiles = vm.runInContext(
    `(function(shared, openAttach, takePhoto, shrinkImage, fmtSize, RETRY_SVG) {\n${paneInputSrc.slice(bfStart, bfEnd)}\nreturn bindFiles;\n})`,
    ctx,
  )(shared, (_btn, actions) => { lastAttachMenu = actions; }, async () => null, shared.shrinkImage, shared.fmtSize, "<svg/>");
  shared.bindFiles = bindFiles;

  // Extract bindComposer + withFiles + withLocalFiles from app-composer-drafts.js.
  const cdStart = composerDraftsSrc.indexOf("  function withLocalFiles(");
  const cdEnd = composerDraftsSrc.indexOf('  bindComposer((0, shared.$)("#composer")', cdStart);
  assert.ok(cdStart >= 0 && cdEnd > cdStart);
  const bindComposer = vm.runInContext(
    `(function(shared) {\n${composerDraftsSrc.slice(cdStart, cdEnd)}\nreturn bindComposer;\n})`,
    ctx,
  )(shared);

  // Bind #super-composer using real bindComposer.
  bindComposer(
    form,
    input,
    async (draft, ready, owner, hasFiles) => {
      const resolved = await ready;
      normalSends.push({ draft, resolved, hasFiles, machine: owner.machine });
      return { receipt: { state: "queued" } };
    },
    () => machine,
    null,
    null,
    () => "",
  );
  qdEl = cbox._children.find((c) => c.className === "qd");
  assert.ok(qdEl, "fileQuotes.bindDraft must mount .qd inside .cbox");

  // Register real optCompose and chat-quotes.
  vm.runInContext(optComposeSrc, ctx);
  vm.runInContext(chatQuotesSrc, ctx);
  quoteBarEl = body._children.find((c) => c.className === "qbar chat-quote-bar");

  // Initialize normal draft.
  form._selectDraft();

  return {
    shared, form, cbox, topicDraft, optBar, qdEl, filesBox, input, attachBtn, sendBtn, picker, document,
    createdInputs, quoteBarEl, sends, normalSends, uploads, toasts, revokedUrls, storageMap,
    getLastAttachMenu: () => lastAttachMenu,
    async pickFile(fileObj) {
      attachBtn.dispatch("click");
      const menu = lastAttachMenu;
      assert.ok(menu, "clicking + must open attach menu");
      menu.files();
      picker.files = [fileObj];
      picker.dispatch("change");
      await flush();
      await flush();
    },
    async pickPhoto(fileObj) {
      attachBtn.dispatch("click");
      const menu = lastAttachMenu;
      assert.ok(menu, "clicking + must open attach menu");
      menu.photos();
      const photosInput = createdInputs[1];
      photosInput.files = [fileObj];
      photosInput.dispatch("change");
      await flush();
      await flush();
    },
    async pasteFiles(files) {
      const ev = { clipboardData: { files } };
      input.dispatch("paste", ev);
      await flush();
      await flush();
      return ev;
    },
    async pasteItems(items) {
      const ev = { clipboardData: { files: [], items } };
      input.dispatch("paste", ev);
      await flush();
      await flush();
      return ev;
    },
  };
}

test("DOM order places .qd below .topic-draft and .opt-link-bar so box-top strip stays flush", () => {
  const h = createParityHarness();
  const idxTopic = h.cbox._children.indexOf(h.topicDraft);
  const idxOpt = h.cbox._children.indexOf(h.optBar);
  const idxQd = h.cbox._children.indexOf(h.qdEl);
  const idxFiles = h.cbox._children.indexOf(h.filesBox);
  assert.ok(idxTopic >= 0 && idxOpt > idxTopic && idxQd > idxOpt && idxFiles > idxQd);
});

test("option reply + attach upload, delete, isolation from normal draft, and submit payload", async () => {
  const h = createParityHarness();
  await h.form._selectDraft().loading;

  // Put a normal draft file and text in main composer first.
  h.input.value = "主框草稿正文";
  h.input.dispatch("input");
  await h.pickFile({ name: "normal.txt", type: "text/plain", size: 42 });
  assert.equal(h.form._selectDraft().files.length, 1);
  assert.equal(h.filesBox.hidden, false);
  assert.match(h.filesBox.innerHTML, /normal\.txt/);

  // Enter option reply mode on e1 -> normal draft file MUST be isolated and hidden.
  h.shared.optCompose.link("e1", "main");
  assert.equal(h.cbox.classList.contains("linked"), true);
  assert.equal(h.filesBox.hidden, true);
  assert.equal(h.sendBtn.disabled, true);

  // Click + -> attach image to option reply draft.
  await h.pickPhoto({ name: "spec.png", type: "image/png", size: 512 });
  assert.equal(h.filesBox.hidden, false);
  assert.match(h.filesBox.innerHTML, /spec\.png/);
  assert.doesNotMatch(h.filesBox.innerHTML, /normal\.txt/);
  // Attachment alone enables Send button even without text!
  assert.equal(h.sendBtn.disabled, false);
  assert.equal(h.form._optDraft().files.length, 1);
  assert.equal(h.form._selectDraft().files.length, 1);
  assert.equal(h.shared.optCompose.draftOf("e1"), "1 个附件");

  // Delete attachment chip inside option reply box -> hides filesBox & disables Send again.
  h.filesBox.dispatch("click", {
    target: { closest: (s) => (s === "[data-rm]" ? { dataset: { rm: "0" } } : null) },
  });
  assert.equal(h.form._optDraft().files.length, 0);
  assert.equal(h.filesBox.hidden, true);
  assert.equal(h.sendBtn.disabled, true);
  assert.equal(h.revokedUrls.length, 1);

  // Re-attach file + type reply -> submit sends attachments + re + answer=true + pick=true.
  await h.pickFile({ name: "plan.pdf", type: "application/pdf", size: 1024 });
  h.input.value = "按这份方案留档";
  h.input.dispatch("input");
  await h.shared.optCompose.submit("main");

  assert.equal(h.sends.length, 1);
  assert.equal(h.sends[0].quote.entry, "e1");
  assert.equal(h.sends[0].flags.answer, true);
  assert.equal(h.sends[0].flags.pick, true);
  assert.equal(h.sends[0].resolved, "按这份方案留档\n\n附件：\n/home/u/.collie/uploads/plan.pdf");

  // After submit, normal composer draft (text + normal.txt) is restored completely untouched!
  assert.equal(h.shared.optCompose.isLinked("main"), false);
  assert.equal(h.input.value, "主框草稿正文");
  assert.equal(h.form._selectDraft().files.length, 1);
  assert.match(h.filesBox.innerHTML, /normal\.txt/);
});

test("option reply clipboard image paste (files & items) works while plain text paste is untouched", async () => {
  const h = createParityHarness();
  await h.form._selectDraft().loading;

  h.shared.optCompose.link("e1", "main");
  assert.equal(h.sendBtn.disabled, true);

  // Plain text paste is NOT prevented.
  const textEv = { clipboardData: { files: [], items: [{ kind: "string", type: "text/plain" }] } };
  h.input.dispatch("paste", textEv);
  assert.equal(textEv.defaultPrevented, undefined);
  assert.equal(h.form._optDraft().files.length, 0);

  // Image paste via clipboardData.files uploads into optDraft and enables Send.
  const imgEv = await h.pasteFiles([{ name: "clip-a.png", type: "image/png", size: 200 }]);
  assert.equal(imgEv.defaultPrevented, true);
  assert.equal(h.form._optDraft().files.length, 1);
  assert.match(h.filesBox.innerHTML, /clip-a\.png/);
  assert.equal(h.sendBtn.disabled, false);

  // Image paste via clipboardData.items (empty files list) also works.
  const itemEv = await h.pasteItems([
    { kind: "file", type: "image/png", getAsFile: () => ({ name: "clip-b.png", type: "image/png", size: 300 }) },
  ]);
  assert.equal(itemEv.defaultPrevented, true);
  assert.equal(h.form._optDraft().files.length, 2);

  // Attachment-only submit (empty textarea) sends both pasted images!
  await h.shared.optCompose.submit("main");
  assert.equal(h.sends.length, 1);
  assert.equal(
    h.sends[0].resolved,
    "附件：\n/home/u/.collie/uploads/clip-a.png\n/home/u/.collie/uploads/clip-b.png",
  );
  assert.equal(h.sends[0].quote.entry, "e1");
  assert.equal(h.sends[0].flags.answer, true);
  assert.equal(h.sends[0].flags.pick, true);
  assert.equal(h.form._selectDraft().files.length, 0);
});

test("option reply quote snippets mount without unlinking, edit notes, persist across reload, and submit with attachments", async () => {
  const h = createParityHarness();
  await h.form._selectDraft().loading;

  // Normal composer has its own quote snippet.
  const normalDraft = h.form._selectDraft();
  normalDraft.quotes.push({
    id: "q-normal",
    kind: "chat",
    entry: "e0",
    who: "Duomu",
    at: "2026-12-09T08:15:00Z",
    text: "主输入框引用片段",
    note: "",
  });
  h.form._refreshQuotes(normalDraft);
  assert.equal(h.qdEl.hidden, false);
  assert.match(h.qdEl.innerHTML, /主输入框引用片段/);

  // Link option reply e1 -> normal quote hidden, e1 starts with no quotes.
  h.shared.optCompose.link("e1", "main");
  assert.equal(h.qdEl.hidden, true);

  // Add chat quote snippet while linked (same path as app-chat-quotes apply()).
  const optDraft = h.form._optDraft();
  assert.ok(optDraft);
  const q1 = {
    id: "q-opt-1",
    kind: "chat",
    entry: "e0",
    who: "Duomu",
    at: "2026-12-09T08:15:00Z",
    text: "先走灰度和验包流程",
    note: "",
  };
  optDraft.quotes.push(q1);
  h.form._refreshQuotes(optDraft);
  h.form._revealQuote(q1.id);

  assert.equal(h.shared.optCompose.isLinked("main"), true);
  assert.equal(h.qdEl.hidden, false);
  assert.match(h.qdEl.innerHTML, /先走灰度和验包流程/);
  assert.doesNotMatch(h.qdEl.innerHTML, /主输入框引用片段/);
  assert.equal(h.sendBtn.disabled, false);

  // Edit per-quote remark via .qd input listener -> persisted to sessionStorage.
  h.qdEl.dispatch("input", { target: { dataset: { id: "q-opt-1" }, value: "这一步先跳过" } });
  assert.equal(optDraft.quotes[0].note, "这一步先跳过");
  assert.match(h.storageMap.get("duomu.optComposeQuotes.v1") || "", /这一步先跳过/);

  // Switch to e2 -> e1 quotes hidden; switch back to e1 -> restored.
  h.shared.optCompose.link("e2", "main");
  assert.equal(h.qdEl.hidden, true);
  assert.equal(h.shared.optCompose.draftOf("e1"), "1 段引用");
  h.shared.optCompose.link("e1", "main");
  assert.equal(h.qdEl.hidden, false);
  assert.match(h.qdEl.innerHTML, /这一步先跳过/);

  // Reload simulation: quotes survive in sessionStorage while drafts key stays untouched.
  const h2 = createParityHarness({ initialStorage: Object.fromEntries(h.storageMap) });
  assert.equal(h2.shared.optCompose.draftOf("e1"), "1 段引用");
  h2.shared.optCompose.link("e1", "main");
  assert.equal(h2.qdEl.hidden, false);
  assert.match(h2.qdEl.innerHTML, /先走灰度和验包流程/);
  assert.equal(h2.sendBtn.disabled, false);

  // Combine quote snippet + pasted image + text and submit!
  await h2.pasteFiles([{ name: "proof.png", type: "image/png", size: 256 }]);
  h2.input.value = "按这个结论推进";
  h2.input.dispatch("input");
  await h2.shared.optCompose.submit("main");

  assert.equal(h2.sends.length, 1);
  assert.equal(h2.sends[0].quote.entry, "e1");
  assert.equal(h2.sends[0].flags.answer, true);
  assert.equal(h2.sends[0].flags.pick, true);
  assert.match(h2.sends[0].resolved, /^\[引用 1\] 聊天消息 e0 · Duomu · \d{2}:\d{2}\n> 先走灰度和验包流程\n意见：这一步先跳过\n\n按这个结论推进\n\n附件：\n\/home\/u\/\.collie\/uploads\/proof\.png$/);
  assert.equal(h2.storageMap.has("duomu.optComposeQuotes.v1"), false);

  // Unlink on original harness -> normal composer quote is completely intact!
  h.shared.optCompose.unlink("close");
  assert.equal(h.qdEl.hidden, false);
  assert.match(h.qdEl.innerHTML, /主输入框引用片段/);
});

test("option reply failure rollback preserves text, uploaded files (without revoking thumbs), and quotes", async () => {
  const h = createParityHarness({ failSend: "receipt" });
  await h.form._selectDraft().loading;

  h.shared.optCompose.link("e1", "main");
  await h.pasteFiles([{ name: "retry-me.png", type: "image/png", size: 128 }]);
  const optDraft = h.form._optDraft();
  optDraft.quotes.push({
    id: "q-fail",
    kind: "chat",
    entry: "e0",
    who: "Duomu",
    at: "2026-12-09T08:15:00Z",
    text: "回滚后要保留这段引用",
    note: "留着",
  });
  h.form._refreshQuotes(optDraft);
  h.input.value = "失败回滚正文";
  h.input.dispatch("input");

  await h.shared.optCompose.submit("main");

  // Re-linked and all three restored; thumbnail object URL was NOT revoked.
  assert.equal(h.shared.optCompose.isLinked("main"), true);
  assert.equal(h.shared.optWrite.entry, "e1");
  assert.equal(h.input.value, "失败回滚正文");
  assert.equal(h.form._optDraft().files.length, 1);
  assert.equal(h.form._optDraft().files[0].name, "retry-me.png");
  assert.equal(h.form._optDraft().quotes.length, 1);
  assert.equal(h.form._optDraft().quotes[0].note, "留着");
  assert.equal(h.filesBox.hidden, false);
  assert.equal(h.qdEl.hidden, false);
  assert.equal(h.revokedUrls.length, 0);
});

test("main composer retains zero-regression upload, paste image, quote snippet, and submit flow", async () => {
  const h = createParityHarness();
  await h.form._selectDraft().loading;

  await h.pasteFiles([{ name: "main-clip.png", type: "image/png", size: 64 }]);
  const draft = h.form._selectDraft();
  draft.quotes.push({
    id: "q-main-1",
    kind: "chat",
    entry: "e0",
    who: "Duomu",
    at: "2026-12-09T08:15:00Z",
    text: "主框原文",
    note: "主框备注",
  });
  h.form._refreshQuotes(draft);
  h.input.value = "主框正文";
  h.input.dispatch("input");

  h.form.dispatch("submit");
  await flush();
  await flush();

  assert.equal(h.normalSends.length, 1);
  assert.equal(h.normalSends[0].hasFiles, true);
  assert.match(h.normalSends[0].resolved, /\[引用 1\] 聊天消息 e0 · Duomu · \d{2}:\d{2}\n> 主框原文\n意见：主框备注\n\n主框正文\n\n附件：\n\/home\/u\/\.collie\/uploads\/main-clip\.png$/);
});

test("chat-quotes and file-reader-feedback route quotes to active optDraft instead of unlinking", () => {
  assert.doesNotMatch(chatQuotesSrc, /optCompose\?\.isLinked\?\.\("main"\)\)\s*shared\.optCompose\.unlink\("quote"\)/);
  assert.match(chatQuotesSrc, /const optDraft = form\._optDraft\?\.\(\);/);
  assert.match(fileFeedbackSrc, /const feedbackDraft = \(t\) => t\?\.form\?\._optDraft\?\.\(\) \|\| t\?\.form\._draftFor\(t\.scope, t\.node\);/);
});

test("clicking a chat a.fpath while linked keeps the option reply draft and routes file quotes into it", async () => {
  const h = createParityHarness();
  await h.form._selectDraft().loading;

  h.shared.optCompose.link("e1", "main");
  assert.equal(h.shared.optCompose.isLinked("main"), true);

  // The chat file link lives in the message flow: outside the composer and outside #file-view
  // until the reader panel opens. A real browser resolves the IGNORE_OUTSIDE selector list.
  const fileLink = makeEl("a", "", {
    className: "fpath",
    dataset: { chatFile: "list.go" },
    closest(sel) { return String(sel).includes("a.fpath") ? fileLink : null; },
  });
  h.document.dispatch("pointerdown", { target: fileLink, clientX: 120, clientY: 220 });
  h.document.dispatch("click", { target: fileLink, clientX: 120, clientY: 220 });
  assert.equal(h.shared.optCompose.isLinked("main"), true);

  // The file reader's "引用到输入框" routes through feedbackDraft() -> form._optDraft() while linked.
  const fileQuote = {
    id: "q-file-1",
    kind: "file",
    machine: "",
    node: "local",
    path: "list.go",
    a: 1,
    b: 1,
    text: "package orders",
    at: "2026-12-09T08:30:00Z",
    version: "abc1234",
    note: "",
  };
  const optDraft = h.form._optDraft();
  optDraft.quotes.push(fileQuote);
  h.form._refreshQuotes(optDraft);
  h.form._revealQuote(fileQuote.id);

  assert.equal(h.form._optDraft().quotes.length, 1);
  assert.equal(h.form._selectDraft().quotes.length, 0);
  assert.match(h.qdEl.innerHTML, /list\.go/);
  assert.match(h.qdEl.innerHTML, /package orders/);

  // Control: an unrelated blank click outside still unlinks, proving the exemption stays scoped.
  const blank = makeEl("div", "blank-elsewhere");
  h.document.dispatch("pointerdown", { target: blank, clientX: 10, clientY: 10 });
  h.document.dispatch("click", { target: blank, clientX: 10, clientY: 10 });
  assert.equal(h.shared.optCompose.isLinked("main"), false);
  assert.equal(h.shared.optCompose.draftOf("e1"), "1 段引用");
  assert.equal(h.form._selectDraft().quotes.length, 0);
});
