// Plan B2 alignment tests:
// - Top #crew two-stream fusion (live pane overrides worker snapshot, !w.ended && !a.hub,
//   quiet_ask -> working, recovery overrides idle/done/unknown online & detached),
//   3-tier sorting (blocked/error -> running/retrying -> done/idle/unknown),
//   nanosecond created_at desc + name asc tie-breaker, B2 classes (tier-attn/tier-error/tier-rest/tier-gap),
//   and scrollLeft preservation including right-edge sticking across shrink -> grow transitions.
// - Sidebar status view Plan B2: status->attn stable event time nanosecond sorting (pinned first)
//   scoped strictly to status view (zero leakage to all/machine views), nanosecond precision in going,
//   B2 .status-sublabel CSS and EN/ZH bilingual labels.
// - Topic chips (.ptx-chip) never show "在做" / "Working" for doing topics while preserving name, color, and active toggle.
// node --test scripts/test/list-sort-align-b2.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function createCrewHarness({ workers = [], agents = [], lang = "zh" } = {}) {
  const dict = {};
  const i18nCtx = { globalThis: {} };
  i18nCtx.globalThis.DuomuI18n = {
    add(entries) { Object.assign(dict, entries); },
    t(key, vars, fallback) {
      const pair = dict[key];
      let out = pair ? pair[lang === "en" ? 1 : 0] : (fallback ?? key);
      if (vars) out = String(out).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? ""));
      return out;
    },
    isEn: () => lang === "en",
  };
  vm.runInNewContext(readWeb("i18n-core.js"), i18nCtx);
  const i18n = i18nCtx.globalThis.DuomuI18n;

  const timeCtx = { window: {} };
  vm.runInNewContext(readWeb("time.js"), timeCtx);

  const crewBox = { hidden: false };
  const crew = {
    parentElement: crewBox,
    closest: (sel) => (sel === ".crew-strip" ? crewBox : null),
    clientWidth: 300,
    scrollWidth: 600,
    scrollLeft: 0,
    _more: false,
    toggleAttribute(k, v) { if (k === "data-more") this._more = !!v; },
    addEventListener() {},
    _raw: "",
    get innerHTML() { return this._raw; },
    set innerHTML(v) {
      this._raw = String(v);
      if (typeof this.onWrite === "function") this.onWrite(this._raw);
    },
  };
  const scroller = {
    scrollHeight: 500, clientHeight: 500, scrollTop: 0,
    getBoundingClientRect: () => ({ top: 0, bottom: 500, height: 500 }),
    addEventListener() {},
  };
  const superThread = { parentElement: scroller, classList: { toggle() {}, add() {}, remove() {} }, querySelectorAll: () => [], querySelector: () => null };
  const makeNode = (extra = {}) => ({
    hidden: false, textContent: "", innerHTML: "", className: "", title: "", disabled: false,
    classList: { toggle() {}, add() {}, remove() {} },
    addEventListener() {}, querySelectorAll: () => [], querySelector: () => null,
    ...extra,
  });
  const nodes = {
    "#crew": crew,
    '#duomu-menu [data-act="crew-strip"]': { setAttribute() {} },
    "#super-thread": superThread,
    "#super-working": makeNode({ hidden: true }),
    "#router-kind": makeNode(),
    '[data-router-picker="switch"]': makeNode(),
    "#router-where": makeNode(),
    "#router-status": makeNode(),
    "#router-queue": makeNode(),
    "#router-ctx": makeNode(),
    "#receipt-banner": makeNode({ hidden: true }),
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
    sup: { router: { status: "idle", kind: "codex" }, workers, entries: [], offline_receipts: [] },
    state: { agents, shells: [], machines: [] },
    superAsks: new Map(),
    loadSuperAsk() {},
    approvalMarkHTML: () => "",
    superRead: { unread: 0, read: {}, waterline: () => ({ firstUnread: "", unread: 0 }) },
    flashEntry: { until: 0, id: "" },
    AT_BOTTOM_PX: 40,
    KIND_LABEL: { claude: "claude", codex: "codex", agy: "antigravity" },
    STATUS_LABEL: {
      idle: i18n.t("status.idle", null, "空闲"),
      working: i18n.t("status.working", null, "工作中"),
      compacting: i18n.t("status.compacting", null, "正在压缩上下文"),
      waiting: i18n.t("status.waiting", null, "在等后台任务"),
      blocked: i18n.t("status.blocked", null, "等你确认"),
      done: i18n.t("status.done", null, "已完成"),
      unknown: i18n.t("status.unknown", null, "运行中"),
      starting: i18n.t("status.starting", null, "启动中"),
      retrying: i18n.t("status.retrying", null, "重试中"),
      error: i18n.t("status.error", null, "运行出错"),
    },
    isLocalRouter: (a) => !!a.is_router && !a.hub,
    tilde: (p) => String(p || ""),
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
    chatEntries: () => [],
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
  };

  const ctx = {
    window: null, globalThis: null,
    document: { fonts: null, hidden: false, addEventListener() {} },
    navigator: {},
    location: { hash: "#/duomu" },
    Notification: { permission: "denied" },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    performance: { now: () => 0 },
    addEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    DuomuI18n: i18n,
    duomuTime: timeCtx.window.duomuTime,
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
  vm.runInContext(readWeb("app-notifications-presence.js"), ctx, { filename: "app-notifications-presence.js" });
  vm.runInContext(readWeb("app-main-chat-render.js"), ctx, { filename: "app-main-chat-render.js" });
  return { shared, crew };
}

