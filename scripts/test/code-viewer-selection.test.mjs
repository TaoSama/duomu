import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { webcrypto } from "node:crypto";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (name) => readFileSync(path.join(ROOT, "web", name), "utf8");

// Bindings of a self-contained page module, for a fixture's `shared`.
function pageModule(name, globals = {}) {
  let module;
  vm.runInNewContext(readWeb(name), { ...globals, duomuApp: { register(fn) { module = fn({}); } } }, { filename: name });
  const { value } = module.next();
  module.next();
  return value;
}

const ELEMENT_NODE = 1;
const TEXT_NODE = 3;

// ── Minimal DOM ──────────────────────────────────────────────────────────────
// Only the subset selectionIn/codeLineTexts touch: parent chains, class and
// dataset lookups, subtree containment and a Range prefix probe.

class FakeNode {
  constructor(tag) {
    this.nodeType = ELEMENT_NODE;
    this.tagName = tag.toUpperCase();
    this.childNodes = [];
    this.parentElement = null;
    this.dataset = {};
    this._classes = new Set();
    this.classList = {
      contains: (c) => this._classes.has(c),
      add: (c) => this._classes.add(c),
      remove: (c) => this._classes.delete(c),
      toggle: (c, force) => {
        const on = force === undefined ? !this._classes.has(c) : Boolean(force);
        if (on) this._classes.add(c); else this._classes.delete(c);
        return on;
      },
    };
  }

  get textContent() {
    return this.childNodes.map((n) => (n.nodeType === TEXT_NODE ? n.data : n.textContent)).join("");
  }

  addClass(c) { this._classes.add(c); return this; }
  append(...nodes) {
    for (const node of nodes) {
      node.parentElement = this;
      this.childNodes.push(node);
    }
    return this;
  }

