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

async function sessionSearchFixture(overrides) {
  let search;
  vm.runInNewContext(await readFile(path.join(root, "web/app-session-search.js"), "utf8"), {
    duomuTranscriptSearchModel: model,
    duomuApp: { register(init) {
      const module = init({ $: () => null, tx: (_, fallback) => fallback, ...overrides });
      search = module.next().value;
      module.next();
    } },
  });
  return search;
}

test("current history search resolves a lifecycle-only session via the history accessor", async () => {
  const calls = [];
  const search = await sessionSearchFixture({
    extCur: "h:archived", hist: [],
    historyEntry: (id) => id === "archived" ? { kind: "codex", session: "archived-log" } : undefined,
    async api(url, { body }) {
      calls.push(url);
      assert.equal(body.query, "fixture");
      assert.deepEqual(Array.from(body.roles), ["tool"]);
      return { hits: [{ role: "tool", loc: { at: 1, part: 0 } }], total: 1 };
    },
  });
  const target = search.activeSessionTarget("ext");
  assert.equal(target.sessionRef, "#/h/archived");
  const results = await search.searchSessionHits("current", target, "fixture", { role: "tool" }, null, false, undefined, 40);
  assert.deepEqual(calls, ["/api/transcript/search?kind=codex&session=archived-log"]);
  assert.equal(results.hits[0].key, "#/h/archived:1:0");
});

test("normalizeSessionRef converts legacy #/e/ routes to #/x/ and leaves other routes intact", () => {
  assert.equal(model.normalizeSessionRef("#/e/claude-ext-7"), "#/x/claude-ext-7");
  assert.equal(model.normalizeSessionRef("#/x/claude-ext-7"), "#/x/claude-ext-7");
  assert.equal(model.normalizeSessionRef("#/p/w1%3Ap1"), "#/p/w1%3Ap1");
  assert.equal(model.normalizeSessionRef("#/h/hist-1"), "#/h/hist-1");
  assert.equal(model.normalizeSessionRef(""), "");
});

test("empty cross-session query keeps filters and pagination together", async () => {
  const search = await sessionSearchFixture({
    async api(url, { body }) {
      assert.equal(url, "/api/search/sessions");
      assert.equal(body.browse, true);
      assert.equal(body.query, "");
      assert.equal(body.since, "today");
      assert.equal(body.engine, "codex");
      assert.equal(body.role, "tool");
      assert.equal(body.cursor, "first");
      return { total: 1000, total_capped: true, has_more: false, results: [{ doc_id: "second" }] };
    },
  });
  const results = await search.searchSessionHits("all", null, "", {
    since: "today", engine: "codex", role: "tool",
  }, { cursor: "first" }, false, undefined, 40);
  assert.equal(results.total, 1000);
  assert.equal(results.totalCapped, true);
  assert.equal(results.hasMore, false);
  assert.equal(results.hits[0].key, "second");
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
