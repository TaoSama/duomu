import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function createAsyncLocks() {
  const queues = new Map();
  return {
    request(name, fn) {
      const prev = queues.get(name) || Promise.resolve();
      let release;
      const tail = new Promise((r) => { release = r; });
      const next = prev.then(() => tail);
      queues.set(name, next);
      return prev.then(async () => {
        try { return await fn(); } finally { release(); }
      });
    },
    drain(name) {
      return queues.get(name) || Promise.resolve();
    },
  };
}

function loadTab({ storage, locks = null, nowFn = () => Date.now(), randFn = () => Math.random(), api = async () => ({ slots: [] }), onStorageOp = null } = {}) {
  const cacheSrc = readFileSync(new URL("../../web/app-header-status-cache.js", import.meta.url), "utf8");
  const src = readFileSync(new URL("../../web/app-header-status.js", import.meta.url), "utf8");
  const rendererSrc = readFileSync(new URL("../../web/header_status.js", import.meta.url), "utf8");
  let lastHTML = "";

  const store = {
    get(k, d) {
      onStorageOp?.("get", k);
      if (!storage.has(k)) return d;
      try { return JSON.parse(storage.get(k)); } catch { return d; }
    },
    set(k, v) {
      onStorageOp?.("set", k, v);
      storage.set(k, JSON.stringify(v));
    },
    del(k) {
      onStorageOp?.("del", k);
      storage.delete(k);
    },
    keys(prefix = "") {
      onStorageOp?.("keys", prefix);
      return [...storage.keys()].filter((k) => k.startsWith(prefix));
    },
  };

  const shared = {
    GLYPHS: { claude: "", codex: "", agy: "" }, ico: () => "", narrow: () => false,
    taskPanel: { hidden: true }, taskDock: { pinned: false }, toggleTaskPanel: () => {},
    layerStep: () => {}, navCur: 0, $: () => null, $$: () => [{ closest: () => null, classList: { remove() {} } }],
    find: () => null, ext: [], extCur: "", view: "collie", booted: true, draftsSignedOut: false,
    lastRouterModel: "claude-opus-4", lastRouter: { model: "claude-opus-4" },
    when: (t) => String(t || ""), composing: () => false, api, store, toast: () => {},
  };

  class FakeDate extends Date { static now() { return nowFn(); } }
  const registeredFns = [];
  const sandbox = {
    duomuApp: { register(fn) { registeredFns.push(fn); } },
    window: {}, document: { visibilityState: "visible", addEventListener() {} },
    navigator: locks ? { locks } : {},
    addEventListener() {}, BroadcastChannel: undefined,
    history: { state: {}, replaceState() {}, back() {} }, matchMedia: () => ({ matches: false }),
    CSS: { escape: (s) => String(s) }, URLSearchParams, Date: FakeDate,
    Math: Object.assign(Object.create(Math), { random: () => randFn() }),
    setTimeout: () => 0, clearTimeout() {}, setInterval: () => 0,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(rendererSrc, sandbox);
  const realRender = sandbox.window.duomuHeaderStatus.render;
  sandbox.window.duomuHeaderStatus = { render(slots, opts) { lastHTML = realRender(slots, opts); return lastHTML; } };
  vm.runInNewContext(cacheSrc, sandbox);
  vm.runInNewContext(src, sandbox);

  const gens = registeredFns.map((fn) => fn(shared));
  const exports = {};
  for (const g of gens) {
    const mod = g.next().value || {};
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(mod));
    Object.defineProperties(exports, Object.getOwnPropertyDescriptors(mod));
  }
  for (const g of gens) g.next();
  return { exports, shared, get lastHTML() { return lastHTML; } };
}

