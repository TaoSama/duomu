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

test("formatCoverageSummary surfaces count_uncertain and degraded node counts", () => {
  const certain = model.formatCoverageSummary(
    { indexed_sessions: 5, matched_sessions: 2, offline_machines: 0, count_uncertain: false },
    4,
  );
  const uncertain = model.formatCoverageSummary(
    { indexed_sessions: 5, matched_sessions: 2, offline_machines: 0, count_uncertain: true },
    4,
  );
  assert.notEqual(uncertain, certain, "count_uncertain=true must visibly change the summary");
  assert.ok(uncertain.includes("~4"), `expected approximate total in summary, got: ${uncertain}`);
  assert.ok(uncertain.includes("计数可能含重复"), `expected uncertain note in summary, got: ${uncertain}`);

  const omitTotalUncertain = model.formatCoverageSummary(
    { indexed_sessions: 5, matched_sessions: 2, timed_out_machines: 1, failed_machines: 1, count_uncertain: true },
    4,
    undefined,
    { omitTotal: true },
  );
  assert.ok(omitTotalUncertain.includes("1 台超时未返回"));
  assert.ok(omitTotalUncertain.includes("1 台查询失败"));
  assert.ok(omitTotalUncertain.includes("计数可能含重复"));
});

test("searchSessionHits marks has_more=false with non-empty next_cursor as retryable", async () => {
  const search = await sessionSearchFixture({
    async api(url, { body }) {
      assert.equal(url, "/api/search/sessions");
      if (!body.cursor) {
        return {
          total: 1,
          has_more: false,
          next_cursor: "k:recover-b",
          results: [{ doc_id: "doc-a" }],
          coverage: { indexed_sessions: 2, matched_sessions: 1, timed_out_machines: 1 },
        };
      }
      assert.equal(body.cursor, "k:recover-b");
      return {
        total: 2,
        has_more: false,
        next_cursor: "",
        results: [{ doc_id: "doc-b" }],
        coverage: { indexed_sessions: 2, matched_sessions: 2, timed_out_machines: 0 },
      };
    },
  });
  const p1 = await search.searchSessionHits("all", null, "needle", { since: "all", engine: "", role: "" }, null, false, undefined, 40);
  assert.equal(p1.hasMore, false);
  assert.equal(p1.retryable, true);
  assert.equal(p1.cursor, "k:recover-b");

  const p2 = await search.searchSessionHits("all", null, "needle", { since: "all", engine: "", role: "" }, p1, false, undefined, 40);
  assert.equal(p2.hasMore, false);
  assert.equal(p2.retryable, false);
  assert.equal(p2.cursor, "");
  assert.equal(p2.hits[0].key, "doc-b");
});

