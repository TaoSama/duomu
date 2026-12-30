// Regression tests for the frozen report-source attribution and its
// generation-safe navigation:
// - title and metadata markup / i18n / escaping in the shared module
// - exact pane-id or exact name+created_at history resolution only;
//   same-name rebuilds and timestamp drift must never cross-link
// - the topics event row renders the same source line without new controls
// - the main chat renderer emits the strict anchor (pane/history/div),
//   including the receipt-wrapper path, while legacy events are unchanged
// node --test scripts/test/report-source.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (f) => readFileSync(new URL("../../web/" + f, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function i18nStub(lang = "zh") {
  const enDict = { "chat.reportSourcePrefix": "Source session: " };
  return {
    lang,
    t(key, vars, fallback) {
      let raw = lang === "en" ? (enDict[key] ?? fallback ?? key) : (fallback ?? key);
      return vars ? String(raw).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : raw;
    },
    isEn: () => lang === "en",
    getLang: () => lang,
  };
}

function assertTarget(actual, kind, id) {
  assert.ok(actual, "expected a resolved target");
  assert.equal(actual.kind, kind);
  assert.equal(actual.id, id);
}

function loadModule(lang = "zh") {
  const ctx = { window: {}, console, DuomuI18n: i18nStub(lang) };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("report-source.js"), ctx);
  return ctx.duomuReportSource;
}

const source = {
  title: "整理 v1.4 发布说明",
  agent: "Claude Code",
  machine: "macbook",
  worker: "release-notes",
  created_at: "2026-12-12T08:00:00.000Z",
  pane_id: "w6:p1@macbook",
};

test("renders the title separately from the prefix and metadata", () => {
  const html = loadModule().originHTML(source, esc);
  assert.match(html, /<span class="report-source-prefix"><span class="narrow-hide">来源会话：<\/span>/);
  assert.match(html, /<span class="report-source-title" title="整理 v1.4 发布说明">整理 v1.4 发布说明<\/span>/);
  assert.match(html, /<span class="report-source-meta" title="Claude Code · macbook"> · Claude Code · macbook<\/span>/);
});

test("omits the title and leading divider when title is missing or blank", () => {
  const R = loadModule();
  for (const fields of [{ title: "  ", agent: "Claude Code", machine: "macbook" }, { agent: "Claude Code", machine: "macbook" }]) {
    const html = R.originHTML(fields, esc);
    assert.match(html, /<span class="report-source-meta" title="Claude Code · macbook">Claude Code · macbook<\/span>/);
    assert.doesNotMatch(html, /report-source-title/);
  }
  assert.match(R.originHTML({ title: "T", agent: "  " }, esc), /title="T">T<\/span><\/span><\/span>$/);
  for (const empty of [null, {}, "nope"]) assert.equal(R.originHTML(empty, esc), "");
});

test("renders the English prefix with its space", () => {
  assert.match(loadModule("en").originHTML(source, esc), /<span class="report-source-prefix"><span class="narrow-hide">Source session: <\/span>/);
});