function slotWith(pct, email = "") {
  const sections = [{
    title: "订阅额度",
    rows: [{ label: "Claude", meters: [{ label: "5H", value: `剩 ${pct}%`, percent: pct }] }],
  }];
  if (email) sections.push({ title: "node-m", icon: "machine", rows: [{ label: "Claude", sublabel: email, value: "10k tok" }] });
  return {
    id: "usage", name: "订阅用量", state: "ok",
    status: {
      title: "订阅用量", compact: `Claude · 5H ${pct}%`, subline: `5H ${pct}%`,
      items: [{ label: "Claude", value: "" }, { label: "5H", value: `${pct}%`, percent: pct }],
      sections,
    },
  };
}

const cacheVals = (s) => [...s.entries()].filter(([k]) => k === "header-status-cache" || k.startsWith("header-status-cache.")).map(([, v]) => v);
const hasCache = (s) => cacheVals(s).length > 0;
const getCacheRaw = (s) => cacheVals(s)[0];

test("R2#1 per-switch pending keys prevent Tab A endAuthSwitch from erasing Tab B registration", async () => {
  const now = 1_760_000_000_000;
  const storage = new Map();
  const tabA = loadTab({ storage, nowFn: () => now });
  const tabB = loadTab({ storage, nowFn: () => now });

  const swA = tabA.exports.beginHeaderStatusAuthSwitch();
  let insertedB = false;
  let swB = "";

  // Interleave: right as Tab A deletes its own pending key, Tab B registers swB.
  const origDel = tabA.shared.store.del;
  tabA.shared.store.del = (k) => {
    if (!insertedB && k === "header-status-auth-pending." + swA) {
      insertedB = true;
      swB = tabB.exports.beginHeaderStatusAuthSwitch();
    }
    return origDel(k);
  };
  tabA.exports.endHeaderStatusAuthSwitch(swA);

  assert.equal(insertedB, true);
  assert.equal(tabB.shared.hsCache.isAuthSwitching(tabB.shared.store, now), true);

  // While Tab B is still pending, Tab C cannot persist old-cookie 83% and Tab D cannot hydrate it.
  const tabC = loadTab({ storage, nowFn: () => now, api: async () => ({ slots: [slotWith(83)] }) });
  await tabC.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(storage), false);

  const tabD = loadTab({ storage, nowFn: () => now, api: () => new Promise(() => {}) });
  tabD.exports.fetchHeaderStatus();
  assert.equal(tabD.exports.hdrStatus.slots.length, 0);

  // Once Tab B ends, switching clears cleanly and new writes persist.
  tabB.exports.endHeaderStatusAuthSwitch(swB);
  assert.equal(tabB.shared.hsCache.isAuthSwitching(tabB.shared.store, now), false);
  await tabC.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(storage), true);
});

