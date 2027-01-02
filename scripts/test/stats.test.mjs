import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const ctx = { window: {} };
vm.runInNewContext(readFileSync(new URL("../../web/stats.js", import.meta.url), "utf8"), ctx);
const stats = ctx.window.duomuStats;

function sampleToday(overrides = {}) {
  const todayHours = Array.from({ length: 24 }, (_, h) => (h <= 14 ? (h + 1) * 2_000_000 : 0));
  const usualHours = Array.from({ length: 24 }, (_, h) => (h + 1) * 1_800_000);
  return {
    now: 1796720000,
    now_hour: 14.5,
    today_hours: todayHours,
    pace: {
      today: 240_000_000,
      usual_by_now: 216_000_000,
      usual_day: 360_000_000,
      projected: 384_000_000,
      ahead_pct: 11,
      has_baseline: true,
      baseline_days: 7,
      can_compare: true,
      partial_coverage: false,
      online_machines: 2,
      total_machines: 2,
      usual_hours: usualHours,
      ...overrides.pace,
    },
    per_minute: 192_000,
    cache_hit: 92.4,
    requests: 218,
    in_tok: 14_000_000,
    out_tok: 8_000_000,
    cache_read: 205_000_000,
    cache_write: 13_000_000,
    ...overrides,
  };
}

function sampleSummary(overrides = {}) {
  const r1 = {
    total: 180_000_000,
    projects: [
      { key: "app-alpha", name: "app-alpha", place: "dev", total: 140_000_000, in_tok: 10_000_000, out_tok: 6_000_000, cache_read: 116_000_000, cache_write: 8_000_000, req: 120 },
      { key: "xss", name: "script<xss>", place: "other", total: 40_000_000, in_tok: 3_000_000, out_tok: 2_000_000, cache_read: 33_000_000, cache_write: 2_000_000, req: 40 },
    ],
    models: [
      { model: "claude-opus-4-6", total: 120_000_000, in_tok: 8_000_000, out_tok: 4_000_000, cache_read: 102_000_000, cache_write: 6_000_000, req: 90 },
      { model: "gpt-5.3-codex", total: 60_000_000, in_tok: 4_000_000, out_tok: 3_000_000, cache_read: 50_000_000, cache_write: 3_000_000, req: 70 },
    ],
    agents: { claude: 120_000_000, codex: 60_000_000 },
    machines: { "": 180_000_000 },
  };
  return {
    now: 1796720000,
    now_hour: 14.5,
    today_total: 240_000_000,
    total_7d: 1_250_000_000,
    total_30d: 4_120_000_000,
    top_models: ["claude-opus-4-6", "gpt-5.3-codex"],
    heatmap_7d: [
      { date: "2026-12-02", total: 0, recorded: false, hours: Array(24).fill(0) },
      { date: "2026-12-08", total: 42_000_000, recorded: true, hours: Array.from({ length: 24 }, (_, h) => (h === 14 ? 42_000_000 : 0)) },
    ],
    ranges: { "1d": r1, "3d": r1, "7d": r1 },
    ...overrides,
  };
}

function sampleAttention(overrides = {}) {
  return {
    days: 7,
    collie_handled: 31,
    collie_dialogs: 19,
    silent_acks: 12,
    human_decisions: 4,
    closed_tasks: 11,
    response_median_sec: 145,
    response_samples: 8,
    pending_total: 0,
    pending_over_24h: 0,
    ...overrides,
  };
}

test("renderPage renders both Token usage and Attention Saved sections with escaped names and unrecorded heatmap cells", () => {
  const html = stats.renderPage(
    { today: sampleToday(), summary: sampleSummary(), attention: { 7: sampleAttention() } },
    { dim: "projects", range: "1d", attDays: 7, selectedCell: { dIdx: 1, h: 14 } },
  );

  assert.match(html, /Token 用量/);
  assert.match(html, /预计全天/);
  assert.match(html, /240M/);
  assert.match(html, /384M/);
  assert.match(html, /每分钟/);
  assert.match(html, /缓存命中/);
  assert.match(html, /按项目/);
  assert.match(html, /按模型/);
  assert.match(html, /script&lt;xss&gt;/);
  assert.doesNotMatch(html, /<xss>/);
  assert.match(html, /tu-hm-cell nodata/);
  assert.match(html, /今天 14:00 · 42\.0M/);
  assert.match(html, /节省的注意力/);
  assert.match(html, /31/);
  assert.match(html, /挡掉 89% 无需打扰/);
  assert.match(html, /2 分钟/);
});

