import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { webcrypto } from "node:crypto";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (name) => readFileSync(path.join(ROOT, "web", name), "utf8");

function loadMarkdownEnv() {
  const ctx = vm.createContext({
    window: {}, URL, crypto: webcrypto, Intl, Date, Uint8Array,
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
  });
  for (const file of ["icons.js", "markdown.js", "rich-content.js", "highlight.js", "html-selection.js", "file-quotes.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: "web/" + file });
    if (file === "markdown.js") ctx.duomuMarkdown = ctx.window.duomuMarkdown;
    if (file === "html-selection.js") ctx.duomuHTMLSelection = ctx.window.duomuHTMLSelection;
  }
  const { createRenderer, esc } = ctx.window.duomuMarkdown;
  const highlighter = ctx.window.duomuHighlight.createHighlighter(esc);
  const md = createRenderer({
    fileLinkAttrs: (_raw, escaped) => `class="fpath" href="#" data-file="${escaped}"`,
    imagePattern: /\.(?:png|jpg|svg|webp)$/i,
    thumbnailURL: (p) => "/thumb?p=" + encodeURIComponent(p),
    ...highlighter,
  });
  return { md, esc, fileQuotes: ctx.window.duomuFileQuotes, ctx };
}

function loadRenderFileMarkdown(md) {
  let bindings = null;
  const ctx = vm.createContext({
    duomuApp: {
      register(fn) {
        const gen = fn({
          md,
          $: () => null,
          HTML_EXT: /\.html?$/i,
          store: { get: () => false, set() {} },
        });
        bindings = gen.next().value;
      },
    },
    URLSearchParams,
    document: {},
    window: {},
    globalThis: {},
  });
  vm.runInContext(readWeb("app-file-preview-rendering.js"), ctx, { filename: "web/app-file-preview-rendering.js" });
  return bindings.renderFileMarkdown;
}

test("renderFileMarkdown enables rich blocks and copyCode while preserving relative links and omitting shareBlocks", () => {
  const { md } = loadMarkdownEnv();
  const renderFileMarkdown = loadRenderFileMarkdown(md);
  const src = [
    "# 架构说明",
    "",
    "```mermaid 写链路",
    "sequenceDiagram",
    "    participant Agent as 宿主 Agent",
    "    participant Core as 索引核心",
    "    Agent->>Core: Safe Inventory<br/>Managed Scope",
    "```",
    "",
    "```kpi",
    "延迟 | 14 ms | P95",
    "```",
    "",
    "> [!WARNING] 注意边界",
    "> 仅在空闲时执行。",
    "",
    "<details>",
    "<summary>更多细节</summary>",
    "折叠正文",
    "</details>",
    "",
    "| 指标 | 值 |",
    "| --- | ---: |",
    "| QPS | 1200 |",
    "",
    "```go",
    "package main",
    "```",
    "",
    "[同目录](notes.md) ![](shots/fig.png)",
  ].join("\n");

  const html = renderFileMarkdown(src, { path: "/repo/docs/design.md", machine: "host-a" });
  assert.match(html, /<figure data-source-line="3" data-source-end="8" class="rich-card" data-rich-card="mermaid">/);
  assert.match(html, /<figcaption><span>写链路<\/span>/);
  assert.match(html, /Safe Inventory&lt;br\/&gt;Managed Scope/);
  assert.match(html, /<dl class="rich-kpi"><div data-source-line="11">/);
  assert.match(html, /<aside class="rich-callout" data-tone="warning">/);
  assert.match(html, /<details class="rich-details">/);
  assert.match(html, /class="rich-table"/);
  assert.match(html, /data-table-format="TSV"/);
  assert.match(html, /<div data-source-line="26" data-source-end="28" class="md-code">/);
  assert.match(html, /class="md-code-copy"/);
  assert.match(html, /data-relative-file="notes\.md"/);
  assert.match(html, /data-img="\/repo\/docs\/shots\/fig\.png"/);
  assert.doesNotMatch(html, /data-share-block=/, "file reader must not emit chat share-card block buttons");
});

test("openInboxFile renders Feishu .md attachments with rich and copyCode enabled", () => {
  const src = readWeb("app-file-preview-rendering.js");
  const idx = src.indexOf("async function openInboxFile(");
  assert.ok(idx >= 0, "openInboxFile exists");
  const slice = src.slice(idx, src.indexOf("async function openDeliveryPR(", idx));
  assert.match(slice, /\(0,\s*shared\.md\)\(text,\s*\{[^}]*rich:\s*true[^}]*copyCode:\s*true[^}]*\}\)/);
});

