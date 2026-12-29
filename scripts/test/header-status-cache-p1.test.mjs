import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function createFakeTimers() {
  let nextId = 1;
  const timers = new Map();
  return {
    setTimeout(fn, ms) { const id = nextId++; timers.set(id, { fn, ms }); return id; },
    clearTimeout(id) { timers.delete(id); },
    fireAll() { const list = [...timers.entries()]; timers.clear(); for (const [, t] of list) t.fn(); },
    get size() { return timers.size; },
  };
}

function loadHeaderStatusTab({
  api,
  storage = new Map(),
  storagePeers = null,
  bus = null,
  enableBroadcast = true,
  booted = true,
  draftsSignedOut = false,
  view = "collie",
  model = "claude-opus-4",
  narrow = false,
  nowFn = () => Date.now(),
  timers = createFakeTimers(),
  lang = "zh",
} = {}) {
  const i18nCore = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
  const i18nEn = readFileSync(new URL("../../web/i18n-core.js", import.meta.url), "utf8");
  const i18nServer = readFileSync(new URL("../../web/i18n-server.js", import.meta.url), "utf8");
  const cacheSrc = readFileSync(new URL("../../web/app-header-status-cache.js", import.meta.url), "utf8");
  const src = readFileSync(new URL("../../web/app-header-status.js", import.meta.url), "utf8");
  const rendererSrc = readFileSync(new URL("../../web/header_status.js", import.meta.url), "utf8");
  const docListeners = new Map();
  const winListeners = new Map();
  let lastRenderedHTML = "";

  const emitStorage = (key) => {
    if (!storagePeers) return;
    for (const peer of storagePeers) {
      if (peer !== peerEntry) peer.onStorage({ key });
    }
  };

  const store = {
    get(k, d) { if (!storage.has(k)) return d; try { return JSON.parse(storage.get(k)); } catch { return d; } },
    set(k, v) { storage.set(k, JSON.stringify(v)); emitStorage("collie." + k); },
    del(k) { storage.delete(k); emitStorage("collie." + k); },
    keys(prefix = "") { return [...storage.keys()].filter((k) => k.startsWith(prefix)); },
  };

  const shared = {
    GLYPHS: { claude: "", codex: "", agy: "" }, ico: () => "", narrow: () => narrow,
    taskPanel: { hidden: true }, taskDock: { pinned: false }, toggleTaskPanel: () => {},
    layerStep: () => {}, navCur: 0, $: () => null, $$: () => [{ closest: () => null, classList: { remove() {} } }],
    find: () => null, ext: [], extCur: "", view, booted, draftsSignedOut,
    lastRouterModel: model, lastRouter: { model }, when: (t) => String(t || ""),
    composing: () => false, api, store, toast: () => {},
  };

  class FakeDate extends Date {
    static now() { return nowFn(); }
  }

  class FakeBroadcastChannel {
    constructor(name) { this.name = name; this.handlers = []; if (bus) bus.push(this); }
    addEventListener(type, fn) { if (type === "message") this.handlers.push(fn); }
    postMessage(data) {
      if (!bus) return;
      for (const peer of bus) if (peer !== this && peer.name === this.name) for (const fn of peer.handlers) fn({ data });
    }
  }

  const registeredFns = [];
  const doc = {
    visibilityState: "visible",
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
  };
  const sandbox = {
    duomuApp: { register(fn) { registeredFns.push(fn); } },
    window: {}, document: doc,
    localStorage: { getItem: () => lang, setItem() {} },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN" },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    BroadcastChannel: enableBroadcast ? FakeBroadcastChannel : undefined,
    history: { state: {}, replaceState() {}, back() {} }, matchMedia: () => ({ matches: false }),
    CSS: { escape: (s) => String(s) }, URLSearchParams, Date: FakeDate,
    setTimeout: timers.setTimeout, clearTimeout: timers.clearTimeout, setInterval: () => 0,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(i18nCore, sandbox);
  vm.runInNewContext(i18nEn, sandbox);
  vm.runInNewContext(i18nServer, sandbox);
  vm.runInNewContext(rendererSrc, sandbox);
  const realRender = sandbox.window.duomuHeaderStatus.render;
  sandbox.window.duomuHeaderStatus = {
    render(slots, opts) {
      lastRenderedHTML = realRender(slots, opts);
      return lastRenderedHTML;
    },
  };

  vm.runInNewContext(cacheSrc, sandbox);
  vm.runInNewContext(src, sandbox);
  const gens = registeredFns.map((fn) => fn(shared));
  const exports = {};
  for (const g of gens) {
    const modExports = g.next().value || {};
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(modExports));
    Object.defineProperties(exports, Object.getOwnPropertyDescriptors(modExports));
  }
  for (const g of gens) g.next();

  const peerEntry = {
    onStorage(ev) {
      for (const fn of (winListeners.get("storage") || [])) fn(ev);
    },
  };
  if (storagePeers) storagePeers.push(peerEntry);

  return {
    exports,
    shared,
    storage,
    timers,
    triggerVisibility(state = "visible") {
      doc.visibilityState = state;
      for (const fn of (docListeners.get("visibilitychange") || [])) fn();
    },
    get lastRenderedHTML() { return lastRenderedHTML; },
  };
}