test("renderPage handles models view, first-day baseline, partial coverage, and small response sample", () => {
  const noBaseHtml = stats.renderPage(
    {
      today: sampleToday({
        pace: {
          today: 80_000_000,
          usual_by_now: 0,
          usual_day: 0,
          projected: 0,
          ahead_pct: 0,
          has_baseline: false,
          baseline_days: 0,
          can_compare: false,
          usual_hours: Array(24).fill(0),
        },
      }),
      summary: sampleSummary(),
      attention: { 7: sampleAttention({ response_samples: 2, response_median_sec: null }) },
    },
    { dim: "models", range: "1d", attDays: 7 },
  );

  assert.match(noBaseHtml, /首日无基线/);
  assert.match(noBaseHtml, /tu-mchart/);
  assert.match(noBaseHtml, /claude-opus-4-6/);
  assert.match(noBaseHtml, /样本不足/);

  const partialHtml = stats.renderPage(
    {
      today: sampleToday({
        pace: {
          today: 120_000_000,
          has_baseline: true,
          baseline_days: 7,
          can_compare: false,
          partial_coverage: true,
          online_machines: 2,
          total_machines: 3,
          offline_machines: ["node<3>"],
        },
      }),
      summary: sampleSummary(),
      attention: { 7: sampleAttention() },
    },
    { dim: "projects", range: "7d", attDays: 7 },
  );
  assert.match(partialHtml, /覆盖不全（2\/3 台在线）/);
  assert.match(partialHtml, /离线前已同步数据待重新上线后合并/);
  assert.match(partialHtml, /node&lt;3&gt;/);
  assert.doesNotMatch(partialHtml, /node<3>/);
});

test("renderPage renders graceful empty states for zero token and zero attention data", () => {
  const html = stats.renderPage(
    {
      today: { now: 1796720000, now_hour: 10, today_hours: Array(24).fill(0), pace: { today: 0, has_baseline: false, usual_hours: Array(24).fill(0) }, per_minute: 0, cache_hit: 0, requests: 0 },
      summary: { now: 1796720000, now_hour: 10, today_total: 0, total_7d: 0, total_30d: 0, top_models: [], heatmap_7d: [], ranges: { "1d": { total: 0, projects: [], models: [], agents: {} }, "3d": { total: 0, projects: [], models: [], agents: {} }, "7d": { total: 0, projects: [], models: [], agents: {} } } },
      attention: { 7: { days: 7, collie_handled: 0, collie_dialogs: 0, silent_acks: 0, human_decisions: 0, closed_tasks: 0, response_median_sec: null, response_samples: 0 } },
    },
    { dim: "projects", range: "7d", attDays: 7 },
  );
  assert.match(html, /所选时段暂无项目用量记录/);
  assert.match(html, /暂无热力图数据/);
  assert.match(html, /近 7 天暂无免打扰与决策记录/);
});

test("renderTodayShortcut renders compact Computers-tab shortcut button with real today total and details CTA", () => {
  const html = stats.renderTodayShortcut(sampleToday());
  assert.match(html, /data-goto-stats/);
  assert.match(html, /mc-tok-summary/);
  assert.match(html, /今日 Token/);
  assert.match(html, /240M/);
  assert.match(html, /查看明细/);

  const loadingHtml = stats.renderTodayShortcut(null, { loading: true });
  assert.match(loadingHtml, /正在读取今日用量汇总/);

  const emptyHtml = stats.renderTodayShortcut({ pace: { today: 0 }, per_minute: 0, requests: 0 }, { loading: false });
  assert.match(emptyHtml, /今日暂无 Token 记录/);
  assert.match(emptyHtml, /查看明细/);
});

// The page elements here are fakes; which ones a redraw keeps is tested in a browser.
const drawWhole = (body, html) => { body.innerHTML = body._html = html; };

