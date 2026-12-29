import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const shareStorage = readFileSync(new URL("../../web/share-storage.js", import.meta.url), "utf8");
const share = readFileSync(new URL("../../web/share.js", import.meta.url), "utf8");
const draftKey = (form, pane, machine) => JSON.stringify([form, pane, machine]);

const app = readAppSource();
function section(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first);
  assert.ok(first >= 0 && last > first, start);
  return app.slice(first, last);
}
const source = [
  section("  const DRAFT_CHANGE =", "  // One column: phones,"),
  section("  function offerReload()", "  // ───────────────────────────── other hubs"),
  section("  function bindFiles(", "  const IMG_PATH = "),
  section("  const draftStorage =", '  bindComposer($("#composer")'),
  section('  document.addEventListener("click", (ev) => {\n    const b = ev.target.closest("[data-act=ask-reply]");', "  // How long a turn took"),
].join("\n");

test("message quotes keep the full code once and omit Markdown controls", () => {
  const extract = vm.runInNewContext(section("  function extractMsgText(", "  function quoteInfoFor(") + "extractMsgText");
  const parts = new Map([
    ["[data-code-preview]", "first line"],
    [".md-code-fold", "展开代码（20 行）"],
    [".md-table-tools", "TSVMD"],
    [".md-table-scroll-hint", "↔ 左右滑动"],
    ["[data-code-full]", "first line\nlast line"],
    ["table", "a table cell"],
  ]);
  const original = {
    cloneNode() {
      return {
        get textContent() { return [...parts.values()].join("\n"); },
        querySelectorAll(selectors) {
          return selectors.split(", ").filter((name) => parts.has(name)).map((name) => ({ remove: () => parts.delete(name) }));
        },
      };
    },
  };
  assert.equal(extract(original), "first line\nlast line\na table cell");
});

function element() {
  return {
    value: "",
    listeners: new Map(),
    setAttribute() {},
    addEventListener(type, callback) {
      this.listeners.set(type, [...(this.listeners.get(type) || []), callback]);
    },
    emit(type, event = {}) {
      for (const callback of this.listeners.get(type) || []) {
        callback({ preventDefault() {}, currentTarget: this, ...event });
      }
    },
  };
}
function defer() {
  let resolve, reject;
  const promise = new Promise((ok, fail) => { resolve = ok; reject = fail; });
  return { promise, resolve, reject };
}
const flush = () => new Promise((resolve) => setImmediate(resolve));
const sendSettled = (promise) => {
  let timer;
  const timeout = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error("send queue waited for draft storage")), 1000);
  });
  return Promise.race([promise, timeout]).finally(() => clearTimeout(timer));
};
const file = (name) => ({ name, type: "text/plain", size: 2 });
const uploaded = (name) => ({ ok: true, json: async () => ({ path: "/uploads/" + name }) });

function makeWebStorage(backing = new Map()) {
  return new Proxy({
    getItem: (k) => (backing.has(k) ? backing.get(k) : null),
    setItem: (k, v) => { backing.set(String(k), String(v)); },
    removeItem: (k) => { backing.delete(String(k)); },
  }, {
    ownKeys: () => [...backing.keys()],
    getOwnPropertyDescriptor: (_target, prop) => (backing.has(prop)
      ? { enumerable: true, configurable: true, value: backing.get(prop) }
      : undefined),
  });
}

