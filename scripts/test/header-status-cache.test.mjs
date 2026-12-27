import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function loadHeaderStatusModule({
  api,
  storage = new Map(),
  bus = null,
  booted = true,
  draftsSignedOut = false,
  view = "collie",
  model = "gemini-3-flash",
  nowFn = () => Date.now(),
} = {}) {
  const cacheSrc = readFileSync(new URL("../../web/app-header-status-cache.js", import.meta.url), "utf8");
  const src = readFileSync(new URL("../../web/app-header-status.js", import.meta.url), "utf8");
  const rendererSrc = readFileSync(new URL("../../web/header_status.js", import.meta.url), "utf8");
  const listeners = new Map();
  let renderCount = 0;
  let lastRenderedHTML = "";
  const toastCalls = [];
  let registeredFn = null;

  const store = {
    get(k, d) {
      if (!storage.has(k)) return d;
      try {
        return JSON.parse(storage.get(k));
      } catch {
        return d;
      }
    },
    set(k, v) {
      storage.set(k, JSON.stringify(v));
    },
    del(k) {
      storage.delete(k);
    },
    keys(prefix = "") {
      return [...storage.keys()].filter((k) => k.startsWith(prefix));
    },
  };

  const shared = {
    GLYPHS: { claude: "", codex: "", agy: "" },
    ico: () => "",
    narrow: () => false,
    taskPanel: { hidden: true },
    taskDock: { pinned: false },
    toggleTaskPanel: () => {},
    layerStep: () => {},
    navCur: 0,
    $: () => null,
    $$: () => [{ closest: () => null }],
    find: () => null,
    ext: [],
    extCur: "",
    view,
    booted,
    draftsSignedOut,
    lastRouterModel: model,
    lastRouter: { model },
    when: (t) => String(t || ""),
    composing: () => false,
    api,
    store,
    toast: (msg, tone) => toastCalls.push({ msg, tone }),
  };

  class FakeDate extends Date {
    static now() {
      return nowFn();
    }
  }

  class FakeBroadcastChannel {
    constructor(name) {
      this.name = name;
      this.handlers = [];
      if (bus) bus.push(this);
    }
    addEventListener(type, fn) {
      if (type === "message") this.handlers.push(fn);
    }
    postMessage(data) {
      if (!bus) return;
      for (const peer of bus) {
        if (peer !== this && peer.name === this.name) {
          for (const fn of peer.handlers) fn({ data });
        }
      }
    }
  }

  const registeredFns = [];
  const sandbox = {
    duomuApp: {
      register(fn) {
        registeredFns.push(fn);
      },
    },
    window: {},
    document: {
      visibilityState: "visible",
      addEventListener(type, fn) {
        listeners.set(type, fn);
      },
    },
    addEventListener(type, fn) {
      listeners.set("win:" + type, fn);
    },
    BroadcastChannel: FakeBroadcastChannel,
    history: { state: {}, replaceState() {}, back() {} },
    matchMedia: () => ({ matches: false }),
    URLSearchParams,
    Date: FakeDate,
    setTimeout,
    clearTimeout,
    setInterval: () => 0,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(rendererSrc, sandbox);
  const realRender = sandbox.window.duomuHeaderStatus.render;
  sandbox.window.duomuHeaderStatus = {
    render(slots, opts) {
      renderCount++;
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
  return {
    exports,
    shared,
    storage,
    get renderCount() { return renderCount; },
    get lastRenderedHTML() { return lastRenderedHTML; },
    toastCalls,
  };
}

const GOOD_USAGE_SLOT = {
  id: "usage",
  name: "订阅用量",
  state: "ok",
  status: {
    title: "订阅用量",
    compact: "Gemini · 5H 82% · 7D 90%",
    subline: "5H 82% · 7D 90%",
    items: [
      { label: "Gemini", value: "" },
      { label: "5H", value: "82%", percent: 82 },
      { label: "7D", value: "90%", percent: 90 },
    ],
    sections: [{
      title: "订阅额度",
      rows: [{
        label: "Gemini",
        meters: [
          { label: "5H", value: "剩 82%", percent: 82 },
          { label: "7D", value: "剩 90%", percent: 90 },
        ],
      }],
    }],
  },
};

const CONFIRMED_EMPTY_USAGE = {
  id: "usage",
  name: "订阅用量",
  state: "ok",
  status: {
    title: "订阅用量",
    compact: "用量 · 未检测到订阅",
    items: [{ label: "用量", value: "未检测到登录", tone: "muted" }],
  },
};

const cacheValues = (storage) => [...storage.entries()]
  .filter(([k]) => k === "header-status-cache" || k.startsWith("header-status-cache."))
  .map(([, v]) => v);
const hasCache = (storage) => cacheValues(storage).length > 0;
const getCacheRaw = (storage) => cacheValues(storage)[0];

test("degraded retain and network reject both enforce 30m TTL and never renew savedAt", async () => {
  let now = 1_760_000_000_000;
  let nextResp = async () => ({ slots: [GOOD_USAGE_SLOT] });
  const env = loadHeaderStatusModule({ api: (url) => nextResp(url), nowFn: () => now });

  await env.exports.fetchHeaderStatus({ fresh: true });
  const persisted = JSON.parse(getCacheRaw(env.storage));
  assert.equal(persisted.v, 2);
  assert.equal(persisted.savedAt, now);

  // Network error at +29m keeps cached copy with 缓存 marker and original savedAt.
  now += 29 * 60_000;
  nextResp = async () => { throw new Error("network down"); };
  await env.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(env.exports.hdrStatus.slots[0].state, "ok");
  assert.match(env.exports.hdrStatus.slots[0].status.compact, /缓存/);
  assert.equal(JSON.parse(getCacheRaw(env.storage)).savedAt, persisted.savedAt);

  // Network error at +31m (>30m TTL): deletes storage AND evicts stale 5H/7D from memory & rendered DOM.
  now += 2 * 60_000;
  await env.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(env.storage), false);
  assert.equal(env.exports.hdrStatus.slots[0].state, "error");
  assert.equal(env.exports.hdrStatus.slots[0].status, undefined);
  assert.equal(env.lastRenderedHTML.includes("82%"), false);
});

test("repeated Hub all-cached state=ok responses never advance browser savedAt past original capture time", async () => {
  let now = 1_760_000_000_000;
  const originalCapturedAt = new Date(now - 5 * 60_000).toISOString();
  const serverCachedSlot = {
    id: "usage",
    name: "订阅用量",
    state: "ok",
    status: {
      title: "订阅用量",
      compact: "Claude · 5H 80% · 7D 60% · 缓存",
      subline: "5H 80% · 7D 60% · 缓存",
      updated_at: originalCapturedAt,
      items: [
        { label: "Claude", value: "" },
        { label: "5H", value: "80%", percent: 80 },
        { label: "7D", value: "60%", percent: 60 },
      ],
      sections: [{
        title: "订阅额度",
        rows: [{
          label: "Claude",
          badges: [{ text: "缓存", tone: "muted" }],
          detail: "使用缓存（5m 前）· 用量接口限流，已自动退避",
          meters: [
            { label: "5H", value: "剩 80%", percent: 80 },
            { label: "7D", value: "剩 60%", percent: 60 },
          ],
        }],
      }],
    },
  };

  const env = loadHeaderStatusModule({ api: async () => ({ slots: [serverCachedSlot] }), nowFn: () => now });
  await env.exports.fetchHeaderStatus({ fresh: true });
  const firstSaved = JSON.parse(getCacheRaw(env.storage));
  assert.equal(firstSaved.savedAt, Date.parse(originalCapturedAt));

  // Second poll 31 minutes later with identical Hub-cached payload -> savedAt must NOT advance; expired cache cleared.
  now += 31 * 60_000;
  await env.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(env.storage), false);
});

test("confirmed empty clears localStorage and cross-tab auth switch blocks stale Tab A write-back", async () => {
  const now = 1_760_000_000_000;
  const sharedStorage = new Map();
  const bus = [];

  // Tab A sends usage fetch and hangs.
  let resolveTabA;
  const tabA = loadHeaderStatusModule({
    storage: sharedStorage,
    bus,
    nowFn: () => now,
    api: () => new Promise((r) => { resolveTabA = r; }),
  });
  const tabAFetch = tabA.exports.fetchHeaderStatus({ fresh: true });

  // Tab B switches login (?t=) via resetHeaderStatus -> bumps authGen and clears cache.
  const tabB = loadHeaderStatusModule({ storage: sharedStorage, bus, nowFn: () => now, api: async () => ({ slots: [] }) });
  tabB.exports.resetHeaderStatus();
  assert.equal(hasCache(sharedStorage), false);

  // Tab A's pre-switch request finally resolves -> MUST be dropped and NOT written back!
  resolveTabA({ slots: [GOOD_USAGE_SLOT] });
  await tabAFetch;
  assert.equal(hasCache(sharedStorage), false);
  assert.equal(tabA.exports.hdrStatus.slots.length, 0);

  // Tab C cold-boots with hanging fetch -> sees ZERO leaked old quota.
  const tabC = loadHeaderStatusModule({ storage: sharedStorage, bus, nowFn: () => now, api: () => new Promise(() => {}) });
  tabC.exports.fetchHeaderStatus();
  assert.equal(tabC.exports.hdrStatus.slots.length, 0);

  // Confirmed empty response clears cache cleanly.
  let nextResp = async () => ({ slots: [GOOD_USAGE_SLOT] });
  const env = loadHeaderStatusModule({ storage: sharedStorage, bus, nowFn: () => now, api: (u) => nextResp(u) });
  await env.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(sharedStorage), true);
  nextResp = async () => ({ slots: [CONFIRMED_EMPTY_USAGE] });
  await env.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(sharedStorage), false);
});