const SAMPLE_USAGE_SLOT = {
  id: "usage", name: "订阅用量", state: "ok",
  status: {
    title: "订阅用量", compact: "Claude · 5H 82% · 7D 90%", subline: "5H 82% · 7D 90%",
    items: [{ label: "Claude", value: "" }, { label: "5H", value: "82%", percent: 82 }, { label: "7D", value: "90%", percent: 90 }],
    sections: [{
      title: "订阅额度",
      rows: [{ label: "Claude", meters: [{ label: "5H", value: "剩 82%", percent: 82 }, { label: "7D", value: "剩 90%", percent: 90 }] }],
    }],
  },
};

const cacheVals = (s) => [...s.entries()].filter(([k]) => k === "header-status-cache" || k.startsWith("header-status-cache.")).map(([, v]) => v);
const hasCache = (s) => cacheVals(s).length > 0;
const getCacheRaw = (s) => cacheVals(s)[0];

for (const enableBroadcast of [true, false]) {
  test(`P1#1 async login/pair blocks old-cookie write-back in ${enableBroadcast ? "BroadcastChannel" : "storage-only"} mode`, async () => {
    const now = 1_760_000_000_000;
    const sharedStorage = new Map();
    const storagePeers = [];
    const bus = [];

    let resolveTabA;
    const tabA = loadHeaderStatusTab({
      storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now,
      api: () => new Promise((r) => { resolveTabA = r; }),
    });
    const tabB = loadHeaderStatusTab({
      storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now,
      api: async () => ({ slots: [] }),
    });

    // Tab B starts async login (before /api/login returns new Set-Cookie).
    const sw = tabB.exports.beginHeaderStatusAuthSwitch();
    assert.equal(hasCache(sharedStorage), false);

    // While B's login is pending, Tab A launches a refresh carrying the OLD cookie.
    const tabAFetch = tabA.exports.fetchHeaderStatus({ fresh: true });

    // Tab B completes login (new cookie set) and settles auth switch.
    tabB.exports.endHeaderStatusAuthSwitch(sw);

    // Tab A's old-cookie response resolves after B finished switching cookie.
    resolveTabA({ slots: [SAMPLE_USAGE_SLOT] });
    await tabAFetch;

    assert.equal(hasCache(sharedStorage), false);
    assert.equal(tabA.exports.hdrStatus.slots.length, 0);

    // Tab C cold-boots with hanging fetch: must NOT hydrate any old quota.
    const tabC = loadHeaderStatusTab({
      storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now,
      api: () => new Promise(() => {}),
    });
    tabC.exports.fetchHeaderStatus();
    assert.equal(tabC.exports.hdrStatus.slots.length, 0);

    // Also test A's old-cookie response resolving BEFORE B finishes login.
    const sw2 = tabB.exports.beginHeaderStatusAuthSwitch();
    let resolveTabA2;
    tabA.shared.api = () => new Promise((r) => { resolveTabA2 = r; });
    const tabAFetch2 = tabA.exports.fetchHeaderStatus({ fresh: true });
    resolveTabA2({ slots: [SAMPLE_USAGE_SLOT] });
    await tabAFetch2;
    assert.equal(hasCache(sharedStorage), false);
    assert.equal(tabA.exports.hdrStatus.slots.length, 0);
    tabB.exports.endHeaderStatusAuthSwitch(sw2);

    // After auth switch settles, fresh requests persist normally.
    tabB.shared.api = async () => ({ slots: [SAMPLE_USAGE_SLOT] });
    await tabB.exports.fetchHeaderStatus({ fresh: true });
    assert.equal(hasCache(sharedStorage), true);
  });

  test(`R1#1 concurrent login+pair completing out of order still invalidates Tab 3 old-cookie fetch in ${enableBroadcast ? "BroadcastChannel" : "storage-only"} mode`, async () => {
    const now = 1_760_000_000_000;
    const sharedStorage = new Map();
    const storagePeers = [];
    const bus = [];

    const tab1 = loadHeaderStatusTab({ storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now, api: async () => ({ slots: [] }) });
    const tab2 = loadHeaderStatusTab({ storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now, api: async () => ({ slots: [] }) });
    let resolveTab3;
    const tab3 = loadHeaderStatusTab({
      storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now,
      api: () => new Promise((r) => { resolveTab3 = r; }),
    });

    // Tab 1 starts login; Tab 2 starts pair concurrently.
    const swLogin = tab1.exports.beginHeaderStatusAuthSwitch();
    const swPair = tab2.exports.beginHeaderStatusAuthSwitch();

    // Tab 2 (pair) finishes FIRST; Tab 1 (login) is still pending!
    tab2.exports.endHeaderStatusAuthSwitch(swPair);
    const genAfterPair = tab1.shared.hsCache.readAuthGen(tab1.shared.store);

    // Tab 3 fires usage fetch with pair cookie while Tab 1 login is still in flight.
    const tab3Fetch = tab3.exports.fetchHeaderStatus({ fresh: true });

    // Tab 1 (login) finishes LAST (overwriting browser cookie): MUST bump authGen!
    tab1.exports.endHeaderStatusAuthSwitch(swLogin);
    assert.notEqual(tab1.shared.hsCache.readAuthGen(tab1.shared.store), genAfterPair);

    // Tab 3's response resolves -> MUST be dropped and NOT persisted.
    resolveTab3({ slots: [SAMPLE_USAGE_SLOT] });
    await tab3Fetch;
    assert.equal(hasCache(sharedStorage), false);
    assert.equal(tab3.exports.hdrStatus.slots.length, 0);

    // Tab 4 cold-boots with hanging fetch -> zero leaked old quota.
    const tab4 = loadHeaderStatusTab({ storage: sharedStorage, storagePeers, bus, enableBroadcast, nowFn: () => now, api: () => new Promise(() => {}) });
    tab4.exports.fetchHeaderStatus();
    assert.equal(tab4.exports.hdrStatus.slots.length, 0);
  });
}

