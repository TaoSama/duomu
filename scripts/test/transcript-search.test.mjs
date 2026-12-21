import test from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import vm from "node:vm";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(__dirname, "../..");
const require = createRequire(import.meta.url);
const model = require(path.join(root, "web/transcript-search-model.js"));

test("highlightTermsHTML escapes HTML and highlights multi-term, CJK, and regex symbols", () => {
  const out = model.highlightTermsHTML(
    "HTTP 429 <script>Retry-After</script> 幂等重试 [test]+",
    "retry-after 幂等重试 [test]+",
    false,
  );
  assert.ok(!out.includes("<script>"), "must escape raw HTML tags");
  assert.ok(out.includes("&lt;script&gt;<mark>Retry-After</mark>&lt;/script&gt;"));
  assert.ok(out.includes("<mark>幂等重试</mark>"));
  assert.ok(out.includes("<mark>[test]+</mark>"));

  const cs = model.highlightTermsHTML("Retry-After retry-after", "Retry-After", true);
  assert.equal(cs, "<mark>Retry-After</mark> retry-after");
});

test("sanitizeContextMarkdownHTML neutralizes remote images while keeping local images", () => {
  const html = '<p>Hi <img src="https://tracker.example/p.png" alt="pixel"> and <img src="/icon.svg" alt="local"> and <img src="//cdn.example/a.jpg"></p>';
  const safe = model.sanitizeContextMarkdownHTML(html);
  assert.ok(!safe.includes("tracker.example"), "must strip remote https image");
  assert.ok(!safe.includes("cdn.example"), "must strip protocol-relative image");
  assert.ok(safe.includes('<img src="/icon.svg" alt="local">'), "must preserve local image");
  assert.ok(safe.includes("tr-img-blocked"));
});

test("formatToolOutputLines numbers lines from startLine and marks matched line", () => {
  const html = model.formatToolOutputLines("line one\nERROR sqlstate=40P01 DEADLOCK\nline three", "DEADLOCK", false, 2);
  assert.ok(html.includes('class="tr-code-line is-hit" data-line="2"'));
  assert.ok(html.includes("<mark>DEADLOCK</mark>"));
  assert.ok(html.includes('data-line="1"'));
  assert.ok(html.includes('data-line="3"'));

  const chunked = model.formatToolOutputLines("ctx\nMIDDLE_NEEDLE\nnext", "MIDDLE_NEEDLE", false, 1500, undefined, 1499);
  assert.ok(chunked.includes('data-line="1499"'));
  assert.ok(chunked.includes('class="tr-code-line is-hit" data-line="1500"'));
  assert.ok(chunked.includes('data-line="1501"'));
});