test("corrupted JSON, scalar object payloads, and nested folded_rows are rejected and deleted without throwing", () => {
  const now = 1_760_000_000_000;
  const badPayloads = [
    JSON.stringify({ v: 2, authGen: "0", savedAt: now, slot: { id: "usage", state: "ok", status: { compact: { toString: null }, items: [{ label: "5H", value: "80%", percent: 80 }] } } }),
    JSON.stringify({ v: 2, authGen: "0", savedAt: now, slot: { id: "usage", state: "ok", status: { sections: [{ title: "订阅额度", rows: [{ label: "Claude", detail: { toString: null } }] }] } } }),
    JSON.stringify({ v: 2, authGen: "0", savedAt: now, slot: { id: "usage", state: "ok", status: { sections: [{ title: "订阅额度", rows: [{ label: "Claude", folded_rows: [{ label: "Sub", folded_rows: [null] }] }] }] } } }),
    JSON.stringify({ v: 2, authGen: "0", savedAt: now, slot: { id: "usage", state: "ok", status: { sections: [{ rows: [null] }] } } }),
    JSON.stringify({ v: 2, authGen: "wrong-gen", savedAt: now, slot: GOOD_USAGE_SLOT }),
    JSON.stringify({ v: 2, authGen: "0", savedAt: now - 40 * 60_000, slot: GOOD_USAGE_SLOT }),
    "{bad-json",
  ];

  for (const raw of badPayloads) {
    const storage = new Map([["header-status-cache", raw]]);
    const env = loadHeaderStatusModule({ storage, nowFn: () => now, api: () => new Promise(() => {}) });
    assert.doesNotThrow(() => env.exports.fetchHeaderStatus());
    assert.equal(env.exports.hdrStatus.slots.length, 0);
    assert.equal(hasCache(storage), false);
  }
});

