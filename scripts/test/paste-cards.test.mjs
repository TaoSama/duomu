import { readAppSource } from "./app-source.cjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import vm from "node:vm";

const pasteCardsSource = readFileSync(new URL("../../web/paste-cards.js", import.meta.url), "utf8");
const shareStorageSource = readFileSync(new URL("../../web/share-storage.js", import.meta.url), "utf8");
const shareSource = readFileSync(new URL("../../web/share.js", import.meta.url), "utf8");
const i18nSource = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
const i18nChatSource = readFileSync(new URL("../../web/i18n-chat.js", import.meta.url), "utf8");
const iconsSource = readFileSync(new URL("../../web/icons.js", import.meta.url), "utf8");

const app = readAppSource();
function section(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first);
  assert.ok(first >= 0 && last > first, start);
  return app.slice(first, last);
}

const composerSource = [
  section("  const DRAFT_CHANGE =", "  // One column: phones,"),
  section("  function bindFiles(", "  const IMG_PATH = "),
  section("  const draftStorage =", '  bindComposer($("#composer")'),
].join("\n");

function loadPasteCards(lang = "zh") {
  const storage = new Map([["collie.lang", JSON.stringify(lang)]]);
  const ctx = {
    window: null,
    globalThis: null,
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    Intl,
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(i18nSource, ctx);
  vm.runInContext(i18nChatSource, ctx);
  vm.runInContext(iconsSource, ctx);
  vm.runInContext(pasteCardsSource, ctx);
  return { api: ctx.duomuPasteCards, i18n: ctx.DuomuI18n };
}

test("paste-cards thresholds, line counting, formatting, preview and bilingual labels", () => {
  const { api, i18n } = loadPasteCards("zh");

  // Short text (< 10 lines and < 800 chars) does not collapse
  assert.equal(api.shouldCollapse("hello world"), false);
  assert.equal(api.shouldCollapse(Array.from({ length: 9 }, (_, i) => `line ${i + 1}`).join("\n")), false);
  assert.equal(api.shouldCollapse(Array.from({ length: 9 }, (_, i) => `line ${i + 1}`).join("\n") + "\n"), false);
  assert.equal(api.shouldCollapse("a".repeat(799)), false);
  assert.equal(api.shouldCollapse("\n".repeat(20) + "   "), false);

  // Threshold triggers: >= 10 lines OR >= 800 chars
  const tenLines = Array.from({ length: 10 }, (_, i) => `line ${i + 1}`).join("\n");
  assert.equal(api.countLines(tenLines), 10);
  assert.equal(api.countLines(tenLines + "\n"), 10);
  assert.equal(api.countLines(tenLines.replace(/\n/g, "\r\n")), 10);
  assert.equal(api.shouldCollapse(tenLines), true);
  assert.equal(api.shouldCollapse("x".repeat(800)), true);

  // Count formatting
  assert.equal(api.formatCount(850), "850");
  assert.equal(api.formatCount(1000), "1K");
  assert.equal(api.formatCount(2100), "2.1K");
  assert.equal(api.formatCount(12460), "12.5K");
  assert.equal(api.formatCount(120400), "120K");

  // Bilingual meta labels
  const sample42 = Array.from({ length: 42 }, (_, i) => `row-${String(i + 1).padStart(2, "0")}: ${"a".repeat(40)}`).join("\n");
  assert.match(api.metaLabel(sample42), /^粘贴文本 · 42 行 \/ 2\.1K 字$/);
  assert.equal(api.metaLabel("x".repeat(900)), "粘贴文本 · 1 行 / 900 字");

  i18n.setLang("en");
  assert.match(api.metaLabel(sample42), /^Pasted text · 42 lines \/ 2\.1K chars$/);
  assert.equal(api.metaLabel("x".repeat(900)), "Pasted text · 1 line / 900 chars");

  // Preview skips leading blank lines and collapses internal whitespace
  assert.equal(api.previewLine("\n\n   Error:   boom\tat line 3\nnext"), "Error: boom at line 3");
  assert.equal(api.previewLine("   \n  "), "(Empty text)");

  // Lossless formatting of pastes + typed text
  const p1 = "\nfirst block\nline 2\n";
  const p2 = "second block\n  indented";
  assert.equal(api.format([], "only typed"), "only typed");
  assert.equal(api.format([{ id: "1", text: p1 }], ""), p1);
  assert.equal(api.format([{ id: "1", text: p1 }, { id: "2", text: p2 }], ""), `${p1}\n\n${p2}`);
  assert.equal(api.format([{ id: "1", text: p1 }, { id: "2", text: p2 }], "please check line 3"), `${p1}\n\n${p2}\n\nplease check line 3`);

  // Inline restoration text helper
  assert.equal(api.inlineText("", p1), p1);
  assert.equal(api.inlineText("intro:", p1), `intro:\n\n${p1}`);

  // Clipboard file detection
  assert.equal(api.hasClipboardFiles({ files: [{ name: "shot.png" }] }), true);
  assert.equal(api.hasClipboardFiles({ files: [], items: [{ kind: "file", type: "image/png" }] }), true);
  assert.equal(api.hasClipboardFiles({ files: [], items: [{ kind: "string", type: "text/plain" }] }), false);
});

function makeEl() {
  return {
    value: "",
    hidden: false,
    innerHTML: "",
    dataset: {},
    listeners: new Map(),
    setAttribute() {},
    contains: () => false,
    focus() {},
    setSelectionRange() {},
    querySelector: () => null,
    addEventListener(type, cb) {
      this.listeners.set(type, [...(this.listeners.get(type) || []), cb]);
    },
    emit(type, event = {}) {
      let prevented = false;
      const ev = {
        preventDefault() { prevented = true; },
        stopPropagation() {},
        get defaultPrevented() { return prevented; },
        currentTarget: this,
        ...event,
      };
      for (const cb of this.listeners.get(type) || []) cb(ev);
      return ev;
    },
  };
}

function defer() {
  let resolve, reject;
  const promise = new Promise((ok, fail) => { resolve = ok; reject = fail; });
  return { promise, resolve, reject };
}

const flush = () => new Promise((resolve) => setImmediate(resolve));
const draftKey = (form, pane, machine) => JSON.stringify([form, pane, machine]);

function createComposerHarness({
  send = (_, ready) => ready,
  upload = async (_, { body }) => ({ ok: true, json: async () => ({ path: "/uploads/" + body.name }) }),
  records = new Map(),
  onEmpty = null,
  writeDraftOverride = null,
} = {}) {
  const form = makeEl(), input = makeEl(), filesBox = makeEl(), picker = makeEl(), attach = makeEl();
  form.id = "composer";
  let pasteUI = null;
  let quoteUI = null;
  let optLinked = false;
  form._isOptLinked = () => optLinked;

  const editorWrap = {
    parentNode: {
      insertBefore(el) { pasteUI = el; },
    },
  };
  const cbox = {
    prepend(el) { quoteUI = el; },
    append(el) { pasteUI = el; },
  };
  const nodes = new Map([
    [".cbox", cbox],
    [".composer-editor", editorWrap],
    [".files", filesBox],
    ['input[type="file"]', picker],
    ["textarea", input],
    [".attach", attach],
  ]);
  form.querySelector = (sel) => nodes.get(sel) || null;
  form.append = () => {};
  form.requestSubmit = () => form.emit("submit");

  const document = {
    ...makeEl(),
    documentElement: { lang: "zh-CN", dataset: {} },
    createElement: () => makeEl(),
    getElementById: () => null,
    body: { append() {}, classList: { add() {} } },
  };
  const windowEvents = makeEl();
  const messages = [];
  let pane = "A", machine = "node-a";
  let growCalls = 0;

  const context = vm.createContext({
    form, input, document,
    drawFeedback() {},
    describeFeedback: () => null,
    feedbackContext: () => "",
    send, console, onEmpty,
    localShareStateReady: false,
    sharePicker: { refresh() {} },
    store: { get() {}, set() {}, del() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    crypto,
    CSS: { escape: (s) => s },
    addEventListener: windowEvents.addEventListener.bind(windowEvents),
    hubsLoaded: Promise.resolve(),
    hubSuffix: () => "",
    $: (sel) => nodes.get(sel) || (sel === "#app" ? { hidden: false } : null),
    $$: (sel) => (sel === "textarea" ? [input] : sel === "form.composer" ? [form] : []),
    esc: (text) => String(text),
    fmtSize: String,
    RETRY_SVG: "",
    grow: () => { growCalls++; },
    toast: (msg) => messages.push(msg),
    navigator: { userAgent: "Desktop", language: "zh-CN", languages: ["zh-CN"] },
    Intl,
    window: {},
    setTimeout, clearTimeout, AbortController, URL: Object.assign(URL, { createObjectURL: () => "blob:mock", revokeObjectURL() {} }), URLSearchParams,
    touchMQ: { matches: false, addEventListener() {} },
    narrowMQ: { matches: false, addEventListener() {} },
    openAttach() {},
    takePhoto: async () => null,
    shrinkImage: async (blob) => blob,
    seedImage() {},
    hubOf: () => null,
    untag: (v) => v,
    routeReq: (p) => ({ url: p, hub: null }),
    fetch: upload,
    machineOf: () => machine,
    scope: () => pane,
  });
  context.window = context;
  context.globalThis = context;
  for (const fname of ["i18n", "i18n-chat", "icons", "markdown", "rich-content", "html-selection", "file-quotes", "paste-cards"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${fname}.js`, import.meta.url), "utf8"), context);
  }
  context.fileQuotes = context.duomuFileQuotes;
  vm.runInContext(shareStorageSource + shareSource, context);
  const disk = context.duomuShareStorage;
  disk.epoch = async () => 0;
  context.openDrafts = () => disk.epoch();
  disk.getDraft = async (key) => records.get(key) || null;
  disk.writeDraft = async (key, _epoch, before, next, filesChanged) => {
    if (writeDraftOverride) return writeDraftOverride(key, _epoch, before, next, filesChanged, disk);
    const record = disk.patchDraft(records.get(key) || disk.emptyDraft(), before, next, filesChanged);
    if (disk.hasDraft(record)) records.set(key, structuredClone(record));
    else records.delete(key);
    return { ...record, meta: disk.hasDraft(record) ? disk.draftMeta({ ...record, key, at: Date.now() }) : null };
  };
  vm.runInContext(composerSource + "\nbindComposer(form, input, send, machineOf, onEmpty, null, scope);", context);
  form._selectDraft();

  return {
    form, input, filesBox, pasteUI, quoteUI, messages,
    get growCalls() { return growCalls; },
    setOptLinked(v) { optLinked = v; },
    loaded: form._selectDraft().loading,
    open(id, node) { pane = id; machine = node; return form._selectDraft().loading; },
    pasteText(text) {
      return input.emit("paste", {
        clipboardData: { files: [], items: [{ kind: "string", type: "text/plain" }], getData: (t) => (t === "text/plain" ? text : "") },
      });
    },
    pasteImage(name = "shot.png") {
      const f = { name, type: "image/png", size: 128 };
      return input.emit("paste", {
        clipboardData: { files: [f], items: [{ kind: "file", type: "image/png" }], getData: () => "" },
      });
    },
  };
}

test("bindComposer: short paste stays inline, long paste collapses, image paste stays unaffected", async () => {
  const { form, input, filesBox, pasteUI, pasteText, pasteImage, loaded } = createComposerHarness();
  await loaded;

  // Short paste does NOT preventDefault or create a card
  const shortEv = pasteText("short 2-line\ntext");
  assert.equal(shortEv.defaultPrevented, false);
  assert.equal(form._selectDraft().pastes.length, 0);
  assert.equal(pasteUI.hidden, true);

  // Long paste (>= 10 lines) prevents default and creates a collapsed card
  const log1 = Array.from({ length: 12 }, (_, i) => `ERROR line ${i + 1}: detail`).join("\n");
  const longEv = pasteText(log1);
  assert.equal(longEv.defaultPrevented, true);
  assert.equal(form._selectDraft().pastes.length, 1);
  assert.equal(form._selectDraft().pastes[0].text, log1);
  assert.equal(pasteUI.hidden, false);
  assert.match(pasteUI.innerHTML, /粘贴文本 · 12 行/);
  assert.match(pasteUI.innerHTML, /ERROR line 1: detail/);

  // Image paste still goes to filesBox and does not add a paste card
  const imgEv = pasteImage("bug.png");
  await flush();
  assert.equal(imgEv.defaultPrevented, true);
  assert.equal(form._selectDraft().pastes.length, 1);
  assert.match(filesBox.innerHTML, /bug\.png/);
});

test("bindComposer: expand/edit, inline restore, single-card delete, multi-card + typed submit, and failed send restore", async () => {
  const sent = [];
  let failNext = null;
  const records = new Map();
  const h = createComposerHarness({
    records,
    send: async (_shown, ready) => {
      const text = await ready;
      if (failNext) {
        const p = failNext;
        failNext = null;
        await p.promise;
      }
      sent.push(text);
    },
  });
  await h.loaded;

  const blockA = "\n" + Array.from({ length: 11 }, (_, i) => `A-${i + 1}`).join("\n");
  const blockB = Array.from({ length: 14 }, (_, i) => `B-${i + 1}`).join("\n");
  const blockC = "C".repeat(850);

  h.pasteText(blockA);
  h.pasteText(blockB);
  h.pasteText(blockC);
  const draft = h.form._selectDraft();
  assert.equal(draft.pastes.length, 3);
  const [idA, idB, idC] = draft.pastes.map((p) => p.id);

  // Expand card A and verify editor receives lossless value including leading newline
  let fakeEditor = { value: "", focus() {} };
  h.pasteUI.querySelector = (sel) => (sel === ".paste-editor" ? fakeEditor : null);
  h.pasteUI.emit("click", { target: { closest: () => ({ dataset: { pasteToggle: idA } }) } });
  assert.equal(fakeEditor.value, blockA);
  assert.match(h.pasteUI.innerHTML, /paste-card expanded/);

  // Edit card A in place
  const editedA = blockA + "\nA-12-edited";
  h.pasteUI.emit("input", { target: { dataset: { pasteEdit: idA }, value: editedA, closest: () => null } });
  assert.equal(draft.pastes[0].text, editedA);

  // Delete card B
  h.pasteUI.emit("click", { target: { closest: () => ({ dataset: { pasteRm: idB } }) } });
  assert.deepEqual(Array.from(draft.pastes, (p) => p.id), [idA, idC]);

  // Restore card C inline to textarea
  h.input.value = "请重点看这两段：";
  h.pasteUI.emit("click", { target: { closest: () => ({ dataset: { pasteInline: idC } }) } });
  assert.deepEqual(Array.from(draft.pastes, (p) => p.id), [idA]);
  assert.equal(h.input.value, `请重点看这两段：\n\n${blockC}`);

  // Add another paste card and verify persisted draft restores cleanly in a fresh composer
  h.pasteText(blockB);
  await draft.writing;
  const key = draftKey("composer", "A", "node-a");
  assert.equal(records.get(key).pastes.length, 2);
  assert.equal(h.form._draftInfo("A", "node-a").text, true);
  assert.equal(h.form._draftInfo("A", "node-a").any, true);

  const restored = createComposerHarness({ records });
  await restored.loaded;
  assert.equal(restored.form._selectDraft().pastes.length, 2);
  assert.equal(restored.form._selectDraft().pastes[0].text, editedA);
  assert.equal(restored.form._selectDraft().pastes[1].text, blockB);
  assert.equal(restored.input.value, `请重点看这两段：\n\n${blockC}`);

  // Submit multi-card + typed text: full verbatim payload sent and cards cleared
  h.form.requestSubmit();
  await flush();
  assert.equal(sent.length, 1);
  assert.equal(sent[0], `${editedA}\n\n${blockB}\n\n请重点看这两段：\n\n${blockC}`);
  assert.equal(draft.pastes.length, 0);
  assert.equal(h.input.value, "");
  assert.equal(h.pasteUI.hidden, true);

  // Paste-only submit fails -> cards restore only to originating pane
  failNext = defer();
  h.pasteText(blockB);
  h.form.requestSubmit();
  h.open("B", "node-b");
  assert.equal(h.form._selectDraft().pastes.length, 0);
  failNext.reject(new Error("network failed"));
  await flush();
  assert.equal(h.form._selectDraft().pastes.length, 0);
  h.open("A", "node-a");
  assert.equal(h.form._selectDraft().pastes.length, 1);
  assert.equal(h.form._selectDraft().pastes[0].text, blockB);
});

test("bindComposer: opt-linked composer does not capture pastes into normal draft", async () => {
  const h = createComposerHarness();
  await h.loaded;
  h.setOptLinked(true);
  const longText = Array.from({ length: 15 }, (_, i) => `opt line ${i + 1}`).join("\n");
  const ev = h.pasteText(longText);
  assert.equal(ev.defaultPrevented, false);
  assert.equal(h.form._selectDraft().pastes.length, 0);
});

test("P0-1 regression: single IDB write abort preserves paste card across subsequent typing, pane switch and reload", async () => {
  const records = new Map();
  let abortedOnce = false;
  const h = createComposerHarness({
    records,
    writeDraftOverride: async (key, _epoch, before, next, filesChanged, disk) => {
      if (!abortedOnce && next.pastes?.length) {
        abortedOnce = true;
        throw new Error("AbortError: simulated IDBTransaction.abort()");
      }
      const record = disk.patchDraft(records.get(key) || disk.emptyDraft(), before, next, filesChanged);
      if (disk.hasDraft(record)) records.set(key, structuredClone(record));
      else records.delete(key);
      return record;
    },
  });
  await h.loaded;

  const exact805 = "\n  " + "汉".repeat(800) + "\n\n";
  h.pasteText(exact805);
  await h.form._selectDraft().writing;
  assert.equal(abortedOnce, true);
  assert.equal(h.form._selectDraft().pastes.length, 1);
  assert.equal(records.size, 0);

  // Subsequent typing must merge uncommitted paste card instead of wiping it
  h.input.value = "补充说明";
  h.input.emit("input");
  h.form._saveDraft();
  await h.form._selectDraft().writing;

  assert.equal(h.form._selectDraft().pastes.length, 1);
  assert.equal(h.form._selectDraft().pastes[0].text, exact805);
  const key = draftKey("composer", "A", "node-a");
  assert.equal(records.get(key).pastes.length, 1);
  assert.equal(records.get(key).pastes[0].text, exact805);
  assert.equal(records.get(key).text, "补充说明");

  // Reloading in a fresh composer restores both paste card and typed text
  const restored = createComposerHarness({ records });
  await restored.loaded;
  assert.equal(restored.form._selectDraft().pastes.length, 1);
  assert.equal(restored.form._selectDraft().pastes[0].text, exact805);
  assert.equal(restored.input.value, "补充说明");
});

test("P0-2 regression: rejected send (receipt.state=failed) after switching scope restores paste card & persisted draft to originating scope", async () => {
  const records = new Map();
  const pendingSend = defer();
  const sentBodies = [];
  const h = createComposerHarness({
    records,
    send: async (_shown, ready) => {
      sentBodies.push(await ready);
      return pendingSend.promise;
    },
  });
  await h.loaded;

  const exact805 = "\n  " + "汉".repeat(800) + "\n\n";
  h.pasteText(exact805);
  await h.form._selectDraft().writing;
  const keyA = draftKey("composer", "A", "node-a");
  assert.equal(records.get(keyA).pastes.length, 1);

  h.form.requestSubmit();
  // Switch to scope B while A's send is in flight
  h.open("B", "node-b");
  assert.equal(h.form._selectDraft().pastes.length, 0);

  // Hub explicitly rejects A with HTTP 400 (mapped to receipt.state === "failed")
  pendingSend.resolve({ receipt: { state: "failed", reason: "bad request" } });
  await flush();
  await flush();

  // B must remain clean; A's in-memory and persisted draft must both have the paste card back
  assert.equal(h.form._selectDraft().pastes.length, 0);
  assert.equal(records.get(keyA).pastes.length, 1);
  assert.equal(records.get(keyA).pastes[0].text, exact805);

  await h.open("A", "node-a");
  assert.equal(h.form._selectDraft().pastes.length, 1);
  assert.equal(h.form._selectDraft().pastes[0].text, exact805);

  // Fresh reload restores A's draft intact
  const fresh = createComposerHarness({ records });
  await fresh.loaded;
  assert.equal(fresh.form._selectDraft().pastes.length, 1);
  assert.equal(fresh.form._selectDraft().pastes[0].text, exact805);

  // When a subsequent send succeeds (queued), persisted draft is cleaned up
  const okSend = defer();
  const h2 = createComposerHarness({
    records,
    send: async (_shown, ready) => { await ready; return okSend.promise; },
  });
  await h2.loaded;
  assert.equal(h2.form._selectDraft().pastes.length, 1);
  h2.form.requestSubmit();
  okSend.resolve({ receipt: { state: "queued" } });
  await flush();
  await flush();
  assert.equal(records.has(keyA), false);
});

test("P1-1 regression: paste card with leading/trailing whitespace & newlines keeps exact length with file attachment and file quote", async () => {
  const sent = [];
  const h = createComposerHarness({
    send: async (_shown, ready) => {
      sent.push(await ready);
      return { receipt: { state: "queued" } };
    },
  });
  await h.loaded;

  const exact805 = "\n  " + "汉".repeat(800) + "\n\n";
  assert.equal(exact805.length, 805);
  h.pasteText(exact805);
  h.pasteImage("report.txt");
  await flush();

  h.form.requestSubmit();
  await flush();
  assert.equal(sent.length, 1);
  const attachMarker = "\n\n附件：\n/uploads/report.txt";
  assert.ok(sent[0].endsWith(attachMarker), "expected attachment suffix");
  const bodyBeforeAttach = sent[0].slice(0, -attachMarker.length);
  assert.equal(bodyBeforeAttach.length, 805);
  assert.equal(bodyBeforeAttach, exact805);

  // Also verify with a file quote + attachment together
  h.pasteText(exact805);
  h.form._selectDraft().quotes.push({
    id: "q1", node: "node-a", machine: "node-a", path: "/a/b.go", a: 1, b: 2,
    version: "1234567", at: "2026-12-08T12:00:00Z", text: "quoted line", note: "",
  });
  h.pasteImage("spec.txt");
  await flush();
  h.form.requestSubmit();
  await flush();
  assert.equal(sent.length, 2);
  assert.ok(sent[1].includes(`\n\n${exact805}\n\n附件：\n/uploads/spec.txt`), "quoted + attached paste body must be byte-for-byte intact");
});

// ───────────────────────────── Real Headless Browser E2E
const endpoint = process.env.COLLIE_TEST_CDP;
const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!(endpoint || playwrightPath);
const demoOrigin = "https://collie-long-paste-test.example";
const demoAssets = new URL("../../docs/demo/", import.meta.url);
const mimeTypes = {
  html: "text/html; charset=utf-8",
  js: "text/javascript",
  css: "text/css",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};

async function openBrowser() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath || "playwright");
  if (endpoint) {
    const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
    return { browser, close: () => browser.close() };
  }
  const browser = await chromium.launch({ headless: true });
  return { browser, close: () => browser.close() };
}

async function mountDemo(context) {
  const demoJs = await readFile(new URL("demo.js", demoAssets), "utf8");
  const threaded = demoJs.replace(
    '  const pinnedIds = [entries[1].id];',
    `  entries.push(
    entry("user", "回复串 A 首条追问", { at: ago(0.9), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
    entry("collie", "收到，正在跟进回复串 A。", { at: ago(0.8), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
    entry("user", "回复串 B 首条追问", { at: ago(0.7), re: { entry: entries[4].id, who: "你", text: entries[4].text } }),
    entry("collie", "收到，正在跟进回复串 B。", { at: ago(0.6), re: { entry: entries[4].id, who: "你", text: entries[4].text } }),
  );
  const pinnedIds = [entries[1].id];`,
  );
  assert.notEqual(threaded, demoJs, "demo.js no longer has the pinned line that the reply threads go before");
  const sayRoute = 'if (p === "/api/super/say") {';
  const instrumented = threaded.replace(sayRoute, `${sayRoute}
      (window.__sentSays ||= []).push(body);
      if (typeof window.__onSuperSay === "function") return await window.__onSuperSay(body, json);`);
  assert.notEqual(instrumented, threaded, "demo.js no longer has the /api/super/say route to watch");
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== demoOrigin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "demo.js") return route.fulfill({ contentType: mimeTypes.js, body: instrumented });
    const contentType = mimeTypes[rel.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(rel) || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(new URL(rel, demoAssets)) });
    } catch (err) {
      if (err.code !== "ENOENT") throw err;
      return route.fulfill({ status: 404 });
    }
  });
}

async function dispatchPasteText(page, selector, text) {
  await page.evaluate(({ selector, text }) => {
    const el = document.querySelector(selector);
    el.focus();
    const dt = new DataTransfer();
    dt.setData("text/plain", text);
    const ev = new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true });
    const notCanceled = el.dispatchEvent(ev);
    if (notCanceled) {
      const start = el.selectionStart ?? el.value.length;
      const end = el.selectionEnd ?? el.value.length;
      el.value = el.value.slice(0, start) + text + el.value.slice(end);
      el.setSelectionRange(start + text.length, start + text.length);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    }
  }, { selector, text });
}

// Text typed right before a reload comes back once the hub has confirmed the account, after the cards.
async function textRestored(page, text) {
  const input = page.locator("#super-input");
  for (const end = Date.now() + 5000; await input.inputValue() !== text && Date.now() < end;) await page.waitForTimeout(20);
  assert.equal(await input.inputValue(), text);
}

test("browser E2E (desktop 1280x800 & mobile 390x844): long paste collapse, expand/edit, inline, delete, multi-card submit, image paste, zero overflow", { skip: !canRunBrowser }, async (t) => {
  const { browser, close } = await openBrowser();
  t.after(close);

  for (const cfg of [
    { name: "desktop", viewport: { width: 1280, height: 800 }, isMobile: false, hasTouch: false },
    { name: "mobile", viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true },
  ]) {
    const context = await browser.newContext({
      viewport: cfg.viewport,
      isMobile: cfg.isMobile,
      hasTouch: cfg.hasTouch,
      locale: "zh-CN",
      serviceWorkers: "block",
    });
    t.after(() => context.close());
    await mountDemo(context);

    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await page.goto(`${demoOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-input", { state: "visible", timeout: 10000 }).catch((err) => {
      throw new Error(`${cfg.name}: #super-input not visible (${err.message}); pageErrors=${JSON.stringify(pageErrors)}`);
    });
    // Hide the demo-only floating badge so it does not cover bottom-right controls on narrow mobile viewports.
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });

    // 1. Short paste stays in textarea
    await dispatchPasteText(page, "#super-input", "短粘贴\n第二行");
    assert.equal(await page.locator("#super-composer .paste-card").count(), 0);
    assert.equal(await page.locator("#super-input").inputValue(), "短粘贴\n第二行");
    await page.locator("#super-input").fill("");

    // 2. Long paste collapses into compact card without inflating textarea
    const log1 = Array.from({ length: 24 }, (_, i) => `[20:15:${String(i).padStart(2, "0")}] ERROR worker/task-${i}: stack trace frame detail payload`).join("\n");
    const log2 = Array.from({ length: 14 }, (_, i) => `const step${i + 1} = verifyPipelineStage(${i + 1}, { retry: true });`).join("\n");

    await dispatchPasteText(page, "#super-input", log1);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 1);
    assert.equal(await page.locator("#super-input").inputValue(), "");
    const inputH = await page.locator("#super-input").evaluate((el) => el.getBoundingClientRect().height);
    assert.ok(inputH <= 64, `${cfg.name}: textarea should stay compact (${inputH}px)`);

    // 3. Second long paste coexists + click expand & edit + check no horizontal overflow
    await dispatchPasteText(page, "#super-input", log2);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 2);

    await page.locator("#super-composer .paste-toggle").first().click();
    const editor = page.locator("#super-composer .paste-editor");
    await editor.waitFor({ state: "visible" });
    assert.equal(await editor.inputValue(), log1);
    const editedLog1 = log1 + "\n[20:15:99] NOTE verified line";
    await editor.fill(editedLog1);
    assert.match(await page.locator("#super-composer .paste-meta").first().textContent(), /25 行/);

    const overflow = await page.evaluate(() => ({
      docOverflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      cboxOverflow: document.querySelector("#super-composer .cbox").scrollWidth > document.querySelector("#super-composer .cbox").clientWidth + 1,
    }));
    assert.equal(overflow.docOverflow, false, `${cfg.name}: no document horizontal overflow`);
    assert.equal(overflow.cboxOverflow, false, `${cfg.name}: no composer horizontal overflow`);

    // 4. Add a 3rd card, delete it with x, verify 2 remain
    const log3 = "Z".repeat(900);
    await dispatchPasteText(page, "#super-input", log3);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 3);
    await page.locator("#super-composer .paste-rm").nth(2).click();
    assert.equal(await page.locator("#super-composer .paste-card").count(), 2);

    // 5. Type note + verify draft persists across reload + submit -> full lossless payload arrives at /api/super/say & cards cleared
    await page.locator("#super-input").fill("请帮我对比这两段日志并查明原因");
    await page.waitForTimeout(120);
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-input", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
    await page.waitForFunction(() => document.querySelectorAll("#super-composer .paste-card").length === 2);
    await textRestored(page, "请帮我对比这两段日志并查明原因");

    // Verify bilingual live switch on rendered paste cards
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    assert.match(await page.locator("#super-composer .paste-meta").first().textContent(), /Pasted text · 25 lines/);
    await page.evaluate(() => window.DuomuI18n.setLang("zh"));
    assert.match(await page.locator("#super-composer .paste-meta").first().textContent(), /粘贴文本 · 25 行/);

    if (!cfg.isMobile) {
      await page.locator("#super-input").focus();
      await page.keyboard.press("Enter");
    } else {
      await page.locator("#super-composer .send").click();
    }
    await page.waitForFunction(() => (window.__sentSays || []).length >= 1);
    const sentText = await page.evaluate(() => window.__sentSays.at(-1).text);
    assert.equal(sentText, `${editedLog1}\n\n${log2}\n\n请帮我对比这两段日志并查明原因`);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 0);
    assert.equal(await page.locator("#super-input").inputValue(), "");

    // 6. Move to input (还原为正文)
    await dispatchPasteText(page, "#super-input", log2);
    await page.locator("#super-composer .paste-toggle").first().click();
    await page.locator("#super-composer [data-paste-inline]").click();
    assert.equal(await page.locator("#super-composer .paste-card").count(), 0);
    assert.equal(await page.locator("#super-input").inputValue(), log2);
    await page.locator("#super-input").fill("");

    // 7. Image paste creates file chip, NOT paste card
    await page.evaluate(() => {
      const el = document.querySelector("#super-input");
      el.focus();
      const dt = new DataTransfer();
      dt.items.add(new File([new Uint8Array([137, 80, 78, 71])], "capture.png", { type: "image/png" }));
      el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    });
    await page.waitForSelector("#super-composer .files .file", { state: "visible" });
    assert.equal(await page.locator("#super-composer .paste-card").count(), 0);
    assert.match(await page.locator("#super-composer .files").textContent(), /capture\.png/);

    assert.deepEqual(pageErrors, [], `${cfg.name}: no uncaught page errors`);
  }
});