  contains(other) {
    let cur = other;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentElement;
    }
    return false;
  }

  closest(selector) {
    let cur = this;
    while (cur && cur.nodeType === ELEMENT_NODE) {
      if (matchesSimple(cur, selector)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  querySelector(selector) {
    return this.querySelectorAll(selector)[0] ?? null;
  }

  querySelectorAll(selector) {
    // Small subset of CSS selectors: compound tag/class/[attr] parts joined by
    // descendant combinators, enough for the code-viewer DOM.
    const parts = selector.trim().split(/\s+/);
    let scopes = [this];
    for (const part of parts) {
      const hits = [];
      for (const scope of scopes) {
        for (const desc of scope.descendants()) {
          if (matchesSimple(desc, part)) hits.push(desc);
        }
      }
      scopes = [...new Set(hits)];
    }
    return scopes;
  }

  descendants() {
    const out = [];
    const walk = (node) => {
      for (const child of node.childNodes) {
        if (child.nodeType === ELEMENT_NODE) {
          out.push(child);
          walk(child);
        }
      }
    };
    walk(this);
    return out;
  }
}

function matchesSimple(node, part) {
  const tagMatch = /^([a-zA-Z][\w-]*)/.exec(part);
  if (tagMatch && node.tagName !== tagMatch[1].toUpperCase()) return false;
  const classes = [...part.matchAll(/\.([\w-]+)/g)].map((m) => m[1]);
  if (classes.some((c) => !node._classes.has(c))) return false;
  for (const attr of part.matchAll(/\[([\w-]+)\]/g)) {
    const key = attr[1].replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
    if (!Object.prototype.hasOwnProperty.call(node.dataset, key)) return false;
  }
  return true;
}

class FakeText {
  constructor(data) {
    this.nodeType = TEXT_NODE;
    this.data = data;
    this.parentElement = null;
  }

  get textContent() { return this.data; }
}

function el(tag, { className = "", dataset = {}, text = null } = {}) {
  const node = new FakeNode(tag);
  for (const c of className.split(/\s+/).filter(Boolean)) node.addClass(c);
  Object.assign(node.dataset, dataset);
  if (text !== null) node.append(new FakeText(text));
  return node;
}

// Emulates the prefix text a Range would expose from selectNodeContents(root)
// through setEnd(endNode, endOffset): text nodes are truncated at the endpoint,
// and an element endpoint counts its first endOffset children.
function prefixText(root, endNode, endOffset) {
  if (!root || !endNode) return "";
  let out = "";
  let stopped = false;
  const walk = (node) => {
    if (stopped) return;
    if (node.nodeType === TEXT_NODE) {
      if (node === endNode) { out += node.data.slice(0, endOffset); stopped = true; return; }
      out += node.data;
      return;
    }
    if (node === endNode) {
      for (let i = 0; i < endOffset && i < node.childNodes.length; i++) walk(node.childNodes[i]);
      stopped = true;
      return;
    }
    for (const child of node.childNodes) walk(child);
  };
  walk(root);
  return out;
}

function createFakeDocument() {
  return {
    createRange() {
      let root = null;
      let endNode = null;
      let endOffset = 0;
      return {
        selectNodeContents(node) { root = node; },
        setEnd(node, offset) {
          const length = node.nodeType === TEXT_NODE ? node.data.length : node.childNodes.length;
          if (!Number.isInteger(offset) || offset < 0 || offset > length) {
            const err = new Error("IndexSizeError");
            err.name = "IndexSizeError";
            throw err;
          }
          endNode = node;
          endOffset = offset;
        },
        toString() { return prefixText(root, endNode, endOffset); },
      };
    },
  };
}

function codeRow(n, text) {
  const row = el("span", { className: "fv-line", dataset: { sourceLine: String(n) } });
  const gutter = el("span", { className: "fv-ln" });
  gutter.append(el("button", { text: String(n) }));
  const codeText = el("span", { className: "fv-code-text", text });
  row.append(gutter, codeText);
  return { row, codeText, textNode: codeText.childNodes[0] ?? null };
}

function markdownRow(line, end) {
  return el("span", {
    dataset: end ? { sourceLine: String(line), sourceEnd: String(end) } : { sourceLine: String(line) },
    text: `markdown line ${line}`,
  });
}

function fakeSelection(start, end, text = "selected text") {
  const range = {
    startContainer: start.node,
    startOffset: start.offset,
    endContainer: end.node,
    endOffset: end.offset,
    toString: () => text,
    getBoundingClientRect: () => ({}),
  };
  return {
    rangeCount: 1,
    isCollapsed: false,
    getRangeAt: () => range,
    toString: () => text,
  };
}

// ── Load the real file-quotes module in a vm ────────────────────────────────
const sandbox = {
  window: {},
  crypto: webcrypto,
  Intl, Date, Uint8Array,
  Node: { ELEMENT_NODE, TEXT_NODE },
  document: createFakeDocument(),
};
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(readWeb("markdown.js"), sandbox, { filename: "markdown.js" });
sandbox.duomuMarkdown = sandbox.window.duomuMarkdown;
vm.runInContext(readWeb("html-selection.js"), sandbox, { filename: "html-selection.js" });
sandbox.duomuHTMLSelection = sandbox.window.duomuHTMLSelection;
vm.runInContext(readWeb("file-quotes.js"), sandbox, { filename: "file-quotes.js" });
const { selectionIn, codeLineTexts } = sandbox.window.duomuFileQuotes;

// ── P1-B: line-start endpoint overcount ─────────────────────────────────────

test("end at the first offset of a later code row drops that row", () => {
  const root = el("code");
  const rows = [1, 2, 3, 4, 5].map((n) => codeRow(n, `const value${n} = ${n};`));
  root.append(...rows.map((r) => r.row));

  const sel = fakeSelection(
    { node: rows[1].textNode, offset: 0 },
    { node: rows[4].textNode, offset: 0 },
    "const value2 = 2;\nconst value3 = 3;\nconst value4 = 4;",
  );
  const picked = selectionIn(root, sel);
  assert.ok(picked, "selection must resolve");
  assert.equal(picked.a, 2);
  assert.equal(picked.b, 4, "line 5 has no selected content and must be excluded");
});

test("end mid-line keeps the closing row", () => {
  const root = el("code");
  const rows = [1, 2, 3, 4, 5].map((n) => codeRow(n, `const value${n} = ${n};`));
  root.append(...rows.map((r) => r.row));

  const sel = fakeSelection(
    { node: rows[1].textNode, offset: 0 },
    { node: rows[4].textNode, offset: 6 },
  );
  const picked = selectionIn(root, sel);
  assert.equal(picked.a, 2);
  assert.equal(picked.b, 5, "a non-empty probe on line 5 keeps it");
});

test("the first source line never collapses to line 0", () => {
  const root = el("code");
  const rows = [1, 2].map((n) => codeRow(n, `line ${n}`));
  root.append(...rows.map((r) => r.row));

  const sel = fakeSelection(
    { node: rows[0].textNode, offset: 0 },
    { node: rows[1].textNode, offset: 0 },
  );
  const pickedFirst = selectionIn(root, sel);
  assert.equal(pickedFirst.a, 1);
  assert.equal(pickedFirst.b, 1);
});

test("markdown source spans keep sourceEnd semantics without the probe", () => {
  const root = el("div");
  const first = markdownRow(1, 2);
  const ranged = markdownRow(3, 5);
  const plain = markdownRow(7);
  root.append(first, ranged, plain);

  const startText = first.childNodes[0];
  const endText = ranged.childNodes[0];
  const sel = fakeSelection({ node: startText, offset: 0 }, { node: endText, offset: 0 });
  assert.equal(selectionIn(root, sel).b, 5, "explicit sourceEnd must survive even at offset 0");

  const plainText = plain.childNodes[0];
  const sel2 = fakeSelection({ node: startText, offset: 0 }, { node: plainText, offset: 0 });
  assert.equal(selectionIn(root, sel2).b, 7, "sourceLine-only markdown spans keep their line");
});

test("element-node endpoint at offset 0 also rolls back; out-of-range offset is safe", () => {
  const root = el("code");
  const rows = [1, 2, 3, 4, 5].map((n) => codeRow(n, `line ${n}`));
  root.append(...rows.map((r) => r.row));

  const atElementStart = fakeSelection(
    { node: rows[1].textNode, offset: 0 },
    { node: rows[4].codeText, offset: 0 },
  );
  assert.equal(selectionIn(root, atElementStart).b, 4);

  const outOfRange = fakeSelection(
    { node: rows[1].textNode, offset: 0 },
    { node: rows[4].codeText, offset: 99 },
  );
  // An offset past the element's child count is rejected by the bounds guard;
  // selectionIn must not throw and must keep the marked row.
  assert.equal(selectionIn(root, outOfRange).b, 5);
});

test("end inside the gutter does not roll the line back", () => {
  const root = el("code");
  const rows = [1, 2, 3, 4, 5].map((n) => codeRow(n, `line ${n}`));
  root.append(...rows.map((r) => r.row));
  const gutterText = rows[4].row.querySelector(".fv-ln button").childNodes[0];

  const sel = fakeSelection(
    { node: rows[1].textNode, offset: 0 },
    { node: gutterText, offset: 0 },
  );
  assert.equal(selectionIn(root, sel).b, 5);
});

// ── P2: row text mapping ────────────────────────────────────────────────────

test("codeLineTexts maps every row including blank and special lines, excluding gutter", () => {
  const source = [
    "package main",
    "",
    'import "fmt"',
    "// 中文注释：<tag> & \"quotes\" 'x'",
    'const html = "<script>alert(1)</script>"',
    "func main() {",
    "\tfmt.Println(`raw",
    "multi",
    "line`)",
    "}",
  ];
  const root = el("code");
  root.append(...source.map((text, i) => codeRow(i + 1, text).row));

  const lines = [...codeLineTexts(root)];
  assert.deepEqual(lines, source);
  assert.equal(lines.join("\n"), source.join("\n"));
  assert.equal(lines[1], "", "blank line stays an empty string");
  for (const [i, line] of lines.entries()) assert.notEqual(line, String(i + 1), "gutter number never leaks into text");
});

test("codeLineTexts handles 120 rows across 1/2/3 digit numbers", () => {
  const source = Array.from({ length: 120 }, (_, i) => {
    const n = i + 1;
    if (n === 7) return "";
    if (n === 42) return "// 超长无空格串 " + "z".repeat(180);
    return `const line${n} = ${JSON.stringify(`值 ${n} 中文 <&>`)};`;
  });
  const root = el("code");
  root.append(...source.map((text, i) => codeRow(i + 1, text).row));

  const lines = [...codeLineTexts(root)];
  assert.equal(lines.length, 120);
  assert.deepEqual(lines, source);
  assert.equal(lines.join("\n"), source.join("\n"));
});

test("codeLineTexts falls back to pre text when no row markup exists", () => {
  const pre = el("pre");
  pre.append(new FakeText("a\nb\nc"));
  assert.deepEqual([...codeLineTexts(pre)], ["a", "b", "c"]);
  assert.deepEqual([...codeLineTexts(null)], [""]);
});

// ── P2: gutter digits ───────────────────────────────────────────────────────

function loadRenderingBindings() {
  const fvBody = el("div");
  const sandbox = { console, DuomuI18n: undefined };
  const elements = new Map([["#fv-body", fvBody]]);
  const $ = (sel) => elements.get(sel) ?? null;
  let generator = null;
  sandbox.duomuApp = { register(fn) { generator = fn({ store: { get: () => null, set: () => {} }, $ }); } };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-preview-rendering.js"), sandbox, { filename: "app-file-preview-rendering.js" });
  const bindings = generator.next().value;
  generator.next();
  return { bindings, fvBody, sandbox };
}

test("gutterDigits follows total line count: 9 to 1, 10 to 2, 120 to 3", () => {
  const { bindings } = loadRenderingBindings();
  assert.equal(bindings.gutterDigits(1), 1);
  assert.equal(bindings.gutterDigits(9), 1);
  assert.equal(bindings.gutterDigits(10), 2);
  assert.equal(bindings.gutterDigits(99), 2);
  assert.equal(bindings.gutterDigits(100), 3);
  assert.equal(bindings.gutterDigits(120), 3);
});

test("renderCodeBody stamps the shared digit variable only on the row gutter", () => {
  const highlighterSandbox = { window: {} };
  vm.createContext(highlighterSandbox);
  vm.runInContext(readWeb("highlight.js"), highlighterSandbox, { filename: "highlight.js" });
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const highlighter = highlighterSandbox.window.duomuHighlight.createHighlighter(esc);

  const body = el("div");
  const sandbox = { console, DuomuI18n: undefined };
  const shared = {
    store: { get: () => null, set: () => {} },
    $: () => null,
    esc,
    ...highlighter,
    ...pageModule("app-file-rows.js"),
  };
  let generator = null;
  sandbox.duomuApp = { register(fn) { generator = fn(shared); } };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-preview-rendering.js"), sandbox, { filename: "app-file-preview-rendering.js" });
  const b = generator.next().value;
  generator.next();

  const source120 = Array.from({ length: 120 }, (_, i) => `const v${i + 1} = ${i + 1};`).join("\n");
  b.renderCodeBody(body, "sample.go", source120, "", "fv-code-src");
  assert.match(body.innerHTML, /<div class="fv-code" style="--fv-ln-digits:3">/);
  assert.equal((body.innerHTML.match(/class="fv-line"/g) || []).length, 120);

  const body10 = el("div");
  b.renderCodeBody(body10, "sample.go", Array.from({ length: 10 }, (_, i) => `v${i}`).join("\n"), "", "fv-code-src2");
  assert.match(body10.innerHTML, /--fv-ln-digits:2/);

  const body9 = el("div");
  b.renderCodeBody(body9, "sample.go", Array.from({ length: 9 }, (_, i) => `v${i}`).join("\n"), "", "fv-code-src3");
  assert.match(body9.innerHTML, /--fv-ln-digits:1/);

  // Non-highlighted plain pre path has no row gutter variable.
  const bodyPlain = el("div");
  b.renderCodeBody(bodyPlain, "notes.unknown-ext", "just plain\ntext", "", "fv-code-src4");
  assert.doesNotMatch(bodyPlain.innerHTML, /class="fv-code"/);
  assert.doesNotMatch(bodyPlain.innerHTML, /--fv-ln-digits/);
});