test("rich + sourceLines preserves exact data-source-line across lists, tasks, callouts, details, tables, kpi and mermaid", () => {
  const { md } = loadMarkdownEnv();
  const src = [
    "# 标题",                       // 1
    "",                             // 2
    "- 普通列表项",                  // 3
    "- [x] 已完成任务",              // 4
    "- [ ] 待完成任务",              // 5
    "",                             // 6
    "> [!TIP] 提示标题",             // 7
    "> 提示正文第一行",              // 8
    "> 提示正文第二行",              // 9
    "",                             // 10
    "<details>",                    // 11
    "<summary>折叠标题</summary>",   // 12
    "折叠内段落",                    // 13
    "</details>",                   // 14
    "",                             // 15
    "<details><summary>单行</summary>同行正文</details>", // 16
    "",                             // 17
    "| 列1 | 列2 |",                // 18
    "| --- | --- |",                // 19
    "| 值1 | 值2 |",                // 20
    "",                             // 21
    "```mermaid",                   // 22
    "sequenceDiagram",              // 23
    "  A->>B: ping<br/>pong",       // 24
    "```",                          // 25
    "",                             // 26
    "```kpi",                       // 27
    "成功率 | 99.9%",               // 28
    "延迟 | 14 ms | P95",           // 29
    "```",                          // 30
    "",                             // 31
    "```timeline",                  // 32
    "done | 拉取代码",              // 33
    "running | 执行验证",           // 34
    "```",                          // 35
    "",                             // 36
    "```go",                        // 37
    "func ok() {}",                 // 38
    "```",                          // 39
  ].join("\n");

  const html = md(src, { rich: true, copyCode: true, sourceLines: true });
  assert.match(html, /<h2 data-source-line="1">标题<\/h2>/);
  assert.match(html, /<li data-source-line="3">普通列表项<\/li>/);
  assert.match(html, /<li class="rich-task" data-source-line="4">/);
  assert.match(html, /<li class="rich-task" data-source-line="5">/);
  assert.match(html, /<strong data-source-line="7">[^]*提示标题/);
  assert.match(html, /<span data-source-line="8">提示正文第一行<\/span><br><span data-source-line="9">提示正文第二行<\/span>/);
  assert.match(html, /<summary data-source-line="12">/, "summary must anchor strictly to its own line, not merge outer <details> line");
  assert.doesNotMatch(html, /<summary data-source-line="11"/);
  assert.match(html, /<span data-source-line="13">折叠内段落<\/span>/);
  assert.match(html, /<summary data-source-line="16">[^]*单行[^]*<span data-source-line="16">同行正文<\/span>/);
  assert.match(html, /<tr data-source-line="18"><th scope="col">列1<\/th>/);
  assert.match(html, /<tr data-source-line="20"><td>值1<\/td>/);
  assert.match(html, /<figure data-source-line="22" data-source-end="25" class="rich-card" data-rich-card="mermaid">/);
  assert.match(html, /<dl class="rich-kpi"><div data-source-line="28">[^]*<div data-source-line="29">/);
  assert.doesNotMatch(html, /<dl data-source-line=/);
  assert.match(html, /<ol class="rich-timeline"><li data-step="done" data-source-line="33">[^]*<li data-step="running" aria-current="step" data-source-line="34">/);
  assert.doesNotMatch(html, /<ol data-source-line=/);
  assert.match(html, /<div data-source-line="37" data-source-end="39" class="md-code">/);
});

