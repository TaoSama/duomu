import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const read = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function markdownFixture() {
  const caches = [];
  let capture = false, highlights = 0, parsed = 0;
  class MeasuredMap extends Map {
    constructor(...args) {
      super(...args);
      if (capture) caches.push(this);
    }
  }
  const context = vm.createContext({ window: {}, URL, Map: MeasuredMap });
  for (const file of ["markdown.js", "rich-content.js"]) vm.runInContext(read(file), context);
  const rich = context.window.duomuRichContent;
  const extract = rich.extractFences;
  rich.extractFences = (text, ...opts) => { parsed += text.length; return extract(text, ...opts); };
  capture = true;
  const { createRenderer, esc } = context.window.duomuMarkdown;
  const md = createRenderer({
    detectCodeLang: () => ({ id: "test", label: "Test" }),
    highlightCode: (code) => { highlights++; return esc(code); },
  });
  capture = false;
  const bytes = (value) => typeof value === "string" ? value.length * 2
    : value && typeof value === "object" ? Object.values(value).reduce((n, v) => n + bytes(v), 0) : 0;
  return {
    md, highlights: () => highlights, parsed: () => parsed,
    retainedBytes: () => caches.reduce((sum, map) => sum + [...map].reduce((n, [k, v]) => n + bytes(k) + bytes(v), 0), 0),
    entries: () => caches.reduce((sum, map) => sum + map.size, 0),
  };
}

test("append-only Markdown highlights a closed prefix only once and retains one stream version", () => {
  const f = markdownFixture();
  const full = markdownFixture();
  const options = { rich: true, session: true };
  const stream = { ...options, stream: "thread", streamId: "message-1" };
  let text = "```test\nclosed\n```\n\n";
  for (let frame = 0; frame < 60; frame++) {
    text += "中文 & 😀 ".repeat(70) + "\n\n";
    assert.equal(f.md(text, stream), full.md(text, options));
  }
  assert.equal(f.highlights(), 1, "closed code must not be re-highlighted across 60 patches");
  assert.equal(f.parsed(), text.length, "each completed paragraph is parsed once across all 60 patches");
  assert.equal(f.entries(), 1, "only the newest version occupies the stream slot");
  assert.equal(f.md("replaced", stream), full.md("replaced", options));
});

test("stream snapshots match full Markdown while block delimiters arrive in pieces", () => {
  const f = markdownFixture();
  const full = markdownFixture();
  const opts = { session: true, rich: true, copyCode: true, shareBlocks: true };
  const cases = [
    "# Heading\n\n- list one\n- list two\n\n> [!NOTE] Callout\n> Body\n\n"
      + "| A | B |\n| -- | -- |\n| row | 10 |\n\n$$\nx=1\n$$\n\n",
    "\n~~~~test\ninside\n\n```\ninside\n~~~~\n\nordinary\n\n",
    "before\n\n<details open>\n\n<summary>Summary</summary>\n\n"
      + "```test\ninside\n\n```\n</details>\n\nafter\n\n",
    "before\n\n```test\r\ninside\r\n\r\n```\r\n\r\nafter\n\n",
  ];
  for (const [i, text] of cases.entries()) {
    const stream = { ...opts, stream: "thread", streamId: String(i) };
    for (let n = 1; n <= text.length; n++) {
      assert.equal(f.md(text.slice(0, n), stream), full.md(text.slice(0, n), opts), "case " + i + " at " + n);
    }
  }
});

test("Markdown cache enforces a byte bound across render variants and retains hot entries", () => {
  const f = markdownFixture();
  const code = (value) => "\n```test\n" + value + "\n```";
  const hot = code("hot");
  f.md(hot);
  for (let i = 0; i < 24; i++) {
    f.md(code(i + "汉<&😀".repeat(32000)), { session: i % 2 === 0, rich: i % 3 === 0 });
    const before = f.highlights();
    f.md(hot);
    assert.equal(f.highlights(), before, "access renews the LRU entry");
  }
  assert.ok(f.retainedBytes() <= 4 * 1024 ** 2, `retained ${f.retainedBytes()} string bytes`);
  const before = f.entries();
  f.md(code("&".repeat(1024 ** 2)));
  assert.equal(f.entries(), before, "oversized results bypass admission");
});

