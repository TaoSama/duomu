import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const read = (path) => readFileSync(new URL("../../" + path, import.meta.url), "utf8");

// ---- Markdown pipeline, loaded the same way as the rich-text suite ----------
const mdContext = vm.createContext({ window: {}, URL, console });
for (const file of ["icons.js", "markdown.js", "rich-content.js", "highlight.js", "clipboard-rich.js"]) {
  vm.runInContext(read("web/" + file), mdContext);
}
const { createRenderer, esc } = mdContext.window.duomuMarkdown;
const highlighter = mdContext.window.duomuHighlight.createHighlighter(esc);
const md = createRenderer({ ...highlighter });
const clipboard = mdContext.duomuClipboard;

const REPRESENTATIVE = [
  "**加粗文本**",
  "",
  "- 第一项",
  "- 第二项",
  "",
  "```go",
  "package main",
  "func main() {}",
  "```",
  "",
  "| 名称 | 值 |",
  "| --- | --- |",
  "| a | 1 |",
].join("\n");

test("richMimeMap exposes both flavours and keeps raw Markdown as plain text", () => {
  const html = md(REPRESENTATIVE, { rich: true, copyCode: true, shareBlocks: true });
  const map = clipboard.richMimeMap(REPRESENTATIVE, html);
  assert.deepEqual(Object.keys(map).sort(), ["text/html", "text/plain"]);
  assert.equal(map["text/plain"], REPRESENTATIVE);
  assert.ok(map["text/html"].startsWith('<meta charset="utf-8">'), "HTML flavour must declare UTF-8");
  const body = map["text/html"].slice('<meta charset="utf-8">'.length);
  assert.match(body, /<strong>加粗文本<\/strong>/, "bold survives");
  assert.match(body, /<ul>[\s\S]*<li>第一项<\/li>/, "unordered list survives");
  assert.match(body, /<pre>[\s\S]*<code[^>]*data-lang="go"/, "code block survives");
  assert.match(body, /<table>[\s\S]*<td>a<\/td>/, "table survives");
});