test("security boundary: untrusted markdown with rich enabled never emits executable HTML or script attributes", () => {
  const { md } = loadMarkdownEnv();
  const hostile = [
    '<script>window.__xss=1</script>',
    '<img src=x onerror="window.__xss=2">',
    '<details onclick="window.__xss=3"><summary>bad</summary>body</details>',
    '<details><summary onclick="window.__xss=4">bad</summary>body</details>',
    '[click](javascript:alert(1))',
    '```svg Evil\n<svg onload="window.__xss=5"><script>alert(1)</script></svg>\n```',
    '```html-card Evil\n<img src=x onerror="window.__xss=6"><script>alert(1)</script>\n```',
    '```mermaid\n%%{init:{"securityLevel":"loose"}}%%\nsequenceDiagram\nA->>B: hi\n```',
  ].join("\n\n");

  const html = md(hostile, { rich: true, copyCode: true });
  assert.doesNotMatch(html, /<script\b/i);
  assert.doesNotMatch(html, /<img\b/i);
  assert.doesNotMatch(html, /<[^>]*\son(?:error|load|click)=/i);
  assert.doesNotMatch(html, /href="javascript:/i);
  assert.match(html, /<pre class="rich-source" hidden>&lt;svg onload=/);
  assert.match(html, /<pre class="rich-source" hidden>&lt;img src=x onerror=/);
});

test("fileQuotes.selectionIn ignores selections inside rich UI chrome and mark places badges safely", () => {
  const { fileQuotes } = loadMarkdownEnv();
  const makeEl = (tag, { classes = [], dataset = {}, children = [], text = "" } = {}) => {
    const el = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      dataset,
      childNodes: [],
      parentElement: null,
      _classes: new Set(classes),
      classList: {
        add(c) { el._classes.add(c); },
        remove(c) { el._classes.delete(c); },
        contains(c) { return el._classes.has(c); },
      },
      matches(sel) {
        return sel.split(",").some((part) => {
          part = part.trim();
          const tagM = /^([a-z]+)/i.exec(part);
          if (tagM && el.tagName !== tagM[1].toUpperCase()) return false;
          for (const m of part.matchAll(/\.([\w-]+)/g)) if (!el._classes.has(m[1])) return false;
          for (const m of part.matchAll(/\[([\w-]+)\]/g)) {
            const k = m[1].replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
            if (!(k in el.dataset)) return false;
          }
          return true;
        });
      },
      closest(sel) {
        let cur = el;
        while (cur && cur.nodeType === 1) {
          if (cur.matches(sel)) return cur;
          cur = cur.parentElement;
        }
        return null;
      },
      contains(other) {
        let cur = other;
        while (cur) {
          if (cur === el) return true;
          cur = cur.parentElement;
        }
        return false;
      },
      prepend(child) {
        child.parentElement = el;
        el.childNodes.unshift(child);
      },
      get firstElementChild() { return el.childNodes.find((c) => c.nodeType === 1) || null; },
      querySelector(sel) {
        const stack = [...el.childNodes];
        while (stack.length) {
          const n = stack.shift();
          if (n.nodeType !== 1) continue;
          if (sel === "figcaption > span") {
            if (n.tagName === "SPAN" && n.parentElement?.tagName === "FIGCAPTION") return n;
          } else if (n.matches(sel)) return n;
          stack.push(...n.childNodes);
        }
        return null;
      },
    };
    for (const c of children) { c.parentElement = el; el.childNodes.push(c); }
    if (text) el.childNodes.push({ nodeType: 3, data: text, parentElement: el });
    return el;
  };

  const root = makeEl("div", { classes: ["fv-md"] });
  const codeWrap = makeEl("div", { classes: ["md-code"], dataset: { sourceLine: "10", sourceEnd: "14" } });
  const codeBar = makeEl("div", { classes: ["md-code-bar"], text: "Go 复制" });
  const codeText = { nodeType: 3, data: "func main() {}", parentElement: null };
  const codeEl = makeEl("code");
  codeText.parentElement = codeEl;
  codeEl.childNodes.push(codeText);
  codeBar.parentElement = codeWrap;
  codeEl.parentElement = codeWrap;
  codeWrap.childNodes.push(codeBar, codeEl);
  codeWrap.parentElement = root;
  root.childNodes.push(codeWrap);

  const chromeSelection = {
    rangeCount: 1,
    isCollapsed: false,
    toString: () => "复制",
    getRangeAt: () => ({
      startContainer: codeBar.childNodes[0], startOffset: 0,
      endContainer: codeBar.childNodes[0], endOffset: 2,
      getBoundingClientRect: () => ({ left: 0, top: 0, right: 20, bottom: 16 }),
    }),
  };
  assert.equal(fileQuotes.selectionIn(root, chromeSelection), null, "selection inside .md-code-bar must be ignored");

  const codeSelection = {
    rangeCount: 1,
    isCollapsed: false,
    toString: () => "func main() {}",
    getRangeAt: () => ({
      startContainer: codeText, startOffset: 0,
      endContainer: codeText, endOffset: 14,
      getBoundingClientRect: () => ({ left: 0, top: 20, right: 120, bottom: 36 }),
    }),
  };
  const picked = fileQuotes.selectionIn(root, codeSelection);
  assert.deepEqual({ a: picked?.a, b: picked?.b, text: picked?.text }, { a: 10, b: 14, text: "func main() {}" });
});