test("already-read main-chat scrolling performs zero row queries and rectangle reads", () => {
  const source = read("app-main-chat-history.js");
  const block = source.slice(source.indexOf("  const SCROLL_READ_DEBOUNCE_MS"), source.indexOf("  // The held"));
  let queries = 0, rects = 0;
  const rows = Array.from({ length: 1600 }, (_, i) => ({
    dataset: { id: "e" + (i + 1) },
    getBoundingClientRect() { rects++; return { bottom: (i - 1500) * 40 }; },
  }));
  const sc = { scrollTop: 500, clientHeight: 400, getBoundingClientRect: () => ({ top: 0 }) };
  const window = {};
  vm.runInNewContext(read("chat-unread.js"), { window });
  const superRead = window.duomuChatUnread.create();
  superRead.receive({ id: "e1600", latest: "e1600", unread: 0 });
  const shared = {
    view: "collie", chatSelectionActive: () => false, superRead,
    $: () => ({ querySelectorAll() { queries++; return rows; } }),
    updateSuperJump() {},
  };
  const timers = [];
  const advance = vm.runInNewContext(block + "\nadvanceReadByScroll", {
    document: { hidden: false }, shared, superAtBottom: () => false,
    setTimeout: (fn) => timers.push(fn),
  });
  advance(sc);
  assert.deepEqual({ queries, rects }, { queries: 0, rects: 0 });
  superRead.receive({ id: "e1600", latest: "e3200", first_unread: "e1601", unread: 1600 });
  rows.forEach((row, i) => { row.dataset.id = "e" + (i + 1601); });
  advance(sc);
  assert.equal(superRead.pending, "e3101");
  assert.equal(timers.length, 1);
});

function viewportFixture() {
  const source = read("app.js");
  const block = source.slice(source.indexOf("  // ───────────────────────────── viewport"), source.indexOf("  // iOS only shrinks"));
  const frames = [], viewportEvents = {}, windowEvents = {}, changes = [], writes = [];
  let resize, top = 430, layoutTop = 90, height = 600;
  const viewport = {
    height: 800, offsetTop: 0, scale: 1,
    addEventListener(name, fn) { viewportEvents[name] = fn; },
  };
  const el = {
    offsetParent: {}, matches: () => false,
    get clientHeight() { return height; },
    get scrollHeight() { return 2000; },
    get scrollTop() { return top; },
    set scrollTop(value) { writes.push(value); top = value; },
    getBoundingClientRect: () => ({ top: layoutTop }),
    addEventListener() {},
  };
  const other = { ...el, matches: () => true };
  const sandbox = {
    window: { visualViewport: viewport }, innerHeight: 800, innerWidth: 400,
    document: {
      documentElement: {
        style: { setProperty(name, value) { changes.push([name, value]); } },
        classList: { contains: () => false, toggle() {} },
      },
      querySelectorAll: () => [el, other],
    },
    shared: { $: () => null, $$: () => [el, other], touchMQ: { matches: true }, AT_BOTTOM_PX: 48, markProgrammaticScroll() {}, chatSelectionActive: () => false },
    addEventListener: (name, fn) => { windowEvents[name] = fn; },
    requestAnimationFrame: (fn) => frames.push(fn),
    ResizeObserver: class { constructor(fn) { resize = fn; } observe() {} },
    matchMedia: () => ({ matches: true }),
  };
  vm.runInNewContext(block, sandbox);
  const flush = () => { for (const fn of frames.splice(0)) fn(); };
  const observe = (newHeight, newTop) => {
    height = newHeight;
    layoutTop = newTop;
    resize([{ target: el, contentRect: { height } }]);
  };
  const notify = () => { viewportEvents.resize(); viewportEvents.scroll(); windowEvents.resize(); };
  flush();
  observe(600, 90);
  el._atBottom = false;
  changes.length = writes.length = 0;
  return { viewport, frames, changes, writes, el, notify, observe, flush };
}

test("keyboard event bursts commit one viewport frame and ignore repeated samples", () => {
  const f = viewportFixture();
  f.viewport.height = 500;
  f.notify();
  f.viewport.offsetTop = 60;
  f.notify();
  assert.deepEqual(f.changes, [], "event handlers must defer layout changes");
  assert.equal(f.frames.length, 1);
  f.flush();
  assert.deepEqual(f.changes, [["--vh", "500px"], ["--vtop", "60px"]]);
  f.notify();
  f.flush();
  assert.equal(f.changes.length, 2, "unchanged state must skip CSS writes");
});

test("keyboard translation does not move a reader but a local top shift still compensates", () => {
  const f = viewportFixture();
  f.viewport.height = 500;
  f.viewport.offsetTop = 60;
  f.notify();
  f.flush();
  f.observe(300, 150);
  assert.deepEqual(f.writes, [], "the scroller stayed at the same visual position");
  f.observe(280, 170);
  assert.deepEqual(f.writes, [450], "the reader keeps their place after a 20px local shift");
  f.el._atBottom = true;
  f.observe(260, 170);
  assert.equal(f.writes.at(-1), 2000, "a previously pinned reader still follows the tail");
});
