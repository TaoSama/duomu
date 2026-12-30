import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { test } from "node:test";
import vm from "node:vm";
import { appStyles } from "./app-assets.mjs";

const read = (path) => readFileSync(new URL("../../" + path, import.meta.url), "utf8");
const context = vm.createContext({ window: {}, URL });
for (const file of ["icons.js", "markdown.js", "rich-content.js", "highlight.js"]) {
  vm.runInContext(read("web/" + file), context);
}
const { createRenderer, esc } = context.window.duomuMarkdown;
const highlighter = context.window.duomuHighlight.createHighlighter(esc);
const md = createRenderer({ ...highlighter });

test("rich message syntax is opt-in and isolated from the preview cache", () => {
  const text = ["> [!WARNING]", "> Check the **threshold**", "", "- [x] desktop", "- [ ] phone", "",
    "<kbd>Enter</kbd> ==focus== [[Build|& <safe>]]"].join("\n");
  assert.match(md(text), /<blockquote>\[!WARNING\]<\/blockquote>/);
  const html = md(text, { rich: true });
  assert.match(html, /<aside class="rich-callout" data-tone="warning">.*Check the <strong>threshold<\/strong>/);
  assert.match(html, /checkbox" disabled checked aria-label="已完成"/);
  assert.match(html, /checkbox" disabled aria-label="待完成"/);
  assert.match(html, /<kbd>Enter<\/kbd> <mark class="rich-mark">focus<\/mark>/);
  assert.match(html, /data-rich-entity="&amp; &lt;safe&gt;"/);
  const external = createRenderer({ ...highlighter, externalContent: true });
  assert.equal(external(text, { rich: true }), md(text));
});

test("only highlights bounded prose after code and URLs are protected", () => {
  const source = [
    "a == 1 && b == 2",
    "a==1&&b==2",
    "word==red==word",
    "===red===",
    "https://example.test/?a=YQ==&b=Yg==",
    "[下载](https://example.test/?a=YQ==&b=Yg==)",
    "`==code==`",
  ].join("\n");
  assert.equal(md(source, { rich: true }), md(source));
  assert.match(md("重点是 ==测试通过==，继续", { rich: true }), /<mark class="rich-mark">测试通过<\/mark>/);
  assert.match(md("重点是==测试通过==然后继续", { rich: true }), /重点是<mark class="rich-mark">测试通过<\/mark>然后继续/);
  assert.match(md("==好==", { rich: true }), /<mark class="rich-mark">好<\/mark>/);
});

test("supports five callout tones and preserves ordinary quotations", () => {
  for (const level of ["NOTE", "TIP", "IMPORTANT", "WARNING", "CAUTION"]) {
    assert.match(md(`> [!${level}] Details`, { rich: true }), new RegExp(`data-tone="${level.toLowerCase()}"[^]*Details`));
  }
  assert.equal(md("> first\n> second", { rich: true }), "<blockquote>first</blockquote><blockquote>second</blockquote>");
});

test("renders a callout only once after collecting continuation lines", () => {
  const rich = context.window.duomuRichContent;
  const render = rich.callout;
  let renders = 0;
  rich.callout = (...args) => { renders++; return render(...args); };
  try {
    const html = md(["> [!TIP] *Before shipping*", "> - First line", "> + [x] Ready", ">",
      "> | Check | Count |", "> | --- | --- |", "> | Linux | 12 |"].join("\n"), { rich: true, shareBlocks: true });
    assert.match(html, /<span><em>Before shipping<\/em><\/span><\/strong>/);
    assert.match(html, /<li>First line<\/li>.*checkbox" disabled checked/);
    assert.match(html, /<table>.*Linux.*text-align:right">12<\/td>/);
    assert.doesNotMatch(html, /data-share-block=/, "nested callout content cannot be indexed as a top-level share block");
    assert.equal(renders, 1);
  } finally {
    rich.callout = render;
  }
});

test("renders typed blocks and stores visual markup as escaped source", () => {
  const text = [
    "```kpi", "P95 | 14 ms | Down <1 ms", "```", "",
    "```timeline", "done | Deploy", "running | Verify", "```", "",
    "```svg Trend", '<svg onload="alert(1)"></svg>', "```", "",
    "```html-card Review", "<script>window.result = true</script>", "```",
  ].join("\n");
  const html = md(text, { rich: true });
  assert.match(html, /<dt>P95<\/dt><dd>14 ms<\/dd><dd class="rich-kpi-note">Down &lt;1 ms/);
  assert.match(html, /data-step="running" aria-current="step"/);
  assert.match(html, /<pre class="rich-source" hidden>&lt;svg onload=&quot;alert\(1\)&quot;&gt;/);
  assert.match(html, /<pre class="rich-source" hidden>&lt;script&gt;window.result/);
  assert.doesNotMatch(html, /<script>|<svg onload/);
  assert.match(md("```html\n<p>Example</p>\n```", { rich: true }), /<pre><code data-lang="html">/);
  assert.match(md("```timeline\nunknown | Verify\n```", { rich: true }), /<pre><code>unknown/);
});

test("rich fenced blocks keep the source range and following line", () => {
  const html = md("```go\nvar x = 1\n```\nAfter", { rich: true, sourceLines: true });
  assert.match(html, /<pre data-source-line="1" data-source-end="3">/);
  assert.match(html, /<span data-source-line="4">After<\/span>/);
});

test("details render a native disclosure and keep normal Markdown in its body", () => {
  const source = [
    "<details open>", "<summary>Check & compare</summary>",
    "- **Ready**", "- [x] Verified", "",
    "| Case | Result |", "| --- | --- |", "| A | Pass |",
    "<details><summary>Nested | details</summary>",
    "[report](https://example.test/report)", "```go", "var x = 1", "```",
    "</details>", "</details>",
  ].join("\n");
  const html = md(source, { rich: true });
  const chevron = context.window.duomuIcons.svg("chevron-right");
  const heading = (text) => `<summary>${chevron}<span>${text}</span></summary><div class="rich-details-body">`;
  assert.ok(html.includes(`<details class="rich-details" open>${heading("Check &amp; compare")}`));
  assert.match(html, /<li><strong>Ready<\/strong><\/li>/);
  assert.match(html, /<input type="checkbox" disabled checked/);
  assert.match(html, /<table>.*<td>Pass<\/td>/);
  assert.ok(html.includes(`<details class="rich-details">${heading("Nested | details")}`));
  assert.ok(html.endsWith("</div></details></div></details>"));
  assert.match(html, /<a href="https:\/\/example.test\/report"/);
  assert.match(html, /<pre><code data-lang="go">/);
  assert.equal(html.match(/<\/details>/g).length, 2);
  assert.doesNotMatch(md(source), /<details/);
});

test("details accept empty or styled summaries and inline bodies", () => {
  const html = md([
    "<details>", "", "<summary>*Diagonal* ==focus==</summary>", "First body", "</details>",
    "<details open><summary>Inline</summary>Next body</details>",
    "<details>", "<summary>Next line</summary>Same line body</details>",
    "<details>", "", "- Default summary body", "</details>",
  ].join("\n"), { rich: true });
  assert.match(html, /<em>Diagonal<\/em> <mark class="rich-mark">focus<\/mark>/);
  assert.match(html, /rich-details" open>.*<span>Inline<\/span>.*<p>Next body<\/p>/);
  assert.match(html, /<span>Next line<\/span>.*<p>Same line body<\/p>/);
  assert.match(html, /<span>详情<\/span>.*<li>Default summary body<\/li>/);
  assert.equal(html.match(/<\/details>/g).length, 4);
});

test("links format labels while preserving URL punctuation", () => {
  const text = "[*斜体* ==重点== ~~旧值~~](https://example.test/one_two?a=Code==)";
  const html = md(text, { rich: true });
  assert.match(html, /href="https:\/\/example.test\/one_two\?a=Code=="/);
  assert.match(html, /<em>斜体<\/em> <mark class="rich-mark">重点<\/mark> <del>旧值<\/del><\/a>/);
});

test("formats safe line breaks and deletion in cells and indents nested tasks", () => {
  const text = [
    "~~previous~~<br />Next <br onclick=bad>", "",
    "| A | B |", "| --- | --- |", "| ~~old~~ | a<BR>b |", "",
    "+ [ ] Parent", "  - [x] Child", "    * [ ] Grandchild",
  ].join("\n");
  const html = md(text, { rich: true });
  assert.match(html, /<p><del>previous<\/del><br>Next &lt;br onclick=bad&gt;<\/p>/);
  assert.match(html, /<td><del>old<\/del><\/td><td>a<br>b<\/td>/);
  assert.match(html, /class="rich-task" style="--task-depth:1".*Child/);
  assert.match(html, /class="rich-task" style="--task-depth:2".*Grandchild/);
  assert.match(md("`~~code~~<br>` \\~~literal~~ \\<br>", { rich: true }),
    /<code[^>]*>~~code~~&lt;br&gt;<\/code> ~~literal~~ &lt;br&gt;/);
});

test("rich fences accept case, language prefix and HTML aliases", () => {
  for (const info of ["LANGUAGE-HTML-CARD Review", "html Preview Review", "language-Html Card Review"]) {
    assert.match(md("```" + info + "\n<p>Card</p>\n```", { rich: true }), /data-rich-card="html"[^]*<figcaption><span>Review<\/span>[^]*data-rich-source/);
  }
  assert.match(md("```language-MERMAID\ngraph TD; A-->B\n```", { rich: true }), /data-rich-card="mermaid"/);
  assert.match(md("```LANGUAGE-Go\npackage main\n```"), /data-lang="go"/);
});

test("details escape HTML and ignore malformed structures and code", () => {
  const sources = [
    ['<details onclick="alert(1)">', "<summary>Bad</summary>", "</details>"],
    ["<details>", '<summary onclick="alert(1)">Bad</summary>', "</details>"],
    ["<details>", "<summary>Missing close</summary>", "<details>", "<summary>Nested</summary>", "</details>"],
    ["</details>", "<summary>Orphan</summary>"],
    ["````html", "```", "<details><summary>Code</summary>", "</details>", "````"],
    ["~~~html", "<details><summary>Code</summary>", "</details>", "~~~"],
    ["`<details><summary>Inline</summary></details>`"],
  ];
  for (const source of sources) assert.doesNotMatch(md(source.join("\n"), { rich: true }), /<details|<summary/);
  const source = ["<details>", '<summary><img src=x onerror="alert(1)"></summary>',
    "<script>alert(1)</script>", '<img src=x onerror="alert(1)">', "</details>"].join("\n");
  const html = md(source, { rich: true });
  assert.match(html, /<summary><svg[^]*?<\/svg><span>&lt;img/);
  assert.match(html, /&lt;script&gt;alert/);
  assert.doesNotMatch(html, /<script|<img|<[^>]* onerror=/);
});

test("chat diff counts hunk lines and keeps a searchable full copy of long code", () => {
  const diff = ["diff --git a/file b/file", "--- a/file", "+++ b/file", "@@ -1 +1 @@",
    "--- removed content", "+++ added content", ...Array.from({ length: 12 }, (_, i) => ` context ${i}`)];
  const fence = "```";
  const rendered = md(`${fence}diff\n${diff.join("\n")}\n${fence}`, { rich: true, copyCode: true });
  assert.match(rendered, /aria-label="新增 1 行">\+1/);
  assert.match(rendered, /aria-label="删除 1 行">−1/);
  assert.match(rendered, /data-code-full hidden="until-found"[^]*context 11/);
  assert.match(rendered, /data-code-preview[^]*展开代码（18 行）/);
  assert.doesNotMatch(md(`${fence}diff\n${diff.join("\n")}\n${fence}`, { copyCode: true }), /data-code-full|md-diff-counts/);
});

test("adjacent unified diffs count changes across their file headers", () => {
  const source = ["```diff", "--- a/first", "+++ b/first", "@@ -1 +1 @@", "--- changed", "+++ changed",
    "--- a/second", "+++ b/second", "@@ -1 +1 @@", "-old", "+new", "```"].join("\n");
  assert.match(md(source, { rich: true, copyCode: true }), /新增 2 行[^]*删除 2 行/);
});

test("Mermaid only passes supported directives to the strict renderer", async () => {
  const sources = [
    "flowchart LR\nA --> B", "graph TD\nA --> B", "sequenceDiagram\nA->>B: Hi",
    "stateDiagram\n[*] --> Ready", "stateDiagram-v2\n[*] --> Ready",
    "pie\nTitle", "erDiagram\nHUB ||--o{ NODE : connects", "classDiagram\nclass Hub", "gantt\nsection Hub\nRelease : 2026-11-01, 1d",
    "stateDiagram-v3\n[*] --> Ready", "sequenceDiagram\n%%{init:{}}%%",
    "---\nconfig:\n  securityLevel: loose\n---\nflowchart LR",
  ];
  for (const [index, source] of sources.entries()) {
    let handler, rendered, config;
    const messages = [];
    const parent = { postMessage: (message) => messages.push(message.type) };
    const host = { querySelector: () => null, querySelectorAll: () => [] };
    vm.runInNewContext(read("web/rich-diagram.js"), {
      document: { querySelector: () => host, body: { getBoundingClientRect: () => ({ height: 123.4 }) }, documentElement: {} },
      parent, window: { addEventListener: (_, fn) => { handler = fn; } },
      ResizeObserver: class { observe() {} }, console: { warn() {} },
      mermaid: {
        initialize: (options) => { config = options; },
        render: async (_, input) => { rendered = input; return { svg: "<svg></svg>" }; },
      },
    });
    await handler({ source: parent, data: { type: "duomu-diagram-render", source, palette: {} } });
    if (index < 9) {
      assert.equal(rendered, source);
      assert.equal(config.securityLevel, "strict");
      assert.equal(config.htmlLabels, false);
      assert.deepEqual(messages, ["duomu-diagram-size"]);
    } else {
      assert.equal(rendered, undefined);
      assert.deepEqual(messages, ["duomu-diagram-error"]);
    }
  }
});

test("a Mermaid export exception sends an immediate empty reply", async () => {
  let handler;
  const messages = [];
  const parent = { postMessage: ({ type, svg }) => messages.push([type, svg]) };
  const host = { querySelector: () => ({ cloneNode() { throw new Error("export failed"); } }) };
  vm.runInNewContext(read("web/rich-diagram.js"), {
    document: { querySelector: () => host },
    parent, window: { addEventListener: (_, fn) => { handler = fn; } },
    console: { warn() {} },
  });
  await handler({ source: parent, data: { type: "duomu-diagram-export" } });
  assert.deepEqual(messages, [["duomu-diagram-svg", ""]]);
});

test("Mermaid export waits for an in-flight render and supports on-demand render-export", async () => {
  let handler, releaseRender;
  const messages = [];
  const parent = { postMessage: (msg) => messages.push(msg) };
  let renderedSvg = null;
  const fakeSvg = {
    cloneNode() { return { attributes: [], style: { setProperty() {} }, setAttribute() {}, querySelectorAll: () => [] }; },
    querySelectorAll: () => [],
    closest: () => null,
    matches: () => false,
    viewBox: { baseVal: { width: 320, height: 80 } },
    getBoundingClientRect: () => ({ width: 320, height: 80 }),
  };
  const host = {
    set innerHTML(val) { renderedSvg = val ? fakeSvg : null; },
    querySelector: (sel) => (sel === "svg" ? renderedSvg : null),
    querySelectorAll: () => [],
  };
  const applied = new Map();
  vm.runInNewContext(read("web/rich-diagram.js"), {
    document: {
      querySelector: (sel) => (sel === "#diagram" ? host : { textContent: "" }),
      body: { getBoundingClientRect: () => ({ height: 90 }) },
      documentElement: { style: { setProperty: (k, v) => applied.set(k, v) } },
      getElementById: () => null,
    },
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    XMLSerializer: class { serializeToString() { return '<svg width="320" height="80"></svg>'; } },
    parent, window: { addEventListener: (_, fn) => { handler = fn; } },
    ResizeObserver: class { observe() {} }, console: { warn() {} },
    mermaid: {
      initialize() {},
      render: () => new Promise((resolve) => {
        releaseRender = () => resolve({ svg: "<svg></svg>" });
      }),
    },
  });

  const renderTask = handler({ source: parent, data: { type: "duomu-diagram-render", source: "flowchart LR\nA-->B", palette: { "--bg": "#fff" } } });
  const exportTask = handler({ source: parent, data: { type: "duomu-diagram-export" } });
  assert.equal(messages.some((m) => m.type === "duomu-diagram-svg"), false, "export must wait for in-flight render");
  releaseRender();
  await Promise.all([renderTask, exportTask]);
  const svgMsg = messages.find((m) => m.type === "duomu-diagram-svg");
  assert.equal(svgMsg?.svg, '<svg width="320" height="80"></svg>');

  // On-demand render-export updates palette and echoes request id
  messages.length = 0;
  const onDemand = handler({
    source: parent,
    data: { type: "duomu-diagram-render-export", id: "req-42", source: "flowchart LR\nA-->B", palette: { "--bg": "#0b0b0c", "--fg": "#ececee" }, narrow: false },
  });
  releaseRender();
  await onDemand;
  assert.equal(applied.get("--bg"), "#0b0b0c");
  assert.equal(applied.get("--fg"), "#ececee");
  assert.deepEqual(JSON.parse(JSON.stringify(messages)), [{ type: "duomu-diagram-svg", id: "req-42", svg: '<svg width="320" height="80"></svg>' }]);
});

test("tables inside details omit nested share-block buttons while rendering full table markup", () => {
  const source = [
    "<details>",
    "<summary>额度参考</summary>",
    "",
    "| 功能 | 额度 |",
    "| --- | --- |",
    "| 语音 | 60 分钟 |",
    "</details>",
  ].join("\n");
  const html = md(source, { rich: true, shareBlocks: true });
  assert.match(html, /<details class="rich-details">[\s\S]*<table>[\s\S]*<td>60 分钟<\/td>/);
  assert.doesNotMatch(html, /data-share-block="table"/);
});

test("shared frameSVG export validates source and opaque origin", async () => {
  const listeners = new Map();
  const ctx = {
    window: null,
    globalThis: null,
    duomuIcons: { svg: () => "" },
    duomuMarkdown: { esc: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(read("web/rich-viewer.js"), ctx);
  const content = { postMessage(message) { this.message = message; } };
  const promise = ctx.duomuRichViewer.frameSVG({ contentWindow: content }, new AbortController().signal);
  assert.equal(content.message?.type, "duomu-diagram-export");
  const receive = listeners.get("message");
  receive({ source: {}, origin: "null", data: { type: "duomu-diagram-svg", svg: "wrong-source" } });
  receive({ source: content, origin: "https://outside.test", data: { type: "duomu-diagram-svg", svg: "wrong-origin" } });
  receive({ source: content, origin: "null", data: { type: "duomu-diagram-svg", svg: "<svg>ok</svg>" } });
  assert.equal(await promise, "<svg>ok</svg>");
  assert.equal(listeners.has("message"), false);
});

test("shared frameSVG export rejects when its caller aborts", async () => {
  const listeners = new Map();
  const ctx = {
    window: null,
    globalThis: null,
    duomuIcons: { svg: () => "" },
    duomuMarkdown: { esc: (s) => String(s) },
    matchMedia: () => ({ matches: false }),
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(read("web/rich-viewer.js"), ctx);
  const controller = new AbortController();
  const pending = ctx.duomuRichViewer.frameSVG({ contentWindow: { postMessage() {} } }, controller.signal);
  controller.abort(new Error("export timeout"));
  await assert.rejects(pending, /export timeout/);
});

test("renderDiagramSVG aborts while awaiting slow scripts without creating an offscreen iframe or stalling the queue", async () => {
  let resolveFetch;
  const fetchPromise = new Promise((resolve) => { resolveFetch = resolve; });
  const appendedFrames = [];
  const listeners = new Set();
  const body = {
    append(el) {
      el.isConnected = true;
      appendedFrames.push(el);
    },
  };
  const ctx = {
    window: null,
    globalThis: null,
    URL,
    AbortController,
    AbortSignal,
    Error,
    Promise,
    Set,
    Map,
    WeakMap,
    WeakSet,
    setTimeout,
    clearTimeout,
    console,
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    HTMLElement: function HTMLElement() {},
    duomuMarkdown: { esc: (s) => String(s) },
    duomuIcons: { svg: () => "" },
    matchMedia: () => ({ matches: false }),
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    IntersectionObserver: class { observe() {} unobserve() {} },
    ResizeObserver: class { observe() {} unobserve() {} },
    MutationObserver: class { observe() {} },
    fetch: () => fetchPromise,
    addEventListener(type, fn) { if (type === "message") listeners.add(fn); },
    removeEventListener(type, fn) { if (type === "message") listeners.delete(fn); },
    document: {
      currentScript: { src: "https://duomu.test/rich-text.js" },
      documentElement: { dataset: { theme: "light" } },
      body,
      createElement(tag) {
        return {
          tagName: tag.toUpperCase(),
          style: {},
          isConnected: false,
          attributes: {},
          setAttribute(k, v) { this.attributes[k] = v; },
          addEventListener(type, fn) { this._listeners ||= {}; this._listeners[type] = fn; },
          removeEventListener(type) { if (this._listeners) delete this._listeners[type]; },
          remove() { this.isConnected = false; },
          contentWindow: { postMessage() {} },
        };
      },
      querySelectorAll: () => [],
      addEventListener() {},
    },
  };
  ctx.HTMLElement.prototype = {};
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(read("web/rich-text.js"), ctx);
  const baseListeners = listeners.size;

  const ac = new AbortController();
  const pending = ctx.duomuRichText.renderDiagramSVG("flowchart LR\nA-->B", { signal: ac.signal });
  // Let the queued task enter ensureOffscreenDiagram and suspend on slow offlineDiagramScripts()
  await new Promise((r) => setTimeout(r, 15));
  ac.abort(new Error("modal closed"));
  const raced = await Promise.race([
    pending.then(() => "resolved", (e) => `rejected:${e.message}`),
    new Promise((r) => setTimeout(() => r("timed-out"), 80)),
  ]);
  assert.equal(raced, "rejected:modal closed", "must abort immediately while waiting on slow script fetch");

  // Even after the slow script fetch later resolves, no orphan offscreen iframe may be appended
  resolveFetch({ ok: true, text: async () => "/* mermaid */" });
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(appendedFrames.length, 0, "aborted render must never append an offscreen iframe after close");
  assert.equal(listeners.size, baseListeners, "aborted render must not leak message listeners");
});

test("R2 P1 #1: renderDiagramSVG disposes offscreen iframe on empty/failed SVG reply and recovers for next render", async () => {
  const activeFrames = new Set();
  const messageListeners = new Set();
  const body = {
    append(el) {
      el.isConnected = true;
      activeFrames.add(el);
      queueMicrotask(() => el._listeners?.load?.());
    },
  };
  let nextReplySvg = "";
  const ctx = {
    window: null,
    globalThis: null,
    URL,
    AbortController,
    AbortSignal,
    Error,
    Promise,
    Set,
    Map,
    WeakMap,
    WeakSet,
    setTimeout,
    clearTimeout,
    console,
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    HTMLElement: function HTMLElement() {},
    duomuMarkdown: { esc: (s) => String(s) },
    duomuIcons: { svg: () => "" },
    matchMedia: () => ({ matches: false }),
    getComputedStyle: () => ({ getPropertyValue: () => "" }),
    IntersectionObserver: class { observe() {} unobserve() {} },
    ResizeObserver: class { observe() {} unobserve() {} },
    MutationObserver: class { observe() {} },
    fetch: async () => ({ ok: true, text: async () => "/* mermaid */" }),
    addEventListener(type, fn) { if (type === "message") messageListeners.add(fn); },
    removeEventListener(type, fn) { if (type === "message") messageListeners.delete(fn); },
    document: {
      currentScript: { src: "https://duomu.test/rich-text.js" },
      documentElement: { dataset: { theme: "light" } },
      body,
      createElement(tag) {
        const el = {
          tagName: tag.toUpperCase(),
          style: {},
          isConnected: false,
          attributes: {},
          setAttribute(k, v) { this.attributes[k] = v; },
          addEventListener(type, fn) { this._listeners ||= {}; this._listeners[type] = fn; },
          removeEventListener(type) { if (this._listeners) delete this._listeners[type]; },
          remove() { this.isConnected = false; activeFrames.delete(this); },
          contentWindow: null,
        };
        el.contentWindow = {
          postMessage(msg) {
            if (msg?.type === "duomu-diagram-render-export") {
              queueMicrotask(() => {
                for (const fn of Array.from(messageListeners)) {
                  fn({ source: el.contentWindow, origin: "null", data: { type: "duomu-diagram-svg", id: msg.id, svg: nextReplySvg } });
                }
              });
            }
          },
        };
        return el;
      },
      querySelectorAll: () => [],
      addEventListener() {},
    },
  };
  ctx.HTMLElement.prototype = {};
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(read("web/rich-text.js"), ctx);
  const baseListeners = messageListeners.size;

  // First render fails with empty SVG (invalid Mermaid syntax)
  nextReplySvg = "";
  await assert.rejects(ctx.duomuRichText.renderDiagramSVG("flowchart LR\n  A --> -->"), /无法渲染图表/);
  assert.equal(activeFrames.size, 0, "failed Mermaid render must immediately dispose its offscreen iframe");
  assert.equal(messageListeners.size, baseListeners, "failed Mermaid render must not leak message listeners");

  // Subsequent valid Mermaid render still succeeds cleanly
  nextReplySvg = '<svg viewBox="0 0 100 40"></svg>';
  const svg = await ctx.duomuRichText.renderDiagramSVG("flowchart LR\n  A-->B");
  assert.equal(svg, '<svg viewBox="0 0 100 40"></svg>');
  ctx.duomuRichText.disposeDiagramRenderer();
  assert.equal(activeFrames.size, 0);
});

// A container reaches the fixture via its host bridge. Keep the browser URL
// on localhost so its secure-context service worker works over HTTP.
const endpoint = process.env.COLLIE_TEST_CDP;
const fixtureHost = process.env.COLLIE_TEST_RICH_HOST || "127.0.0.1";
test("isolates HTML, cleans SVG and renders Mermaid offline with the app service worker", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const refs = [...read("web/index.html").matchAll(/<(?:script|link)\b[^>]*\s(?:src|href)="(\/[^"]+)"/g)].map((m) => m[1]);
  const deferred = read("internal/duomu/server_web.go").split("var deferredShellFiles = []string{")[1].split("}")[0];
  const assets = ["/", ...refs, ...[...deferred.matchAll(/"([^"]+)"/g)].map((m) => m[1])];
  const main = `<!doctype html><meta charset="utf-8"><link rel="icon" href="/icon.svg">${[...appStyles, "/rich-text.css"].map((path) => `<link rel="stylesheet" href="${path}">`).join("")}
    <main id="thread" style="height:100dvh;overflow-y:auto"></main>
    ${["icons", "markdown", "rich-content", "rich-text", "image-zoom", "rich-viewer"].map((name) => `<script src="/${name}.js"></script>`).join("")}`;
  const sw = read("web/sw.js").replace("__BUILD__", "rich-test").replace('["__SHELL__"]', JSON.stringify(assets));
  const requests = [];
  const server = createServer((req, res) => {
    const { pathname: path } = new URL(req.url, "http://localhost");
    requests.push(path);
    if (path === "/") { res.setHeader("Content-Type", "text/html"); return res.end(main); }
    if (path === "/sw.js") { res.setHeader("Content-Type", "text/javascript"); return res.end(sw); }
    if (!assets.includes(path)) { res.statusCode = 404; return res.end(); }
    if (path.endsWith(".js")) res.setHeader("Content-Type", "text/javascript");
    if (path.endsWith(".css")) res.setHeader("Content-Type", "text/css");
    if (path.endsWith(".svg")) res.setHeader("Content-Type", "image/svg+xml");
    res.end(readFileSync(new URL("../../web" + path, import.meta.url)));
  });
  await new Promise((resolve) => server.listen(0, fixtureHost, resolve));
  t.after(() => new Promise((resolve) => { server.close(resolve); server.closeAllConnections(); }));
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  const port = server.address().port;
  const proxy = fixtureHost === "127.0.0.1" ? undefined : { server: `http://${fixtureHost}:${port}`, bypass: "<-loopback>" };
  const isolated = await browser.newContext({ serviceWorkers: "allow", proxy });
  t.after(async () => { await isolated.close(); await browser.close(); });
  const page = await isolated.newPage();
  const errors = [], external = [];
  page.on("console", (event) => { if (["error", "warning"].includes(event.type())) errors.push(event.text()); });
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (req) => {
    const origin = `http://localhost:${port}/`;
    if (!req.url().startsWith(origin) && !req.url().startsWith("blob:" + origin)) external.push(req.url());
  });
  await page.goto(`http://localhost:${port}/`);
  assert.equal(requests.includes("/vendor/mermaid/mermaid.min.js"), false);
  await page.evaluate(() => navigator.serviceWorker.register("/sw.js"));
  await page.waitForFunction(() => navigator.serviceWorker.controller !== null);
  await isolated.setOffline(true);
  await page.reload();
  const src = [
    "```mermaid Demo flow", "flowchart LR", "A[Start] --> B[Done]", "%% @note A Check first", 'click B "https://outside.test/diagram"', "```", "",
    "```mermaid Demo sequence", "sequenceDiagram", "Client->>Server: Request", "Server-->>Client: Response", "%% @note Client From the browser", "```", "",
    "```mermaid Demo state", "stateDiagram-v2", "[*] --> 待处理", "待处理 --> Done", "%% @note 待处理 Waiting to start", "```", "",
    "```mermaid Legacy state", "stateDiagram", "[*] --> Ready", "Ready --> Done", "```", "",
    "```mermaid Database model", "erDiagram", "HUB ||--o{ NODE : connects", "```", "",
    "```mermaid Service classes", "classDiagram", "class Hub", "class Node", "Hub --> Node", "```", "",
    "```mermaid Publish plan", "gantt", "title Rollout", "dateFormat YYYY-MM-DD", "section Hub", "Release : 2026-11-01, 1d", "```", "",
    "```mermaid Traffic", "pie", "title Traffic split", ' "Hub" : 70', ' "Node" : 30', "```", "",
    "<details><summary>Markdown disclosure</summary>", "- **Visible after opening**", "", "Final paragraph.", "</details>", "",
    "```svg Safe chart", '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 30" onload="window.test = false">',
    '<defs><linearGradient id="r"><stop offset="1" stop-color="red"/></linearGradient><marker id="arrow" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto"><path d="M0 0L8 4L0 8Z"/></marker></defs>',
    '<path d="M0 0L12 4" marker-end="url(#arrow)"/><path d="M0 0L12 4" marker-end="url(https://outside.test/marker)"/>',
    '<rect width="100" height="30" fill="url(#r)" data-note="Sample 32" aria-label="Sample"/>',
    '<rect width="10" height="10" fill="url(https://outside.test/paint)" style="fill: black"/>',
    '<foreignObject width="10" height="10"><iframe src="https://outside.test"></iframe></foreignObject>',
    '<script>window.test = false</script><use href="https://outside.test/shape.svg#c"/></svg>', "```", "",
    "```html-card Review", '<meta http-equiv="refresh" content="0; URL=https://outside.test">',
    '<details><summary onclick="top.test=false">Options</summary><p>Read me</p></details>',
    '<label><input type="checkbox">Confirm</label><form action="https://outside.test"><input type="submit"></form>',
    '<script>window.test = false</script><a href="https://outside.test">Bad link</a>', "```",
  ].join("\n");
  await page.evaluate((text) => {
    const md = window.duomuMarkdown.createRenderer({ detectCodeLang: () => null });
    const thread = document.querySelector("#thread");
    window.redraw = (suffix = "") => {
      window.duomuRichText.replaceThread(thread, `<div class="say"><span class="avatar"></span><article class="msg assistant" data-id="t1">${md(text, { rich: true })}</article></div>${suffix}`);
    };
    window.redraw();
  }, src);
  assert.equal(requests.filter((path) => path === "/vendor/mermaid/mermaid.min.js").length, 1);
  const diagram = page.frameLocator('iframe[title="Demo flow"]');
  await diagram.locator("svg").waitFor();
  assert.equal(await diagram.locator("a").count(), 0);
  for (const [title, label, node, note] of [
    ["Demo sequence", "Request", "Client", "From the browser"],
    ["Demo state", "待处理", "待处理", "Waiting to start"],
  ]) {
    const card = page.locator(`figure:has-text("${title}")`);
    await card.scrollIntoViewIfNeeded();
    const frame = page.frameLocator(`iframe[title="${title}"]`);
    await frame.getByText(label, { exact: true }).first().waitFor();
    await frame.getByRole("button", { name: node, exact: true }).first().press("Enter");
    assert.equal(await frame.getByRole("status").textContent(), note);
  }
  await page.locator("figure:has-text('Legacy state')").scrollIntoViewIfNeeded();
  await page.frameLocator('iframe[title="Legacy state"]').getByText("Ready", { exact: true }).waitFor();
  for (const [title, label] of [
    ["Database model", "HUB"], ["Service classes", "Hub"], ["Publish plan", "Release"], ["Traffic", "Hub"],
  ]) {
    await page.locator(`figure:has-text("${title}")`).scrollIntoViewIfNeeded();
    await page.frameLocator(`iframe[title="${title}"]`).getByText(label, { exact: true }).first().waitFor();
  }
  const disclosure = page.locator(".rich-details");
  assert.equal(await disclosure.getByText("Visible after opening").isVisible(), false);
  await disclosure.locator("summary").press("Enter");
  await disclosure.getByText("Visible after opening").waitFor();
  assert.equal(await disclosure.locator(".rich-details-body > p:last-child")
    .evaluate((p) => getComputedStyle(p).marginBottom), "0px");
  await diagram.getByRole("button", { name: "Start" }).press("Enter");
  assert.equal(await diagram.getByRole("status").textContent(), "Check first");
  assert.equal(await page.evaluate(() => {
    const frame = document.querySelector(".rich-diagram");
    const oldWindow = frame.contentWindow;
    window.redraw('<div class="say"><span class="avatar"></span><article class="msg assistant" data-id="t2">New message</article></div>');
    window.redraw('<div class="say"><span class="avatar"></span><article class="msg assistant" data-id="t3">Another message</article></div>');
    return frame.isConnected && frame.contentWindow === oldWindow && !document.querySelector('[data-id="t2"]');
  }), true);
  assert.equal(await page.locator('[data-id="t3"]').textContent(), "Another message");
  assert.equal(await diagram.getByRole("status").textContent(), "Check first");
  assert.equal(await page.locator(".rich-details").evaluate((el) => el.open), true);
  await page.getByRole("button", { name: "放大图表" }).first().press("Enter");
  const viewer = page.locator(".rich-viewer");
  await viewer.getByRole("img").waitFor();
  assert.equal(await viewer.evaluate((el) => el.getBoundingClientRect().width === innerWidth), true);
  await viewer.getByRole("button", { name: "放大", exact: true }).press("Enter");
  assert.equal(await viewer.locator("output").textContent(), "135%");
  await viewer.getByRole("button", { name: "缩小", exact: true }).press("Enter");
  assert.equal(await viewer.locator("output").textContent(), "100%");
  const diagramDownload = viewer.getByRole("link", { name: "下载 SVG" });
  const exported = await diagramDownload.evaluate((link) => fetch(link.href).then((response) => response.text()));
  assert.match(exported, /<svg[\s>]/);
  assert.match(exported, />Start</);
  assert.doesNotMatch(exported, /<script|https:\/\/outside.test/);
  await viewer.getByRole("button", { name: "源码" }).press("Enter");
  assert.match(await viewer.locator("pre").textContent(), /flowchart LR/);
  await viewer.getByRole("button", { name: "预览" }).press("Enter");
  await viewer.getByRole("img").waitFor();
  await page.keyboard.press("Escape");
  await viewer.waitFor({ state: "detached" });

  await diagram.locator("svg").evaluate((svg) => {
    const serializer = svg.ownerDocument.defaultView.XMLSerializer.prototype;
    const serialize = serializer.serializeToString;
    serializer.serializeToString = () => {
      serializer.serializeToString = serialize;
      throw new Error("test export failure");
    };
  });
  await page.getByRole("button", { name: "放大图表" }).first().press("Enter");
  await viewer.getByRole("status").filter({ hasText: "无法预览图表" }).waitFor({ timeout: 2000 });
  assert.equal(await viewer.getByRole("button", { name: "预览" }).isDisabled(), true);
  assert.equal(await viewer.getByRole("button", { name: "放大", exact: true }).isDisabled(), true);
  assert.match(await viewer.locator("pre").textContent(), /flowchart LR/);
  await viewer.getByRole("button", { name: "关闭" }).press("Enter");
  const expectedWarnings = errors.splice(0);
  assert.equal(expectedWarnings.length, 2);
  assert.ok(expectedWarnings.some((error) => error.startsWith("Mermaid export:")));
  assert.ok(expectedWarnings.some((error) => error.startsWith("SVG viewer:")));

  const svg = page.locator('[data-rich-card="svg"] .rich-canvas > svg');
  await svg.getByRole("button", { name: "Sample" }).press("Enter");
  assert.equal(await page.locator('[data-rich-card="svg"] [role="status"]').textContent(), "Sample 32");
  assert.equal(await svg.locator("script, foreignObject, use, [onload], [style]").count(), 0);
  assert.match(await svg.locator("rect").first().getAttribute("fill"), /^url\(#rich-svg-\d+-r\)$/);
  assert.equal(await svg.locator("rect").last().getAttribute("fill"), null);
  assert.deepEqual(await svg.locator("rect").last().evaluate((el) => {
    const style = getComputedStyle(el);
    return [style.stroke, style.fill];
  }), ["none", "rgb(0, 0, 0)"]);

  const arrow = await svg.locator("marker").getAttribute("id");
  assert.match(arrow, /^rich-svg-\d+-arrow$/);
  assert.equal(await svg.locator(":scope > path").first().getAttribute("marker-end"), `url(#${arrow})`);
  assert.equal(await svg.locator(":scope > path").last().getAttribute("marker-end"), null);

  const svgCard = page.locator('[data-rich-card="svg"]');
  await svgCard.getByRole("button", { name: "源码" }).press("Enter");
  assert.match(await svgCard.locator(".rich-source").textContent(), /<marker id="arrow"/);
  assert.equal(await svg.locator("path[marker-end]").isVisible(), false);
  await svgCard.getByRole("button", { name: "放大矢量图" }).press("Enter");
  await viewer.getByRole("img").waitFor();
  const svgDownload = viewer.getByRole("link", { name: "下载 SVG" });
  const svgExport = await svgDownload.evaluate((link) => fetch(link.href).then((response) => response.text()));
  assert.match(svgExport, /marker-end="url\(#rich-svg-/);
  assert.doesNotMatch(svgExport, /<script|https:\/\/outside.test/);
  await viewer.getByRole("button", { name: "关闭" }).press("Enter");
  await svgCard.getByRole("button", { name: "预览" }).press("Enter");

  const sandbox = page.locator("iframe.rich-html-card");
  assert.equal(await sandbox.getAttribute("sandbox"), "allow-scripts");
  assert.equal(await sandbox.evaluate((frame) => frame.contentDocument), null);
  const html = page.frameLocator("iframe.rich-html-card");
  await page.waitForFunction(() => document.querySelector("iframe.rich-html-card").height !== "140");
  const collapsedHeight = Number(await sandbox.getAttribute("height"));
  await html.getByText("Options").press("Enter");
  await html.getByText("Read me").waitFor();
  await page.waitForFunction((height) => Number(document.querySelector("iframe.rich-html-card").height) > height, collapsedHeight);
  const checkbox = html.getByRole("checkbox", { name: "Confirm" });
  await checkbox.press("Space");
  assert.equal(await checkbox.isChecked(), true);
  assert.equal(await html.locator("script:not([src]), a, form, [onclick]").count(), 0);
  const light = await html.locator("body").evaluate((el) => getComputedStyle(el).color);
  await page.evaluate(() => { document.documentElement.dataset.theme = "dark"; });
  await html.locator("body").evaluate((el, previous) => new Promise((resolve) => {
    const style = el.ownerDocument.documentElement;
    if (getComputedStyle(el).color !== previous) return resolve();
    new MutationObserver((_, observer) => {
      if (getComputedStyle(el).color === previous) return;
      observer.disconnect();
      resolve();
    }).observe(style, { attributes: true });
  }), light);
  assert.equal(await html.getByRole("checkbox", { name: "Confirm" }).isChecked(), true);
  assert.equal(await html.getByText("Read me").isVisible(), true);
  for (const [title, selectors] of [
    ["Publish plan", ".titleText, .sectionTitle, .tick text, .taskText, .taskTextOutsideRight"],
    ["Traffic", ".pieTitleText, .legend text, .slice"],
  ]) {
    const figure = page.locator("figure").filter({ hasText: title });
    await figure.scrollIntoViewIfNeeded();
    const chart = figure.frameLocator("iframe").locator("svg");
    await figure.frameLocator("iframe").locator('html[style*="--diagram-scheme: dark"]').waitFor();
    const colors = await chart.evaluate((svg, selectors) => ({
      foreground: getComputedStyle(svg.ownerDocument.body).color,
      background: getComputedStyle(svg.ownerDocument.documentElement).backgroundColor,
      labels: [...svg.querySelectorAll(selectors)].map((label) => getComputedStyle(label).fill),
    }), selectors);
    assert.ok(colors.labels.length > 2);
    assert.deepEqual([...new Set(colors.labels)], [colors.foreground]);
    await figure.getByRole("button", { name: "放大图表" }).press("Enter");
    await viewer.getByRole("img").waitFor();
    const exported = await viewer.getByRole("link", { name: "下载 SVG" }).evaluate(async (link, selectors) => {
      const source = await fetch(link.href).then((response) => response.text());
      const svg = new DOMParser().parseFromString(source, "image/svg+xml").documentElement;
      return { background: svg.style.backgroundColor, labels: [...svg.querySelectorAll(selectors)].map((label) => label.style.fill) };
    }, selectors);
    assert.deepEqual(exported, { background: colors.background, labels: colors.labels });
    await viewer.getByRole("button", { name: "关闭" }).press("Enter");
  }

  const htmlCard = page.locator('[data-rich-card="html"]');
  await htmlCard.getByRole("button", { name: "源码" }).press("Enter");
  assert.equal(await htmlCard.locator(".rich-source").isVisible(), true);
  await htmlCard.getByRole("button", { name: "预览" }).press("Enter");
  assert.equal(await html.getByRole("checkbox", { name: "Confirm" }).isChecked(), true);
  assert.equal(await html.getByText("Read me").isVisible(), true);
  await page.evaluate(() => {
    const md = window.duomuMarkdown.createRenderer({ detectCodeLang: () => null });
    const fence = "```";
    const code = Array.from({ length: 20 }, (_, i) => `line ${i}`).join("\n");
    const block = md(`${fence}\n${code}\n${fence}`, { rich: true, copyCode: true });
    window.redraw(`<article class="msg assistant">${block}</article>`);
  });
  const fold = page.getByRole("button", { name: /展开代码/ });
  const fullCode = page.locator("[data-code-full]");
  assert.equal(await fullCode.evaluate((pre) => getComputedStyle(pre).display), "block");
  assert.equal(await page.locator("[data-code-preview]").evaluate((pre) =>
    pre.clientHeight >= 8 * parseFloat(getComputedStyle(pre).lineHeight) +
      parseFloat(getComputedStyle(pre).paddingTop) + parseFloat(getComputedStyle(pre).paddingBottom) - 1), true);
  await fold.press("Enter");
  assert.equal(await fullCode.isVisible(), true);
  await page.getByRole("button", { name: "收起代码" }).press("Enter");
  await fullCode.dispatchEvent("beforematch", { bubbles: true });
  assert.equal(await fullCode.isVisible(), true);
  await page.getByRole("button", { name: "收起代码" }).press("Enter");
  await page.keyboard.press("Control+f");
  assert.equal(await fold.getAttribute("aria-expanded"), "false");
  await page.keyboard.press("Escape");

  await page.setViewportSize({ width: 390, height: 844 });
  await page.evaluate(() => {
    const md = window.duomuMarkdown.createRenderer({ detectCodeLang: () => null });
    const fence = "```";
    const flow = `${fence}mermaid Wide flow\nflowchart LR\nA[Browser client] --> B[Duomu hub] --> C[Herdr socket] --> D[Agent session]\n${fence}`;
    const sequence = `${fence}mermaid Wide sequence\nsequenceDiagram\nBrowser->>Hub: HTTP request to the Duomu Hub\nHub->>Herdr: Socket request to the local Herdr daemon\nHerdr->>Agent: Read messages from the Agent session\n${fence}`;
    window.redraw(`<article class="msg assistant">${md(flow + "\n\n" + sequence, { rich: true })}</article>`);
  });
  const wideFlow = page.frameLocator('iframe[title="Wide flow"]');
  await wideFlow.locator("svg").waitFor();
  assert.equal(await wideFlow.locator("svg").evaluate((svg) =>
    svg.viewBox.baseVal.height > svg.viewBox.baseVal.width), true);
  await page.locator('figure:has-text("Wide sequence")').scrollIntoViewIfNeeded();
  const wideSequence = page.frameLocator('iframe[title="Wide sequence"]');
  await wideSequence.locator("svg").waitFor();
  assert.equal(await wideSequence.locator("#diagram").evaluate((stage) => {
    const label = stage.querySelector(".messageText");
    const svg = stage.querySelector("svg");
    const fontSize = parseFloat(getComputedStyle(label).fontSize) * svg.getBoundingClientRect().width / svg.viewBox.baseVal.width;
    stage.scrollLeft = 50;
    return stage.scrollLeft > 0 && fontSize >= 12.9;
  }), true);
  await page.evaluate(() => {
    const md = window.duomuMarkdown.createRenderer({
      detectCodeLang: () => ({ id: "diff", label: "Diff" }),
      highlightCode: window.duomuMarkdown.esc,
    });
    const fence = "```";
    const lines = [...Array(4).fill("+" + "part ".repeat(14)), "+ninth visual line", ...Array(9).fill(" context")];
    const block = md(`${fence}diff\n${lines.join("\n")}\n${fence}`, { rich: true, copyCode: true });
    window.redraw(`<article class="msg assistant">${block}</article>`);
  });
  assert.equal(await page.locator("[data-code-preview] > code").evaluate((code) => {
    const style = getComputedStyle(code);
    const range = document.createRange();
    const text = code.firstChild;
    const ninth = text.textContent.indexOf("ninth visual line");
    range.setStart(text, ninth);
    range.setEnd(text, ninth + "ninth visual line".length);
    const bounds = code.getBoundingClientRect();
    return style.overflowY === "hidden" && Math.abs(bounds.height - 8 * parseFloat(style.lineHeight)) < 1 &&
      range.getBoundingClientRect().bottom > bounds.bottom;
  }), true);

  // The disclosure must survive redraws on its own, including changes to message controls.
  const isolatedDetails = await page.evaluate(() => {
    const thread = document.querySelector("#thread");
    const message = `<div class="say"><article class="msg assistant" data-id="standalone"><details class="rich-details"><summary>Details</summary>Body</details>`;
    const render = (controls) => window.duomuRichText.replaceThread(thread, message + controls + "</article></div>");
    render("");
    thread.querySelector("details").open = true;
    render("<button>1 reply</button>");
    return thread.querySelector("details").open;
  });
  assert.equal(isolatedDetails, true);
  await page.evaluate(() => {
    const md = window.duomuMarkdown.createRenderer({ detectCodeLang: () => null });
    const source = ["```svg Without viewBox", '<svg><rect width="100" height="50" fill="blue"/></svg>', "```"].join("\n");
    window.redraw(md(source, { rich: true }));
  });
  const sizedCard = page.locator("figure").filter({ hasText: "Without viewBox" });
  // The button stays disabled until the drawing mounts, and press() does not wait for that.
  await sizedCard.locator("[data-rich-expand]:enabled").waitFor();
  for (const fromSource of [false, true]) {
    if (fromSource) await sizedCard.getByRole("button", { name: "源码" }).press("Enter");
    await sizedCard.getByRole("button", { name: "放大矢量图" }).press("Enter");
    const image = viewer.getByRole("img");
    await image.waitFor();
    assert.ok(await image.evaluate((img) => img.naturalWidth > 0 && img.naturalHeight > 0 && img.clientWidth > 0));
    await viewer.getByRole("button", { name: "关闭" }).press("Enter");
  }

  assert.deepEqual(errors, []);
  assert.deepEqual(external, []);
  assert.equal(requests.filter((path) => path === "/vendor/mermaid/mermaid.min.js").length, 1);
});