test("P1#4 hanging fetch past 30m TTL evicts localStorage, memory, and open drawer via visibilitychange and TTL timer", () => {
  const savedAt = 1_760_000_000_000;
  let now = savedAt + 29 * 60_000;
  const seedStorage = () => new Map([[
    "header-status-cache",
    JSON.stringify({ v: 2, authGen: "0", savedAt, slot: SAMPLE_USAGE_SLOT }),
  ]]);

  // Subcase A: visibilitychange at +32m while fetch is still hanging.
  const storageA = seedStorage();
  const envA = loadHeaderStatusTab({ storage: storageA, nowFn: () => now, api: () => new Promise(() => {}) });
  envA.exports.fetchHeaderStatus();
  envA.exports.hdrStatus.openId = "usage";
  envA.exports.renderHeaderStatus();
  assert.equal(hasCache(storageA), true);
  assert.match(envA.lastRenderedHTML, /82%/);

  now = savedAt + 32 * 60_000;
  envA.triggerVisibility("visible");
  assert.equal(hasCache(storageA), false);
  assert.equal(envA.exports.hdrStatus.slotSavedAt.has("usage"), false);
  assert.equal(envA.exports.hdrStatus.slots[0].state, "error");
  assert.equal(envA.lastRenderedHTML.includes("82%"), false);
  assert.equal(envA.lastRenderedHTML.includes("90%"), false);

  now = savedAt + 29 * 60_000;
  const storageB = seedStorage();
  const envB = loadHeaderStatusTab({ storage: storageB, nowFn: () => now, api: () => new Promise(() => {}) });
  envB.exports.fetchHeaderStatus();
  envB.exports.hdrStatus.openId = "usage";
  envB.exports.renderHeaderStatus();
  assert.equal(envB.timers.size > 0, true);

  now = savedAt + 30 * 60_000 + 1000;
  envB.timers.fireAll();
  assert.equal(hasCache(storageB), false);
  assert.equal(envB.exports.hdrStatus.slotSavedAt.has("usage"), false);
  assert.equal(envB.exports.hdrStatus.slots[0].state, "error");
  assert.equal(envB.lastRenderedHTML.includes("82%"), false);
});