test("R2#3 Web Locks serialize prune and legacy migration against concurrent Tab B fresh 86% write", async () => {
  const savedAt = 1_760_000_000_000;
  let now = savedAt + 32 * 60_000;
  const locks = createAsyncLocks();

  // Case A: Tab A starts prune while expired 82% is stored, queued behind Tab B's fresh 86% write.
  const storageA = new Map([
    ["header-status-auth-gen", JSON.stringify("g1")],
    ["header-status-cache", JSON.stringify({ v: 2, authGen: "g1", savedAt, slot: slotWith(82) })],
  ]);
  const tabA = loadTab({ storage: storageA, locks, nowFn: () => now });
  const tabB = loadTab({ storage: storageA, locks, nowFn: () => now, api: async () => ({ slots: [slotWith(86)] }) });

  let releaseGate;
  const gate = new Promise((r) => { releaseGate = r; });
  const hold = locks.request("collie-header-status-cache", () => gate);
  const bWrite = tabB.exports.fetchHeaderStatus({ fresh: true });
  const aPrune = tabA.shared.hsCache.pruneExpiredStorage(tabA.shared.store, now);
  releaseGate();
  await Promise.all([hold, bWrite, aPrune, locks.drain("collie-header-status-cache")]);

  assert.equal(hasCache(storageA), true, "Tab A prune must NOT delete Tab B fresh 86%");
  assert.equal(getCacheRaw(storageA).includes("86%"), true);

  // Case B: Tab A reads legacy 82% (with email) and queues migration, while Tab B writes fresh 86% first.
  now = savedAt + 5 * 60_000;
  const storageB = new Map([
    ["header-status-auth-gen", JSON.stringify("g2")],
    ["header-status-cache", JSON.stringify({ v: 2, authGen: "g2", savedAt, slot: slotWith(82, "old@example.com") })],
  ]);
  const tabA2 = loadTab({ storage: storageB, locks, nowFn: () => now, api: () => new Promise(() => {}) });
  const tabB2 = loadTab({ storage: storageB, locks, nowFn: () => now, api: async () => ({ slots: [slotWith(86)] }) });

  let releaseGate2;
  const gate2 = new Promise((r) => { releaseGate2 = r; });
  const hold2 = locks.request("collie-header-status-cache", () => gate2);
  const bWrite2 = tabB2.exports.fetchHeaderStatus({ fresh: true });
  // Tab A cold-hydrates legacy 82% while Tab B's write is queued ahead on the lock.
  tabA2.exports.fetchHeaderStatus();
  releaseGate2();
  await Promise.all([hold2, bWrite2, locks.drain("collie-header-status-cache")]);

  const finalRaw = getCacheRaw(storageB);
  assert.equal(typeof finalRaw, "string");
  assert.equal(finalRaw.includes("86%"), true, "legacy migration must NOT overwrite Tab B fresh 86%");
  assert.equal(finalRaw.includes("old@example.com"), false);
  assert.equal(cacheVals(storageB).every((v) => !v.includes("old@example.com")), true);
});

test("R2#4 successful response missing usage slot clears cache while transient error preserves valid shared cache", async () => {
  const now = 1_760_000_000_000;
  const storage = new Map();
  let nextResp = async () => ({ slots: [slotWith(86)] });
  const tabA = loadTab({ storage, nowFn: () => now, api: () => nextResp() });

  await tabA.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(getCacheRaw(storage).includes("86%"), true);

  // Transient error slot (state="error") keeps valid shared 86% cache.
  nextResp = async () => ({ slots: [{ id: "usage", name: "订阅用量", state: "error", error: "暂不可用" }] });
  await tabA.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(storage), true);
  assert.equal(getCacheRaw(storage).includes("86%"), true);

  // Usage extension disabled -> Hub returns successful { slots: [] } -> MUST remove cache!
  nextResp = async () => ({ slots: [] });
  await tabA.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(hasCache(storage), false);

  // Cold-boot Tab B with hanging request must NOT display old 86%.
  const tabB = loadTab({ storage, nowFn: () => now, api: () => new Promise(() => {}) });
  tabB.exports.fetchHeaderStatus();
  assert.equal(tabB.exports.hdrStatus.slots.length, 0);
  assert.equal(tabB.lastHTML.includes("86%"), false);
});