test("originHTML escapes hostile snapshot fields", () => {
  const R = loadModule("zh");
  const html = R.originHTML({
    title: '<img src=x onerror=alert(1)>', agent: "<b>Codex</b>", machine: 'dev"box&',
  }, esc);
  assert.match(html, /title="&lt;img src=x onerror=alert\(1\)&gt;"/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.match(html, /&lt;b&gt;Codex&lt;\/b&gt;/);
  assert.match(html, /dev&quot;box&amp;/);
  assert.doesNotMatch(html, /<img|<b>/);
});

test("originHTML retains the full source text and hover label for long titles", () => {
  const R = loadModule();
  for (const title of ["修复会话标题显示问题".repeat(4), "SessionTitle".repeat(4), "👩‍💻".repeat(13)]) {
    const html = R.originHTML({ ...source, title }, esc);
    assert.ok(html.includes(`<span class="report-source-title" title="${title}">${title}</span><span class="report-source-meta" title="Claude Code · macbook"> · Claude Code · macbook</span>`));
  }
});

test("resolve prefers an exact live pane id", () => {
  const R = loadModule();
  const deps = { findPane: (id) => (id === "w6:p1@macbook" ? { pane_id: id } : null), hist: [] };
  assertTarget(R.resolve(source, deps), "pane", "w6:p1@macbook");
  assert.equal(R.href(source, deps), "#/p/w6%3Ap1%40macbook");
});

test("a pane id that is not live falls through to an exact history generation", () => {
  const R = loadModule();
  const hist = [{ id: "h3", name: "release-notes", worker_created_at: source.created_at }];
  const deps = { findPane: () => null, hist };
  assertTarget(R.resolve(source, deps), "history", "h3");
  assert.equal(R.href(source, deps), "#/h/h3");
});

test("same worker name rebuilt with a different creation time never cross-links", () => {
  const R = loadModule();
  const rs = { ...source, pane_id: "" };
  // The old generation's ended record carries an older worker_created_at.
  const hist = [{ id: "h-old", name: "release-notes", worker_created_at: "2026-12-10T08:00:00.000Z" }];
  assert.equal(R.resolve(rs, { findPane: () => null, hist }), null);
  assert.equal(R.href(rs, { findPane: () => null, hist }), "");
  // A same-name row with a missing timestamp must not match either.
  assert.equal(R.resolve(rs, { findPane: () => null, hist: [{ id: "h-no-ts", name: "release-notes" }] }), null);
  // Name mismatch is not enough even when the timestamp agrees.
  assert.equal(R.resolve(rs, { findPane: () => null, hist: [{ id: "h-other", name: "other-worker", worker_created_at: source.created_at }] }), null);
});

test("timestamp match is exact string equality with no time fuzzy fallback", () => {
  const R = loadModule();
  const rs = { worker: "coupon-fix", created_at: "2026-12-12T08:00:00.000Z" };
  const near = [{ id: "h-near", name: "coupon-fix", worker_created_at: "2026-12-12T08:00:01.000Z" }];
  assert.equal(R.resolve(rs, { hist: near }), null);
  const exact = [{ id: "h-exact", name: "coupon-fix", worker_created_at: "2026-12-12T08:00:00.000Z" }];
  assertTarget(R.resolve(rs, { hist: exact }), "history", "h-exact");
});

test("topics event rows show the source line for report_source and nothing new for legacy rows", () => {
  const ctx = { window: {}, console, DuomuI18n: i18nStub("zh") };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("report-source.js"), ctx);
  vm.runInContext(readWeb("topics.js"), ctx);
  const topicEntriesHTML = ctx.window.duomuTopics.topicEntriesHTML;
  const opts = { esc, hhmm: () => "10:00" };

  const rsHTML = topicEntriesHTML([
    { id: "e64", role: "event", tone: "done", at: "2026-12-12T08:01:00Z", text: "coupon-fix 回报：已修复。", report_source: {
      title: "修复优惠券作用域空值报错", agent: "Codex", machine: "devbox", worker: "coupon-fix", created_at: "2026-12-12T08:00:00.000Z",
    } },
  ], opts);
  assert.match(rsHTML, /<div class="event has-source" data-id="e64">/);
  assert.match(rsHTML, /<span class="report-source-body">coupon-fix 回报：已修复。<span class="report-source">.*<span class="report-source-title" title="修复优惠券作用域空值报错">修复优惠券作用域空值报错<\/span><span class="report-source-meta" title="Codex · devbox"> · Codex · devbox<\/span>/);
  // No button/anchor is added inside topics.
  assert.doesNotMatch(rsHTML, /<a |<button/);

  const oldHTML = topicEntriesHTML([
    { id: "e-old", role: "event", tone: "done", at: "2026-12-12T08:02:00Z", text: "旧回报正文" },
  ], opts);
  assert.equal(oldHTML, '<div class="event" data-id="e-old"><span class="dot done"></span><span class="when">10:00</span><span>旧回报正文</span></div>');
});

// ── main chat renderer ──────────────────────────────────────────────────────