test("bindStatsContainer is idempotent across repeated polls so desktop heatmap single-click stays selected", async () => {
  const appStatsSrc = readFileSync(new URL("../../web/app-stats.js", import.meta.url), "utf8");
  const cells = [
    {
      tagName: "BUTTON",
      disabled: false,
      dataset: { hmD: "1", hmH: "14" },
      attrs: new Map([["aria-selected", "false"], ["tabindex", "0"]]),
      cls: new Set(["tu-hm-cell"]),
      classList: {
        toggle(k, on) { if (on) cells[0].cls.add(k); else cells[0].cls.delete(k); },
        remove(k) { cells[0].cls.delete(k); },
      },
      setAttribute(k, v) { this.attrs.set(k, String(v)); },
      getAttribute(k) { return this.attrs.get(k); },
      focus() {},
      closest(sel) { return sel === "button.tu-hm-cell" ? this : null; },
    },
  ];
  const readout = { textContent: "点击或用方向键查看具体时段" };
  let addEventCalls = 0;
  const grid = {
    onclick: null,
    onkeydown: null,
    addEventListener() { addEventCalls++; },
    querySelectorAll(sel) {
      if (sel === ".tu-hm-cell") return cells;
      if (sel === ".tu-hm-cell.sel") return cells.filter((c) => c.cls.has("sel"));
      return [];
    },
  };
  const pageNode = {};
  const body = {
    _html: "",
    innerHTML: "",
    scrollTop: 0,
    querySelector(sel) {
      if (sel === ".st-page") return pageNode;
      if (sel === "#tu-hm-grid") return grid;
      if (sel === "#tu-hm-readout") return readout;
      return null;
    },
    querySelectorAll() { return []; },
  };

  let api;
  const shared = {
    $: (sel) => (sel === "#devices-body" ? body : null),
    store: { get: (_k, d) => d, set() {} },
    touchMQ: { matches: false },
    narrowMQ: { addEventListener() {} },
    narrow: () => false,
    ico: () => "",
    sysm: new Map(),
    view: "devices",
    devTab: "stats",
    api: async (url) => {
      if (url === "/api/usage/today") return sampleToday();
      if (url === "/api/usage/summary") return sampleSummary();
      if (url.startsWith("/api/super/attention-summary")) return sampleAttention();
      return {};
    },
  };
  const appCtx = {
    window: { duomuStats: { ...stats, drawPage: drawWhole } },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        api = it.next().value;
        it.next();
      },
    },
    document: { activeElement: null },
    history: { state: {} },
    location: { hash: "#/devices/stats" },
    CSS: { escape: (s) => s },
    Date,
    Number,
    Array,
    String,
    Math,
    Promise,
    Set,
    Map,
  };
  vm.runInNewContext(appStatsSrc, appCtx);
  await api.loadStats(true);

  // Simulate repeated 5-second loadDevices() polls invoking bindStatsContainer on the same DOM.
  for (let i = 0; i < 5; i++) api.bindStatsContainer(body);
  assert.equal(addEventCalls, 0, "heatmap grid must not stack addEventListener handlers across polls");
  assert.equal(typeof grid.onclick, "function");

  // Single click selects cell and updates readout cleanly.
  grid.onclick({ target: cells[0] });
  assert.equal(cells[0].getAttribute("aria-selected"), "true");
  assert.match(readout.textContent, /今天 14:00 · 42\.0M/);

  // Second click on same cell deselects cleanly.
  grid.onclick({ target: cells[0] });
  assert.equal(cells[0].getAttribute("aria-selected"), "false");
  assert.equal(readout.textContent, "点击或用方向键查看具体时段");
});

function makeProjects(prefix, place, count) {
  return Array.from({ length: count }, (_, i) => ({
    key: `${prefix}-${i + 1}`,
    name: `${prefix}-${i + 1}`,
    place,
    total: (count - i) * 10_000_000,
    in_tok: 1_000_000,
    out_tok: 500_000,
    cache_read: 8_000_000,
    cache_write: 500_000,
    req: 20,
  }));
}