test("fileQuotes.selectionIn and mark target the second KPI card accurately", () => {
  const { fileQuotes, ctx } = loadMarkdownEnv();
  const makeEl = (tag, { classes = [], dataset = {}, children = [], text = "" } = {}) => {
    const el = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      dataset: { ...dataset },
      childNodes: [],
      parentElement: null,
      _classes: new Set(classes),
      get className() { return [...el._classes].join(" "); },
      set className(v) { el._classes = new Set(String(v).split(/\s+/).filter(Boolean)); },
      setAttribute() {},
      remove() {
        if (!el.parentElement) return;
        el.parentElement.childNodes = el.parentElement.childNodes.filter((c) => c !== el);
        el.parentElement = null;
      },
      classList: {
        add(c) { el._classes.add(c); },
        remove(c) { el._classes.delete(c); },
        contains(c) { return el._classes.has(c); },
      },
      matches(sel) {
        return sel.split(",").some((part) => {
          part = part.trim();
          const direct = part.split(/\s*>\s*/);
          if (direct.length === 2) {
            return el.matches(direct[1]) && Boolean(el.parentElement?.matches(direct[0]));
          }
          const tagM = /^([a-z]+)/i.exec(part);
          if (tagM && el.tagName !== tagM[1].toUpperCase()) return false;
          for (const m of part.matchAll(/\.([\w-]+)/g)) if (!el._classes.has(m[1])) return false;
          for (const m of part.matchAll(/\[([\w-]+)\]/g)) {
            const k = m[1].replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
            if (!(k in el.dataset)) return false;
          }
          return true;
        });
      },
      closest(sel) {
        let cur = el;
        while (cur && cur.nodeType === 1) {
          if (cur.matches(sel)) return cur;
          cur = cur.parentElement;
        }
        return null;
      },
      contains(other) {
        let cur = other;
        while (cur) {
          if (cur === el) return true;
          cur = cur.parentElement;
        }
        return false;
      },
      prepend(child) {
        child.parentElement = el;
        el.childNodes.unshift(child);
      },
      querySelector(sel) { return el.querySelectorAll(sel)[0] || null; },
      querySelectorAll(sel) {
        const out = [];
        const walk = (node) => {
          for (const c of node.childNodes) {
            if (c.nodeType !== 1) continue;
            if (c.matches(sel)) out.push(c);
            walk(c);
          }
        };
        walk(el);
        return out;
      },
    };
    for (const c of children) { c.parentElement = el; el.childNodes.push(c); }
    if (text) el.childNodes.push({ nodeType: 3, data: text, parentElement: el });
    return el;
  };
  ctx.document = { createElement: (tag) => makeEl(tag) };

  const dt1 = makeEl("dt", { text: "P95 延迟" });
  const dd1 = makeEl("dd", { text: "14 ms" });
  const item1 = makeEl("div", { dataset: { sourceLine: "27" }, children: [dt1, dd1] });
  const dt2 = makeEl("dt", { text: "成功率" });
  const dd2 = makeEl("dd", { text: "99.94%" });
  const item2 = makeEl("div", { dataset: { sourceLine: "28" }, children: [dt2, dd2] });
  const dl = makeEl("dl", { classes: ["rich-kpi"], children: [item1, item2] });
  const body = makeEl("div", { classes: ["fv-md"], children: [dl] });

  const sel = {
    rangeCount: 1,
    isCollapsed: false,
    toString: () => "99.94%",
    getRangeAt: () => ({
      startContainer: dd2.childNodes[0], startOffset: 0,
      endContainer: dd2.childNodes[0], endOffset: 6,
      getBoundingClientRect: () => ({ left: 100, top: 20, right: 160, bottom: 40 }),
    }),
  };
  const picked = fileQuotes.selectionIn(body, sel);
  assert.deepEqual({ a: picked?.a, b: picked?.b }, { a: 28, b: 28 }, "selecting second KPI card reports strictly line 28");

  const cur = { body, machine: "", path: "/repo/doc.md", version: "a1b2c3d", code: false };
  fileQuotes.mark(cur, [{ machine: "", path: "/repo/doc.md", version: "a1b2c3d", a: 28, b: 28 }]);
  assert.equal(item1.classList.contains("q-on"), false, "first KPI card must not be highlighted");
  assert.equal(item2.classList.contains("q-on"), true, "second KPI card must be highlighted");
  assert.equal(item1.querySelectorAll(".q-num").length, 0, "first KPI card must not receive badge");
  assert.equal(dt2.querySelectorAll(".q-num").length, 1, "badge must attach inside second KPI card's <dt>");
});
