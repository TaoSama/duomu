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
    window: { duomuStats: stats },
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
    window: { duomuStats: stats },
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
