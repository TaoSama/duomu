import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = (p) => readFileSync(new URL("../../" + p, import.meta.url), "utf8");

function loadExt() {
  const ctx = { window: { addEventListener() {} }, document: { addEventListener() {} } };
  vm.runInNewContext(read("web/icons.js"), ctx);
  vm.runInNewContext(read("web/machines.js"), ctx);
  vm.runInNewContext(read("web/ext.js"), ctx);
  const ext = ctx.window.duomuExt;
  ext.init({ esc: (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])), hhmm: String, calendarDate: String, fullTime: (t) => String(t ?? "") });
  return { ctx, ext };
}

// Full browser-realm harness where window === global, so ext.js's bare
// duomuLarkBotSettings lookup resolves the same way it does in the page.
function loadExtWithLarkPage() {
  const ctx = { console, setTimeout, clearTimeout };
  ctx.window = ctx;
  ctx.document = { addEventListener() {} };
  ctx.addEventListener = () => {};
  vm.createContext(ctx);
  for (const file of ["web/icons.js", "web/machines.js", "web/ext.js", "web/lark-bot-settings.js"]) {
    vm.runInContext(read(file), ctx, { filename: file });
  }
  const ext = ctx.duomuExt;
  ext.init({ esc: (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])), hhmm: String, calendarDate: String, fullTime: (t) => String(t ?? ""), ago: () => "" });
  return { ctx, ext };
}

const bundle = (over = {}) => ({
  auto_update: { enabled: true, interval_minutes: 30, last_check_at: "2026-12-09T21:00:00+08:00", last_check_error: "" },
  active_jobs: [],
  recent_updates: [],
  markets: [
    {
      repo: "o/market", name: "市场", ref: "main", commit: "abcdef",
      installed: { lark: "0.1.11", gh: "1.0.0", fresh: "2.0.0" },
      upgradable: { lark: true, gh: true, fresh: false },
      index: [
        { id: "lark", name: "飞书机器人", version: "0.1.13", description: "机器人" },
        { id: "gh", name: "GitHub", version: "1.1.0", description: "动态" },
        { id: "fresh", name: "最新", version: "2.0.0", description: "同版" },
        { id: "newbie", name: "新装", version: "0.3.0", description: "未装" },
      ],
    },
  ],
  ...over,
});

test("marketModel trusts backend upgradable and falls back to semantic compare", () => {
  const { ext } = loadExt();
  const model = ext.marketModel(bundle());
  assert.deepEqual([...model.rows.map((r) => r.e.id)], ["lark", "gh"]);
  assert.equal(model.count, 2);

  // No map -> numeric compare fallback; string inequality would also flag 1.10 vs 1.9.
  const fallback = ext.marketModel({
    markets: [{ repo: "o/m", installed: { a: "1.9", b: "1.10" }, index: [{ id: "a", version: "1.10" }, { id: "b", version: "1.9" }] }],
  });
  assert.deepEqual([...fallback.rows.map((r) => r.e.id)], ["a"]);

  // An explicit false map beats a newer-looking version.
  const pinned = ext.marketModel({
    markets: [{ repo: "o/m", installed: { a: "1.0.0" }, upgradable: { a: false }, index: [{ id: "a", version: "9.9.9" }] }],
  });
  assert.equal(pinned.count, 0);
});

test("failureFor matches only a current rolled-back/failed record", () => {
  const { ext } = loadExt();
  const logs = [
    { id: "lark", status: "ok", from: "0.1.11", to: "0.1.13", at: "t2" },
    { id: "lark", status: "rolled_back", from: "0.1.11", to: "0.1.13", reason: "健康检查超时", at: "t1" },
  ];
  // Latest ok means the retry succeeded and installed moved on: no failure.
  assert.equal(ext.failureFor(logs, "lark", "0.1.13", "0.1.13"), null);
  // A newer success clears the old failure even if an external change restored the old version.
  assert.equal(ext.failureFor(logs, "lark", "0.1.11", "0.1.13"), null);
  // Without a newer success, a rollback matching both versions is current.
  const fail = ext.failureFor(logs.slice(1), "lark", "0.1.11", "0.1.13");
  assert.equal(fail?.status, "rolled_back");
  // A stale target mismatch is not shown.
  assert.equal(ext.failureFor(logs, "lark", "0.1.11", "0.1.14"), null);
});