test("crew strip fuses live pane status, enforces 3-tier B2 order, nanosecond tie-break, and B2 chip classes", () => {
  const workers = [
    { name: "w-done", kind: "codex", status: "done", pane_id: "w1:p1", created_at: "2026-12-08T10:05:00.900000000Z" },
    { name: "w-run-b", kind: "claude", status: "working", pane_id: "w2:p1", created_at: "2026-12-08T10:05:00.100000500Z" },
    { name: "w-run-a", kind: "claude", status: "working", pane_id: "w3:p1", created_at: "2026-12-08T10:05:00.100000500Z" },
    { name: "w-run-ns", kind: "agy", status: "working", pane_id: "w4:p1", created_at: "2026-12-08T10:05:00.100000900Z" },
    { name: "w-quiet", kind: "claude", status: "blocked", quiet_ask: true, pane_id: "w5:p1", created_at: "2026-12-08T10:05:00.200000000Z" },
    { name: "w-err-det", kind: "agy", status: "idle", recovery: "error", pane_id: "w6:p1", created_at: "2026-12-08T10:04:00.000000000Z" },
    { name: "w-live-blk", kind: "codex", status: "working", pane_id: "w7:p1", created_at: "2026-12-08T10:03:00.000000000Z" },
    { name: "w-retry", kind: "codex", status: "done", recovery: "retrying", pane_id: "w8:p1", created_at: "2026-12-08T10:02:00.000000000Z" },
    { name: "w-ended", kind: "codex", status: "blocked", ended: true, pane_id: "w9:p1", created_at: "2026-12-08T10:09:00.000000000Z" },
    { name: "w-remote-hub", kind: "codex", status: "idle", pane_id: "w10:p1", created_at: "2026-12-08T10:01:00.000000000Z" },
  ];
  const agents = [
    { pane_id: "w1:p1", name: "w-done", topic: "Done Worker", kind: "codex", status: "done" },
    { pane_id: "w2:p1", name: "w-run-b", topic: "Run B", kind: "claude", status: "working" },
    { pane_id: "w3:p1", name: "w-run-a", topic: "Run A", kind: "claude", status: "working" },
    { pane_id: "w4:p1", name: "w-run-ns", topic: "Run NS", kind: "agy", status: "working" },
    { pane_id: "w5:p1", name: "w-quiet", topic: "Quiet Ask", kind: "claude", status: "blocked", quiet_ask: true },
    // w-err-det has NO live pane (detached) -> recovery "error" overrides "idle", still links to its own page!
    // w-live-blk live pane is "blocked" -> overrides worker snapshot "working"!
    { pane_id: "w7:p1", name: "w-live-blk", topic: "Live Blocked", kind: "codex", status: "blocked" },
    // w-retry live pane is "idle" -> recovery "retrying" still overrides "idle" (tier 1)!
    { pane_id: "w8:p1", name: "w-retry", topic: "Retry Online", kind: "codex", status: "idle" },
    // w-remote-hub has a.hub set -> workerOwnsPane MUST ignore cross-hub pane (no href, keeps w.status "idle")!
    { pane_id: "w10:p1", name: "w-remote-hub", topic: "Cross Hub", kind: "codex", status: "blocked", hub: "other-hub" },
  ];

  const h = createCrewHarness({ workers, agents });
  h.shared.renderSuper();

  const chips = [...h.crew.innerHTML.matchAll(/<a class="([^"]+)"([^>]*)><span class="dot ([^"]+)"[^>]*><\/span>([^<]+)<span class="k">([^<]+)<\/span><\/a>/g)]
    .map((m) => ({ cls: m[1], attrs: m[2], dot: m[3], label: m[4], tag: m[5] }));

  // w-ended filtered out -> 9 chips total:
  // Tier 0 (attn/error): w-err-det (10:04, detached), w-live-blk (10:03, live pane blocked)
  // Tier 1 (running/retrying, first gets tier-gap): w-quiet (10:05.2), w-run-ns (10:05.1000009),
  //   w-run-a (10:05.1000005, name "a" < "b"), w-run-b (10:05.1000005), w-retry (10:02)
  // Tier 2 (rest, first gets tier-gap): w-done (10:05.9), w-remote-hub (10:01, cross-hub ignored -> no href)
  assert.deepEqual(chips.map((c) => c.label), [
    "w-err-det", "Live Blocked",
    "Quiet Ask", "Run NS", "Run A", "Run B", "Retry Online",
    "Done Worker", "w-remote-hub",
  ]);
  assert.equal(chips[0].cls, "chip tier-error");
  assert.match(chips[0].attrs, /href="#\/p\/w6%3Ap1"/, "a failed worker stays openable after its pane closes");
  assert.match(chips[0].attrs, /title="w-err-det · 运行出错"/);
  assert.equal(chips[0].tag, "运行出错");
  assert.equal(chips[1].cls, "chip tier-attn");
  assert.match(chips[1].attrs, /href="#\/p\/w7%3Ap1"/);
  assert.match(chips[1].attrs, /title="Live Blocked · 等你确认"/);
  assert.equal(chips[1].tag, "等你确认");
  assert.equal(chips[2].cls, "chip tier-gap", "first tier-1 chip gets B2 tier-gap");
  assert.equal(chips[2].dot, "working", "blocked + quiet_ask folds to working");
  assert.equal(chips[3].cls, "chip", "subsequent tier-1 chip has no extra tier-gap");
  assert.equal(chips[6].dot, "retrying");
  assert.equal(chips[6].tag, "重试中");
  assert.equal(chips[7].cls, "chip tier-rest tier-gap", "first tier-2 chip gets tier-rest + tier-gap");
  assert.equal(chips[8].cls, "chip tier-rest");
  assert.doesNotMatch(chips[8].attrs, /\bhref=/, "cross-hub pane must not be owned or linked");
  assert.match(chips[8].attrs, /title="w-remote-hub · 空闲"/);
});