test("renderPage does not render collapse buttons when each project group has 5 or fewer items", () => {
  const projects = [
    ...makeProjects("dev-repo", "dev", 5),
    ...makeProjects("other-dir", "other", 5),
    ...makeProjects("unk-dir", "unknown", 3),
  ];
  const total = projects.reduce((sum, p) => sum + p.total, 0);
  const summary = sampleSummary({
    ranges: {
      "1d": { total, projects, models: [], agents: {}, machines: {} },
      "3d": { total, projects, models: [], agents: {}, machines: {} },
      "7d": { total, projects, models: [], agents: {}, machines: {} },
    },
  });
  const html = stats.renderPage(
    { today: sampleToday(), summary, attention: { 7: sampleAttention() } },
    { dim: "projects", range: "7d", attDays: 7 },
  );

  assert.doesNotMatch(html, /tu-more-btn/);
  assert.doesNotMatch(html, /显示其余/);
  assert.doesNotMatch(html, /收起其余项/);
  for (let i = 1; i <= 5; i++) {
    assert.match(html, new RegExp(`data-tu-row="p:dev-repo-${i}"`));
    assert.match(html, new RegExp(`data-tu-row="p:other-dir-${i}"`));
  }
  for (let i = 1; i <= 3; i++) {
    assert.match(html, new RegExp(`data-tu-row="p:unk-dir-${i}"`));
  }
});

test("renderPage defaults each project group to Top 5 and expands/collapses groups independently", () => {
  const projects = [
    ...makeProjects("dev-repo", "dev", 8),
    ...makeProjects("other-dir", "other", 7),
    ...makeProjects("unk-dir", "unknown", 6),
  ];
  const total = projects.reduce((sum, p) => sum + p.total, 0);
  const summary = sampleSummary({
    ranges: {
      "1d": { total, projects, models: [], agents: {}, machines: {} },
      "3d": { total, projects, models: [], agents: {}, machines: {} },
      "7d": { total, projects, models: [], agents: {}, machines: {} },
    },
  });

  // Default collapsed state: Top 5 per group
  const collapsed = stats.renderPage(
    { today: sampleToday(), summary, attention: { 7: sampleAttention() } },
    { dim: "projects", range: "7d", attDays: 7 },
  );
  assert.match(collapsed, /data-tu-row="p:dev-repo-5"/);
  assert.doesNotMatch(collapsed, /data-tu-row="p:dev-repo-6"/);
  assert.match(collapsed, /data-tu-more="1" data-tu-group="dev" data-fk="more:dev" aria-expanded="false">显示其余 3 项</);

  assert.match(collapsed, /data-tu-row="p:other-dir-5"/);
  assert.doesNotMatch(collapsed, /data-tu-row="p:other-dir-6"/);
  assert.match(collapsed, /data-tu-more="1" data-tu-group="other" data-fk="more:other" aria-expanded="false">显示其余 2 项</);

  assert.match(collapsed, /data-tu-row="p:unk-dir-5"/);
  assert.doesNotMatch(collapsed, /data-tu-row="p:unk-dir-6"/);
  assert.match(collapsed, /data-tu-more="1" data-tu-group="unknown" data-fk="more:unknown" aria-expanded="false">显示其余 1 项</);

  // Expanding dev only keeps other and unknown collapsed
  const devExpanded = stats.renderPage(
    { today: sampleToday(), summary, attention: { 7: sampleAttention() } },
    { dim: "projects", range: "7d", attDays: 7, expandedGroups: { dev: true } },
  );
  assert.match(devExpanded, /data-tu-row="p:dev-repo-8"/);
  assert.match(devExpanded, /data-tu-more="0" data-tu-group="dev" data-fk="more:dev" aria-expanded="true">收起其余项</);
  assert.doesNotMatch(devExpanded, /data-tu-row="p:other-dir-6"/);
  assert.match(devExpanded, /data-tu-more="1" data-tu-group="other" data-fk="more:other" aria-expanded="false">显示其余 2 项</);

  // Legacy showAllOther flag continues to expand only the non-dev group
  const legacyOtherExpanded = stats.renderPage(
    { today: sampleToday(), summary, attention: { 7: sampleAttention() } },
    { dim: "projects", range: "7d", attDays: 7, showAllOther: true },
  );
  assert.doesNotMatch(legacyOtherExpanded, /data-tu-row="p:dev-repo-6"/);
  assert.match(legacyOtherExpanded, /data-tu-row="p:other-dir-7"/);
  assert.match(legacyOtherExpanded, /data-tu-more="0" data-tu-group="other" data-fk="more:other" aria-expanded="true">收起其余项</);
});