test("R1#4 Tab A local TTL expiry evicts only Tab A and preserves Tab B freshly refreshed shared cache", async () => {
  const savedAt = 1_760_000_000_000;
  let now = savedAt + 29 * 60_000;
  const freshSlot = {
    ...SAMPLE_USAGE_SLOT,
    status: {
      ...SAMPLE_USAGE_SLOT.status,
      compact: "Claude · 5H 86% · 7D 91%",
      items: [{ label: "Claude", value: "" }, { label: "5H", value: "86%", percent: 86 }],
      sections: [{ title: "订阅额度", rows: [{ label: "Claude", meters: [{ label: "5H", value: "剩 86%", percent: 86 }] }] }],
    },
  };
  const sharedStorage = new Map([[
    "header-status-cache",
    JSON.stringify({ v: 2, authGen: "0", savedAt, slot: SAMPLE_USAGE_SLOT }),
  ]]);

  const tabA = loadHeaderStatusTab({ storage: sharedStorage, nowFn: () => now, api: () => new Promise(() => {}) });
  tabA.exports.fetchHeaderStatus();
  tabA.exports.hdrStatus.openId = "usage";
  tabA.exports.renderHeaderStatus();
  assert.equal(tabA.lastRenderedHTML.includes("82%"), true);

  // Tab B refreshes and persists fresh 86% at +29m30s.
  now = savedAt + 29 * 60_000 + 30_000;
  const tabB = loadHeaderStatusTab({ storage: sharedStorage, nowFn: () => now, api: async () => ({ slots: [freshSlot] }) });
  await tabB.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(getCacheRaw(sharedStorage).includes("86%"), true);

  // Advance past Tab A's 30m TTL (+32m): Tab A evicts its own drawer, but shared 86% stays!
  now = savedAt + 32 * 60_000;
  tabA.triggerVisibility("visible");
  assert.equal(tabA.exports.hdrStatus.slots[0].state, "error");
  assert.equal(tabA.lastRenderedHTML.includes("82%"), false);
  assert.equal(hasCache(sharedStorage), true);
  assert.equal(getCacheRaw(sharedStorage).includes("86%"), true);

  // Tab C cold-boots with hanging fetch and hydrates Tab B's fresh 86%.
  const tabC = loadHeaderStatusTab({ storage: sharedStorage, nowFn: () => now, api: () => new Promise(() => {}) });
  tabC.exports.fetchHeaderStatus();
  tabC.exports.hdrStatus.openId = "usage";
  tabC.exports.renderHeaderStatus();
  assert.equal(tabC.lastRenderedHTML.includes("86%"), true);
});