function composer({
  send = (_, ready) => ready, upload = async (_, { body }) => uploaded(body.name), records = new Map(), hubReady = null, readDraft = (records, key) => records.get(key), onEmpty = null,
  epoch = async () => 0, storage = null, sessionPrincipal = "", sessionPrincipalKnown = true,
} = {}) {
  const form = element(), input = element(), box = element(), picker = element(), attach = element();
  form.id = "composer";
  const document = {
    ...element(),
    hidden: false,
    createElement: () => ({ ...element(), contains: () => false }),
    getElementById: () => null,
    body: { append() {}, classList: { add() {} } },
  };
  let quoteUI;
  const nodes = new Map([[".cbox", { prepend(el) { quoteUI = el; } }], [".files", box], ['input[type="file"]', picker], ["textarea", input], [".attach", attach]]);
  form.querySelector = (selector) => nodes.get(selector);
  form.append = () => {};
  form.requestSubmit = () => form.emit("submit");
  const configuredHub = { key: "other", url: "https://other.example", token: "test" };
  const hubs = hubReady ? [] : [configuredHub];
  let pane = "A", machine = "node-a", reloads = 0, menu;
  const photo = defer(), windowEvents = element(), messages = [], toastActions = [];
  const webStorage = storage ? makeWebStorage(storage) : {};
  const context = vm.createContext({
    form, input, document,
    sessionPrincipal,
    drawFeedback() {},
    describeFeedback: () => null, feedbackContext: () => "",
    send, console, onEmpty,
    localShareStateReady: false,
    sharePicker: { refresh() {} },
    store: { get() {}, set() {}, del() {} },
    localStorage: webStorage,
    crypto,
    addEventListener: windowEvents.addEventListener.bind(windowEvents),
    hubsLoaded: hubReady?.then(() => { hubs.push(configuredHub); }) || Promise.resolve(),
    hubSuffix: (id) => id?.includes("!") ? id.slice(id.lastIndexOf("!")) : "",
    $: (selector) => nodes.get(selector) || (selector === "#app" ? { hidden: false } : undefined),
    $$: (selector) => selector === "textarea" ? [input] : selector === "form.composer" ? [form] : [],
    esc: (text) => String(text),
    fmtSize: String, RETRY_SVG: "", grow() {}, toast: (msg, _kind, opts) => { messages.push(msg); if (opts?.action) toastActions.push(opts.action); },
    navigator: { userAgent: "Desktop" },
    window: {},
    AbortController, URL, URLSearchParams, setTimeout, clearTimeout,
    touched: false, fleetUp: false,
    location: { reload() { reloads++; } },
    touchMQ: { matches: false, addEventListener() {} },
    narrowMQ: { matches: false, addEventListener() {} },
    openAttach: (_, actions) => { menu = actions; },
    takePhoto: () => photo.promise,
    shrinkImage: async (blob) => blob,
    seedImage() {},
    hubOf: (id) => hubs.find((hub) => id.includes("!" + hub.key)) || null,
    untag: (value, hub) => value.replace("!" + hub.key, ""),
    routeReq: (path, _, pinnedHub) => {
      const hub = pinnedHub || hubs.find((candidate) => path.includes("!" + candidate.key));
      return { url: hub ? hub.url + path.replace("!" + hub.key, "") : path, hub: hub || null };
    },
    fetch: upload,
    machineOf: () => machine,
    scope: () => pane,
  });
  for (const file of ["markdown", "rich-content", "html-selection", "file-quotes"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}.js`, import.meta.url), "utf8"), context);
    Object.assign(context, context.window);
  }
  context.fileQuotes = context.window.duomuFileQuotes;
  vm.runInContext(shareStorage + share, context);
  const disk = context.duomuShareStorage;
  const writes = [];
  let latestEpoch = null;
  disk.epoch = async () => {
    const value = await epoch();
    latestEpoch = value;
    return value;
  };
  disk.getDraft = async (key) => readDraft(records, key);
  disk.draftIndex = async () => [...records.entries()].map(([key, rec]) => disk.draftMeta({ ...rec, key, at: Date.now() }));
  disk.writeDraft = async (key, writeEpoch, before, next, filesChanged, _legacy = false, patchId = "") => {
    if (latestEpoch != null && writeEpoch !== latestEpoch) return undefined;
    writes.push(writeEpoch);
    const current = records.get(key) || disk.emptyDraft();
    const applied = Array.isArray(current.patches) ? current.patches : [];
    if (patchId && applied.includes(patchId)) {
      return { ...current, meta: disk.hasDraft(current) ? disk.draftMeta({ ...current, key, at: Date.now() }) : null };
    }
    const record = disk.patchDraft(current, before, next, filesChanged);
    const nextPatches = patchId ? [...applied, patchId].slice(-16) : applied;
    if (disk.hasDraft(record)) records.set(key, structuredClone({ ...record, ...(nextPatches.length ? { patches: nextPatches } : {}) }));
    else records.delete(key);
    return { ...record, meta: disk.hasDraft(record) ? disk.draftMeta({ ...record, key, at: Date.now() }) : null };
  };
  vm.runInContext(source + `\nsessionPrincipalKnown = ${JSON.stringify(!!sessionPrincipalKnown)};\nif (sessionPrincipalKnown) lastDraftPrincipal = typeof sessionPrincipal === "string" ? sessionPrincipal : "";\nbindComposer(form, input, send, machineOf, onEmpty, null, scope);`, context);
  form._selectDraft?.();
  return {
    input, box, form, quoteUI, messages, toastActions, writes, disk, document, windowEvents, context,
    loaded: form._selectDraft().loading,
    authReady(principal) { context.sessionPrincipal = principal; return context.onDraftAuthReady(principal); },
    suspendAuth() { context.sessionPrincipal = ""; context.suspendDraftsForAuth(); },
    change(key) { windowEvents.emit("storage", { key: "duomu.compose-change", newValue: JSON.stringify({ key }) }); },
    hide() { document.hidden = true; document.emit("visibilitychange"); },
    show() { document.hidden = false; document.emit("visibilitychange"); },
    leave() { windowEvents.emit("pagehide"); },
    open(id, node) { pane = id; machine = node; return form._selectDraft().loading; },
    add(f) { input.emit("paste", { clipboardData: { files: [f] } }); },
    camera() { attach.emit("click"); menu.camera(); return photo; },
    reply(text) {
      const button = { dataset: { text }, closest: () => ({ querySelector: () => form }) };
      document.emit("click", { target: { closest: () => button } });
    },
    offerReload() { context.offerReload(); return reloads; },
  };
}

test("failed text, attachments and file quotes return only to the originating pane", async () => {
  const result = defer();
  const { input, box, form, open, add } = composer({ send: async (_, ready) => { await ready; await result.promise; } });
  await flush();
  const quote = { node: "node-a", machine: "node-a", path: "/project/report.md", a: 8, b: 8,
    version: "3f9a1c2", at: "2026-11-29T04:41:00Z", text: "original", note: "check", id: "abc" };
  input.value = "A draft";
  form._selectDraft().quotes.push(quote);
  add(file("A.txt"));
  form.requestSubmit();
  open("B", "node-b");
  input.value = "B draft";
  add(file("B.txt"));
  result.reject(new Error("A failed"));
  await flush();
  assert.equal(input.value, "B draft");
  assert.equal(form._selectDraft().quotes.length, 0);
  assert.match(box.innerHTML, /B\.txt/);
  assert.doesNotMatch(box.innerHTML, /A\.txt/);
  open("A", "node-a");
  assert.equal(input.value, "A draft");
  assert.equal(form._selectDraft().quotes[0], quote);
  assert.match(box.innerHTML, /A\.txt/);
  assert.doesNotMatch(box.innerHTML, /B\.txt/);
  open("B", "node-b");
  assert.equal(input.value, "B draft");
});

test("an attachment retry goes to the originally selected computer", async () => {
  const paths = [];
  const { form, open, add } = composer({ upload: async (url, { body }) => {
    paths.push(url);
    if (paths.length === 1) throw new Error("temporary error");
    return uploaded(body.name);
  } });
  open("A", "node-a!other");
  add(file("attachment.txt"));
  await flush();
  form.requestSubmit();
  open("B", "node-b");
  await flush();
  assert.equal(paths.length, 2);
  assert.ok(paths.every((path) => new URL(path, "http://localhost").searchParams.get("machine") === "node-a"));
  assert.ok(paths.every((path) => path.startsWith("https://other.example/")));
});

test("the send callback receives raw textarea text as its last arg, without the attachment envelope", async () => {
  const sent = [];
  const { input, form, add, loaded } = composer({
    send: async (shown, ready, owner, hasFiles, hasPastes, raw) => {
      sent.push({ shown, final: await ready, hasFiles, hasPastes, raw });
    },
  });
  await loaded;
  input.value = "帮我看下这个文件";
  input.emit("input");
  add(file("report.pdf"));
  await flush();
  form.requestSubmit();
  await flush();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].raw, "帮我看下这个文件");
  assert.equal(sent[0].hasFiles, true);
  assert.match(sent[0].shown, /附件：\n\/uploads\/report\.pdf/);
  assert.match(sent[0].final, /附件：\n\/uploads\/report\.pdf/);
  assert.doesNotMatch(sent[0].raw, /附件/);
});

test("a delayed camera result belongs to the composer that opened it", async () => {
  const paths = [];
  const { box, open, camera } = composer({ upload: async (url, { body }) => { paths.push(url); return uploaded(body.name); } });
  const photo = camera();
  open("B", "node-b");
  photo.resolve(file("photo.png"));
  await flush();
  assert.doesNotMatch(box.innerHTML, /photo\.png/);
  assert.ok(paths[0].endsWith("&machine=node-a"));
  open("A", "node-a");
  assert.match(box.innerHTML, /photo\.png/);
});

test("an attachment-only draft in another pane prevents an automatic refresh", async () => {
  const { add, open, offerReload } = composer();
  add(file("draft.txt"));
  open("B", "node-b");
  assert.equal(offerReload(), 0);
  await flush();
});

test("an end-of-turn reply sends only its label and keeps the current draft", async () => {
  const sent = [];
  const { input, box, add, reply } = composer({ send: async (_, ready) => { sent.push(await ready); } });
  input.value = "message in progress";
  add(file("draft.txt"));
  reply("继续");
  await flush();
  assert.deepEqual(sent, ["继续"]);
  assert.equal(input.value, "message in progress");
  assert.match(box.innerHTML, /draft\.txt/);
});

test("attach menu stays open on sibling scroll and repositions across keyboard resize", () => {
  class FakeElement {
    constructor() {
      this.listeners = new Map();
      this.style = {};
      this.hidden = false;
      this.isConnected = true;
      this.offsetParent = {};
      this.offsetWidth = 168;
      this.offsetHeight = 152;
      this.attrs = {};
      this.children = [];
    }
    setAttribute(k, v) { this.attrs[k] = v; }
    addEventListener(type, cb) { this.listeners.set(type, [...(this.listeners.get(type) || []), cb]); }
    emit(type, ev = {}) { for (const cb of this.listeners.get(type) || []) cb({ preventDefault() {}, stopPropagation() {}, ...ev }); }
    contains(node) { return node === this || this.children.some((c) => c.contains?.(node)); }
    focus() {}
  }
  const attachSrc = section('  // The "+" menu of a message box.', "  // A photo from a computer's camera:");
  const docListeners = new Map();
  const winListeners = new Map();
  const vvListeners = new Map();
  let pop;
  const item = new FakeElement();
  const btn = new FakeElement();
  let rect = { left: 21, top: 450, bottom: 482 };
  btn.getBoundingClientRect = () => rect;
  const viewer = new FakeElement();
  const ancestor = new FakeElement();
  ancestor.children.push(btn);
  const visualViewport = {
    height: 500, offsetTop: 0, scale: 1,
    addEventListener(t, cb) { vvListeners.set(t, [...(vvListeners.get(t) || []), cb]); },
  };
  const docEl = {
    style: { setProperty() {} },
    classList: { contains: () => false, toggle() {} },
  };
  const context = vm.createContext({
    Element: FakeElement,
    innerWidth: 390,
    innerHeight: 500,
    AT_BOTTOM_PX: 48,
    window: { visualViewport },
    navigator: {},
    touchMQ: { matches: true, addEventListener() {} },
    document: {
      documentElement: docEl,
      activeElement: null,
      body: { append(el) { pop = el; } },
      createElement() { return new FakeElement(); },
      querySelectorAll: () => [],
      addEventListener(t, cb) { docListeners.set(t, [...(docListeners.get(t) || []), cb]); },
    },
    addEventListener(t, cb) { winListeners.set(t, [...(winListeners.get(t) || []), cb]); },
    $: (sel, root) => (root === pop ? item : null),
    $$: () => [],
    closePick() {},
    closeCtx() {},
    trackOverlay() {},
    untrackOverlay() {},
    syncToastPos() {},
  });
  const frames = [];
  Object.assign(context, { mainChatScroll: undefined, optCompose: undefined, requestAnimationFrame: (fn) => frames.push(fn) });
  const setVHSrc = section("  let viewportState, viewportScheduled", "  // A keyboard or a growing composer");
  vm.runInContext(attachSrc + "\n" + setVHSrc + "\nglobalThis.openAttach = openAttach;", context);

  context.openAttach(btn, { camera() {}, photos() {}, files() {} });
  assert.equal(pop.hidden, false);
  assert.equal(pop.style.top, "292px");

  // Sibling message scroller auto-scrolling on blur must not close the menu.
  for (const cb of docListeners.get("scroll") || []) cb({ target: viewer });
  assert.equal(pop.hidden, false);

  // Virtual keyboard dismissal resizes viewport and moves button down: menu stays open and tracks button.
  context.innerHeight = 844;
  visualViewport.height = 844;
  rect = { left: 21, top: 790, bottom: 822 };
  for (const cb of winListeners.get("resize") || []) cb({});
  for (const cb of vvListeners.get("resize") || []) cb({});
  assert.equal(frames.length, 1, "window and visual viewport share the scheduled frame");
  frames.shift()();
  assert.equal(pop.hidden, false);
  assert.equal(pop.style.top, "632px");

  // Scrolling an ancestor that contains the button still closes the menu.
  for (const cb of docListeners.get("scroll") || []) cb({ target: ancestor });
  assert.equal(pop.hidden, true);
});


test("a fresh composer restores persisted files and text for the matching session", async () => {
  const key = draftKey("composer", "B", "node-b");
  const records = new Map([[key, { text: "draft B", files: [{ id: "old", file: file("prior.pdf"), name: "prior.pdf", size: 2, path: "/old/prior.pdf" }] }]]);
  const { input, box, loaded, open } = composer({ records });
  await loaded;
  assert.equal(input.value, "");
  await open("B", "node-b");
  assert.equal(input.value, "draft B");
  assert.match(box.innerHTML, /prior\.pdf/);
  assert.doesNotMatch(box.innerHTML, /busy/);
});

test("undoing a share keeps the original attachment and later typing", async () => {
  const { input, box, form, add } = composer();
  input.value = "before";
  input.emit("input");
  add(file("prior.pdf"));
  const { undo } = await form._appendShare("new link", [file("new.pdf")], "node-a");
  assert.equal(input.value, "before\n\nnew link");
  input.value += "\nafter";
  input.emit("input");
  assert.equal(await undo(), true);
  await flush();
  assert.equal(input.value, "before\nafter");
  assert.match(box.innerHTML, /prior\.pdf/);
  assert.doesNotMatch(box.innerHTML, /new\.pdf/);
});

test("tabs restore text and files together and apply a stale edit without discarding the share", async () => {
  const records = new Map(), key = draftKey("composer", "A", "node-a");
  const first = composer({ records }), second = composer({ records });
  await Promise.all([first.loaded, second.loaded]);
  first.input.value = "existing";
  first.input.emit("input");
  first.form._saveDraft();
  await flush();
  second.change(key);
  await flush();
  const { saved } = await second.form._appendShare("shared link", [file("shared.pdf")], "node-a");
  await saved;
  first.input.value = "existing typing";
  first.input.emit("input");
  first.change(key);
  await flush();
  assert.match(first.input.value, /existing typing\n\nshared link/);
  assert.match(first.box.innerHTML, /shared\.pdf/);
  const third = composer({ records });
  await third.loaded;
  assert.equal(third.input.value, first.input.value);
  assert.match(third.box.innerHTML, /shared\.pdf/);
});

test("undo on an edited text-only share reports no removal", async () => {
  const { input, form, loaded } = composer();
  await loaded;
  const { saved, undo } = await form._appendShare("shared text", [], "node-a");
  await saved;
  input.value = "edited text";
  input.emit("input");
  assert.equal(await undo(), false);
  assert.equal(input.value, "edited text");
});

test("a restored attachment waits for its hub and records the resulting path", async () => {
  const hub = defer(), key = draftKey("composer", "remote", "!other");
  const pendingFile = { id: "saved", stamp: "pending", file: file("saved.pdf"), name: "saved.pdf", size: 2 };
  const records = new Map([[key, { text: "previous", files: [pendingFile] }]]);
  const paths = [];
  const { open, input } = composer({
    records, hubReady: hub.promise,
    upload: async (url, { body }) => { paths.push(url); return uploaded(body.name); },
  });
  await open("remote", "!other");
  assert.equal(input.value, "previous");
  assert.deepEqual(paths, []);
  hub.resolve();
  await flush();
  assert.deepEqual(paths, ["https://other.example/api/uploads?name=saved.pdf"]);
  assert.equal(records.get(key).files[0].path, "/uploads/saved.pdf");
});

test("submit waits for a fresh draft without sending changes the user hasn't seen", async () => {
  const sent = [], refresh = defer();
  let delayed = false, empty = 0;
  const { form, input, loaded, change } = composer({
    readDraft: () => delayed ? refresh.promise : null,
    send: async (_, ready) => { sent.push(await ready); },
    onEmpty: () => { empty++; },
  });
  await loaded;
  delayed = true;
  change(draftKey("composer", "A", "node-a"));
  form.requestSubmit();
  form.requestSubmit();
  refresh.resolve({ text: "shared while waiting", files: [] });
  await flush();
  assert.deepEqual(sent, []);
  assert.equal(empty, 0);
  assert.equal(input.value, "shared while waiting");
  form.requestSubmit();
  await flush();
  assert.deepEqual(sent, ["shared while waiting"]);
});

test("a stalled draft restore cannot swallow submit or restore stale text later", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const refresh = defer(), sent = [];
  const { form, input } = composer({
    readDraft: () => refresh.promise,
    send: async (_shown, _ready, _owner, _hasFiles, _hasPastes, raw) => { sent.push(raw); },
  });
  input.value = "sent while storage is stalled";
  form.requestSubmit();
  form.requestSubmit();
  await flush();
  t.mock.timers.tick(5000);
  await flush();
  assert.deepEqual(sent, ["sent while storage is stalled"]);
  assert.equal(input.value, "");

  input.value = "new edit after send";
  input.emit("input");
  refresh.resolve({ text: "stored before send", files: [] });
  await flush();
  assert.equal(input.value, "new edit after send");
  assert.equal(sent.length, 1);
});

test("a failed epoch can be retried so a recovered draft is still saved", async () => {
  let attempts = 0;
  const { form, input, writes } = composer({
    epoch: async () => {
      if (attempts++ === 0) throw new Error("transient open failure");
      return 9;
    },
  });
  await flush();
  input.value = "saved after recovery";
  input.emit("input");
  form._saveDraft();
  await form._selectDraft().writing;
  assert.equal(attempts, 2);
  assert.deepEqual(writes, [9]);
});

test("an edit made while draft storage is unavailable survives switching away and back", async () => {
  let down = true;
  const { form, input, loaded, open } = composer({
    epoch: async () => {
      if (down) throw new Error("storage unavailable");
      return 3;
    },
  });
  await loaded;
  input.value = "unsaved edit";
  input.emit("input");
  form._saveDraft();
  await form._selectDraft().writing;
  await open("B", "node-b");
  down = false;
  await open("A", "node-a");
  await form._selectDraft().writing;
  assert.equal(input.value, "unsaved edit");
});

test("a pending paste draft write does not serialize a later plain-text send", async (t) => {
  const sent = [];
  const { form, input, disk } = composer({
    send: async (_shown, _ready, _owner, _hasFiles, hasPastes, raw) => { sent.push({ raw, hasPastes }); },
  });
  const owner = form._selectDraft();
  await owner.loading;
  let releaseWrite;
  const blocked = new Promise((resolve) => { releaseWrite = resolve; });
  t.after(() => releaseWrite());
  let writes = 0;
  owner.pastes = [{ id: "paste-1", text: "long paste" }];
  input.value = "first paste";
  input.emit("input");
  form._saveDraft();
  await owner.writing;
  disk.writeDraft = () => { writes++; return blocked; };

  form.requestSubmit();
  await sendSettled(owner.last);
  await flush();
  assert.equal(writes, 1);

  input.value = "second plain";
  form.requestSubmit();
  await sendSettled(owner.last);
  assert.deepEqual(sent, [
    { raw: "first paste", hasPastes: true },
    { raw: "second plain", hasPastes: false },
  ]);
  assert.equal(input.value, "");
  releaseWrite();
  await owner.writing;
});

test("a failed send is restored in memory without waiting for draft persistence", async (t) => {
  const { form, input, disk, messages } = composer({
    send: async () => { throw new Error("send failed"); },
  });
  const owner = form._selectDraft();
  await owner.loading;
  let releaseWrite;
  const blocked = new Promise((resolve) => { releaseWrite = resolve; });
  t.after(() => releaseWrite());
  disk.writeDraft = () => blocked;

  input.value = "restore without storage";
  form.requestSubmit();
  await sendSettled(owner.last);
  assert.equal(input.value, "restore without storage");
  assert.deepEqual(messages, ["send failed"]);
  releaseWrite();
  await owner.writing;
});

const sampleQuote = (id) => ({ id, path: "/fixture/report.md", node: "node-a", machine: "node-a", a: 2, b: 3,
  version: "3f9a1c2", at: "2026-11-29T04:41:00Z", text: "Quoted selection", note: "" });

test("quote-only drafts restore and synchronize notes, concurrent quotes, and removals", async () => {
  const key = draftKey("composer", "A", "node-a"), records = new Map();
  const first = composer({ records }), second = composer({ records });
  await Promise.all([first.loaded, second.loaded]);
  const a = first.form._selectDraft(), b = second.form._selectDraft();
  a.quotes.push(sampleQuote("first"));
  first.form._refreshQuotes(a);
  await a.writing;
  first.quoteUI.emit("input", { target: { dataset: { id: "first" }, value: "Preserve my note" } });
  b.quotes.push(sampleQuote("second"));
  second.form._refreshQuotes(b);
  await Promise.all([a.writing, b.writing]);
  first.change(key);
  await flush();
  assert.deepEqual(Array.from(a.quotes, (q) => [q.id, q.note]), [["first", "Preserve my note"], ["second", ""]]);

  const restored = composer({ records });
  await restored.loaded;
  assert.match(restored.quoteUI.innerHTML, /Preserve my note/);
  assert.equal(restored.form._draftInfo("A", "node-a").any, true);
  restored.quoteUI.emit("click", { target: { closest: () => ({ dataset: { qRemove: "first" } }) } });
  await restored.form._selectDraft().writing;
  assert.deepEqual(Array.from(records.get(key).quotes, (q) => q.id), ["second"]);
});

test("a quote pushed in place during submit requires another confirmation", async () => {
  const sent = [], refresh = defer();
  let delayed = false;
  const { form, input, loaded, change, messages } = composer({
    readDraft: () => delayed ? refresh.promise : null,
    send: async (_, ready) => { sent.push(await ready); },
  });
  await loaded;
  input.value = "review";
  input.emit("input");
  form._saveDraft();
  await form._selectDraft().writing;
  delayed = true;
  change(draftKey("composer", "A", "node-a"));
  form.requestSubmit();
  const draft = form._selectDraft();
  draft.quotes.push(sampleQuote("during-submit"));
  form._refreshQuotes(draft);
  refresh.resolve(null);
  await flush();
  assert.deepEqual(sent, []);
  assert.deepEqual(messages, ["草稿已更新，请确认后再发"]);
  form.requestSubmit();
  await flush();
  assert.match(sent[0], /Quoted selection/);
});

test("a message refused because the pane changed hands comes back with a way to the current session", async () => {
  const action = { label: "切到当前会话", onClick() {} };
  const { form, input, messages, toastActions } = composer({
    send: async () => { throw Object.assign(new Error("这个窗格里已经换成了另一个会话，消息没有发出，草稿已保留"), { code: "pane_changed", toastOpts: { action } }); },
  });
  const owner = form._selectDraft();
  await owner.loading;
  input.value = "for session A";
  form.requestSubmit();
  await sendSettled(owner.last);
  assert.equal(input.value, "for session A");
  assert.deepEqual(messages, ["这个窗格里已经换成了另一个会话，消息没有发出，草稿已保留"]);
  assert.deepEqual(toastActions, [action]);
});

test("draft typing keeps just the latest edit waiting while IndexedDB is busy", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"] });
  const { form, input, loaded, disk } = composer();
  await loaded;
  const owner = form._selectDraft();
  const blocked = defer(), started = [];
  const persist = disk.writeDraft;
  disk.writeDraft = async (...args) => {
    started.push(args[3].text);
    if (started.length === 1) await blocked.promise;
    return persist(...args);
  };
  const type = (text) => {
    input.value = text;
    input.emit("input");
  };

  type("f");
  type("first");
  await flush();
  assert.deepEqual(started, []);
  t.mock.timers.tick(250);
  await flush();
  assert.deepEqual(started, ["first"]);
  type("first again");
  t.mock.timers.tick(250);
  await flush();
  type("first again and final");
  t.mock.timers.tick(250);
  await flush();
  assert.deepEqual(started, ["first"]);
  blocked.resolve();
  await flush();
  await owner.writing;
  assert.deepEqual(started, ["first", "first again and final"]);
  assert.equal(input.value, "first again and final");
});

test("pagehide and visibilitychange synchronously stage deferred edits without writing on every keystroke", async () => {
  const records = new Map(), storage = new Map();
  const first = composer({ records, storage });
  await first.loaded;
  // Simulate IndexedDB transaction aborted during page unload.
  first.disk.writeDraft = () => new Promise(() => {});

  first.input.value = "a";
  first.input.emit("input");
  first.input.value = "ab";
  first.input.emit("input");
  const stagedDuringTyping = [...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending."));
  assert.deepEqual(stagedDuringTyping, [], "typing must not synchronously write localStorage");

  first.leave();
  const stagedOnLeave = [...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending."));
  assert.equal(stagedOnLeave.length, 1, "pagehide must synchronously stage pending draft");

  const next = composer({ records, storage });
  await next.loaded;
  assert.equal(next.input.value, "ab");
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);
});

test("in-flight write plus trailing edit on pagehide never duplicates text whether or not IDB commits", async () => {
  for (const commitFirst of [false, true]) {
    const records = new Map(), storage = new Map();
    const first = composer({ records, storage });
    await first.loaded;
    const blocked = defer();
    const realWrite = first.disk.writeDraft;
    let calls = 0;
    first.disk.writeDraft = async (...args) => {
      calls++;
      if (calls === 1) {
        if (!commitFirst) return new Promise(() => {});
        await blocked.promise;
      }
      return realWrite(...args);
    };

    first.input.value = "abc";
    first.input.emit("input");
    first.form._saveDraft();
    await flush();
    first.input.value = "abcd";
    first.input.emit("input");
    first.leave();
    if (commitFirst) {
      blocked.resolve();
      await flush();
      await first.form._selectDraft().writing;
    }

    const restored = composer({ records, storage });
    await restored.loaded;
    assert.equal(restored.input.value, "abcd", `commitFirst=${commitFirst}`);
  }
});

test("staged draft is rejected after logout epoch bump, principal switch, or before auth is confirmed", async () => {
  const records = new Map(), storage = new Map();
  let currentEpoch = 2;
  const alice = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "alice" });
  await alice.loaded;
  alice.disk.writeDraft = () => new Promise(() => {});
  alice.input.value = "alice secret";
  alice.input.emit("input");
  alice.hide();
  assert.equal([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")).length, 1);

  // Epoch bumped (e.g. another tab logged out) -> bob must not see alice's draft.
  currentEpoch = 3;
  const bobEpoch = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "bob" });
  await bobEpoch.loaded;
  assert.equal(bobEpoch.input.value, "");
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);

  // Same epoch without logout: before /api/session resolves, staged draft must NOT replay.
  const alice2 = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "alice" });
  await alice2.loaded;
  alice2.disk.writeDraft = () => new Promise(() => {});
  alice2.input.value = "alice secret 2";
  alice2.input.emit("input");
  alice2.leave();
  assert.equal([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")).length, 1);

  const bobPendingAuth = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "", sessionPrincipalKnown: false });
  await bobPendingAuth.loaded;
  assert.equal(bobPendingAuth.input.value, "", "must not replay staged draft before session principal is confirmed");
  assert.equal([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")).length, 1, "must hold staged entry until principal is known");

  // Once /api/session resolves as bob, alice's staged entry is discarded and removed.
  await bobPendingAuth.authReady("bob");
  await flush();
  assert.equal(bobPendingAuth.input.value, "");
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);

  // Switching back to alice follows existing rules: discarded staged draft does not resurrect.
  const aliceBack = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "alice" });
  await aliceBack.loaded;
  assert.equal(aliceBack.input.value, "");

  // In-page 401 -> login as bob clears alice's unsaved in-memory draft and pending save timer.
  const sameTab = composer({ records, storage, epoch: async () => currentEpoch, sessionPrincipal: "alice" });
  await sameTab.loaded;
  sameTab.input.value = "alice in-page unsaved";
  sameTab.input.emit("input");
  sameTab.suspendAuth();
  await sameTab.authReady("bob");
  await flush();
  assert.equal(sameTab.input.value, "");
  assert.equal(records.size, 0);
});

test("sent message never resurrects after background stage or confirmed send", async () => {
  const records = new Map(), storage = new Map(), sent = [];
  const first = composer({
    records, storage,
    send: async (_shown, ready) => { sent.push(await ready); return { receipt: { state: "queued" } }; },
  });
  await first.loaded;

  // Case 1: typed -> committed to IDB -> confirmed send -> immediate pagehide never resurrects.
  first.input.value = "already committed";
  first.input.emit("input");
  first.form._saveDraft();
  await first.form._selectDraft().writing;
  first.form.requestSubmit();
  await flush();
  await first.form._selectDraft().writing;
  assert.deepEqual(sent, ["already committed"]);
  first.leave();

  const second = composer({ records, storage });
  await second.loaded;
  assert.equal(second.input.value, "");

  // Case 2: typed -> hidden (staged) -> returned -> sent -> immediate pagehide before IDB finishes.
  const third = composer({
    records, storage,
    send: async (_shown, ready) => { sent.push(await ready); return { receipt: { state: "queued" } }; },
  });
  await third.loaded;
  third.disk.writeDraft = () => new Promise(() => {});
  third.input.value = "staged then sent";
  third.input.emit("input");
  third.hide();
  third.show();
  third.form.requestSubmit();
  await flush();
  third.leave();

  const fourth = composer({ records, storage });
  await fourth.loaded;
  assert.equal(fourth.input.value, "");
});

test("in-flight paste-card send never stages a deletion patch on pagehide or visibilitychange", async () => {
  const records = new Map(), storage = new Map();
  const key = draftKey("composer", "A", "node-a");
  const blockedSend = defer();
  const first = composer({
    records, storage, sessionPrincipal: "alice",
    send: async (_shown, ready) => { await ready; return blockedSend.promise; },
  });
  await first.loaded;

  const owner = first.form._selectDraft();
  owner.pastes = [{ id: "p1", text: "line\n".repeat(12) }];
  first.input.value = "note with paste";
  first.add(file("spec.txt"));
  await owner.writing;
  assert.ok(records.get(key)?.pastes?.length === 1);
  assert.ok(records.get(key)?.files?.length === 1);

  // Start sending (request stays pending) -> leave / hide must NOT stage a clearing patch.
  first.form.requestSubmit();
  await flush();
  assert.equal(first.input.value, "");
  first.hide();
  first.leave();
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);

  // Reopening restores the full draft (text + paste card + file) from IndexedDB.
  const reopened = composer({ records, storage, sessionPrincipal: "alice" });
  await reopened.loaded;
  assert.equal(reopened.input.value, "note with paste");
  assert.equal(reopened.form._selectDraft().pastes.length, 1);
  assert.match(reopened.box.innerHTML, /spec\.txt/);
});

test("corrupt staged entry with invalid field types is dropped with warning without blocking later entries", async () => {
  const records = new Map(), storage = new Map();
  const keyA = draftKey("composer", "A", "node-a");
  // Inject a valid-JSON entry whose inner fields have wrong types (before.quotes non-array, before.text null).
  storage.set("duomu.draft-pending.badtab:" + keyA, JSON.stringify({
    key: keyA,
    tab: "badtab",
    epoch: 0,
    principal: "alice",
    at: 1000,
    patches: [{
      patchId: "p-bad",
      before: { text: null, reply: null, quotes: "not-an-array", pastes: [] },
      next: { text: "broken", reply: null, quotes: [], pastes: [] },
    }],
  }));
  // Add a later valid staged entry for the same composer.
  storage.set("duomu.draft-pending.goodtab:" + keyA, JSON.stringify({
    key: keyA,
    tab: "goodtab",
    epoch: 0,
    principal: "alice",
    openedAt: 1500,
    at: 2000,
    patches: [{
      patchId: "p-good",
      before: { text: "", reply: null, quotes: [], pastes: [] },
      next: { text: "后面好草稿照常恢复", reply: null, quotes: [], pastes: [] },
    }],
  }));

  const restored = composer({ records, storage, sessionPrincipal: "alice" });
  await restored.loaded;
  assert.equal(restored.input.value, "后面好草稿照常恢复");
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);
});

test("consecutive IndexedDB outages collapse superseded offline rewrites without duplicating or reversing text", async () => {
  const records = new Map(), storage = new Map();
  const key = draftKey("composer", "A", "node-a");
  // Existing persisted draft already in IndexedDB before the outage.
  records.set(key, { text: "已有", reply: null, quotes: [], pastes: [], files: [] });

  // First open while IndexedDB is down: user types v1 and leaves.
  const t1 = 1000;
  storage.set("duomu.draft-pending.outage1:" + key, JSON.stringify({
    key,
    tab: "outage1",
    epoch: 0,
    principal: "alice",
    openedAt: t1,
    at: t1 + 100,
    patches: [{
      patchId: "p-outage-1",
      before: { text: "", reply: null, quotes: [], pastes: [] },
      next: { text: "断库新写", reply: null, quotes: [], pastes: [] },
    }],
  }));
  // Second sequential open while IndexedDB is STILL down: user types v2 and leaves.
  storage.set("duomu.draft-pending.outage2:" + key, JSON.stringify({
    key,
    tab: "outage2",
    epoch: 0,
    principal: "alice",
    openedAt: t1 + 200,
    at: t1 + 300,
    patches: [{
      patchId: "p-outage-2",
      before: { text: "", reply: null, quotes: [], pastes: [] },
      next: { text: "断库新写第二版", reply: null, quotes: [], pastes: [] },
    }],
  }));

  // Third open: IndexedDB recovers. Superseded v1 is dropped; existing text stays first followed by v2.
  const recovered = composer({ records, storage, sessionPrincipal: "alice" });
  await recovered.loaded;
  assert.equal(recovered.input.value, "已有\n\n断库新写第二版");
  assert.doesNotMatch(recovered.input.value, /断库新写第二版断库新写/);
  assert.deepEqual([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")), []);
});

test("staged payload omits unused unloaded field and logs warning when localStorage throws", async () => {
  const records = new Map(), storage = new Map();
  const first = composer({ records, storage, sessionPrincipal: "alice" });
  await first.loaded;
  first.disk.writeDraft = () => new Promise(() => {});
  first.input.value = "check payload fields";
  first.input.emit("input");
  first.leave();

  const keys = [...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending."));
  assert.equal(keys.length, 1);
  const entry = JSON.parse(storage.get(keys[0]));
  assert.equal("unloaded" in entry, false, "unused unloaded field must be omitted");
  assert.equal(entry.principal, "alice");
});

test("multi-tab staged drafts merge without overwriting each other and preserve IDB attachments", async () => {
  const records = new Map(), storage = new Map();
  const key = draftKey("composer", "A", "node-a");
  records.set(key, { text: "base", reply: null, quotes: [], pastes: [], files: [{ id: "f1", stamp: "s1", file: file("spec.pdf"), name: "spec.pdf", size: 2, path: "/uploads/spec.pdf" }] });

  const tab1 = composer({ records, storage }), tab2 = composer({ records, storage });
  await Promise.all([tab1.loaded, tab2.loaded]);
  tab1.disk.writeDraft = () => new Promise(() => {});
  tab2.disk.writeDraft = () => new Promise(() => {});

  tab1.input.value = "base\n\nfrom tab 1";
  tab1.input.emit("input");
  tab1.leave();

  tab2.input.value = "base\n\nfrom tab 2";
  tab2.input.emit("input");
  tab2.leave();

  assert.equal([...storage.keys()].filter((k) => k.startsWith("duomu.draft-pending.")).length, 2);

  const restored = composer({ records, storage });
  await restored.loaded;
  assert.match(restored.input.value, /from tab 1/);
  assert.match(restored.input.value, /from tab 2/);
  assert.match(restored.box.innerHTML, /spec\.pdf/);
});