function createRenderHarness({ entries = [], agents = [], hist = [], receipts = {}, paneOf = null } = {}) {
  const dict = {
    "chat.viewSource": ["查看原会话", "View session"],
    "chat.viewSourceArrow": [" · 查看原会话 →", " · View session →"],
  };
  const i18n = {
    t(key, vars, fallback) {
      const pair = dict[key];
      const raw = pair ? pair[0] : (fallback ?? key);
      return vars ? String(raw).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : raw;
    },
    isEn: () => false,
    getLang: () => "zh",
  };

  const thread = {
    classList: { toggle() {}, add() {}, remove() {} },
    parentElement: { scrollHeight: 500, clientHeight: 500, scrollTop: 0, addEventListener() {} },
    querySelectorAll: () => [],
    querySelector: () => null,
    _html: "",
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = String(v); },
  };
  const node = (extra = {}) => ({
    hidden: false, textContent: "", innerHTML: "", className: "", title: "", disabled: false,
    classList: { toggle() {}, add() {}, remove() {} },
    addEventListener() {}, querySelectorAll: () => [], querySelector: () => null, ...extra,
  });
  const nodes = {
    "#super-thread": thread,
    "#super-working": node({ hidden: true }),
    "#router-kind": node(),
    '[data-router-picker="switch"]': node(),
    "#router-where": node(),
    "#router-status": node(),
    "#router-queue": node(),
    "#router-ctx": node(),
    "#receipt-banner": node({ hidden: true }),
    "#crew": node({ scrollWidth: 0, clientWidth: 0 }),
  };

  const shared = {
    ...withMainChatStubs(),
    $: (sel) => nodes[sel] || null,
    $$: () => [],
    esc,
    store: { get: (_, d) => d, set() {} },
    touchMQ: { addEventListener() {} },
    isMobileDevice: () => false,
    view: "collie",
    ROUTER: "collie",
    sup: { router: { status: "idle", kind: "codex" }, workers: [], entries: [], offline_receipts: [] },
    state: { agents, shells: [], machines: [] },
    hist,
    find: (id) => agents.find((a) => a.pane_id === id) || null,
    superAsks: new Map(),
    loadSuperAsk() {},
    approvalMarkHTML: () => "",
    superRead: { unread: 0, read: {}, waterline: () => ({ firstUnread: "", unread: 0 }) },
    flashEntry: { until: 0, id: "" },
    AT_BOTTOM_PX: 40,
    KIND_LABEL: { claude: "claude", codex: "codex" },
    STATUS_LABEL: { idle: "空闲", working: "工作中", done: "已完成" },
    isLocalRouter: (a) => !!a.is_router && !a.hub,
    tilde: (p) => String(p || ""),
    title: (a) => a.name || "",
    holdChatQuoteRender: () => false,
    leaveHistory() {},
    captureDuomuAnchor: () => null,
    applyDuomuAnchor() {},
    machineName: () => "",
    quietRouterBackground: () => false,
    duomuDot: () => "idle",
    duomuStatus: () => "空闲",
    routerQueueSummary: () => "",
    ctxHTML: () => "",
    renderRouterModel() {},
    renderTarget() {},
    renderResourceAlerts() {},
    discardCoveredDraw() {},
    renderTaskPanel() {},
    crewStripHTML: () => "",
    chatEntries: () => entries,
    drawn: { allEntries: [] },
    renderPendingBar() {},
    historyPagingHTML: (h) => h,
    replaceThreadPreservingOptWrite(box, h) { box.innerHTML = h; },
    markProgrammaticScroll() {},
    updateSuperJump() {},
    renderRun() {},
    paintTopics() {},
    canLoadOlder: () => false,
    chatSelectionActive: () => false,
    narrow: () => false,
    replaceHash() {},
    route() {},
    // Event-path stubs beyond the crew harness.
    refreshReceiptDetail() {},
    activePending: () => [],
    dismissedLocal: new Set(),
    answersPending: () => false,
    leaderCardHTML: () => "",
    chatWorkerLinks: () => [],
    workerChatter: () => false,
    talkKey: (e) => e.id || e._k || "",
    sepTime: () => "",
    activePinned: () => [],
    paneOf: paneOf || (() => null),
    workerHist: () => null,
    receiptHTML: (e) => receipts[e.id] || "",
    hhmm: () => "10:00",
    quoteLine: () => "",
    loadOlder() {},
    loadNewer() {},
    prefetchOlder() {},
  };

  const ctx = {
    window: null, globalThis: null,
    document: { fonts: null, hidden: false, addEventListener() {}, documentElement: { dataset: {} } },
    navigator: {},
    location: { hash: "#/duomu" },
    Notification: { permission: "denied" },
    setInterval: () => 0, clearInterval() {}, setTimeout: () => 0, clearTimeout() {},
    performance: { now: () => 0 },
    addEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    DuomuI18n: i18n,
    duomuDeliveryReceipts: { banner: () => "" },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, encodeURIComponent, console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("report-source.js"), ctx);
  vm.runInContext(readWeb("threads.js"), ctx);
  vm.runInContext(readWeb("app-main-chat-render.js"), ctx, { filename: "app-main-chat-render.js" });
  shared.renderSuper();
  return { html: thread.innerHTML, shared };
}