test("P1#5 browser cache strips account email sublabels while live view still renders them", async () => {
  const now = 1_760_000_000_000;
  const email = "alice.secret@example.com";
    const slotWithEmail = {
    ...SAMPLE_USAGE_SLOT,
    status: {
      ...SAMPLE_USAGE_SLOT.status,
      sections: [
        ...SAMPLE_USAGE_SLOT.status.sections,
        {
          title: "node-m", icon: "machine",
          rows: [
            { label: "Claude", sublabel: email, value: "12k tok" },
            { label: "Group", folded_rows: [{ label: "Nested", sublabel: email, value: "1k tok" }] },
          ],
        },
      ],
    },
  };

  const storage = new Map();
  const env = loadHeaderStatusTab({ storage, nowFn: () => now, api: async () => ({ slots: [slotWithEmail] }) });
  await env.exports.fetchHeaderStatus({ fresh: true });
  env.exports.hdrStatus.openId = "usage";
  env.exports.renderHeaderStatus();
  assert.equal(env.lastRenderedHTML.includes(email), true);

  const persistedRaw = getCacheRaw(storage);
  assert.equal(typeof persistedRaw, "string");
  assert.equal(persistedRaw.includes(email), false);
  assert.equal(persistedRaw.includes("82%"), true);

  const legacyStorage = new Map([["header-status-cache", JSON.stringify({ v: 2, authGen: "0", savedAt: now, slot: slotWithEmail })]]);
  const envLegacy = loadHeaderStatusTab({ storage: legacyStorage, nowFn: () => now, api: () => new Promise(() => {}) });
  envLegacy.exports.fetchHeaderStatus();
  envLegacy.exports.hdrStatus.openId = "usage";
  envLegacy.exports.renderHeaderStatus();
  assert.equal(envLegacy.lastRenderedHTML.includes(email), false);
  assert.equal(envLegacy.lastRenderedHTML.includes("82%"), true);
  assert.equal(legacyStorage.has("header-status-cache"), false);
  const migratedRaw = getCacheRaw(legacyStorage);
  assert.equal(typeof migratedRaw, "string");
  assert.equal(migratedRaw.includes(email), false);
  const migratedObj = JSON.parse(migratedRaw);
  assert.equal(migratedObj.authGen, "0");
  assert.equal(migratedObj.savedAt, now);
});

test("P1#6 English desktop and mobile drawers localize monthly and boost partial-cache labels with zero Chinese", async () => {
  const now = 1_760_000_000_000;
  const codexMonthlySlot = {
    id: "usage", name: "订阅用量", state: "ok",
    status: {
      title: "订阅用量", compact: "Codex · 5H 85% · 月 60% · 部分缓存", subline: "5H 85% · 月 60% · 部分缓存",
      items: [
        { label: "Codex", value: "" },
        { label: "5H", value: "85%", percent: 85, tooltip: "Codex 5H：剩余 85%（已用 15%）" },
        { label: "月", value: "60%", percent: 60, tooltip: "Codex 月：剩余 60%（已用 40%）· 缓存 4h 前" },
      ],
      sections: [{
        title: "订阅额度",
        rows: [{
          label: "Codex", badges: [{ text: "Pro" }, { text: "可用", tone: "ok" }, { text: "部分缓存", tone: "muted" }],
          detail: "部分窗口使用缓存（月 4h 前）",
          meters: [{ label: "5H", value: "剩 85%", percent: 85 }, { label: "月", value: "剩 60%", sub: "缓存 4h 前", percent: 60 }],
        }],
      }],
    },
  };

  for (const narrow of [false, true]) {
    const env = loadHeaderStatusTab({
      narrow,
      lang: "en",
      nowFn: () => now,
      api: async () => ({ slots: [codexMonthlySlot] }),
    });
    await env.exports.fetchHeaderStatus({ fresh: true });
    env.exports.hdrStatus.openId = "usage";
    env.exports.renderHeaderStatus();
    const html = env.lastRenderedHTML;
    assert.equal(html.includes("Partial cache (Month 4h ago)"), true, `narrow=${narrow} missing localized partial cache`);
    assert.equal(html.includes("Codex Month: 60% left (40% used) · Cached 4h ago"), true, `narrow=${narrow} missing localized tooltip`);
    assert.equal(html.includes("Month 60%"), true, `narrow=${narrow} missing localized compact month label`);
    const visibleHtml = html.replace(/\sdata-hs-(?:sec-box|key)="[^"]*"/g, "");
    assert.equal(/[\u4e00-\u9fff]/.test(visibleHtml), false, `narrow=${narrow} leaked Chinese in: ${visibleHtml}`);
  }

  // Also check multi-window & no-age & boost/reset/stale variants directly.
  const i18nCore = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
  const i18nEn = readFileSync(new URL("../../web/i18n-core.js", import.meta.url), "utf8");
  const i18nServer = readFileSync(new URL("../../web/i18n-server.js", import.meta.url), "utf8");
  const ctx = { globalThis: {}, localStorage: { getItem: () => "en", setItem() {} }, navigator: { language: "en-US" } };
  ctx.globalThis = ctx;
  vm.runInNewContext(i18nCore, ctx);
  vm.runInNewContext(i18nServer, ctx);
  const lq = ctx.DuomuI18n.localizeQuotaText;
  const extra = [
    ["部分窗口使用缓存（月 4h 前）", "Partial cache (Month 4h ago)"],
    ["部分窗口使用缓存（7D 4h 前、月 2h 前、加量 30m 前）", "Partial cache (7D 4h ago, Month 2h ago, Boost 30m ago)"],
    ["部分窗口使用缓存（月）", "Partial cache (Month)"],
    ["Codex 月", "Codex Month"],
    ["Claude 加量", "Claude Boost"],
    ["月 已重置", "Month reset"],
    ["月 待刷新", "Month stale"],
    ["Codex 月：缓存已过期，等待刷新", "Codex Month: Cache expired, waiting to refresh"],
  ];
  for (const [input, expected] of extra) {
    const out = lq(input);
    assert.equal(out, expected);
    assert.equal(/[\u4e00-\u9fff]/.test(out), false);
  }
});