test("matchRelocatedHit re-confirms unique hits after 409 conflict and rejects replaced or ambiguous logs", () => {
  const prev = { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", at: 1700000002000, turn: 8 };
  const moved = model.matchRelocatedHit(prev, [
    { role: "assistant", snippet: "other text", loc: { at: 100, part: 0 } },
    { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", loc: { at: 880, part: 1 } },
  ]);
  assert.deepEqual(moved?.loc, { at: 880, part: 1 });

  // Ambiguous duplicate snippets without unique timestamp/turn MUST return null (do not guess first).
  const dupNoTime = model.matchRelocatedHit(
    { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20" },
    [
      { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", loc: { at: 999, part: 0 } },
      { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", loc: { at: 1820, part: 0 } },
    ],
  );
  assert.equal(dupNoTime, null);

  // Duplicate snippets uniquely disambiguated by exact timestamp select the right record.
  const dupByAt = model.matchRelocatedHit(prev, [
    { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", at: 1700000001000, turn: 4, loc: { at: 999, part: 0 } },
    { role: "tool", tool_name: "Bash", snippet: "FAIL TestOrdersPagination offset=20", at: 1700000002000, turn: 8, loc: { at: 1820, part: 0 } },
  ]);
  assert.deepEqual(dupByAt?.loc, { at: 1820, part: 0 });

  // Truncated candidate set (hasMore: true) MUST return null even if the first
  // page shows only 1 matching snippet, because duplicates or the original hit
  // may live on an unexamined later page.
  const crossPageTruncated = model.matchRelocatedHit(
    { role: "assistant", snippet: "retry timeout", loc: { at: 99, part: 0 } },
    [
      { role: "assistant", snippet: "retry timeout", loc: { at: 240, part: 0 } },
    ],
    { hasMore: true },
  );
  assert.equal(crossPageTruncated, null);

  // Different non-zero timestamp MUST NOT match even if snippet matches.
  const wrongTimestamp = model.matchRelocatedHit(
    { role: "assistant", snippet: "retry timeout", at: 1700000001000, loc: { at: 99, part: 0 } },
    [
      { role: "assistant", snippet: "retry timeout", at: 1700000099000, loc: { at: 240, part: 0 } },
    ],
    { hasMore: false },
  );
  assert.equal(wrongTimestamp, null);

  // Replaced log with unrelated content must NOT match.
  const replaced = model.matchRelocatedHit(prev, [
    { role: "tool", tool_name: "Bash", snippet: "completely different replacement record", loc: { at: 880, part: 1 } },
  ]);
  assert.equal(replaced, null);
  assert.equal(model.matchRelocatedHit(prev, []), null);
});

test("formatCoverageSummary distinguishes cached offline machines from excluded offline machines", () => {
  const summary = model.formatCoverageSummary(
    { indexed_sessions: 18, matched_sessions: 3, offline_machines: 1 },
    6,
  );
  assert.equal(summary, "找到 6 条命中 · 3 个会话（已覆盖 18 个 · 1 台离线未纳入）");

  const cachedOnly = model.formatCoverageSummary(
    { indexed_sessions: 18, matched_sessions: 3, offline_machines: 1, offline_cached_machines: 1 },
    6,
  );
  assert.equal(cachedOnly, "找到 6 条命中 · 3 个会话（已覆盖 18 个 · 1 台离线仅搜已缓存）");

  const mixed = model.formatCoverageSummary(
    { indexed_sessions: 18, matched_sessions: 3, offline_machines: 2, offline_cached_machines: 1 },
    6,
  );
  assert.equal(mixed, "找到 6 条命中 · 3 个会话（已覆盖 18 个 · 1 台离线仅搜已缓存 · 1 台离线未纳入）");

  const allOnline = model.formatCoverageSummary(
    { indexed_sessions: 5, matched_sessions: 2, offline_machines: 0 },
    4,
  );
  assert.equal(allOnline, "找到 4 条命中 · 2 个会话（已覆盖 5 个）");

  const capped = model.formatCoverageSummary(
    { indexed_sessions: 12, matched_sessions: 5, offline_machines: 0 },
    1000,
    undefined,
    { totalCapped: true },
  );
  assert.equal(capped, "找到 1000+ 条命中 · 5 个会话（已覆盖 12 个）");
});

test("buildSearchEndpoint routes pane, external, and history targets accurately", () => {
  assert.equal(
    model.buildSearchEndpoint({ sourceType: "pane", paneId: "p-1@nodeA" }),
    "/api/panes/p-1%40nodeA/transcript/search",
  );
  assert.equal(
    model.buildSearchEndpoint({ sourceType: "external", extId: "claude-42" }),
    "/api/external/claude-42/transcript/search",
  );
  assert.equal(
    model.buildSearchEndpoint({
      sourceType: "history",
      kind: "codex",
      session: "sess-99",
      cwd: "/tmp/app",
      machine: "build-node",
    }),
    "/api/transcript/search?kind=codex&session=sess-99&cwd=%2Ftmp%2Fapp&machine=build-node",
  );
});

async function readerFixture({ fileOpen = false, ...session } = {}) {
  const nodes = new Map(), calls = [];
  const node = (selector) => {
    if (!nodes.has(selector)) nodes.set(selector, {
      hidden: false, events: {}, classList: new Set(),
      addEventListener(name, callback) { this.events[name] = callback; },
      setAttribute() {}, insertAdjacentElement() {}, querySelector() { return null; }, append() {}, focus() {}, contains() { return false; },
      show() { this.open = true; }, close() { this.open = false; },
    });
    return nodes.get(selector);
  };
  const app = node("#app"), file = node("#file-view");
  app.classList.contains = app.classList.has.bind(app.classList);
  app.classList.remove = app.classList.delete.bind(app.classList);
  if (fileOpen) app.classList.add("has-file");
  file.hidden = !fileOpen;
  const selectors = new Set([...nodes.keys(), "#transcript-view", "#v-ext", "#v-ext > .d-head", "#x-thread"]);
  let reader;
  vm.runInNewContext(await readFile(path.join(root, "web/app-transcript-reader.js"), "utf8"), {
    navigator: {}, document: {
      documentElement: { style: { setProperty() {} } },
      createElement: (tag) => node(tag),
      addEventListener() {},
    },
    HTMLElement: class {}, matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {}, innerWidth: 1280, setTimeout, clearTimeout, AbortController,
    duomuTranscriptSearchModel: model,
    duomuApp: { register(init) {
      const generator = init({
        $: (selector, scope) => scope || selectors.has(selector) || selector.startsWith("#tr-") ? node(selector) : null,
        $$: () => [], esc: String, ico: () => "", tx: (_, fallback) => fallback, composing: () => false,
        view: "ext", narrow: () => false, store: { get: (_, fallback) => fallback },
        narrowMQ: { addEventListener() {} },
        closeFilePane() { calls.push("close-file"); app.classList.delete("has-file"); },
        roomFor(kind) { calls.push(kind); return false; },
        closeRun() { calls.push("close-run"); },
        async api(url, { body }) {
          calls.push(url);
          return body.around ? { items: [] } :
            { hits: [{ snippet: "fixture match", role: "user", loc: { at: 1, part: 0 } }] };
        },
        ...session,
      });
      reader = generator.next().value;
      generator.next();
    } },
  });
  return { app, reader, calls, node };
}

test("current history search resolves a lifecycle-only session via the history accessor", async () => {
  const f = await readerFixture({
    extCur: "h:archived", hist: [],
    historyEntry: (id) => id === "archived" ? { kind: "codex", session: "archived-log" } : undefined,
  });
  f.reader.openTranscriptSearch({ query: "fixture" });
  await new Promise(setImmediate);
  assert.deepEqual(f.calls, ["/api/transcript/search?kind=codex&session=archived-log"]);
  assert.match(f.node("[data-ts-list]").innerHTML, /data-ts-idx="0"/);
});

test("opening a result replaces the file column and checks room for the transcript column", async () => {
  const f = await readerFixture({ extCur: "live", fileOpen: true });
  f.reader.openTranscriptSearch({ query: "fixture" });
  await new Promise(setImmediate);
  f.node("#ext-ts-input").events.keydown({ key: "Enter", preventDefault() {} });
  assert.deepEqual(f.calls, [
    "/api/external/live/transcript/search", "close-file", "transcript", "close-run",
    "/api/external/live/transcript/search",
  ]);
  assert.equal(f.app.classList.has("has-file"), false);
  assert.equal(f.node("#transcript-view").open, true);
  await new Promise(setImmediate);
});

test("normalizeSessionRef converts legacy #/e/ routes to #/x/ and leaves other routes intact", () => {
  assert.equal(model.normalizeSessionRef("#/e/claude-ext-7"), "#/x/claude-ext-7");
  assert.equal(model.normalizeSessionRef("#/x/claude-ext-7"), "#/x/claude-ext-7");
  assert.equal(model.normalizeSessionRef("#/p/w1%3Ap1"), "#/p/w1%3Ap1");
  assert.equal(model.normalizeSessionRef("#/h/hist-1"), "#/h/hist-1");
  assert.equal(model.normalizeSessionRef(""), "");
});

test("cross-session openSession normalizes legacy #/e/ ref to #/x/ and renders total_capped boundary", async () => {
  const followed = [];
  const nodes = new Map();
  let createSeq = 0;
  const makeNode = (id = "") => ({
    id, hidden: false, value: "", innerHTML: "", textContent: "", events: {}, classList: new Set(),
    addEventListener(name, cb) { this.events[name] = cb; },
    setAttribute() {}, insertAdjacentElement() {}, insertAdjacentHTML() {}, querySelector() { return null; },
    append() {}, focus() {}, select() {}, contains() { return false; },
    show() { this.open = true; }, close() { this.open = false; },
    matches() { return false; },
  });
  const node = (selector) => {
    if (!nodes.has(selector)) nodes.set(selector, makeNode(selector));
    return nodes.get(selector);
  };
  const app = node("#app");
  app.classList.contains = app.classList.has.bind(app.classList);
  app.classList.remove = app.classList.delete.bind(app.classList);
  const selectors = new Set([
    ...nodes.keys(), "#transcript-view", "#v-duomu", "#super-search", "#v-ext", "#v-ext > .d-head", "#x-thread",
  ]);
  let reader;
  vm.runInNewContext(await readFile(path.join(root, "web/app-transcript-reader.js"), "utf8"), {
    navigator: {}, document: {
      documentElement: { style: { setProperty() {} } },
      createElement: (tag) => makeNode(`${tag}-${++createSeq}`),
      addEventListener() {},
    },
    HTMLElement: class {}, matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {}, innerWidth: 1280, setTimeout, clearTimeout, AbortController,
    duomuTranscriptSearchModel: model,
    duomuApp: { register(init) {
      const gen = init({
        $: (selector, scope) => scope ? node(`${scope.id || "s"}:${selector}`) : (selectors.has(selector) || selector.startsWith("#tr-") ? node(selector) : null),
        $$: () => [], esc: String, ico: () => "", tx: (_, fb, vars) => {
          let s = fb;
          if (vars) for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, String(v));
          return s;
        },
        composing: () => false, view: "collie", narrow: () => false,
        narrowMQ: { addEventListener() {} },
        store: { get: (_, fb) => fb },
        followHash: (hash) => followed.push(hash),
        async api(url) {
          if (url === "/api/search/sessions") {
            return {
              total: 1000,
              total_capped: true,
              has_more: true,
              next_cursor: "next-1",
              results: [{
                doc_id: "st:ext-1",
                source_type: "external",
                ext_id: "claude-ext-7",
                session_ref: "#/e/claude-ext-7",
                kind: "claude",
                title: "External Legacy Hit",
                role: "assistant",
                snippet: "legacy route hit",
                loc: { at: 42, part: 0 },
              }],
              sessions: [],
              coverage: { indexed_sessions: 10, matched_sessions: 4, offline_machines: 0 },
            };
          }
          return { items: [{ target: true, role: "assistant", text: "legacy route hit", loc: { at: 42, part: 0 } }] };
        },
      });
      reader = gen.next().value;
      gen.next();
    } },
  });

  reader.openCrossSessionSearch("legacy");
  await new Promise((r) => setTimeout(r, 25));
  assert.equal(node("duomu-tsearch:[data-ts-meta]").textContent, "1/1000+ 条");
  assert.match(node("duomu-tsearch:[data-ts-head]").innerHTML, /找到 1000\+ 条命中/);

  // Open the hit in reader, then click "打开该会话".
  node("duomu-tsearch:#duomu-ts-input").events.keydown({ key: "Enter", preventDefault() {} });
  await new Promise((r) => setTimeout(r, 15));
  await node("#tr-locate-btn").events.click();
  assert.deepEqual(followed, ["#/x/claude-ext-7"]);
});

test("buildExcerptCopyText formats user, assistant, and tool turns cleanly", () => {
  const toolCopy = model.buildExcerptCopyText(
    { role: "tool", turn: 5, tool_name: "Bash", tool_input: "go test ./...", tool_output: "PASS" },
    { title: "webhook fix" },
  );
  assert.equal(toolCopy, "[webhook fix · #5 · Tool: Bash]\n$ go test ./...\nPASS");

  const assistantCopy = model.buildExcerptCopyText(
    { role: "assistant", turn: 6, text: "已修复并发锁问题。" },
    { title: "stock lock", engineLabel: "Antigravity" },
  );
  assert.equal(assistantCopy, "[stock lock · #6 · Antigravity]\n已修复并发锁问题。");
});

test("search modules use Duomu branding and contain no legacy brand literals", async () => {
  const legacyRe = new RegExp("\\b" + "col" + "lie\\b", "i");
  for (const rel of ["web/i18n-search.js", "web/app-transcript-reader.js", "web/transcript-search-model.js"]) {
    const src = await readFile(path.join(root, rel), "utf8");
    assert.ok(!legacyRe.test(src), `${rel} must not contain legacy brand or route literals`);
  }
  const i18nSrc = await readFile(path.join(root, "web/i18n-search.js"), "utf8");
  assert.ok(i18nSrc.includes("tsearch.openTitle"));
  assert.ok(i18nSrc.includes("tsearch.copyFallback"));
  assert.ok(i18nSrc.includes("tsearch.contextStale"));
});