const reportEvent = (over = {}) => ({
  id: "e-rs", role: "event", tone: "done", ref: "release-notes",
  at: "2026-12-12T08:06:00.000Z", text: "release-notes 回报：CHANGELOG 已更新。",
  report_source: { ...source }, ...over,
});

test("main renderer links report rows to the exact live pane and prints the source line", () => {
  const { html } = createRenderHarness({
    entries: [reportEvent()],
    agents: [{ pane_id: "w6:p1@macbook", name: "release-notes", kind: "claude", status: "done" }],
  });
  assert.match(html, /<a href="#\/p\/w6%3Ap1%40macbook" title="查看原会话" class="event  has-source" data-id="e-rs">/);
  assert.match(html, /<span class="report-source-title" title="整理 v1\.4 发布说明">整理 v1\.4 发布说明<\/span><span class="report-source-meta" title="Claude Code · macbook"> · Claude Code · macbook<\/span>/);
  assert.match(html, / · 查看原会话 →/);
});

test("main renderer links to the exact history generation when the pane is gone", () => {
  const rs = { ...source, pane_id: "" };
  const { html } = createRenderHarness({
    entries: [reportEvent({ report_source: rs })],
    hist: [{ id: "h3", name: "release-notes", worker_created_at: source.created_at }],
  });
  assert.match(html, /<a href="#\/h\/h3" title="查看原会话" class="event  has-source" data-id="e-rs">/);
});

test("main renderer falls back to a non-link div when identity does not resolve", () => {
  const rs = { ...source, pane_id: "w6:p1@macbook", created_at: "2026-12-12T08:00:00.000Z" };
  // Live pane missing; history only has a different generation.
  const { html } = createRenderHarness({
    entries: [reportEvent({ report_source: rs })],
    hist: [{ id: "h-old", name: "release-notes", worker_created_at: "2026-12-10T08:00:00.000Z" }],
  });
  assert.match(html, /<div class="event  has-source" data-id="e-rs">/);
  assert.doesNotMatch(html, /href="#\/p\//);
  assert.doesNotMatch(html, /href="#\/h\//);
  assert.match(html, /class="report-source"/);
});

test("main renderer escapes hostile source fields", () => {
  const rs = { title: '<script>x</script>', agent: "C&b", machine: "m", worker: "w", created_at: "t" };
  const { html } = createRenderHarness({ entries: [reportEvent({ report_source: rs })] });
  assert.match(html, /&lt;script&gt;x&lt;\/script&gt;/);
  assert.match(html, /C&amp;b/);
  assert.doesNotMatch(html, /<script>x<\/script>/);
});

test("receipt-wrapped report rows keep the source line inside the event link", () => {
  const { html } = createRenderHarness({
    entries: [reportEvent()],
    agents: [{ pane_id: "w6:p1@macbook", name: "release-notes", kind: "claude", status: "done" }],
    receipts: { "e-rs": '<span class="delivery-receipt">delivered</span>' },
  });
  assert.match(html, /<div class="event has-receipt" data-id="e-rs">/);
  assert.match(html, /<a href="#\/p\/w6%3Ap1%40macbook"[^>]*class="event-link">/);
  assert.match(html, /<span class="report-source"><span class="report-source-prefix"><span class="narrow-hide">来源会话：/);
  // The receipt stays a sibling after the anchor text, as before.
  assert.ok(html.indexOf("report-source") < html.indexOf("delivery-receipt"));
});

test("legacy events without report_source keep the old structure and never get the source line", () => {
  const legacy = {
    id: "e-old", role: "event", tone: "done", ref: "coupon-fix",
    at: "2026-12-12T08:06:00.000Z", text: "coupon-fix 回报：已修复。",
  };
  const { html } = createRenderHarness({
    entries: [legacy],
    agents: [{ pane_id: "w5:p1", name: "coupon-fix", kind: "codex", status: "done" }],
    paneOf: (name) => (name === "coupon-fix" ? "w5:p1" : null),
  });
  assert.doesNotMatch(html, /report-source/);
  assert.match(html, /<span>coupon-fix 回报：已修复。<\/span>/);
  // Legacy pane ownership still resolves through the old paneOf path.
  assert.match(html, /<a href="#\/p\/w5%3Ap1"/);
});