test("browser E2E r1 regressions: P0-1 IDB abort, P0-2 reply-thread HTTP 400 restore & reload, P1-1 attachment exact 805 chars, P1-2 390px touch hit-test", { skip: !canRunBrowser }, async (t) => {
  const { browser, close } = await openBrowser();
  t.after(close);

  const exact805 = "\n  " + "汉".repeat(800) + "\n\n";
  assert.equal(exact805.length, 805);

  // ── P0-1 + P1-1 on desktop Chromium with real IndexedDB
  {
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: "zh-CN", serviceWorkers: "block" });
    t.after(() => context.close());
    await mountDemo(context);
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await page.goto(`${demoOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-input", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });

    // Abort ONLY the first IndexedDB write that holds a paste card
    await page.evaluate(() => {
      const origPut = IDBObjectStore.prototype.put;
      window.__idbAborted = false;
      IDBObjectStore.prototype.put = function (value, key) {
        const req = origPut.call(this, value, key);
        if (!window.__idbAborted && this.name === "draftParts" && key?.[1] === "pastes" && value.length) {
          window.__idbAborted = true;
          const tx = this.transaction;
          queueMicrotask(() => tx.abort());
        }
        return req;
      };
    });

    await dispatchPasteText(page, "#super-input", exact805);
    await page.waitForFunction(() => window.__idbAborted === true);
    await page.waitForTimeout(100);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 1);

    // Next normal typing must NOT wipe the paste card and must persist both
    await page.locator("#super-input").fill("后续键入不丢卡");
    await page.waitForTimeout(200);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 1);

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-input", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
    await page.waitForFunction(() => document.querySelectorAll("#super-composer .paste-card").length === 1);
    await textRestored(page, "后续键入不丢卡");

    // P1-1: attach a file and send exact 805-char paste card with no typed text
    await page.locator("#super-input").fill("");
    await page.evaluate(() => {
      const el = document.querySelector("#super-input");
      el.focus();
      const dt = new DataTransfer();
      dt.items.add(new File(["sample"], "notes.txt", { type: "text/plain" }));
      el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    });
    await page.waitForSelector("#super-composer .files .file", { state: "visible" });
    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => (window.__sentSays || []).length >= 1);
    const sentWithFile = await page.evaluate(() => window.__sentSays.at(-1).text);
    const attachIdx = sentWithFile.lastIndexOf("\n\n附件：\n");
    assert.ok(attachIdx > 0, "expected attachment block");
    const beforeAttach = sentWithFile.slice(0, attachIdx);
    assert.equal(beforeAttach.length, 805, "paste card with leading/trailing whitespace must not be trimmed when sent with attachment");
    assert.equal(beforeAttach, exact805);
    assert.deepEqual(pageErrors, []);
  }

  // ── P0-2: Reply thread A send -> switch to B -> Hub returns HTTP 400 -> return to A & reload preserves card
  {
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: "zh-CN", serviceWorkers: "block" });
    t.after(() => context.close());
    await mountDemo(context);
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await page.goto(`${demoOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-thread [data-run]", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });

    const runButtons = page.locator("#super-thread [data-run]");
    assert.ok((await runButtons.count()) >= 2, "expected at least 2 reply threads");
    const rootA = await runButtons.nth(0).getAttribute("data-run");
    const rootB = await runButtons.nth(1).getAttribute("data-run");
    assert.notEqual(rootA, rootB);

    // Open thread A, paste exact 805 chars, verify persisted in IDB
    await runButtons.nth(0).click();
    await page.waitForSelector("#run-input", { state: "visible" });
    await dispatchPasteText(page, "#run-input", exact805);
    await page.waitForFunction(() => document.querySelectorAll("#run-composer .paste-card").length === 1);
    await page.waitForTimeout(150);

    // Defer /api/super/say so we can switch from A to B while A is in flight, then reject with HTTP 400
    await page.evaluate(() => {
      window.__onSuperSay = (_body, json) => new Promise((resolve) => {
        window.__rejectInflightSay = () => resolve(json({ error: "rejected by hub" }, 400));
      });
    });

    await page.locator("#run-composer .send").click();
    await page.waitForFunction(() => typeof window.__rejectInflightSay === "function");

    // Switch to thread B and reject A's HTTP 400
    await page.locator(`#super-thread [data-run="${rootB}"]`).click();
    await page.waitForTimeout(80);
    assert.equal(await page.locator("#run-composer .paste-card").count(), 0);

    await page.evaluate(() => window.__rejectInflightSay());
    await page.waitForTimeout(200);
    // B still has 0 cards
    assert.equal(await page.locator("#run-composer .paste-card").count(), 0);

    // Return to A: paste card is restored
    await page.locator(`#super-thread [data-run="${rootA}"]`).click();
    await page.waitForFunction(() => document.querySelectorAll("#run-composer .paste-card").length === 1);
    await page.locator("#run-composer .paste-toggle").first().click();
    assert.equal(await page.locator("#run-composer .paste-editor").inputValue(), exact805);

    // Reload page and reopen A (if not already restored by history.state.run): paste card is STILL restored from IndexedDB
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-thread [data-run]", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
    if (await page.locator("#run-view").isHidden()) {
      await page.locator(`#super-thread [data-run="${rootA}"]`).click();
    }
    await page.waitForSelector("#run-input", { state: "visible" });
    await page.waitForFunction(() => document.querySelectorAll("#run-composer .paste-card").length === 1);
    await page.locator("#run-composer .paste-toggle").first().click();
    assert.equal(await page.locator("#run-composer .paste-editor").inputValue(), exact805);
    assert.deepEqual(pageErrors, []);
  }

  // ── P1-2: 390px coarse-pointer touch targets & right-edge hit test in both light and dark themes
  {
    const context = await browser.newContext({
      viewport: { width: 390, height: 844 },
      isMobile: true,
      hasTouch: true,
      locale: "zh-CN",
      serviceWorkers: "block",
    });
    t.after(() => context.close());
    await mountDemo(context);
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await page.goto(`${demoOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-input", { state: "visible", timeout: 10000 });
    await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });

    const block1 = Array.from({ length: 14 }, (_, i) => `mobile-card-1 line ${i + 1}`).join("\n");
    const block2 = Array.from({ length: 14 }, (_, i) => `mobile-card-2 line ${i + 1}`).join("\n");
    await dispatchPasteText(page, "#super-input", block1);
    await dispatchPasteText(page, "#super-input", block2);
    assert.equal(await page.locator("#super-composer .paste-card").count(), 2);

    for (const theme of ["light", "dark"]) {
      await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
      // Expand first card
      await page.locator("#super-composer .paste-toggle").first().tap();
      await page.locator("#super-composer .paste-editor").waitFor({ state: "visible" });

      const metrics = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const card = document.querySelector("#super-composer .paste-card");
        const pastes = card.parentElement;
        const toggle = card.querySelector(".paste-toggle");
        const rm = card.querySelector(".paste-rm");
        const editor = card.querySelector(".paste-editor");
        const acts = [...card.querySelectorAll(".paste-act")];
        const tr = toggle.getBoundingClientRect();
        const rr = rm.getBoundingClientRect();
        const er = editor.getBoundingClientRect();
        const hitRightEdge = document.elementFromPoint(tr.right - 2, tr.top + tr.height / 2);
        const hitRmLeftEdge = document.elementFromPoint(rr.left + 2, rr.top + rr.height / 2);
        const hitEditorBottom = document.elementFromPoint(er.left + er.width / 2, er.bottom - 2);
        return {
          pastesOverflowX: Math.max(0, pastes.scrollWidth - pastes.clientWidth),
          toggleH: tr.height,
          toggleHit: measure(toggle),
          rmW: rr.width,
          rmH: rr.height,
          rmHit: measure(rm),
          gap: rr.left - tr.right,
          actHits: acts.map((a) => ({ h: a.getBoundingClientRect().height, ...measure(a) })),
          hitRightIsToggle: !!hitRightEdge?.closest(".paste-toggle"),
          hitRightIsRm: !!hitRightEdge?.closest(".paste-rm"),
          hitRmIsRm: !!hitRmLeftEdge?.closest(".paste-rm"),
          hitEditorBottomIsEditor: hitEditorBottom === editor || editor.contains(hitEditorBottom),
          tapX: tr.right - 2,
          tapY: tr.top + tr.height / 2,
        };
      }, measureTouchHit.toString());

      assert.ok(metrics.pastesOverflowX <= 1, `${theme}: .pastes horizontal overflow ${metrics.pastesOverflowX}px`);
      assert.ok(metrics.toggleH >= 32 && metrics.toggleHit.hitH >= 44, `${theme}: toggle visual/hit height ${metrics.toggleH}/${metrics.toggleHit.hitH} < 32/44`);
      assert.ok(metrics.rmW >= 32 && metrics.rmH >= 32 && metrics.rmHit.hitW >= 44 && metrics.rmHit.hitH >= 44, `${theme}: rm visual/hit ${metrics.rmW}x${metrics.rmH} / ${metrics.rmHit.hitW}x${metrics.rmHit.hitH}`);
      assert.ok(metrics.gap >= 4, `${theme}: gap between toggle and rm (${metrics.gap}px) too small`);
      for (const act of metrics.actHits) assert.ok(act.h >= 32 && act.hitH >= 44, `${theme}: action visual/hit height ${act.h}/${act.hitH} < 32/44`);
      assert.equal(metrics.hitRightIsToggle, true, `${theme}: right edge of toggle must hit toggle`);
      assert.equal(metrics.hitRightIsRm, false, `${theme}: right edge of toggle must NEVER hit delete`);
      assert.equal(metrics.hitRmIsRm, true, `${theme}: left edge of rm must hit delete`);
      assert.equal(metrics.hitEditorBottomIsEditor, true, `${theme}: paste-editor bottom edge must not be stolen by action buttons`);

      // Real touchscreen tap on expanded .paste-editor top/bottom inner 1px must not trigger toggle/inline actions
      const editorEdges = await page.evaluate(() => {
        const er = document.querySelector("#super-composer .paste-editor").getBoundingClientRect();
        const act = document.querySelector("#super-composer .paste-act").getBoundingClientRect();
        return {
          topX: er.left + er.width / 2,
          topY: er.top + 1,
          botX: act.left + act.width / 2,
          botY: er.bottom - 1,
        };
      });
      await page.touchscreen.tap(editorEdges.topX, editorEdges.topY);
      assert.equal(await page.locator("#super-composer .paste-card.expanded").count(), 1, `${theme}: tapping .paste-editor top 1px must not collapse card`);
      await page.touchscreen.tap(editorEdges.botX, editorEdges.botY);
      assert.equal(await page.locator("#super-composer .paste-card").count(), 2, `${theme}: tapping .paste-editor bottom 1px must not inline/remove card`);
      assert.equal(await page.locator("#super-composer .paste-card.expanded").count(), 1, `${theme}: tapping .paste-editor bottom 1px must not collapse card`);

      // Real touchscreen tap 2px inside right edge of toggle collapses card 1 without deleting it!
      await page.touchscreen.tap(metrics.tapX, metrics.tapY);
      assert.equal(await page.locator("#super-composer .paste-card").count(), 2, `${theme}: tapping toggle right edge must not delete card`);
      assert.equal(await page.locator("#super-composer .paste-card.expanded").count(), 0, `${theme}: tapping toggle right edge should collapse card`);

      // Real touchscreen tap near #super-input top edge (3.5px inside, under collapsed card toggle & rm) must not expand or delete cards
      const inputTopPts = await page.evaluate(() => {
        const ir = document.querySelector("#super-input").getBoundingClientRect();
        const lastCard = [...document.querySelectorAll("#super-composer .paste-card")].at(-1);
        const rmR = lastCard.querySelector(".paste-rm").getBoundingClientRect();
        return {
          midX: ir.left + ir.width / 2,
          rmX: rmR.left + rmR.width / 2,
          y: ir.top + 3.5,
        };
      });
      await page.touchscreen.tap(inputTopPts.midX, inputTopPts.y);
      assert.equal(await page.locator("#super-composer .paste-card.expanded").count(), 0, `${theme}: tapping #super-input top edge (3.5px) must not expand paste card`);
      await page.touchscreen.tap(inputTopPts.rmX, inputTopPts.y);
      assert.equal(await page.locator("#super-composer .paste-card").count(), 2, `${theme}: tapping #super-input top-right edge (3.5px) must not delete paste card`);
    }
    assert.deepEqual(pageErrors, []);
  }
});