test("i18n localizes all cache, parse-error, and node-failure details in English with zero Chinese residuals", () => {
  const i18nCore = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
  const i18nServer = readFileSync(new URL("../../web/i18n-server.js", import.meta.url), "utf8");
  const ctx = {
    globalThis: {},
    localStorage: { getItem: () => "en", setItem() {} },
    navigator: { language: "en-US" },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(i18nCore, ctx);
  vm.runInNewContext(i18nServer, ctx);
  const lq = ctx.DuomuI18n.localizeQuotaText;

  const cases = [
    ["缓存", "Cached"],
    ["部分缓存", "Partial cache"],
    ["用量 · 暂不可用", "Usage · Unavailable"],
    ["Claude · 5H 待刷新 · 7D 已重置 · 缓存", "Claude · 5H stale · 7D reset · Cached"],
    ["Claude · 5H 80% · 7D 60% · 部分缓存", "Claude · 5H 80% · 7D 60% · Partial cache"],
    ["部分窗口使用缓存（7D 4h 前）", "Partial cache (7D 4h ago)"],
    ["使用缓存（4h 前）· 用量接口返回格式无法解析", "Cached (4h ago) · Unable to parse usage API response"],
    ["使用缓存（2h 前）· 模型额度返回格式无法解析", "Cached (2h ago) · Unable to parse model quota response"],
    ["使用缓存（10m 前）· 构造查询请求失败", "Cached (10m ago) · Failed to build usage request"],
    ["使用缓存（10m 前）· 未能连接 Antigravity 用量接口", "Cached (10m ago) · Unable to reach Antigravity usage API"],
    ["使用缓存（10m 前）· 本地凭据读取失败", "Cached (10m ago) · Failed to read local credentials"],
    ["使用缓存（4h 前）· 节点读取超时或隧道断开", "Cached (4h ago) · Node read timed out or tunnel disconnected"],
    ["使用本地会话快照（在线接口不可达）", "Using local session snapshot (online API unreachable)"],
    ["使用缓存：用量接口返回 HTTP 502", "Cached: Usage API returned HTTP 502"],
  ];

  for (const [input, expected] of cases) {
    const out = lq(input);
    assert.equal(out, expected);
    assert.equal(/[\u4e00-\u9fff]/.test(out), false, `Chinese residual in "${out}" for input "${input}"`);
  }
});

test("stale manual force-refresh error banner clears on subsequent silent poll, other-slot refresh, and network error warm-cache fallback", async () => {
  let now = 1_760_000_000_000;
  let nextResp = async () => ({ slots: [GOOD_USAGE_SLOT] });
  const env = loadHeaderStatusModule({ api: (url) => nextResp(url), nowFn: () => now });

  // 1. Seed warm usage slot (82%).
  await env.exports.fetchHeaderStatus({ fresh: false, silent: true });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, undefined);
  assert.equal(env.lastRenderedHTML.includes("hs-err"), false);

  // 2. Manual force refresh of usage times out -> warm cache kept AND timeout banner shown.
  now += 5_000;
  nextResp = async () => ({
    slots: [{ id: "usage", name: "订阅用量", state: "error", error: "强制刷新超时，请稍后重试" }],
  });
  await env.exports.fetchHeaderStatus({ fresh: true, silent: false, slotId: "usage" });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, "强制刷新超时，请稍后重试");
  assert.equal(env.lastRenderedHTML.includes("hs-err"), true);
  assert.equal(env.lastRenderedHTML.includes("82%"), true);

  // 3. Subsequent 60s silent background poll still gets state="error" -> warm cache kept, stale red banner cleared.
  now += 60_000;
  nextResp = async () => ({
    slots: [{ id: "usage", name: "订阅用量", state: "error", error: "暂不可达，稍后自动重试" }],
  });
  await env.exports.fetchHeaderStatus({ fresh: false, silent: true });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, undefined, "silent poll fallback must strip stale manual-refresh error");
  assert.equal(env.lastRenderedHTML.includes("hs-err"), false, "rendered panel must drop stale .hs-err banner");
  assert.equal(env.lastRenderedHTML.includes("82%"), true, "warm cached quota must remain visible");

  // 4. Manual force refresh of ANOTHER slot ("other") must not attach usage's error banner and must clear any prior stale error on usage.
  now += 5_000;
  nextResp = async () => ({
    slots: [{ id: "usage", name: "订阅用量", state: "error", error: "强制刷新超时，请稍后重试" }],
  });
  await env.exports.fetchHeaderStatus({ fresh: true, silent: false, slotId: "usage" });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, "强制刷新超时，请稍后重试");

  now += 5_000;
  nextResp = async () => ({
    slots: [
      { id: "usage", name: "订阅用量", state: "error", error: "后台暂不可用" },
      { id: "other", name: "其他", state: "ok", status: { title: "其他", compact: "OK", items: [{ label: "状态", value: "OK" }] } },
    ],
  });
  await env.exports.fetchHeaderStatus({ fresh: true, silent: false, slotId: "other" });
  const usageAfterOther = env.exports.hdrStatus.slots.find((s) => s.id === "usage");
  assert.equal(usageAfterOther?.status?.error, undefined, "refreshing another slot must not leave or attach error on usage");

  // 5. Network reject (.catch) after a manual timeout also strips stale error while preserving warm cache.
  now += 5_000;
  nextResp = async () => ({
    slots: [{ id: "usage", name: "订阅用量", state: "error", error: "强制刷新超时，请稍后重试" }],
  });
  await env.exports.fetchHeaderStatus({ fresh: true, silent: false, slotId: "usage" });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, "强制刷新超时，请稍后重试");

  now += 60_000;
  nextResp = async () => { throw new Error("network down"); };
  await env.exports.fetchHeaderStatus({ fresh: false, silent: true });
  assert.equal(env.exports.hdrStatus.slots[0]?.status?.error, undefined, "network fallback must strip stale manual-refresh error");
  assert.equal(env.lastRenderedHTML.includes("hs-err"), false);
  assert.equal(env.lastRenderedHTML.includes("82%"), true);
});