test("R3 non-secure HTTP (no navigator.locks) preserves Tab B fresh 86% across expired prune and legacy migration interleavings", async () => {
  const savedAt = 1_760_000_000_000;

  // Case 1: Expired prune pauses after reading 82% (both legacy and per-record keys), Tab B writes 86%, Tab A resumes del.
  for (const seedKey of ["header-status-cache", "header-status-cache.old-82"]) {
    const now = savedAt + 32 * 60_000;
    const storage = new Map([
      ["header-status-auth-gen", JSON.stringify("g-http-1")],
      [seedKey, JSON.stringify({ v: 2, authGen: "g-http-1", savedAt, slot: slotWith(82) })],
    ]);
    const tabA = loadTab({ storage, locks: null, nowFn: () => now });
    const tabB = loadTab({ storage, locks: null, nowFn: () => now, api: async () => ({ slots: [slotWith(86)] }) });

    let injected = false;
    const origDel = tabA.shared.store.del;
    tabA.shared.store.del = (k) => {
      if (!injected && k === seedKey) {
        injected = true;
        // Tab B writes fresh 86% synchronously between Tab A's read and delete!
        const bSaved = new Map([["usage", now]]);
        tabB.shared.hsCache.saveCachedSlots(tabB.shared.store, [slotWith(86)], bSaved, new Set(["usage"]), "g-http-1", now, false);
      }
      return origDel(k);
    };

    tabA.shared.hsCache.pruneExpiredStorage(tabA.shared.store, now);
    assert.equal(injected, true);
    assert.equal(cacheVals(storage).length, 1);
    assert.equal(getCacheRaw(storage).includes("86%"), true, `seedKey=${seedKey} prune must keep Tab B 86%`);

    const tabC = loadTab({ storage, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
    tabC.exports.fetchHeaderStatus();
    assert.equal(tabC.lastHTML.includes("86%"), true);
  }

  // Case 2: Legacy email migration pauses right before store.set (worst-case interleaving), Tab B writes 86% (both t1>t0 and t1===t0).
  for (const deltaMs of [5 * 60_000, 0]) {
    const now = savedAt + deltaMs;
    const storage = new Map([
      ["header-status-auth-gen", JSON.stringify("g-http-2")],
      ["header-status-cache", JSON.stringify({ v: 2, authGen: "g-http-2", savedAt, slot: slotWith(82, "old@example.com") })],
    ]);
    const tabA = loadTab({ storage, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
    const tabB = loadTab({ storage, locks: null, nowFn: () => now });

    let injected = false;
    const origSet = tabA.shared.store.set;
    tabA.shared.store.set = (k, v) => {
      if (!injected && k.startsWith("header-status-cache.")) {
        injected = true;
        const bSaved = new Map([["usage", now]]);
        tabB.shared.hsCache.saveCachedSlots(tabB.shared.store, [slotWith(86)], bSaved, new Set(["usage"]), "g-http-2", now, false);
      }
      return origSet(k, v);
    };

    tabA.exports.fetchHeaderStatus();
    assert.equal(injected, true);
    assert.equal(storage.has("header-status-cache"), false, "legacy email key must be removed");
    assert.equal(cacheVals(storage).every((v) => !v.includes("old@example.com")), true, "no email may remain in storage");
    assert.equal(cacheVals(storage).length, 1, "post-write check must prune superseded migrated key");
    assert.equal(getCacheRaw(storage).includes("86%"), true, `deltaMs=${deltaMs} migration must keep Tab B 86%`);

    const tabC = loadTab({ storage, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
    tabC.exports.fetchHeaderStatus();
    assert.equal(tabC.lastHTML.includes("86%"), true);
  }

  // Case 3: Even if Tab A crashed mid-migration leaving both migrated 82% and fresh 86%, Tab C always picks 86% and prunes 82%.
  const now3 = savedAt + 5 * 60_000;
  const storage3 = new Map([
    ["header-status-auth-gen", JSON.stringify("g-http-3")],
    ["header-status-cache.m-old", JSON.stringify({ v: 2, authGen: "g-http-3", savedAt, migrated: true, slot: slotWith(82) })],
    ["header-status-cache.fresh-b", JSON.stringify({ v: 2, authGen: "g-http-3", savedAt: now3, slot: slotWith(86) })],
  ]);
  const tabC3 = loadTab({ storage: storage3, locks: null, nowFn: () => now3, api: () => new Promise(() => {}) });
  tabC3.exports.fetchHeaderStatus();
  assert.equal(tabC3.lastHTML.includes("86%"), true);
  assert.equal(cacheVals(storage3).length, 1);
  assert.equal(getCacheRaw(storage3).includes("86%"), true);
});

test("R4 P1-1 quota-full write failure preserves existing valid cache and frees only expired entries to retry", async () => {
  const savedAt = 1_760_000_000_000;
  const now = savedAt + 60_000;

  // Subcase A: valid 82% stored; store.set fails (both explicit false and silent-drop undefined) -> 82% stays!
  for (const returnFalse of [true, false]) {
    const storage = new Map([
      ["header-status-auth-gen", JSON.stringify("g-quota")],
      ["header-status-cache.old-82", JSON.stringify({ v: 2, authGen: "g-quota", savedAt, slot: slotWith(82) })],
    ]);
    const tabA = loadTab({ storage, locks: null, nowFn: () => now, api: async () => ({ slots: [slotWith(86)] }) });
    tabA.shared.store.set = () => (returnFalse ? false : undefined);

    await tabA.exports.fetchHeaderStatus({ fresh: true });
    assert.equal(tabA.lastHTML.includes("86%"), true, "current tab still renders live 86%");
    assert.equal(cacheVals(storage).length, 1, "must NOT delete valid 82% when new write fails");
    assert.equal(getCacheRaw(storage).includes("82%"), true);

    const tabB = loadTab({ storage, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
    tabB.exports.fetchHeaderStatus();
    assert.equal(tabB.lastHTML.includes("82%"), true, "cold tab still hydrates 82%");
  }

  // Subcase B: expired 82% fills quota -> deleting expired frees space -> retry persists 86%.
  const expNow = savedAt + 35 * 60_000;
  const storageExp = new Map([
    ["header-status-auth-gen", JSON.stringify("g-quota-exp")],
    ["header-status-cache.exp-82", JSON.stringify({ v: 2, authGen: "g-quota-exp", savedAt, slot: slotWith(82) })],
  ]);
  const tabExp = loadTab({ storage: storageExp, locks: null, nowFn: () => expNow, api: async () => ({ slots: [slotWith(86)] }) });
  const origSetExp = tabExp.shared.store.set;
  tabExp.shared.store.set = (k, v) => {
    if (k.startsWith("header-status-cache.") && storageExp.has("header-status-cache.exp-82")) return false;
    return origSetExp(k, v);
  };
  await tabExp.exports.fetchHeaderStatus({ fresh: true });
  assert.equal(cacheVals(storageExp).length, 1);
  assert.equal(getCacheRaw(storageExp).includes("86%"), true);

  // Subcase C: legacy migration quota failure does not delete legacy key into 0 entries.
  const storageMig = new Map([
    ["header-status-auth-gen", JSON.stringify("g-quota-mig")],
    ["header-status-cache", JSON.stringify({ v: 2, authGen: "g-quota-mig", savedAt, slot: slotWith(82, "old@example.com") })],
  ]);
  const tabMig = loadTab({ storage: storageMig, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
  tabMig.shared.store.set = () => false;
  tabMig.exports.fetchHeaderStatus();
  assert.equal(tabMig.lastHTML.includes("82%"), true);
  assert.equal(tabMig.lastHTML.includes("old@example.com"), false);
  assert.equal(cacheVals(storageMig).length, 1);
});

test("R4 P1-2 cold load re-enumerates when enumerated key vanishes during concurrent replacement", () => {
  const savedAt = 1_760_000_000_000;
  const now = savedAt + 60_000;
  const storage = new Map([
    ["header-status-auth-gen", JSON.stringify("g-replace")],
    ["header-status-cache.old-82", JSON.stringify({ v: 2, authGen: "g-replace", savedAt, slot: slotWith(82) })],
  ]);
  const tabA = loadTab({ storage, locks: null, nowFn: () => now, api: () => new Promise(() => {}) });
  const tabB = loadTab({ storage, locks: null, nowFn: () => now });

  // Interleave right after Tab A enumerates old-82 and before Tab A calls store.get(old-82):
  // Tab B writes fresh 86% and deletes old-82.
  let replaced = false;
  const origGet = tabA.shared.store.get;
  tabA.shared.store.get = (k, d) => {
    if (!replaced && k === "header-status-cache.old-82") {
      replaced = true;
      tabB.shared.hsCache.saveCachedSlots(
        tabB.shared.store, [slotWith(86)], new Map([["usage", now]]), new Set(["usage"]), "g-replace", now, false,
      );
    }
    return origGet(k, d);
  };

  tabA.exports.fetchHeaderStatus();
  assert.equal(replaced, true);
  assert.equal(tabA.exports.hdrStatus.slots.length, 1, "Tab A must not miss valid replacement on first hydration");
  assert.equal(tabA.lastHTML.includes("86%"), true, "Tab A must hydrate Tab B's 86%");
});

test("R4 P2 equal-savedAt writes and cold reads follow the exact same total-order comparator", () => {
  const now = 1_760_000_000_000;
  let nextRand = 0.999;
  const storage = new Map([["header-status-auth-gen", JSON.stringify("g-tie")]]);
  const tab = loadTab({ storage, locks: null, nowFn: () => now, randFn: () => nextRand });

  // High-order key written first (0.999 -> z...), then low-order key written second (0.001 -> 0...) at identical savedAt.
  nextRand = 0.999;
  tab.shared.hsCache.saveCachedSlots(tab.shared.store, [slotWith(82)], new Map([["usage", now]]), new Set(["usage"]), "g-tie", now, false);
  const highKey = [...storage.keys()].find((k) => k.startsWith("header-status-cache."));
  assert.equal(typeof highKey, "string");

  nextRand = 0.001;
  tab.shared.hsCache.saveCachedSlots(tab.shared.store, [slotWith(86)], new Map([["usage", now]]), new Set(["usage"]), "g-tie", now, false);
  const keysAfter = [...storage.keys()].filter((k) => k.startsWith("header-status-cache."));
  assert.deepEqual(keysAfter, [highKey], "lower-order key at equal savedAt must NOT replace higher-order key");
  assert.equal(storage.get(highKey).includes("82%"), true);

  // Reverse order: low-order key first, then high-order key -> high-order key replaces low-order key.
  storage.delete(highKey);
  nextRand = 0.001;
  tab.shared.hsCache.saveCachedSlots(tab.shared.store, [slotWith(86)], new Map([["usage", now]]), new Set(["usage"]), "g-tie", now, false);
  nextRand = 0.999;
  tab.shared.hsCache.saveCachedSlots(tab.shared.store, [slotWith(82)], new Map([["usage", now]]), new Set(["usage"]), "g-tie", now, false);
  assert.equal(cacheVals(storage).length, 1);
  assert.equal(getCacheRaw(storage).includes("82%"), true);
});

test("R5 app-core store.keys uses single Object.keys(localStorage) snapshot without live Storage.key(i) calls", () => {
  const coreSrc = readFileSync(new URL("../../web/app-core.js", import.meta.url), "utf8");
  let keyCalls = 0;
  const fakeLS = {
    "collie.test-pref-0": "1",
    "collie.header-status-cache.old-82": "{}",
    "collie.header-status-auth-gen": '"g1"',
    "other.ignored": "x",
  };
  Object.defineProperty(fakeLS, "length", { get: () => Object.keys(fakeLS).length });
  Object.defineProperty(fakeLS, "key", { value: () => { keyCalls++; throw new Error("live Storage.key(i) must not be called"); } });
  Object.defineProperty(fakeLS, "getItem", { value: (k) => (Object.prototype.hasOwnProperty.call(fakeLS, k) ? fakeLS[k] : null) });
  Object.defineProperty(fakeLS, "setItem", { value: (k, v) => { fakeLS[k] = String(v); } });
  Object.defineProperty(fakeLS, "removeItem", { value: (k) => { delete fakeLS[k]; } });

  const registered = [];
  const sandbox = {
    duomuApp: { register(fn) { registered.push(fn); } }, duomuIcons: {},
    window: { duomuMarkdown: {} }, document: { querySelector: () => null, querySelectorAll: () => [], addEventListener() {} },
    localStorage: fakeLS, navigator: { maxTouchPoints: 0 },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    addEventListener() {}, setTimeout() {}, clearTimeout() {},
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(coreSrc, sandbox);
  const g = registered[0]({});
  const exp = g.next().value;
  g.next();

  assert.deepEqual([...exp.store.keys("header-status-cache")], ["header-status-cache.old-82"]);
  assert.equal(keyCalls, 0);
});