test("bindStatsContainer toggles Top 5 expand/collapse independently per project group", async () => {
  const appStatsSrc = readFileSync(new URL("../../web/app-stats.js", import.meta.url), "utf8");
  const projects = [
    ...makeProjects("dev-repo", "dev", 8),
    ...makeProjects("other-dir", "other", 7),
  ];
  const total = projects.reduce((sum, p) => sum + p.total, 0);
  const summary = sampleSummary({
    ranges: {
      "1d": { total, projects, models: [], agents: {}, machines: {} },
      "3d": { total, projects, models: [], agents: {}, machines: {} },
      "7d": { total, projects, models: [], agents: {}, machines: {} },
    },
  });

  let moreBtns = [];
  const parseMoreButtons = (html) => {
    const out = [];
    const re = /data-tu-more="([01])" data-tu-group="([^"]+)"/g;
    let m;
    while ((m = re.exec(html))) {
      out.push({ dataset: { tuMore: m[1], tuGroup: m[2] }, onclick: null });
    }
    return out;
  };

  let pageNode = {};
  const body = {
    _html: "",
    _inner: "",
    scrollTop: 0,
    get innerHTML() { return this._inner; },
    set innerHTML(v) {
      this._inner = v;
      pageNode = {};
      moreBtns = parseMoreButtons(v);
    },
    querySelector(sel) {
      if (sel === ".st-page") return pageNode;
      return null;
    },
    querySelectorAll(sel) {
      if (sel === "[data-tu-more]") return moreBtns;
      return [];
    },
  };

  let api;
  const shared = {
    $: (sel) => (sel === "#devices-body" ? body : null),
    store: { get: (_k, d) => d, set() {} },
    touchMQ: { matches: false },
    narrowMQ: { addEventListener() {} },
    narrow: () => false,
    ico: () => "",
    sysm: new Map(),
    view: "devices",
    devTab: "stats",
    api: async (url) => {
      if (url === "/api/usage/today") return sampleToday();
      if (url === "/api/usage/summary") return summary;
      if (url.startsWith("/api/super/attention-summary")) return sampleAttention();
      return {};
    },
  };
  const appCtx = {
    window: { duomuStats: { ...stats, drawPage: drawWhole } },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        api = it.next().value;
        it.next();
      },
    },
    document: { activeElement: null },
    history: { state: {} },
    location: { hash: "#/devices/stats" },
    CSS: { escape: (s) => s },
    Date,
    Number,
    Array,
    String,
    Math,
    Promise,
    Set,
    Map,
  };
  vm.runInNewContext(appStatsSrc, appCtx);
  await api.loadStats(true);

  assert.equal(moreBtns.length, 2);
  assert.doesNotMatch(body.innerHTML, /data-tu-row="p:dev-repo-6"/);
  assert.doesNotMatch(body.innerHTML, /data-tu-row="p:other-dir-6"/);

  // Expand dev group
  const devExpandBtn = moreBtns.find((b) => b.dataset.tuGroup === "dev");
  devExpandBtn.onclick();
  assert.match(body.innerHTML, /data-tu-row="p:dev-repo-8"/);
  assert.match(body.innerHTML, /data-tu-more="0" data-tu-group="dev"/);
  assert.doesNotMatch(body.innerHTML, /data-tu-row="p:other-dir-6"/);

  // Collapse dev group back to Top 5
  const devCollapseBtn = moreBtns.find((b) => b.dataset.tuGroup === "dev");
  devCollapseBtn.onclick();
  assert.doesNotMatch(body.innerHTML, /data-tu-row="p:dev-repo-6"/);
  assert.match(body.innerHTML, /data-tu-more="1" data-tu-group="dev"[^>]*>显示其余 3 项</);
});