test("global search dialog exposes retry continuation when has_more=false with recovery cursor (partial & 0-hit)", async () => {
  class FakeEl {
    constructor(tag = "div") {
      this.tagName = tag.toUpperCase();
      this.id = "";
      this.className = "";
      this.dataset = {};
      this.attrs = {};
      this.hidden = false;
      this.disabled = false;
      this.open = false;
      this.value = "";
      this.placeholder = "";
      this.textContent = "";
      this.children = [];
      this.listeners = {};
      this.selectedOptions = [];
      this._innerHTML = "";
      this.classList = {
        _set: new Set(),
        add: (...c) => c.forEach((x) => this.classList._set.add(x)),
        remove: (...c) => c.forEach((x) => this.classList._set.delete(x)),
        toggle: (x, on) => (on ? this.classList._set.add(x) : this.classList._set.delete(x)),
        contains: (x) => this.classList._set.has(x),
      };
    }
    set innerHTML(v) { this._innerHTML = String(v); }
    get innerHTML() { return this._innerHTML; }
    setAttribute(k, v) { this.attrs[k] = String(v); }
    getAttribute(k) { return this.attrs[k] ?? null; }
    removeAttribute(k) { delete this.attrs[k]; }
    hasAttribute(k) { return k in this.attrs; }
    addEventListener(ev, fn) { (this.listeners[ev] ||= []).push(fn); }
    dispatch(ev, e = {}) { for (const fn of this.listeners[ev] || []) fn(e); }
    append(...els) { this.children.push(...els); }
    replaceChildren(...els) { this.children = [...els]; }
    insertBefore(el) { this.children.unshift(el); return el; }
    querySelector() { return null; }
    querySelectorAll() { return []; }
    focus() {}
    select() {}
    showModal() { this.open = true; }
    close() { this.open = false; }
    contains(el) { return el === this || this.children.includes(el); }
    closest() { return null; }
    getClientRects() { return [1]; }
  }

  const els = new Map();
  const make = (id, tag = "div") => {
    const el = new FakeEl(tag);
    el.id = id;
    els.set("#" + id, el);
    return el;
  };
  const appEl = make("app");
  const sideInput = make("side-search-input", "input");
  const sideBtn = make("side-search-fulltext", "button");
  const sideTipStrong = new FakeEl("strong");
  els.set("#side-search-fulltext-tip strong", sideTipStrong);
  const sideTipSub = new FakeEl("span");
  els.set("#side-search-fulltext-tip .tip-sub", sideTipSub);
  const sideGroups = make("side-groups");
  const mainBtn = make("super-search-btn", "button");
  const detailHead = new FakeEl("div");
  els.set("#detail > .d-head", detailHead);
  const extHead = new FakeEl("div");
  els.set("#v-ext > .d-head", extHead);
  const previewEl = make("search-preview");

  const inputEl = make("super-search-input", "input");
  const listEl = make("super-search-list");
  const metaEl = make("super-search-meta", "span");
  const clearEl = make("super-search-clear", "button");
  const emptyEl = new FakeEl("div");
  els.set(".search-empty", emptyEl);
  const coverageEl = new FakeEl("div");
  els.set(".search-coverage", coverageEl);
  const moreEl = new FakeEl("button");
  els.set("[data-search-more]", moreEl);
  const filtersEl = new FakeEl("div");
  els.set(".search-filters", filtersEl);
  const crossFiltersEl = new FakeEl("div");
  els.set(".ts-cross-filters", crossFiltersEl);
  const sessionSelEl = new FakeEl("select");
  els.set("[data-search-filter=session]", sessionSelEl);
  const caseBtnEl = new FakeEl("button");
  els.set("[data-search-case]", caseBtnEl);
  const noticeEl = new FakeEl("div");
  const noticeTextEl = new FakeEl("span");
  noticeEl.querySelector = (sel) => (sel === "[data-search-notice-text]" ? noticeTextEl : null);
  els.set("[data-search-notice]", noticeEl);

  let dialogEl;
  const ctx = {
    navigator: { platform: "Linux" },
    location: { hash: "#/collie" },
    Option: class { constructor(text, value) { this.textContent = text; this.value = value; } },
    addEventListener() {},
    setTimeout,
    clearTimeout,
    AbortController,
    document: {
      activeElement: null,
      body: { append(el) { dialogEl = el; } },
      createElement(tag) { return new FakeEl(tag); },
      addEventListener() {},
    },
    duomuTranscriptSearchModel: model,
    DuomuI18n: null,
    duomuApp: null,
  };
  ctx.globalThis = ctx;

  // Load real i18n strings.
  const dict = {};
  ctx.DuomuI18n = {
    add(entries) { Object.assign(dict, entries); },
    t(key, vars) {
      let s = (dict[key] && dict[key][0]) || key;
      if (vars) for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, String(v));
      return s;
    },
    onChange() {},
  };
  vm.runInNewContext(await readFile(path.join(root, "web/i18n-search.js"), "utf8"), ctx);

  // Wire real app-session-search.js alongside app-global-search.js!
  const apiCalls = [];
  let apiResponder;
  const published = {}; // what each script yields, visible to the ones after it
  ctx.duomuApp = {
    register(init) {
      const shared = {
        $(sel) { return els.get(sel) || null; },
        $$(sel) { return sel === "[data-search-scope]" || sel === "[data-search-role]" || sel === "[data-search-filter]" || sel === "[data-current-search]" ? [] : []; },
        esc: (s) => String(s ?? ""),
        ico: () => "",
        tx: (k, fb, vars) => {
          let s = (dict[k] && dict[k][0]) || fb;
          if (vars) for (const [kk, vv] of Object.entries(vars)) s = s.replaceAll(`{${kk}}`, String(vv));
          return s;
        },
        narrow: () => false,
        narrowMQ: { addEventListener() {} },
        enhance() {},
        syncPick() {},
        composing: () => false,
        searchTurnTime: () => "10:00",
        searchRoleLabel: (r) => r || "user",
        activeSessionTarget: () => null,
        closeTranscriptReader() {},
        openContextHit() {},
        async api(url, opts) {
          apiCalls.push({ url, body: opts?.body });
          return apiResponder(opts?.body);
        },
        __proto__: published,
      };
      const gen = init(shared);
      Object.defineProperties(published, Object.getOwnPropertyDescriptors(gen.next().value || {}));
      gen.next();
    },
  };
  for (const name of ["app-session-search.js", "app-search-instant.js", "app-global-search.js"]) {
    vm.runInNewContext(await readFile(path.join(root, "web", name), "utf8"), ctx);
  }

  // Case 1: Partial result (has_more=false, non-empty next_cursor, timed_out_machines=1).
  apiResponder = (body) => {
    if (!body.cursor) {
      return {
        total: 1,
        has_more: false,
        next_cursor: "k:recover-1",
        results: [{ doc_id: "doc-a", title: "Session A", role: "user", snippet: "needle from A", at: 1000 }],
        coverage: { indexed_sessions: 2, matched_sessions: 1, timed_out_machines: 1 },
      };
    }
    return {
      total: 2,
      has_more: false,
      next_cursor: "",
      results: [{ doc_id: "doc-b", title: "Session B", role: "user", snippet: "needle from B", at: 2000 }],
      coverage: { indexed_sessions: 2, matched_sessions: 2, timed_out_machines: 0 },
    };
  };

  sideInput.value = "needle";
  sideBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(apiCalls.length, 1);
  assert.equal(moreEl.hidden, false, "retry continuation button must be visible when has_more=false and recovery next_cursor is present");

  // Clicking the continuation button triggers the recovery API request with cursor!
  dialogEl.dispatch("click", { target: { closest: () => moreEl } });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(apiCalls.length, 2);
  assert.equal(apiCalls[1].body.cursor, "k:recover-1");
  assert.equal(moreEl.hidden, true, "continuation button must hide once recovery completes cleanly");
  assert.ok(listEl.innerHTML.includes("from A") && listEl.innerHTML.includes("from B"));

  // Case 2: 0-hit degraded page (has_more=false, non-empty next_cursor, timed_out_machines=1).
  apiCalls.length = 0;
  apiResponder = (body) => {
    if (!body.cursor) {
      return {
        total: 0,
        has_more: false,
        next_cursor: "k:recover-zero",
        results: [],
        coverage: { indexed_sessions: 1, matched_sessions: 0, timed_out_machines: 1 },
      };
    }
    return {
      total: 1,
      has_more: false,
      next_cursor: "",
      results: [{ doc_id: "doc-z", title: "Session Z", role: "user", snippet: "recovered zero hit", at: 3000 }],
      coverage: { indexed_sessions: 2, matched_sessions: 1, timed_out_machines: 0 },
    };
  };
  sideInput.value = "zero-hit-needle";
  sideBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(apiCalls.length, 1);
  assert.equal(moreEl.hidden, false, "0-hit degraded page with recovery cursor must still show retry button");

  dialogEl.dispatch("click", { target: { closest: () => moreEl } });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(apiCalls.length, 2);
  assert.equal(apiCalls[1].body.cursor, "k:recover-zero");
  assert.equal(moreEl.hidden, true);
  assert.ok(listEl.innerHTML.includes("recovered zero hit"));

  // Case 3 (R3 P2): Simultaneous timed_out_machines=1 AND count_uncertain=true must NOT display
  // misleading lower-bound "N+" in #super-search-meta; it must use approximate "~N" while keeping
  // both timeout and count-uncertain notes in coverage summary.
  apiCalls.length = 0;
  apiResponder = () => ({
    total: 1,
    has_more: false,
    next_cursor: "k:recover-uncertain",
    results: [{ doc_id: "doc-u", title: "Session U", role: "user", snippet: "uncertain timed out hit", at: 4000 }],
    coverage: { indexed_sessions: 2, matched_sessions: 1, timed_out_machines: 1, count_uncertain: true },
  });
  sideInput.value = "uncertain-timeout";
  sideBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(metaEl.textContent, "1/~1 条");
  assert.ok(!metaEl.textContent.includes("+"), `heading must not use lower-bound "+" when count_uncertain=true: ${metaEl.textContent}`);
  assert.match(coverageEl.textContent, /1 台超时未返回/);
  assert.match(coverageEl.textContent, /计数可能含重复/);

  // Case 4 (R3 P1 + R4 P2): Expired recovery state (HTTP 409 with code="search_cursor_expired")
  // must show the dedicated cursor-expired notice (not "会话记录已更新") and hide append button.
  apiResponder = () => {
    const err = new Error("conflict");
    err.status = 409;
    err.code = "search_cursor_expired";
    throw err;
  };
  dialogEl.dispatch("click", { target: { closest: () => moreEl } });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(noticeEl.hidden, false, "HTTP 409 on expired recovery cursor must show stale refresh notice");
  assert.equal(moreEl.hidden, true, "HTTP 409 on expired recovery cursor must disable continuation button");
  assert.equal(noticeTextEl.dataset.i18n, "search.cursorExpired", "409 search_cursor_expired must use cursor-expired i18n key");
  assert.match(noticeTextEl.textContent, /过期/, `expected ZH cursor-expired copy, got: ${noticeTextEl.textContent}`);
  assert.ok(dict["search.cursorExpired"] && /expired/i.test(dict["search.cursorExpired"][1]), "expected EN cursor-expired copy");

  // Case 5 (R4 P2): A 409 without search_cursor_expired (generation conflict) must preserve "search.stale".
  apiResponder = () => {
    const err = new Error("conflict");
    err.status = 409;
    throw err;
  };
  sideInput.value = "gen-conflict";
  sideBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(noticeEl.hidden, false);
  assert.equal(noticeTextEl.dataset.i18n, "search.stale", "409 generation conflict must preserve search.stale i18n key");
  assert.equal(noticeTextEl.textContent, "会话记录已更新");

  // Also verify formatCoverageSummary directly when totalCapped/timed_out_machines + count_uncertain coexist.
  const combinedHead = model.formatCoverageSummary(
    { indexed_sessions: 4, matched_sessions: 1, timed_out_machines: 1, count_uncertain: true },
    1,
    undefined,
    { totalCapped: true },
  );
  assert.match(combinedHead, /找到 ~1 条命中/);
  assert.ok(!combinedHead.includes("1+"), `formatCoverageSummary must not emit 1+ when count_uncertain=true: ${combinedHead}`);
  assert.match(combinedHead, /1 台超时未返回/);
  assert.match(combinedHead, /计数可能含重复/);
});