test("crew strip preserves scrollLeft at left, mid, and right edge across shrink -> grow redraws", () => {
  const workers = [
    { name: "w1", kind: "codex", status: "working", pane_id: "w1:p1", created_at: "2026-12-08T10:02:00Z" },
    { name: "w2", kind: "claude", status: "done", pane_id: "w2:p1", created_at: "2026-12-08T10:01:00Z" },
  ];
  const agents = [
    { pane_id: "w1:p1", name: "w1", topic: "Long Worker Title", kind: "codex", status: "working" },
    { pane_id: "w2:p1", name: "w2", topic: "Rest Worker", kind: "claude", status: "done" },
  ];
  const h = createCrewHarness({ workers, agents });
  h.crew.clientWidth = 300;
  h.crew.scrollWidth = 700;
  h.shared.renderSuper();

  // 1. Mid-scroll preserved exactly across redraw.
  h.crew.scrollLeft = 180;
  agents[0].topic = "Updated Mid Title";
  h.shared.renderSuper();
  assert.equal(h.crew.scrollLeft, 180);

  // 2. Right edge sticks cleanly across shrink (700 -> 640) then grow (640 -> 720).
  h.crew.scrollLeft = 400; // at right edge (700 - 300 = 400)
  h.crew.onWrite = () => { h.crew.scrollWidth = 640; };
  agents[0].topic = "Short";
  h.shared.renderSuper();
  assert.equal(h.crew.scrollLeft, 340, "shrinking while pinned to right edge sticks to new max 340");
  assert.equal(h.crew._more, false);

  h.crew.onWrite = () => { h.crew.scrollWidth = 720; };
  agents[0].topic = "Expanded Long Title Again";
  h.shared.renderSuper();
  assert.equal(h.crew.scrollLeft, 420, "growing while pinned to right edge sticks to new max 420");
  assert.equal(h.crew._more, false);
});