test("stats.css keeps 44px touch height strictly inside mobile/coarse @media blocks", () => {
  const css = readFileSync(new URL("../../web/stats.css", import.meta.url), "utf8");
  const mediaStart = css.indexOf("@media ");
  assert.ok(mediaStart > 0, "expected @media breakpoints in web/stats.css");
  const desktopSection = css.slice(0, mediaStart);
  assert.doesNotMatch(desktopSection, /(?:min-)?height\s*:\s*44px\b/, "desktop global CSS in web/stats.css must not use 44px touch heights");
});

function createI18nStatsEnv(lang = "en") {
  const store = new Map([["duomu.lang", JSON.stringify(lang)]]);
  const listeners = new Map();
  const enCtx = {
    window: null,
    globalThis: null,
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchEvent(ev) {
      for (const fn of listeners.get(ev.type) || []) fn(ev);
    },
    CustomEvent: class CustomEvent { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    Intl, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
  };
  enCtx.window = enCtx;
  enCtx.globalThis = enCtx;
  vm.createContext(enCtx);
  for (const file of ["i18n.js", "i18n-automation.js", "i18n-stats.js", "i18n-server.js", "stats.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), enCtx, { filename: file });
  }
  return { ctx: enCtx, I: enCtx.DuomuI18n, stats: enCtx.window.duomuStats };
}

test("English stats page and Computers shortcut render zero CJK across all states", () => {
  const { stats: enStats } = createI18nStatsEnv("en");
  const backendDefaultProjects = [
    { key: "home", name: "主目录", place: "other", total: 18_000_000, in_tok: 2_000_000, out_tok: 1_000_000, cache_read: 14_000_000, cache_write: 1_000_000, req: 18 },
    { key: "temp", name: "临时目录", place: "other", total: 12_000_000, in_tok: 1_000_000, out_tok: 500_000, cache_read: 10_000_000, cache_write: 500_000, req: 12 },
    { key: "unknown", name: "未知", place: "unknown", total: 6_000_000, in_tok: 500_000, out_tok: 200_000, cache_read: 5_000_000, cache_write: 300_000, req: 6 },
  ];
  const manyProjects = [
    ...makeProjects("dev-repo", "dev", 7),
    ...backendDefaultProjects,
    ...makeProjects("other-dir", "other", 4),
    ...makeProjects("unk-dir", "unknown", 1),
  ];
  const sumProjects = sampleSummary({
    ranges: {
      "1d": { total: 200_000_000, projects: manyProjects, models: sampleSummary().ranges["1d"].models, agents: { claude: 120_000_000, codex: 80_000_000 } },
      "3d": sampleSummary().ranges["3d"],
      "7d": { total: 200_000_000, projects: manyProjects, models: sampleSummary().ranges["7d"].models, agents: { claude: 120_000_000, codex: 80_000_000 } },
    },
  });

  const renders = [
    // Normal projects + formula + expanded detail + heatmap cell + mobile tap tip
    enStats.renderPage(
      { today: sampleToday(), summary: sumProjects, attention: { 7: sampleAttention() } },
      { dim: "projects", range: "7d", attDays: 7, formulaOpen: true, attFormulaOpen: true, selectedRow: "p:dev-repo-1", selectedCell: { dIdx: 0, h: 9 }, chartTipOpen: true },
      { narrow: true, coarse: true },
    ),
    // Models tab + 1d hourly bars + other models + low response samples
    enStats.renderPage(
      { today: sampleToday({ pace: { ahead_pct: -12 } }), summary: sampleSummary({ top_models: ["claude-opus-4-6"] }), attention: { 30: sampleAttention({ response_samples: 1, response_median_sec: null }) } },
      { dim: "models", range: "1d", attDays: 30, selectedRow: "m:Other models" },
    ),
    // First-day baseline + no usual
    enStats.renderPage(
      { today: sampleToday({ pace: { has_baseline: false, can_compare: false, baseline_days: 0 } }), summary: sampleSummary({ ranges: { "7d": { total: 0, projects: [], models: [], agents: {} } } }), attention: { 7: sampleAttention({ collie_handled: 0, collie_dialogs: 0, silent_acks: 0, human_decisions: 0, closed_tasks: 0, response_samples: 0 }) } },
      { dim: "projects", range: "7d", attDays: 7 },
    ),
    // Partial coverage with offline machine names
    enStats.renderPage(
      { today: sampleToday({ pace: { can_compare: false, partial_coverage: true, online_machines: 1, total_machines: 3, offline_machines: ["box-a", "box<2>"] } }), summary: sampleSummary(), attention: { 7: sampleAttention() } },
      { dim: "models", range: "3d", attDays: 7 },
    ),
    // Loading state
    enStats.renderPage({ today: null, summary: null, attention: {} }, { dim: "projects", range: "7d", attDays: 7 }),
    // Error state with real backend Chinese error messages and retry buttons
    enStats.renderPage({ today: null, summary: null, attention: {}, tokenError: "Token 统计未启用", attentionError: "无法读取注意力汇总" }, { dim: "projects", range: "7d", attDays: 7 }),
    // Shortcut card variants
    enStats.renderTodayShortcut(null, { loading: true }),
    enStats.renderTodayShortcut(null, { fallbackToday: 5_000_000, fallbackPerMin: 12_000 }),
    enStats.renderTodayShortcut(null, { fallbackToday: 0 }),
    enStats.renderTodayShortcut({ pace: { today: 0, has_baseline: false }, per_minute: 0, requests: 0 }),
    enStats.renderTodayShortcut(sampleToday()),
    enStats.renderTodayShortcut(sampleToday({ pace: { partial_coverage: true, can_compare: false, online_machines: 1, total_machines: 2 } })),
    enStats.renderTodayShortcut({ pace: { today: 12_000, has_baseline: true, can_compare: false }, per_minute: 0, cache_hit: 0, requests: 4 }),
  ];

  for (const [idx, html] of renders.entries()) {
    assert.doesNotMatch(html, /[\u4e00-\u9fff]/, `English render #${idx} leaked CJK characters`);
  }
  assert.match(renders[0], /title="Home">Home</, "home project key must localize in English label and title");
  assert.match(renders[0], /title="Temp">Temp</, "temp project key must localize in English label and title");
  assert.match(renders[0], /title="Unknown">Unknown</, "unknown project key must localize in English label and title");
  assert.match(renders[0], /Est\. 384M/, "chart projected label must use compact Est. form");
  assert.doesNotMatch(renders[0], /Projected 384M/);
  assert.match(renders[0], /Wed, Dec 2/, "heatmap date must use English weekday and month abbreviation");
  assert.match(renders[3], /box-a, box&lt;2&gt;/, "offline machine names must be escaped inside HTML alert");
  assert.doesNotMatch(renders[3], /box<2>/);
  assert.match(renders[5], /Token stats are not enabled/, "backend token error must localize in English");
  assert.match(renders[5], /Could not load the attention summary/, "backend attention error must localize in English");
  assert.match(renders[5], /data-stats-retry>Retry<\/button>/, "error cards must render localized Retry buttons");

  // Chinese rendering keeps backend Chinese labels for home/temp/unknown
  const { stats: zhStats } = createI18nStatsEnv("zh");
  const zhHtml = zhStats.renderPage(
    { today: sampleToday(), summary: sumProjects, attention: { 7: sampleAttention() } },
    { dim: "projects", range: "7d", attDays: 7 },
  );
  assert.match(zhHtml, /title="主目录">主目录</);
  assert.match(zhHtml, /title="临时目录">临时目录</);
  assert.match(zhHtml, /title="未知">未知</);
});

test("app-stats redraws stats page and Computers shortcut on duomu:lang and wires retry button", async () => {
  const { ctx, I, stats: i18nStats } = createI18nStatsEnv("zh");
  const appStatsSrc = readFileSync(new URL("../../web/app-stats.js", import.meta.url), "utf8");
  let retryBtns = [];
  let shortcutReplaced = null;
  let pageNode = {};
  const body = {
    _html: "",
    _inner: "",
    scrollTop: 0,
    get innerHTML() { return this._inner; },
    set innerHTML(v) {
      this._inner = v;
      pageNode = {};
      retryBtns = v.includes("data-stats-retry") ? [{ onclick: null }] : [];
    },
    querySelector(sel) {
      if (sel === ".st-page") return pageNode;
      if (sel === ".mc-tok-summary") {
        return {
          outerHTML: "<button>old</button>",
          replaceWith(next) { shortcutReplaced = next.outerHTML; },
        };
      }
      return null;
    },
    querySelectorAll(sel) { return sel === "[data-stats-retry]" ? retryBtns : []; },
  };
  ctx.document.createElement = (tag) => {
    if (tag !== "template") return {};
    return {
      _html: "",
      set innerHTML(v) { this._html = v; },
      get content() { return { firstElementChild: { outerHTML: this._html } }; },
    };
  };
  let failCalls = true;
  let fetchCount = 0;
  let api;
  const shared = {
    $: (sel) => (sel === "#devices-body" ? body : null),
    store: { get: (_k, d) => d, set() {} },
    touchMQ: { matches: false },
    narrowMQ: { addEventListener() {} },
    narrow: () => false,
    ico: () => "",
    sysm: new Map(),
    view: "devices",
    devTab: "stats",
    machineDetail: null,
    api: async (url) => {
      fetchCount++;
      if (failCalls) {
        if (url.startsWith("/api/super/attention-summary")) throw new Error("无法读取注意力汇总");
        throw new Error("Token 统计未启用");
      }
      if (url === "/api/usage/today") return sampleToday();
      if (url === "/api/usage/summary") return sampleSummary();
      if (url.startsWith("/api/super/attention-summary")) return sampleAttention();
      return {};
    },
  };
  ctx.duomuApp = {
    register(gen) {
      const it = gen(shared);
      api = it.next().value;
      it.next();
    },
  };
  ctx.CSS = { escape: (s) => s };
  ctx.history = { state: {} };
  ctx.location = { hash: "#/devices/stats" };
  ctx.window.duomuStats.drawPage = drawWhole;
  vm.runInContext(appStatsSrc, ctx, { filename: "app-stats.js" });

  await api.loadStats(true);
  assert.match(body.innerHTML, /暂时无法读取 Token 统计/);
  assert.match(body.innerHTML, /Token 统计未启用/);
  assert.match(body.innerHTML, /无法读取注意力汇总/);
  assert.equal(retryBtns.length, 1);

  // Switch to English without reloading: server errors localize too (zero CJK)
  I.setLang("en");
  assert.match(body.innerHTML, /Token stats unavailable/);
  assert.match(body.innerHTML, /Token stats are not enabled/);
  assert.match(body.innerHTML, /Could not load the attention summary/);
  assert.match(body.innerHTML, /Retry/);
  assert.doesNotMatch(body.innerHTML, /[\u4e00-\u9fff]/);

  // Recover API and click Retry
  failCalls = false;
  const prevFetches = fetchCount;
  retryBtns[0].onclick();
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(fetchCount > prevFetches, "clicking retry must re-fetch stats");
  assert.match(body.innerHTML, /Token usage/);
  assert.doesNotMatch(body.innerHTML, /[\u4e00-\u9fff]/);

  // Switch to Computers tab and flip language back to zh: shortcut card redraws
  shared.devTab = "machines";
  I.setLang("zh");
  assert.ok(shortcutReplaced && shortcutReplaced.includes("今日 Token"));
  I.setLang("en");
  assert.ok(shortcutReplaced && shortcutReplaced.includes("Tokens today"));
  assert.doesNotMatch(shortcutReplaced, /[\u4e00-\u9fff]/);
  assert.ok(i18nStats);
});

test("partial coverage dismissal survives loading and clears on full coverage", () => {
  const calls = [];
  const env = { window: {}, duomuInlineNotice(id, state) {
    calls.push([id, state]);
    return { hidden: true, button: "" };
  } };
  vm.runInNewContext(readFileSync(new URL("../../web/stats.js", import.meta.url), "utf8"), env);
  const { renderPage } = env.window.duomuStats;
  const today = sampleToday({ pace: { partial_coverage: true, online_machines: 1, total_machines: 2, offline_machines: ["box"] } });
  const partial = renderPage({ today, summary: sampleSummary() });
  assert.doesNotMatch(partial, /tu-coverage-warn/);
  assert.match(partial, /部分覆盖 1\/2/);
  renderPage({});
  assert.equal(calls.length, 1);
  renderPage({ today: sampleToday(), summary: sampleSummary() });
  assert.deepEqual(calls.at(-1), ["token-coverage", null]);
});