test("P1#1 app-auth-state login() and pair() bracket fetch with pending auth switch and settle afterward", async () => {
  const authSrc = readFileSync(new URL("../../web/app-auth-state.js", import.meta.url), "utf8");
  const events = [];
  let resolveFetch;
  const noopEl = { addEventListener() {}, hidden: true, textContent: "", value: "", focus() {} };
  const registered = [];
  const sandbox = {
    duomuApp: { register(fn) { registered.push(fn); } },
    duomuChatUnread: { create: () => ({ read: {}, receive() {}, follow: () => false, seeLatest() {} }) },
    document: { hidden: false, addEventListener() {} },
    navigator: { userAgent: "Mozilla/5.0 Chrome/130.0" },
    fetch: (url) => { events.push("fetch:" + url); return new Promise((r) => { resolveFetch = r; }); },
    localStorage: {}, location: { reload() {} }, setTimeout, clearTimeout,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(authSrc, sandbox);
  const shared = {
    $: () => noopEl,
    beginHeaderStatusAuthSwitch: () => { events.push("begin"); return "pending:1"; },
    endHeaderStatusAuthSwitch: (g) => { events.push("end:" + g); },
    resetHeaderStatus: () => events.push("reset"),
    resetTaskPanel: () => {}, dropSnap: () => {}, workbench: { close() {}, clearAnswers() {} },
    sharePicker: { auth() {} }, remote: new Map(), store: { get: () => null, del() {}, set() {} }, draftStorage: { clear: async () => {}, newID: () => "id" },
  };
  const g = registered[0](shared);
  const exp = g.next().value;
  g.next();
  const lp = exp.login("tok");
  assert.deepEqual(events, ["begin", "fetch:/api/login"]);
  resolveFetch({ ok: true });
  await lp;
  assert.deepEqual(events, ["begin", "fetch:/api/login", "end:pending:1"]);
  events.length = 0;
  const pp = exp.pair("ABCD2345");
  assert.deepEqual(events, ["begin", "fetch:/api/pair"]);
  resolveFetch({ ok: false, json: async () => ({ error: "bad" }) });
  await assert.rejects(pp);
  assert.deepEqual(events, ["begin", "fetch:/api/pair", "end:pending:1"]);
});