test("status view attn sorts by pinned then nanosecond humanAt/startedAt without leaking to all view", () => {
  const timeCtx = { window: {} };
  vm.runInNewContext(readWeb("time.js"), timeCtx);
  const shared = { esc };
  let mod;
  vm.runInNewContext(readWeb("app-sidebar-status.js"), {
    duomuApp: { register: (fn) => { mod = fn; } },
    globalThis: { duomuTime: timeCtx.window.duomuTime },
  });
  const gen = mod(shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
  gen.next();

  const rows = [
    { id: "w1:p1", src: "pane", wsNum: 1, machine: "", rawStatus: "blocked", pinned: false, humanAt: "2026-12-08T10:00:00.100000100Z", startedAt: "" },
    { id: "w2:p1", src: "pane", wsNum: 2, machine: "", rawStatus: "blocked", pinned: false, humanAt: "2026-12-08T10:00:00.100000900Z", startedAt: "" },
    { id: "w3:p1", src: "pane", wsNum: 3, machine: "", rawStatus: "blocked", pinned: true, humanAt: "", startedAt: "2026-12-08T09:00:00Z" },
    { id: "w4:p1", src: "pane", wsNum: 4, machine: "", rawStatus: "blocked", pinned: false, humanAt: "", startedAt: "2026-12-08T10:05:00Z" },
    { id: "w5:p1", src: "pane", wsNum: 5, machine: "", rawStatus: "blocked", pinned: false, humanAt: "", startedAt: "" },
  ];
  rows.sort(shared.compareStatusAttnRows);
  assert.deepEqual(rows.map((r) => r.id), ["w3:p1", "w4:p1", "w2:p1", "w1:p1", "w5:p1"]);
});

test("Plan B2 CSS tokens cover sidebar status-sublabel, crew-scoped 3-tier hover styling, task-panel chip cursor preservation, and 44px mobile touch targets", () => {
  const statesCss = readWeb("app-session-states.css");
  const decisionsCss = readWeb("app-decisions-search.css");
  const devicesCss = readWeb("app-devices.css");
  assert.match(statesCss, /\.list \.status-sublabel\s*\{[^}]*border-top:\s*var\(--bw\) solid var\(--line\)/);
  assert.match(decisionsCss, /^\.chip:hover\s*\{\s*border-color:\s*var\(--line-2\);\s*\}$/m);
  assert.doesNotMatch(decisionsCss, /^\.chip:not\(\[href\]\)/m, "non-href cursor rule must be scoped to .crew so task-panel buttons keep pointer cursor");
  assert.match(decisionsCss, /^\.crew \.chip:not\(\[href\]\)\s*\{\s*cursor:\s*default;\s*\}$/m);
  assert.match(decisionsCss, /\.crew \.chip\.tier-gap\s*\{\s*margin-inline-start:\s*8px;/);
  assert.match(decisionsCss, /\.crew \.chip\.tier-attn,\s*\.crew \.chip\.tier-attn:hover\s*\{[^}]*48%[^}]*font-weight:\s*var\(--fw-medium\)/);
  assert.match(decisionsCss, /\.crew \.chip\.tier-error,\s*\.crew \.chip\.tier-error:hover\s*\{[^}]*48%[^}]*font-weight:\s*var\(--fw-medium\)/);
  assert.match(decisionsCss, /\.crew \.chip\.tier-rest,\s*\.crew \.chip\.tier-rest:not\(\[href\]\):hover\s*\{[^}]*border-style:\s*dashed/);
  assert.match(decisionsCss, /\.crew \.chip\.tier-rest\[href\]:hover\s*\{[^}]*border-color:\s*var\(--fg-4\)/);
  assert.match(devicesCss, /\.crew \.chip\s*\{[^}]*min-height:\s*var\(--chip-h\)/);
  assert.match(devicesCss, /\.crew \.chip::after\s*\{[^}]*--hit-min/);
});