test("the HTML flavour cannot carry a raw script or event handler from the source", () => {
  const text = '<script>alert(1)</script>\n\n<img src=x onerror="alert(1)">';
  const html = md(text, { rich: true });
  const rich = clipboard.richMimeMap(text, html)["text/html"];
  assert.doesNotMatch(rich, /<script/i);
  assert.doesNotMatch(rich, /<img/i);
  assert.doesNotMatch(rich, /onerror="/i);
  assert.match(rich, /&lt;script&gt;/);
  assert.match(rich, /&lt;img/);
});

class BlobStub {
  constructor(parts, options) {
    this.parts = parts;
    this.type = options?.type || "";
  }
}

test("buildClipboardPayload wraps each flavour in a typed Blob", () => {
  const context = vm.createContext({ console, Blob: BlobStub });
  vm.runInContext(read("web/clipboard-rich.js"), context);
  const payload = context.duomuClipboard.buildClipboardPayload("raw", "<p>rich</p>");
  assert.equal(payload["text/plain"].type, "text/plain");
  assert.equal(payload["text/plain"].parts[0], "raw");
  assert.equal(payload["text/html"].type, "text/html");
  assert.equal(payload["text/html"].parts[0], '<meta charset="utf-8"><p>rich</p>');
});

// ---- DOM / navigator stubs for copyRich fallback paths ----------------------
class FakeElement {
  constructor(tag) {
    this.tagName = String(tag).toUpperCase();
    this.style = {};
    this.attributes = {};
    this.children = [];
    this.value = "";
    this.innerHTML = "";
    this.contentEditable = "";
    this.focused = false;
    this.selected = false;
    this.removed = false;
  }
  setAttribute(name, value) { this.attributes[name] = String(value); }
  focus() { this.focused = true; }
  append(...nodes) { for (const node of nodes) this.children.push(node); }
  appendChild(node) { this.children.push(node); return node; }
  select() { this.selected = true; }
  remove() { this.removed = true; }
}

function makeSelection(seed = []) {
  const ranges = [...seed];
  return {
    ranges,
    get rangeCount() { return ranges.length; },
    getRangeAt(i) { return ranges[i]; },
    removeAllRanges() { ranges.length = 0; },
    addRange(range) { ranges.push(range); },
  };
}

function makeDocument({ execCommand = () => true, selection = makeSelection() } = {}) {
  const created = [];
  const execCalls = [];
  const listeners = new Map();
  let lastCopyData = null;
  const doc = {
    body: new FakeElement("body"),
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { listeners.get(type)?.delete(fn); },
    createElement(tag) {
      const el = new FakeElement(tag);
      created.push(el);
      return el;
    },
    createRange() {
      return { selected: null, selectNodeContents(node) { this.selected = node; } };
    },
    getSelection() { return selection; },
    execCommand(command) {
      execCalls.push(command);
      const result = execCommand(command);
      if (command === "copy") {
        for (const fn of listeners.get("copy") || []) {
          const setData = (type, value) => { lastCopyData ||= {}; lastCopyData[type] = value; };
          fn({ clipboardData: { setData }, preventDefault() { this.prevented = true; } });
        }
      }
      return result;
    },
    get lastCopyData() { return lastCopyData; },
    copyListenerCount() { return listeners.get("copy")?.size || 0; },
  };
  return { doc, created, execCalls, selection };
}

const quietConsole = { log() {}, info() {}, warn() {}, error() {}, debug() {} };

function loadCopyRich(stubs = {}) {
  const context = vm.createContext({ console: quietConsole, ...stubs });
  vm.runInContext(read("web/clipboard-rich.js"), context);
  return context;
}

test("secure context writes one ClipboardItem carrying both typed Blobs", async () => {
  const received = [];
  class ItemStub {
    constructor(payload) { this.payload = payload; received.push(payload); }
  }
  const writeCalls = [];
  const context = loadCopyRich({
    Blob: BlobStub,
    ClipboardItem: ItemStub,
    window: { isSecureContext: true },
    navigator: { clipboard: { write: async (items) => writeCalls.push(items) } },
  });
  const html = "<p>**not markdown**</p>";
  const ok = await context.duomuClipboard.copyRich("raw **md**", html);
  assert.equal(ok, true);
  assert.equal(writeCalls.length, 1);
  assert.equal(received.length, 1);
  const payload = received[0];
  assert.equal(payload["text/plain"].type, "text/plain");
  assert.equal(payload["text/plain"].parts[0], "raw **md**");
  assert.equal(payload["text/html"].type, "text/html");
  assert.ok(payload["text/html"].parts[0].startsWith('<meta charset="utf-8"><p>'));
  assert.equal(writeCalls[0][0] instanceof ItemStub, true);
});

test("ClipboardItem write failure falls through to the selection copy", async () => {
  const userRange = { cloneRange: () => ({ restored: true }) };
  const dom = makeDocument({ selection: makeSelection([userRange]) });
  const context = loadCopyRich({
    Blob: class {},
    ClipboardItem: class {},
    window: { isSecureContext: true },
    navigator: { clipboard: { write: async () => { throw new Error("not allowed"); } } },
    document: dom.doc,
  });
  const ok = await context.duomuClipboard.copyRich("raw", "<p>rich</p>");
  assert.equal(ok, true);
  assert.deepEqual(dom.execCalls, ["copy"]);
  const box = dom.created[0];
  assert.equal(box.tagName, "DIV");
  assert.equal(box.attributes.contenteditable, "true");
  assert.equal(box.innerHTML, "<p>rich</p>");
  assert.equal(box.focused, true);
  assert.equal(box.removed, true);
  // The copy event supplies both flavours explicitly and raw Markdown survives.
  assert.equal(dom.doc.lastCopyData["text/plain"], "raw");
  assert.equal(dom.doc.lastCopyData["text/html"], '<meta charset="utf-8"><p>rich</p>');
  assert.equal(dom.doc.copyListenerCount(), 0, "copy listener is removed afterwards");
  // The user's pre-existing selection is restored.
  assert.equal(dom.selection.ranges.length, 1);
  assert.equal(dom.selection.ranges[0].restored, true);
});

test("without ClipboardItem the contenteditable execCommand path succeeds", async () => {
  const dom = makeDocument();
  const context = loadCopyRich({
    window: { isSecureContext: true },
    navigator: { clipboard: { write: async () => {} } },
    document: dom.doc,
  });
  const ok = await context.duomuClipboard.copyRich("raw markdown", "<strong>rich</strong>");
  assert.equal(ok, true);
  assert.deepEqual(dom.execCalls, ["copy"]);
  assert.equal(dom.created.length, 1);
  assert.equal(dom.created[0].innerHTML, "<strong>rich</strong>");
  assert.equal(dom.doc.lastCopyData["text/plain"], "raw markdown");
});

test("a failed rich selection falls back to the textarea and writes plain text", async () => {
  let calls = 0;
  const dom = makeDocument({ execCommand: () => (++calls === 1 ? false : true) });
  const context = loadCopyRich({
    window: { isSecureContext: false },
    document: dom.doc,
  });
  const ok = await context.duomuClipboard.copyRich("plain **source**", "<p>rich</p>");
  assert.equal(ok, true);
  assert.deepEqual(dom.execCalls, ["copy", "copy"]);
  assert.equal(dom.created.length, 2);
  const [box, ta] = dom.created;
  assert.equal(box.tagName, "DIV");
  assert.equal(ta.tagName, "TEXTAREA");
  assert.equal(ta.value, "plain **source**");
  assert.equal(ta.attributes.readonly, "");
  assert.equal(ta.selected, true);
  assert.equal(ta.removed, true);
});

test("a throwing selection copy is caught and still reaches the textarea fallback", async () => {
  let calls = 0;
  const dom = makeDocument({ execCommand: () => {
    calls++;
    if (calls === 1) throw new Error("selection unavailable");
    return true;
  } });
  const context = loadCopyRich({ window: {}, document: dom.doc });
  const ok = await context.duomuClipboard.copyRich("raw", "<p>x</p>");
  assert.equal(ok, true);
  assert.equal(dom.created[1].tagName, "TEXTAREA");
  assert.equal(dom.created[1].value, "raw");
  assert.equal(dom.doc.copyListenerCount(), 0);
});

test("missing selection API skips the rich tier and uses the textarea", async () => {
  const dom = makeDocument();
  dom.doc.getSelection = null;
  const context = loadCopyRich({ window: {}, document: dom.doc });
  const ok = await context.duomuClipboard.copyRich("raw", "<p>rich</p>");
  assert.equal(ok, true);
  assert.equal(dom.created.length, 1);
  assert.equal(dom.created[0].tagName, "TEXTAREA");
  assert.deepEqual(dom.execCalls, ["copy"]);
});

test("every path failing reports false instead of throwing", async () => {
  const dom = makeDocument({ execCommand: () => false });
  const context = loadCopyRich({ window: { isSecureContext: false }, document: dom.doc });
  const ok = await context.duomuClipboard.copyRich("raw", "<p>rich</p>");
  assert.equal(ok, false);
  assert.equal(dom.created.length, 2);
});

test("a runtime without any clipboard surface reports false", async () => {
  const context = loadCopyRich({ window: {} });
  assert.equal(await context.duomuClipboard.copyRich("raw", "<p>rich</p>"), false);
});

// ---- Wiring: the message copy button feeds the renderer into copyRich --------
function loadActions(shared, stubs = {}) {
  const clickHandlers = [];
  const context = vm.createContext({
    console,
    duomuApp: { register(fn) {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
    window: {},
    document: {
      body: { append() {}, appendChild() {} },
      addEventListener: (type, handler) => { if (type === "click") clickHandlers.push(handler); },
    },
    MutationObserver: class { observe() {} },
    addEventListener() {},
    setInterval() {},
    ...stubs,
  });
  vm.runInContext(read("web/app-file-feedback-message-actions.js"), context);
  const handler = clickHandlers.find((fn) => fn.constructor.name === "AsyncFunction");
  return { context, handler };
}

const copyEvent = (id = "e1") => ({ target: { closest: (selector) => (selector === "[data-copy]" ? { dataset: { copy: id } } : null) } });

test("the data-copy handler renders with the row worker links and calls copyRich", async () => {
  const toasts = [];
  const copyRichCalls = [];
  const mdCalls = [];
  const workerLinks = [["w", '<a class="chat-ref">w</a>']];
  const shared = {
    $: () => ({ addEventListener() {} }),
    chatEntries: () => [{ id: "e1", text: "**hi**", cwd: "/work" }],
    chatWorkerLinks: () => () => workerLinks,
    md: (text, options) => { mdCalls.push([text, options]); return "<strong>hi</strong>"; },
    toast: (message) => toasts.push(message),
    drawFeedback() {},
  };
  const { handler } = loadActions(shared, {
    duomuClipboard: { copyRich: async (text, html) => { copyRichCalls.push([text, html]); return true; } },
  });
  await handler(copyEvent());
  assert.equal(mdCalls.length, 1);
  assert.equal(mdCalls[0][0], "**hi**");
  assert.equal(mdCalls[0][1].rich, true);
  assert.equal(mdCalls[0][1].copyCode, true);
  assert.equal(mdCalls[0][1].shareBlocks, true);
  assert.equal(mdCalls[0][1].cwd, "/work");
  assert.deepEqual(mdCalls[0][1].workers, workerLinks);
  assert.deepEqual(copyRichCalls, [["**hi**", "<strong>hi</strong>"]]);
  assert.equal(toasts.length, 1);
  assert.match(toasts[0], /复制|Copied/i);
});

test("a false copyRich result shows the failure toast", async () => {
  const toasts = [];
  const shared = {
    $: () => ({ addEventListener() {} }),
    chatEntries: () => [{ id: "e1", text: "hi" }],
    chatWorkerLinks: () => () => [],
    md: () => "<p>hi</p>",
    toast: (message) => toasts.push(message),
    drawFeedback() {},
  };
  const { handler } = loadActions(shared, { duomuClipboard: { copyRich: async () => false } });
  await handler(copyEvent());
  assert.equal(toasts.length, 1);
  assert.match(toasts[0], /失败|Fail/i);
});

test("the data-copy handler skips rich rendering and uses copyText when the module is absent", async () => {
  const copied = [];
  let mdCalls = 0;
  const shared = {
    $: () => ({ addEventListener() {} }),
    chatEntries: () => [{ id: "e2", text: "plain text" }],
    md: () => { mdCalls++; return "<p>plain text</p>"; },
    toast() {},
    drawFeedback() {},
  };
  const { handler } = loadActions(shared, {
    window: { isSecureContext: true },
    navigator: { clipboard: { writeText: async (text) => copied.push(text) } },
  });
  await handler(copyEvent("e2"));
  assert.equal(mdCalls, 0);
  assert.deepEqual(copied, ["plain text"]);
});

test("a renderer exception falls back to copyText", async () => {
  const copied = [];
  const shared = {
    $: () => ({ addEventListener() {} }),
    chatEntries: () => [{ id: "e3", text: "boom" }],
    chatWorkerLinks: () => () => [],
    md: () => { throw new Error("render failed"); },
    toast() {},
    drawFeedback() {},
  };
  const { handler } = loadActions(shared, {
    duomuClipboard: { copyRich: async () => true },
    window: { isSecureContext: true },
    navigator: { clipboard: { writeText: async (text) => copied.push(text) } },
  });
  await handler(copyEvent("e3"));
  assert.deepEqual(copied, ["boom"]);
});

// ---- Rich HTML cleaning -----------------------------------------------------
const fakeNode = (name) => ({ name, removed: false, attrs: [], hidden: true,
  remove() { this.removed = true; },
  removeAttribute(a) { this.attrs.push(a); if (a === "hidden") this.hidden = false; } });

// querySelectorAll understands a comma list and returns nodes grouped per selector.
function fakeRoot(groups = {}) {
  const calls = [];
  return { calls, innerHTML: "", querySelectorAll(sel) {
    calls.push(sel);
    const out = [];
    for (const part of String(sel).split(",")) for (const n of groups[part.trim()] || []) out.push(n);
    return out;
  } };
}

test("CLIPBOARD_STRIP_SELECTORS is the seven chrome selectors", () => {
  assert.ok(Array.isArray(clipboard.CLIPBOARD_STRIP_SELECTORS));
  assert.deepEqual(Array.from(clipboard.CLIPBOARD_STRIP_SELECTORS), [
    ".md-code-acts", ".md-code-fold", ".md-table-tools", ".rich-actions",
    ".rich-source", ".md-table-scroll-hint", "[data-code-preview]"]);
});

test("stripForClipboard removes listed nodes and unlocks data-code-full", () => {
  const stripped = clipboard.CLIPBOARD_STRIP_SELECTORS.map(fakeNode);
  const full = [fakeNode("full"), fakeNode("full")];
  const groups = {};
  clipboard.CLIPBOARD_STRIP_SELECTORS.forEach((sel, i) => { groups[sel] = [stripped[i]]; });
  groups["[data-code-full]"] = full;
  const root = fakeRoot(groups);
  assert.equal(clipboard.stripForClipboard(root), root);
  assert.equal(root.calls[0], ".rich-card");
  assert.equal(root.calls[1], clipboard.CLIPBOARD_STRIP_SELECTORS.join(","));
  assert.equal(root.calls[2], "[data-code-full]");
  assert.ok(stripped.every((n) => n.removed));
  assert.ok(full.every((n) => !n.removed && n.hidden === false && n.attrs.join() === "hidden"));
  assert.equal(clipboard.stripForClipboard(null), null);
  const plain = {};
  assert.equal(clipboard.stripForClipboard(plain), plain);
});

test("cleanRichHtml strips a fake DOMParser body and falls back on failure", () => {
  const acts = fakeNode("acts");
  const full = fakeNode("full");
  const body = fakeRoot({ ".md-code-acts": [acts], "[data-code-full]": [full] });
  body.innerHTML = "<pre data-code-full>full</pre>";
  let received = null;
  class FakeParser {
    parseFromString(html, mime) { received = [html, mime]; return { body }; }
  }
  const ctx = vm.createContext({ console: quietConsole, DOMParser: FakeParser });
  vm.runInContext(read("web/clipboard-rich.js"), ctx);
  const raw = "<div><span class=md-code-acts>x</span><pre data-code-full hidden>f</pre></div>";
  assert.equal(ctx.duomuClipboard.cleanRichHtml(raw), "<pre data-code-full>full</pre>");
  assert.deepEqual(received, [raw, "text/html"]);
  assert.equal(acts.removed, true);
  assert.deepEqual(full.attrs, ["hidden"]);

  class BoomParser { parseFromString() { throw new Error("boom"); } }
  const warn = [];
  const failCtx = vm.createContext({ console: { ...quietConsole, warn: (...a) => warn.push(a) }, DOMParser: BoomParser });
  vm.runInContext(read("web/clipboard-rich.js"), failCtx);
  assert.equal(failCtx.duomuClipboard.cleanRichHtml(raw), raw);
  assert.equal(warn.length, 1);

  const noParser = vm.createContext({ console: quietConsole });
  vm.runInContext(read("web/clipboard-rich.js"), noParser);
  assert.equal(noParser.duomuClipboard.cleanRichHtml(raw), raw);
});

test("copyRich uses cleaned html in the ClipboardItem and selection tiers", async () => {
  const received = [];
  class Item { constructor(p) { received.push(p); } }
  const preview = fakeNode("preview");
  const body = fakeRoot({ "[data-code-preview]": [preview] });
  body.innerHTML = "<pre data-code-full>full code</pre>";
  const ctx = loadCopyRich({
    Blob: BlobStub, ClipboardItem: Item, window: { isSecureContext: true },
    navigator: { clipboard: { write: async () => {} } },
    DOMParser: class { parseFromString() { return { body }; } },
  });
  assert.equal(await ctx.duomuClipboard.copyRich("raw md", "<pre data-code-preview>p</pre>"), true);
  assert.equal(preview.removed, true);
  assert.equal(received[0]["text/html"].parts[0], '<meta charset="utf-8"><pre data-code-full>full code</pre>');
  assert.equal(received[0]["text/plain"].parts[0], "raw md");

  const dom = makeDocument();
  const selBody = fakeRoot({ ".md-code-acts": [fakeNode("acts")] });
  selBody.innerHTML = "<p>clean</p>";
  const selCtx = loadCopyRich({ window: {}, document: dom.doc,
    DOMParser: class { parseFromString() { return { body: selBody }; } } });
  assert.equal(await selCtx.duomuClipboard.copyRich("raw", "<p>dirty</p>"), true);
  assert.equal(dom.created[0].innerHTML, "<p>clean</p>");
  assert.equal(dom.doc.lastCopyData["text/html"], '<meta charset="utf-8"><p>clean</p>');
});

test("renderer emits every selector the clipboard cleaner removes or unlocks", () => {
  const code = Array.from({ length: 20 }, (_, i) => `result${i} := value(${i})`).join("\n");
  const html = md(["```go", code, "```", "", "| 名称 | 值 |", "| --- | --- |", "| a | 1 |", ""].join("\n"),
    { rich: true, copyCode: true, shareBlocks: true });
  for (const marker of ["data-code-full", "data-code-preview", "md-code-fold", "md-code-acts", "md-table-tools"]) {
    assert.ok(html.includes(marker), `rendered html has ${marker}`);
  }
  const covered = [...clipboard.CLIPBOARD_STRIP_SELECTORS, "[data-code-full]"];
  for (const sel of [".md-code-acts", ".md-code-fold", ".md-table-tools", "[data-code-preview]", "[data-code-full]"]) {
    assert.ok(covered.includes(sel), `${sel} is handled by the cleaner`);
  }
});

// ---- Rich-card source fallback ---------------------------------------------
function makeRichCard({ sourceText = "flowchart LR; A[Start] --> B[Done]", graphic = false, canvasText = "" } = {}) {
  const appended = [];
  const canvas = {
    textContent: canvasText,
    querySelector(selector) {
      return selector === "svg,img,iframe,canvas" && graphic ? { tagName: "svg" } : null;
    },
    appendChild(node) { appended.push(node); return node; },
  };
  const source = { textContent: sourceText };
  const card = {
    appended,
    querySelector(selector) {
      if (selector === ".rich-canvas") return canvas;
      if (selector === ".rich-source") return source;
      return null;
    },
  };
  return card;
}

function makeCardRoot(card, ownerDocument) {
  return {
    ownerDocument,
    querySelectorAll(selector) {
      if (selector === ".rich-card") return [card];
      return [];
    },
  };
}

test("stripForClipboard inserts an escaped plain pre with the source of an unhydrated card", () => {
  const dom = makeDocument();
  const card = makeRichCard();
  const root = makeCardRoot(card, dom.doc);
  assert.equal(clipboard.stripForClipboard(root), root);
  assert.equal(dom.created.length, 1);
  assert.equal(dom.created[0].tagName, "PRE");
  assert.equal(dom.created[0].textContent, "flowchart LR; A[Start] --> B[Done]");
  assert.equal(dom.created[0].className, undefined, "the fallback pre must not carry stripped chrome classes");
  assert.equal(card.appended.length, 1);
  assert.equal(card.appended[0], dom.created[0]);
});

test("stripForClipboard skips the fallback when the canvas already holds a graphic or text", () => {
  const ownerDocument = { createElement() { throw new Error("hydrated card must not create a pre"); } };
  const svgCard = makeRichCard({ graphic: true });
  clipboard.stripForClipboard(makeCardRoot(svgCard, ownerDocument));
  assert.equal(svgCard.appended.length, 0);

  const textCard = makeRichCard({ canvasText: "Diagram rendered as text" });
  clipboard.stripForClipboard(makeCardRoot(textCard, ownerDocument));
  assert.equal(textCard.appended.length, 0);
});

test("stripForClipboard skips the fallback for a card without source text", () => {
  const ownerDocument = { createElement() { throw new Error("empty source must not create a pre"); } };
  const card = makeRichCard({ sourceText: "   " });
  clipboard.stripForClipboard(makeCardRoot(card, ownerDocument));
  assert.equal(card.appended.length, 0);
});

test("stripForClipboard does not throw when no document is reachable", () => {
  const card = makeRichCard();
  const root = makeCardRoot(card, undefined);
  assert.doesNotThrow(() => clipboard.stripForClipboard(root));
  assert.equal(card.appended.length, 0);
});

test("stripForClipboard falls back to the global document when ownerDocument is absent", () => {
  const dom = makeDocument();
  const context = loadCopyRich({ document: dom.doc });
  const card = makeRichCard({ sourceText: "sequenceDiagram\nA->>B: hi" });
  const root = makeCardRoot(card, null);
  context.duomuClipboard.stripForClipboard(root);
  assert.equal(dom.created.length, 1);
  assert.equal(dom.created[0].textContent, "sequenceDiagram\nA->>B: hi");
  assert.equal(card.appended[0], dom.created[0]);
});