test("marketsHTML shows batch primary only at N>=2 and version diffs", () => {
  const { ext } = loadExt();
  const html = ext.marketsHTML(bundle());
  assert.match(html, /data-market-check/);
  assert.match(html, /data-market-update-all/);
  assert.match(html, /全部更新（2）/);
  assert.match(html, /0\.1\.11 → <span class="ver-new">0\.1\.13/);
  assert.match(html, /可更新/);
  // With a batch button present, rows use the secondary style (no row primary).
  assert.doesNotMatch(html, /btn small primary" data-market-install="lark"/);
  assert.match(html, /data-market-install="lark"/);
  // Not-installed entry still offers install.
  assert.match(html, /data-market-install="newbie"/);
  // Auto-update switch defaults on and the history fold exists.
  assert.match(html, /data-market-auto[^>]*checked/);
  assert.match(html, /data-update-log-fold/);

  const one = ext.marketsHTML(bundle({
    markets: [{ repo: "o/m", installed: { lark: "0.1.11" }, upgradable: { lark: true }, index: [{ id: "lark", name: "L", version: "0.1.13" }] }],
  }));
  assert.doesNotMatch(one, /data-market-update-all/);
  assert.match(one, /btn small primary" data-market-install="lark"/);

  const none = ext.marketsHTML(bundle({
    markets: [{ repo: "o/m", installed: { lark: "0.1.13" }, upgradable: { lark: false }, index: [{ id: "lark", version: "0.1.13" }] }],
  }));
  assert.doesNotMatch(none, /data-market-update-all/);
  assert.match(none, /pill ok">已安装/);
});

test("marketsHTML renders job phases, rollback retry, and per-ext pause", () => {
  const { ext } = loadExt();
  const withJob = ext.marketsHTML(bundle({
    active_jobs: [{ id: "lark", phase: "checking", target: "0.1.13" }],
  }));
  assert.match(withJob, /pill info busy">健康验证中…/);
  assert.match(withJob, /aria-busy="true" disabled/);
  assert.doesNotMatch(withJob, /data-market-install="lark"/);

  const rolled = ext.marketsHTML(bundle({
    recent_updates: [{ id: "lark", name: "飞书机器人", from: "0.1.11", to: "0.1.13", status: "rolled_back", reason: "新版本启动健康检查超时，已自动恢复 0.1.11", at: "2026-12-09T21:00:00+08:00" }],
  }));
  assert.match(rolled, /pill bad">已回滚 0\.1\.11/);
  assert.match(rolled, /新版本启动健康检查超时/);
  assert.match(rolled, /data-market-retry="lark"/);
  assert.match(rolled, /data-update-log-fold open/);

  const paused = ext.marketsHTML(bundle(), { ext: { extensions: [{ manifest: { id: "lark" }, setting: { auto_update: "off" } }] } });
  assert.match(paused, /已暂停自动更新/);

  const off = ext.marketsHTML(bundle({ auto_update: { enabled: false } }));
  assert.match(off, /data-market-auto(?! checked)/);
});

test("phase overlay shows optimistic downloading and yields to server jobs", () => {
  const { ext } = loadExt();
  const overlay = new Map([["lark", { id: "lark", phase: "downloading", to: "0.1.13" }]]);
  // No server jobs yet: the overlay supplies the immediate phase.
  const optimistic = ext.marketModel(bundle({ active_jobs: [] }), overlay);
  assert.equal(optimistic.jobById.get("lark")?.phase, "downloading");
  // A server job for the same id wins (real phase replaces the optimistic one).
  const server = ext.marketModel(bundle({ active_jobs: [{ id: "lark", phase: "checking", to: "0.1.13" }] }), overlay);
  assert.equal(server.jobById.get("lark")?.phase, "checking");
  // Overlay for an id absent from the server is still available.
  const other = ext.marketModel(bundle({ active_jobs: [] }), new Map([["gh", { id: "gh", phase: "restarting" }]]));
  assert.equal(other.jobById.get("gh")?.phase, "restarting");

  const html = ext.marketsHTML(bundle({ active_jobs: [] }), { phaseOverlay: overlay });
  assert.match(html, /pill info busy">下载校验中…/);
  assert.doesNotMatch(html, /data-market-install="lark"/); // job branch replaces the update button
  assert.match(html, /aria-busy="true" disabled/);
  const bar = ext.updateBarHTML("lark", { markets: bundle({ active_jobs: [] }), phaseOverlay: overlay });
  assert.match(bar, /下载校验中…/);
});

test("disabled markets hide updates and disable actions", () => {
  const { ext } = loadExt();
  const html = ext.marketsHTML(bundle({
    markets: [{ repo: "o/m", disabled: true, installed: { lark: "0.1.11" }, upgradable: { lark: true }, index: [{ id: "lark", version: "0.1.13" }] }],
  }));
  assert.doesNotMatch(html, /data-market-update-all/);
  assert.match(html, /data-market-install="lark" disabled/);
});

test("hooksList appends update hint and uses backend count for nav", () => {
  const { ext } = loadExt();
  const r = { extensions: [{ manifest: { id: "lark", name: "飞书机器人", market: { repo: "o/m" } }, setting: { enabled: true } }], machines: [] };
  const html = ext.hooksList(r, { convs: [] }, bundle());
  assert.match(html, /可更新至 0\.1\.13/);
  assert.match(html, /1 个市场 · 2 个可更新/);

  const fresh = ext.hooksList(r, { convs: [] }, bundle({
    markets: [{ repo: "o/m", installed: { lark: "0.1.13" }, upgradable: { lark: false }, index: [{ id: "lark", version: "0.1.13" }] }],
  }));
  assert.doesNotMatch(fresh, /可更新至/);
  assert.match(fresh, /1 个市场 · 均为最新/);
});

test("updateBarHTML covers newer, job, failure and hidden states", () => {
  const { ext } = loadExt();
  const state = { markets: bundle() };
  const bar = ext.updateBarHTML("lark", state);
  assert.match(bar, /ext-update-bar/);
  assert.match(bar, /发现新版本 0\.1\.13/);
  assert.match(bar, /data-market-install="lark"/);
  assert.equal(ext.updateBarHTML("fresh", state), "");

  const jobBar = ext.updateBarHTML("lark", { markets: bundle({ active_jobs: [{ id: "lark", phase: "downloading" }] }) });
  assert.match(jobBar, /下载校验中…/);

  const failBar = ext.updateBarHTML("lark", { markets: bundle({ recent_updates: [{ id: "lark", from: "0.1.11", to: "0.1.13", status: "failed", error: "network" }] }) });
  assert.match(failBar, /更新失败/);
  assert.match(failBar, /network/);
  assert.match(failBar, /data-market-retry="lark"/);
});

test("autoPrefHTML only renders for market extensions and reflects the off flag", () => {
  const { ext } = loadExt();
  const marketV = { manifest: { id: "lark", market: { repo: "o/m" } }, setting: {} };
  const on = ext.autoPrefHTML("lark", marketV, { markets: bundle() });
  assert.match(on, /<label class="pref ext-auto-pref">/);
  assert.match(on, /data-ext-auto="lark" checked/);
  assert.match(on, /<\/label>$/);
  const paused = { manifest: { id: "lark", market: { repo: "o/m" } }, setting: { auto_update: "off" } };
  assert.match(ext.autoPrefHTML("lark", paused, { markets: bundle() }), /data-ext-auto="lark"/);
  assert.doesNotMatch(ext.autoPrefHTML("lark", paused, { markets: bundle() }), /data-ext-auto="lark" checked/);
  assert.equal(ext.autoPrefHTML("usage", { manifest: { id: "usage" }, setting: {} }, { markets: bundle() }), "");
});

test("market page global auto switch is a whole-row label", () => {
  const { ext } = loadExt();
  const html = ext.marketsHTML(bundle(), {});
  assert.match(html, /<label class="pref"><span class="pl">/);
  assert.match(html, /data-market-auto/);
});

test("lark-bot detail renders the per-ext auto switch exactly once, inside the notes section", () => {
  const { ext } = loadExtWithLarkPage();
  const larkState = {
    markets: {
      ...bundle(),
      markets: [{
        repo: "o/m", name: "市场", ref: "main", installed: { "lark-bot": "0.1.6" },
        upgradable: { "lark-bot": true },
        index: [{ id: "lark-bot", name: "飞书机器人", version: "0.1.7", description: "机器人" }],
      }],
    },
  };
  const lark = {
    manifest: {
      id: "lark-bot", name: "飞书机器人", version: "0.1.6", market: { repo: "o/m" },
      contributes: { connector: { capabilities: ["multi_bot"] } },
    },
    setting: { id: "lark-bot", enabled: true, machine: "hub" },
    proc: { state: "running" },
    status: { state: "ok", bots: [] },
  };
  const html = ext.extPage(lark, { machines: [] }, null, { convs: [] }, larkState);
  const count = (html.match(/data-ext-auto="lark-bot"/g) || []).length;
  assert.equal(count, 1, "the switch must appear once, not both in notes and a standalone card");
  // The interaction draft places the switch in the 说明/notes card; there is no
  // separate auto card on the multi-bot page.
  assert.doesNotMatch(html, /ext-auto-card/);
  assert.equal((html.match(/data-update-bar="lark-bot"/g) || []).length, 1, "the update bar still renders once");
  const headAt = html.indexOf('class="lark-bot-head"');
  const updateAt = html.indexOf('class="card ext-update-card"');
  const layoutAt = html.indexOf('class="lark-bot-layout"');
  assert.ok(headAt >= 0 && headAt < updateAt && updateAt < layoutAt, "update bar sits between the page head and bot layout");
  const detailCSS = read("web/app-extensions.css");
  assert.match(detailCSS, /\.detail-open :is\([^)]*\.ext-update-card[^)]*\)/);
  const notesAttr = html.indexOf('data-bot-section="notes"');
  assert.ok(notesAttr > -1, "the notes section exists");
  const tagStart = html.lastIndexOf("<details", notesAttr);
  const tagEnd = html.indexOf(">", notesAttr);
  assert.match(html.slice(tagStart, tagEnd + 1), /\bopen\b/, "notes section defaults open so the switch is visible");
  const managementAttr = html.indexOf('data-bot-section="management"');
  const notesBlock = html.slice(notesAttr, managementAttr);
  assert.match(notesBlock, /data-ext-auto="lark-bot"/, "the single switch lives inside the notes section");
  // The ordinary (non-multi-bot) detail also embeds its single switch in notes.
  const plain = ext.extPage({
    manifest: { id: "notes", name: "笔记", version: "1.0.0", market: { repo: "o/m" } },
    setting: { id: "notes", enabled: false },
  }, { machines: [] }, null, { convs: [] }, { markets: bundle() });
  assert.equal((plain.match(/data-ext-auto="notes"/g) || []).length, 1);
  assert.doesNotMatch(plain, /ext-auto-card/);
});

// ── Action handlers ──────────────────────────────────────────────────────────

function loadActions(shared, ext) {
  const ctx = {
    console,
    setTimeout, clearTimeout,
    DuomuI18n: undefined,
    duomuExt: ext,
    duomuApp: { register: (module) => { const run = module(shared); run.next(); run.next(); } },
  };
  vm.createContext(ctx);
  let handler = null;
  shared.$ = () => ({ addEventListener: (type, h) => { if (type === "click") handler = h; } });
  vm.runInContext(read("web/app-automation-actions.js"), ctx);
  return { click: (ev) => handler(ev) };
}

function mockButton(attrs = {}) {
  const btn = {
    dataset: attrs.dataset || {},
    classList: { contains: (c) => c === "primary" && !!attrs.primary },
    hasAttribute: (name) => Object.prototype.hasOwnProperty.call(attrs, name),
    matches: () => false,
    closest(sel) {
      if (sel === "button") return btn;
      if (sel === "[data-market]") return attrs.marketCard === null ? null : { dataset: { market: attrs.marketRepo || "o/m" } };
      return null;
    },
  };
  return btn;
}

function baseShared(over = {}) {
  return {
    autoData: { markets: bundle(), ext: { extensions: [] } },
    autoErr: {},
    marketChecking: false,
    marketUpdateAll: false,
    api: async () => ({}),
    toast: () => {},
    busy: () => {},
    drawAuto: () => {},
    fetchAuto: async () => {},
    fetchHeaderStatus: () => {},
    extConfigure: async () => true,
    handleInboxToolbar: () => false,
    inboxLark: { click: () => false },
    ...over,
  };
}

test("check action posts /check and toasts the discovered count", async () => {
  const { ext } = loadExt();
  const calls = [];
  const toasts = [];
  const shared = baseShared({
    api: async (path, opts) => { calls.push({ path, opts }); return bundle(); },
    toast: (m, tone) => toasts.push({ m, tone }),
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ "data-market-check": true });
  await click({ target: b });
  assert.equal(calls[0].path, "/api/ext-markets/check");
  assert.deepEqual(Object.keys(calls[0].opts.body), []);
  assert.match(toasts[0].m, /发现 2 个可更新/);
  assert.equal(shared.marketChecking, false);
});

test("install action uses the market repo from the row and toasts success", async () => {
  const { ext } = loadExt();
  const calls = [];
  const toasts = [];
  const shared = baseShared({
    api: async (path, opts) => {
      calls.push({ path, opts });
      return { markets: bundle(), result: { id: "lark", name: "飞书机器人", from: "0.1.11", to: "0.1.13", status: "ok" } };
    },
    toast: (m) => toasts.push(m),
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ dataset: { marketInstall: "lark" } });
  await click({ target: b });
  assert.equal(calls[0].path, "/api/ext-markets/install");
  assert.equal(calls[0].opts.body.repo, "o/m");
  assert.equal(calls[0].opts.body.id, "lark");
  assert.match(toasts[0], /飞书机器人 已更新到 0\.1\.13/);
});

test("retry action sends retry:true and reports rollback", async () => {
  const { ext } = loadExt();
  const calls = [];
  const toasts = [];
  const shared = baseShared({
    autoData: { markets: bundle({ recent_updates: [{ id: "lark", from: "0.1.11", to: "0.1.13", status: "rolled_back" }] }), ext: { extensions: [] } },
    api: async (path, opts) => { calls.push(opts.body); return { result: { id: "lark", from: "0.1.11", to: "0.1.13", status: "rolled_back", rolled_back: true } }; },
    toast: (m, tone) => toasts.push({ m, tone }),
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ "data-market-retry": true, dataset: { marketRetry: "lark" } });
  await click({ target: b });
  assert.equal(calls[0].retry, true);
  assert.match(toasts[0].m, /已回滚到 0\.1\.11/);
  assert.equal(toasts[0].tone, "attn");
});

test("update-all posts and summarizes results", async () => {
  const { ext } = loadExt();
  const toasts = [];
  const shared = baseShared({
    api: async () => ({ markets: bundle(), results: [{ id: "lark", status: "ok" }, { id: "gh", status: "rolled_back" }] }),
    toast: (m) => toasts.push(m),
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ "data-market-update-all": true });
  await click({ target: b });
  assert.match(toasts[0], /1 个成功，1 个失败或延后/);
  assert.equal(shared.marketUpdateAll, false);
});

test("global auto-update switch posts enabled state and reverts on failure", async () => {
  const { ext } = loadExt();
  const calls = [];
  const shared = baseShared({
    api: async (path, opts) => { calls.push({ path, opts }); if (opts.body.enabled === false) throw new Error("boom"); return { auto_update: { enabled: opts.body.enabled, interval_minutes: 30 } }; },
  });
  const { click } = loadActions(shared, ext);
  const checkbox = {
    checked: false, dataset: {},
    hasAttribute: (n) => n === "data-market-auto",
    matches: (sel) => sel.includes("data-market-auto"),
    closest: () => null,
  };
  await click({ target: checkbox });
  assert.equal(calls[0].path, "/api/ext-markets/auto-update");
  assert.equal(calls[0].opts.body.enabled, false);
  // Failure reverts the native checkbox.
  assert.equal(checkbox.checked, true);
});

test("per-ext switch calls extConfigure with empty/off policy", async () => {
  const { ext } = loadExt();
  const configured = [];
  const shared = baseShared({
    autoData: { markets: bundle(), ext: { extensions: [{ manifest: { id: "lark", name: "飞书机器人" }, setting: {} }] } },
    extConfigure: async (id, body) => { configured.push({ id, body }); return true; },
  });
  const { click } = loadActions(shared, ext);
  const off = { checked: false, dataset: { extAuto: "lark" }, hasAttribute: () => false, matches: (sel) => sel.includes("data-ext-auto"), closest: () => null };
  await click({ target: off });
  assert.equal(configured[0].id, "lark");
  assert.equal(configured[0].body.auto_update, "off");
  const on = { checked: true, dataset: { extAuto: "lark" }, hasAttribute: () => false, matches: (sel) => sel.includes("data-ext-auto"), closest: () => null };
  await click({ target: on });
  assert.equal(configured[1].body.auto_update, "");
});

test("install polls active_jobs during the request and clears the optimistic overlay on settle", async () => {
  const { ext } = loadExt();
  let resolveInstall;
  const installDone = new Promise((res) => { resolveInstall = res; });
  let marketPolls = 0;
  const shared = baseShared({
    phasePollMs: 15,
    api: async (path) => {
      if (path === "/api/ext-markets/install") {
        await installDone;
        return { result: { id: "lark", name: "飞书机器人", from: "0.1.11", to: "0.1.13", status: "ok" } };
      }
      return {};
    },
    fetchAuto: async (src) => {
      if (src !== "markets") return;
      marketPolls += 1;
      // The backend has registered the real job by the first poll.
      shared.autoData.markets = bundle({ active_jobs: [{ id: "lark", phase: "checking", to: "0.1.13" }] });
    },
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ dataset: { marketInstall: "lark" } });
  const pending = click({ target: b });
  await new Promise((r) => setTimeout(r, 5));
  assert.equal(shared.marketPhaseOverlay.get("lark")?.phase, "downloading", "optimistic downloading shown immediately");
  await new Promise((r) => setTimeout(r, 55));
  assert.ok(marketPolls >= 1, "request-scoped poll fetched /api/ext-markets");
  resolveInstall();
  await pending;
  assert.equal(shared.marketPhaseOverlay.has("lark"), false, "overlay removed after settle");
  assert.equal(shared.marketChecking, false);
});

test("update-all seeds the first row overlay and stops polling after settle", async () => {
  const { ext } = loadExt();
  let resolveAll;
  const done = new Promise((res) => { resolveAll = res; });
  let polls = 0;
  const shared = baseShared({
    phasePollMs: 15,
    api: async (path) => { if (path.endsWith("/update-all")) { await done; return { results: [] }; } return {}; },
    fetchAuto: async (src) => { if (src === "markets") polls += 1; },
  });
  const { click } = loadActions(shared, ext);
  const b = mockButton({ "data-market-update-all": true });
  const pending = click({ target: b });
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(shared.marketUpdateAll, true);
  assert.equal(shared.marketPhaseOverlay.get("lark")?.phase, "downloading");
  resolveAll();
  await pending;
  assert.ok(polls >= 1);
  assert.equal(shared.marketUpdateAll, false);
  assert.equal(shared.marketPhaseOverlay.size, 0, "no overlay left behind");
});

test("custom Git markets label the fetch node and escape repository metadata", () => {
  const { ext } = loadExt();
  const html = ext.marketsHTML(bundle({
    fetch_machines: [{ id: "node-1", name: "Build <One>" }],
    markets: [{ repo: "git@example.com:group/repo.git", fetch_machine: "node-1", index: [] }],
  }));
  assert.match(html, /data-market="git@example.com:group\/repo\.git"/);
  assert.match(html, /拉取电脑 Build &lt;One&gt;/);
  assert.match(html, /name="fetch_machine".*value="node-1"/);
  assert.match(html, /name="source_kind".*自定义 Git/);
  assert.doesNotMatch(html, /Build <One>/);
});