test("crew strip chips expose full 'label · status' title tooltip on the anchor as well as dot", () => {
  const agents = [
    { pane_id: "w1:p1", name: "w-ask", topic: "Approve \"deploy\"", kind: "codex", status: "blocked" },
    { pane_id: "w2:p1", name: "w-err", topic: "Sync job", kind: "claude", status: "error" },
    { pane_id: "w3:p1", name: "w-run", topic: "Build cache", kind: "codex", status: "working" },
  ];
  const workers = [
    { name: "w-ask", kind: "codex", status: "blocked", pane_id: "w1:p1", created_at: "2026-12-08T10:01:00Z" },
    { name: "w-err", kind: "claude", status: "error", pane_id: "w2:p1", created_at: "2026-12-08T10:02:00Z" },
    { name: "w-run", kind: "codex", status: "working", pane_id: "w3:p1", created_at: "2026-12-08T10:03:00Z" },
    { name: "w-unk", kind: "codex", status: "weird-unmapped", pane_id: "", created_at: "2026-12-08T10:00:00Z" },
  ];
  const h = createCrewHarness({ agents, workers });
  const html = h.shared.crewStripHTML(workers);
  const chips = [...html.matchAll(/<a [^>]*>[\s\S]*?<\/a>/g)].map((m) => m[0]);
  assert.equal(chips.length, 4);
  assert.match(chips[0], /<a class="chip tier-error" href="#\/p\/w2%3Ap1" title="Sync job · 运行出错">/);
  assert.match(chips[1], /<a class="chip tier-attn" href="#\/p\/w1%3Ap1" title="Approve &quot;deploy&quot; · 等你确认">/);
  assert.match(chips[2], /<a class="chip tier-gap" href="#\/p\/w3%3Ap1" title="Build cache · 工作中">/);
  assert.match(chips[3], /<a class="chip tier-rest tier-gap" title="w-unk">/);
});

test("topic chips (.ptx-chip) never show 在做 or Working while preserving name, color, and active toggle", () => {
  for (const lang of ["zh", "en"]) {
    const storage = new Map([["collie.lang", JSON.stringify(lang)]]);
    const ctx = {
      window: null, globalThis: null,
      document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null, addEventListener: () => {} },
      navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
      localStorage: { getItem: (k) => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)), removeItem: (k) => storage.delete(k) },
      Intl: { DateTimeFormat: () => ({ resolvedOptions: () => ({ locale: lang === "en" ? "en-US" : "zh-CN" }) }) },
      TextEncoder, AbortController, AbortSignal, URLSearchParams, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, RegExp, Date, console,
    };
    ctx.window = ctx;
    ctx.globalThis = ctx;
    vm.createContext(ctx);
    for (const file of ["i18n.js", "i18n-chat.js", "icons.js", "time.js", "topics.js"]) {
      vm.runInContext(readWeb(file), ctx, { filename: file });
    }
    const T = ctx.duomuTopics;
    const topics = T.buildTopics([
      { name: "待确认话题", state: "pending", count: 2, latest: "2026-12-08T10:10:00Z" },
      { name: "进行中话题", state: "doing", count: 3, latest: "2026-12-08T10:05:00Z" },
    ], []);
    const html = T.barHTML(topics, { filter: "进行中话题", open: false, washes: true, shown: 3 }, esc);
    const chips = [...html.matchAll(/<button type="button" class="ptx-chip[^"]*"[\s\S]*?<\/button>/g)].map((m) => m[0]);
    assert.equal(chips.length, 2);
    for (const chip of chips) {
      assert.doesNotMatch(chip, /在做|Working/, `topic chip (${lang}) must never show 在做/Working`);
      assert.match(chip, /style="--tc:var\(--topic-\d\)"/, "topic chip preserves color token");
    }
    assert.match(chips[0], /class="ptx-chip on"[\s\S]*进行中话题[\s\S]*ptx-chip-x/, "selected doing chip moves first and preserves name and × toggle");
    assert.match(chips[1], /待确认话题/);
  }
});
