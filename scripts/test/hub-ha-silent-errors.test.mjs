import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));

function createHAHarness({ lang = "zh", apiImpl } = {}) {
  const storage = new Map();
  const docListeners = new Map();
  const winListeners = new Map();
  const toasts = [];
  const elements = new Map();

  function makeEl(id, extra = {}) {
    const attrs = new Map();
    const el = {
      id,
      hidden: true,
      disabled: false,
      isConnected: true,
      innerHTML: "",
      textContent: "",
      value: "",
      dataset: {},
      classList: {
        _set: new Set(),
        add(...cs) { cs.forEach((c) => this._set.add(c)); },
        remove(...cs) { cs.forEach((c) => this._set.delete(c)); },
        toggle(c, on) { if (on) this._set.add(c); else this._set.delete(c); },
        contains(c) { return this._set.has(c); },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      addEventListener() {},
      querySelector() { return null; },
      querySelectorAll() { return []; },
      closest(sel) {
        if (extra.closest) return extra.closest(sel);
        return null;
      },
      replaceWith(next) {
        if (next && next.id) elements.set("#" + next.id, next);
      },
      ...extra,
    };
    if (id) elements.set("#" + id, el);
    return el;
  }

  const shell = makeEl("ha-recovery-shell");
  const saveBtn = makeEl("warm-save-btn");
  const haCard = makeEl("ha-connect-card", { hidden: false });

  const document = {
    hidden: false,
    activeElement: null,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    querySelector(sel) { return elements.get(sel) || null; },
    createElement(tag) {
      const node = makeEl("", { tagName: tag.toUpperCase() });
      if (tag === "template") {
        let html = "";
        return {
          set innerHTML(v) { html = v; },
          get innerHTML() { return html; },
          get content() {
            const nextCard = makeEl("ha-connect-card", { hidden: false, innerHTML: html });
            return { firstElementChild: nextCard };
          },
        };
      }
      return node;
    },
  };

  let currentApi = apiImpl || (async () => ({}));
  const shared = {
    api: (p, opts) => currentApi(p, opts),
    toast: (msg, tone) => toasts.push({ msg, tone: tone || "ok" }),
    ask: async () => true,
    cardTitle: (icon, title) => `<h3>${icon}${title}</h3>`,
    esc: (v) => String(v ?? ""),
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => elements.get(sel) || null,
    view: "devices",
    devTab: "connect",
    lastDevices: [],
    state: {},
    store: { set() {} },
    trackOverlay() {},
    untrackOverlay() {},
    enhance() {},
  };

  let exportsObj = null;
  const timers = [];
  const ctx = {
    console,
    URL,
    AbortController,
    Date,
    Math,
    JSON,
    Object,
    Array,
    String,
    Number,
    Boolean,
    Promise,
    Error,
    RegExp,
    Map,
    Set,
    document,
    location: { host: "primary.example.com", origin: "https://primary.example.com" },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    setInterval(fn, ms) {
      const id = timers.length + 1;
      timers.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearInterval(id) {
      const entry = timers.find((t) => t.id === id);
      if (entry) entry.cleared = true;
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        exportsObj = it.next().value;
        it.next();
      },
    },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;

  for (const name of ["i18n.js", "i18n-core.js", "i18n-settings.js", "i18n-ha.js"]) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang, { persist: false });
  vm.runInNewContext(readFileSync(path.join(root, "web/app-ha.js"), "utf8"), ctx);

  async function dispatchDoc(type, event) {
    const handlers = docListeners.get(type) || [];
    for (const h of handlers) {
      await h(event);
    }
  }

  async function clickAct(act, extraTarget = {}) {
    const actEl = makeEl("", {
      dataset: { haAct: act },
      closest(sel) {
        if (sel === "[data-ha-act]") return actEl;
        return null;
      },
      ...extraTarget,
    });
    await dispatchDoc("click", {
      target: actEl,
      preventDefault() {},
      stopPropagation() {},
    });
    return actEl;
  }

  return {
    exports: exportsObj,
    i18n: ctx.DuomuI18n,
    toasts,
    shell,
    saveBtn,
    storage,
    get haCard() { return elements.get("#ha-connect-card"); },
    setApi(fn) { currentApi = fn; },
    dispatchDoc,
    clickAct,
    makeEl,
    elements,
  };
}

const sampleStatus = {
  mode: "ha",
  sys: "normal",
  role: "primary",
  primary: { name: "hub-main", url: "https://primary.example.com" },
  warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: true }],
  active_warm_id: "ws-1",
  grace_min: 10,
  lease: { epoch: 1, holder: "hub-main", holder_id: "primary" },
  machines: [],
};

test("SE29-03: rec-retry keeps recovery shell open on failure even when cached haStatus exists, and closes only on real success", async () => {
  const h = createHAHarness({
    lang: "zh",
    apiImpl: async (p) => {
      if (p === "/api/ha/status") return sampleStatus;
      throw new Error("unexpected " + p);
    },
  });

  // Prime in-memory haStatus cache before outage.
  const initial = await h.exports.loadHAStatus();
  assert.equal(initial.primary.name, "hub-main");

  // Enter outage recovery shell.
  h.exports.setHaOutageActive(true);
  assert.equal(h.shell.hidden, false, "recovery shell must be visible during outage");

  // Primary Hub still down -> network failure.
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1") throw new TypeError("Failed to fetch");
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, false, "recovery shell MUST stay open when rec-retry fails with network error");
  assert.equal(h.toasts.length, 1);
  assert.equal(h.toasts[0].tone, "attn");
  assert.match(h.toasts[0].msg, /hub-main/);
  assert.match(h.toasts[0].msg, /不可达/);

  // Non-throwing background loadHAStatus() still safely returns cached snapshot.
  const cached = await h.exports.loadHAStatus();
  assert.equal(cached.primary.name, "hub-main");

  // Switch to EN and fail again with HTTP 502 (no server JSON error body).
  h.i18n.setLang("en", { persist: false });
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1") {
      throw Object.assign(new Error("HTTP 502"), { status: 502, data: {} });
    }
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, false, "recovery shell MUST stay open when rec-retry fails with HTTP 502");
  assert.equal(h.toasts.length, 2);
  assert.equal(/[\u4e00-\u9fff]/.test(h.toasts[1].msg), false, `EN retry toast must not contain CJK: ${h.toasts[1].msg}`);
  assert.match(h.toasts[1].msg, /unreachable/i);

  // Abnormal 204/empty/array/error-object payloads must NOT overwrite cache or close recovery shell.
  const cachedRawBefore = h.storage.get("duomu.ha.lastSnapshot");
  assert.ok(cachedRawBefore, "expected primed localStorage HA snapshot");

  // 204 -> shared.api returns {}
  h.i18n.setLang("zh", { persist: false });
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1" || p === "/api/ha/status") return {};
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, false, "recovery shell MUST stay open when rec-retry receives {} (HTTP 204)");
  assert.equal(h.exports.haStatus.primary.name, "hub-main", "in-memory haStatus must not be clobbered by {}");
  assert.equal(h.storage.get("duomu.ha.lastSnapshot"), cachedRawBefore, "cached snapshot must not be clobbered by {}");
  assert.match(h.toasts.at(-1).msg, /不可达/);

  // Non-throwing background loadHAStatus() must also ignore {} without overwriting cache.
  const bgAfterEmpty = await h.exports.loadHAStatus();
  assert.equal(bgAfterEmpty.primary.name, "hub-main");
  assert.equal(h.storage.get("duomu.ha.lastSnapshot"), cachedRawBefore);

  // Array payload []
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1") return [];
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, false, "recovery shell MUST stay open when rec-retry receives []");
  assert.equal(h.exports.haStatus.primary.name, "hub-main", "in-memory haStatus must not be clobbered by []");
  assert.equal(h.storage.get("duomu.ha.lastSnapshot"), cachedRawBefore, "cached snapshot must not be clobbered by []");
  assert.match(h.toasts.at(-1).msg, /不可达/);

  // Error object payload {"error":"unavailable"}
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1") return { error: "unavailable" };
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, false, "recovery shell MUST stay open when rec-retry receives error object");
  assert.equal(h.exports.haStatus.primary.name, "hub-main", "in-memory haStatus must not be clobbered by error object");
  assert.equal(h.storage.get("duomu.ha.lastSnapshot"), cachedRawBefore, "cached snapshot must not be clobbered by error object");
  assert.equal(h.toasts.at(-1).msg, "unavailable");

  // Primary recovers -> /api/ha/status?refresh=1 succeeds -> shell closes cleanly.
  h.setApi(async (p) => {
    if (p === "/api/ha/status?refresh=1") return sampleStatus;
    throw new Error("unexpected " + p);
  });
  await h.clickAct("rec-retry");
  assert.equal(h.shell.hidden, true, "recovery shell must close once rec-retry truly succeeds");
});

test("SE29-04: submitWarmForm classifies non-probe errors without falsely marking probe failed or blocking retry", async () => {
  const h = createHAHarness({
    lang: "zh",
    apiImpl: async (p) => {
      if (p === "/api/ha/status") return sampleStatus;
      throw new Error("unexpected " + p);
    },
  });
  await h.exports.loadHAStatus();

  // Open warm add form & fill valid name + URL.
  await h.clickAct("open-warm-add");
  await h.dispatchDoc("input", { target: { id: "warm-form-name", value: "standby-west" } });
  await h.dispatchDoc("input", { target: { id: "warm-form-url", value: "https://standby-west.example.com" } });

  const submitWarm = async () => {
    await h.clickAct("submit-warm-form");
    await new Promise((r) => setImmediate(r));
  };

  // 1. Peer token auth error (HTTP 400) -> specific auth toast, NOT probe failure, retry remains unblocked.
  let postCalls = 0;
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("standby peer authentication/sync failed: HTTP 401"), {
        status: 400,
        data: { error: "standby peer authentication/sync failed: HTTP 401" },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 1);
  assert.match(h.toasts.at(-1).msg, /鉴权令牌/);
  assert.doesNotMatch(h.toasts.at(-1).msg, /探活失败/);

  // Immediately retrying Save MUST still hit POST /api/ha/warm (not blocked by fake probeState="fail").
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("remote standby URL must use https:// (plaintext http:// is only allowed on loopback)"), {
        status: 400,
        data: { error: "remote standby URL must use https://" },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 2, "non-probe error must NOT lock the save button with probeState=fail");
  assert.match(h.toasts.at(-1).msg, /https:\/\//);

  // 2. Primary fenced (HTTP 503 ha_fenced).
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("hub is fenced or in standby mode"), {
        status: 503,
        code: "ha_fenced",
        data: { code: "ha_fenced", error: "hub is fenced or in standby mode" },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 3);
  assert.match(h.toasts.at(-1).msg, /隔离/);

  // 3. Real arbiter unavailable (HTTP 503 with explicit arbiter message).
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("exclusive HA lease arbiter unavailable"), {
        status: 503,
        data: { error: "exclusive HA lease arbiter unavailable" },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 4);
  assert.match(h.toasts.at(-1).msg, /仲裁/);

  // 3b. Generic gateway HTTP 503 (no arbiter signal) must NOT be misclassified as arbiter fault.
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("Service Unavailable"), {
        status: 503,
        data: {},
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 5);
  assert.doesNotMatch(h.toasts.at(-1).msg, /仲裁|arbiter/i, `plain 503 must not be misclassified as arbiter: ${h.toasts.at(-1).msg}`);
  assert.match(h.toasts.at(-1).msg, /Service Unavailable/);

  // 3c. Browser session expiry HTTP 401 must defer to login flow (no false peer token toast, no probe lock).
  const toastsBefore401 = h.toasts.length;
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("unauthorized"), { status: 401 });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 6);
  assert.equal(h.toasts.length, toastsBefore401, "browser 401 must not emit misleading peer token toast");

  // 4. Stale config (HTTP 409) & generic 503 in EN -> localized EN message, zero CJK.
  h.i18n.setLang("en", { persist: false });
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("HTTP 503"), { status: 503, data: {} });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 7);
  assert.equal(/[\u4e00-\u9fff]/.test(h.toasts.at(-1).msg), false, `EN plain 503 toast leaked CJK: ${h.toasts.at(-1).msg}`);
  assert.doesNotMatch(h.toasts.at(-1).msg, /arbiter/i);
  assert.match(h.toasts.at(-1).msg, /HTTP 503/);

  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("HA configuration changed concurrently; retry"), {
        status: 409,
        data: { error: "HA configuration changed concurrently; retry" },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 8);
  assert.equal(/[\u4e00-\u9fff]/.test(h.toasts.at(-1).msg), false, `EN toast leaked CJK: ${h.toasts.at(-1).msg}`);
  assert.match(h.toasts.at(-1).msg, /concurrently/i);

  // 5. Real probe failure (HTTP 422 / reachable:false) -> sets probeState="fail" and blocks subsequent save.
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/warm" && opts?.method === "POST") {
      postCalls += 1;
      throw Object.assign(new Error("standby probe unreachable"), {
        status: 422,
        data: { error: "standby probe unreachable", reachable: false },
      });
    }
    throw new Error("unexpected " + p);
  });
  await submitWarm();
  assert.equal(postCalls, 9);
  assert.equal(h.toasts.at(-1).msg, h.i18n.t("ha.warmProbeBlockSave"));

  // Next click without changing URL or re-probing MUST be blocked client-side (postCalls stays 9).
  await submitWarm();
  assert.equal(postCalls, 9, "true 422 probe failure must still block repeat save until re-probed");
});

test("SE29-03 & SE29-04 i18n keys provide complete zh/en parity with zero CJK in EN", () => {
  const ctx = { window: {}, globalThis: {} };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  for (const name of ["i18n.js", "i18n-core.js", "i18n-ha.js"]) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  const keys = [
    "haRec.retryFailed",
    "ha.warmSaveErrAuth",
    "ha.warmSaveErrHttps",
    "ha.warmSaveErrFenced",
    "ha.warmSaveErrArbiter",
    "ha.warmSaveErrStale",
    "ha.warmSaveErrLeaseLocked",
    "ha.warmSaveErrConflict",
    "ha.warmSaveErrOther",
    "ha.warmSaveFailed",
  ];
  for (const lang of ["zh", "en"]) {
    ctx.DuomuI18n.setLang(lang, { persist: false });
    for (const k of keys) {
      assert.equal(ctx.DuomuI18n.has(k), true, `missing i18n key ${k}`);
      const rendered = ctx.DuomuI18n.t(k, { primary: "hub-a", err: "timeout" });
      assert.notEqual(rendered, k);
      if (lang === "en") {
        assert.equal(/[\u4e00-\u9fff]/.test(rendered), false, `EN ${k} leaked CJK: ${rendered}`);
      }
    }
  }
});

test("SE30-02: router lock alert and card show specific files, reason, and what Verify does in zh and en", async () => {
  const lockedStatus = {
    ...sampleStatus,
    router: {
      supported: true,
      verified: false,
      read_only: true,
      lag_sec: -1,
      error: 'Router files "memory/notes/keep.md", "memory/tasks/a.md" missing since ha-router-published without a deletion record',
      lock: {
        reason: "missing_files",
        files: ["memory/notes/keep.md", "memory/tasks/a.md"],
        total: 2,
      },
    },
  };
  const h = createHAHarness({
    lang: "zh",
    apiImpl: async (p, opts) => {
      if (p === "/api/ha/status") return lockedStatus;
      if (p === "/api/ha/router/verify" && opts?.method === "POST") {
        return {
          ok: true,
          status: {
            ...sampleStatus,
            router: { supported: true, verified: true, read_only: false, lag_sec: 0, files: 2 },
          },
        };
      }
      throw new Error("unexpected " + p);
    },
  });
  const alertEl = h.makeEl("ha-router-alert");
  await h.exports.loadHAStatus();

  assert.equal(alertEl.hidden, false, "top router alert must be visible when read_only");
  assert.match(alertEl.innerHTML, /memory\/notes\/keep\.md/);
  assert.match(alertEl.innerHTML, /memory\/tasks\/a\.md/);
  assert.match(alertEl.innerHTML, /无删除记录/);
  assert.match(alertEl.innerHTML, /重新核验/);
  assert.match(alertEl.innerHTML, /自动恢复同步|无需重启/);

  // Switch to EN -> zero CJK, still names files, reason, and what Verify does.
  h.i18n.setLang("en", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.equal(alertEl.hidden, false);
  assert.match(alertEl.innerHTML, /memory\/notes\/keep\.md/);
  assert.match(alertEl.innerHTML, /memory\/tasks\/a\.md/);
  assert.match(alertEl.innerHTML, /without deletion records/i);
  assert.match(alertEl.innerHTML, /Verify again/i);
  assert.match(alertEl.innerHTML, /resumes automatically|no restart/i);
  assert.equal(/[\u4e00-\u9fff]/.test(alertEl.innerHTML), false, `EN router lock alert leaked CJK: ${alertEl.innerHTML}`);

  // Missing directory reason (zh & en).
  const missingDirStatus = {
    ...sampleStatus,
    router: {
      supported: true,
      verified: false,
      read_only: true,
      lag_sec: -1,
      error: 'Router directory missing',
      lock: { reason: "missing_dir", files: ["memory/notes/keep.md"], total: 1 },
    },
  };
  h.setApi(async (p) => (p === "/api/ha/status" ? missingDirStatus : {}));
  h.i18n.setLang("zh", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.match(alertEl.innerHTML, /router\/ 目录缺失/);
  assert.match(alertEl.innerHTML, /memory\/notes\/keep\.md/);
  assert.match(alertEl.innerHTML, /重新核验/);

  h.i18n.setLang("en", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.match(alertEl.innerHTML, /router\/ directory is missing/i);
  assert.match(alertEl.innerHTML, /memory\/notes\/keep\.md/);
  assert.equal(/[\u4e00-\u9fff]/.test(alertEl.innerHTML), false, `EN missing_dir leaked CJK: ${alertEl.innerHTML}`);

  // Corrupt journal reason (zh & en).
  const corruptStatus = {
    ...sampleStatus,
    router: {
      supported: true,
      verified: false,
      read_only: true,
      lag_sec: -1,
      error: "decode router deletion journal: unexpected end of JSON input",
      lock: { reason: "corrupt_journal" },
    },
  };
  h.setApi(async (p) => (p === "/api/ha/status" ? corruptStatus : {}));
  h.i18n.setLang("zh", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.match(alertEl.innerHTML, /router-deletions\.json/);
  assert.match(alertEl.innerHTML, /损坏|不完整/);

  h.i18n.setLang("en", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.match(alertEl.innerHTML, /router-deletions\.json/);
  assert.match(alertEl.innerHTML, /damaged|incomplete/i);
  assert.equal(/[\u4e00-\u9fff]/.test(alertEl.innerHTML), false, `EN corrupt_journal leaked CJK: ${alertEl.innerHTML}`);

  // Verify button unlocks and shows localized toast mentioning sync resumes without restart.
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/router/verify" && opts?.method === "POST") {
      return {
        ok: true,
        status: {
          ...sampleStatus,
          router: { supported: true, verified: true, read_only: false, lag_sec: 0, files: 2 },
        },
      };
    }
    throw new Error("unexpected " + p);
  });
  await h.clickAct("verify-router");
  assert.equal(alertEl.hidden, true, "top alert must hide after verify succeeds");
  assert.match(h.toasts.at(-1).msg, /resume|without restart|no restart/i);
  assert.equal(/[\u4e00-\u9fff]/.test(h.toasts.at(-1).msg), false);
});

test("SE30-02 R1 #4: writable router with sync error must NOT claim read-only in zh or en", async () => {
  const writableSyncErrStatus = {
    ...sampleStatus,
    router: {
      supported: true,
      verified: false,
      read_only: false,
      lag_sec: -1,
      error: 'capture router: unsupported Router path "extra-link"',
      lock: { reason: "invalid_state" },
    },
  };
  const h = createHAHarness({
    lang: "zh",
    apiImpl: async (p, opts) => {
      if (p === "/api/ha/status") return writableSyncErrStatus;
      if (p === "/api/ha/router/verify" && opts?.method === "POST") {
        return {
          ok: true,
          status: {
            ...sampleStatus,
            router: { supported: true, verified: true, read_only: false, lag_sec: 0, files: 2 },
          },
        };
      }
      throw new Error("unexpected " + p);
    },
  });
  const alertEl = h.makeEl("ha-router-alert");
  await h.exports.loadHAStatus();

  assert.equal(alertEl.hidden, false, "sync issue alert should still be visible");
  assert.doesNotMatch(alertEl.innerHTML, /只读|解锁写入/, `writable router alert must not claim read-only: ${alertEl.innerHTML}`);
  assert.match(alertEl.innerHTML, /仍可写入/);
  assert.match(alertEl.innerHTML, /extra-link/);

  // Switch to EN -> must not claim read-only or leak CJK.
  h.i18n.setLang("en", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.equal(alertEl.hidden, false);
  assert.doesNotMatch(alertEl.innerHTML, /read-only|writes unlock/i, `EN writable router alert must not claim read-only: ${alertEl.innerHTML}`);
  assert.match(alertEl.innerHTML, /writes (still|remain) enabled/i);
  assert.match(alertEl.innerHTML, /extra-link/);
  assert.equal(/[\u4e00-\u9fff]/.test(alertEl.innerHTML), false, `EN writable sync alert leaked CJK: ${alertEl.innerHTML}`);

  // Also test missing_files while read_only is false -> must still not claim read-only.
  const writableMissingStatus = {
    ...sampleStatus,
    router: {
      supported: true,
      verified: false,
      read_only: false,
      lag_sec: -1,
      error: 'Router file "memory/notes/keep.md" missing since ha-router-published without a deletion record',
      lock: { reason: "missing_files", files: ["memory/notes/keep.md"], total: 1 },
    },
  };
  h.setApi(async (p, opts) => {
    if (p === "/api/ha/status") return writableMissingStatus;
    if (p === "/api/ha/router/verify" && opts?.method === "POST") {
      return {
        ok: true,
        status: {
          ...sampleStatus,
          router: { supported: true, verified: true, read_only: false, lag_sec: 0, files: 2 },
        },
      };
    }
    throw new Error("unexpected " + p);
  });
  h.i18n.setLang("zh", { persist: false });
  await h.exports.loadHAStatus({ force: true });
  assert.doesNotMatch(alertEl.innerHTML, /只读|解锁写入/);
  assert.match(alertEl.innerHTML, /仍可写入/);
  assert.match(alertEl.innerHTML, /memory\/notes\/keep\.md/);

  // Verify toast when it was NOT read_only should not say "恢复写入".
  await h.clickAct("verify-router");
  assert.doesNotMatch(h.toasts.at(-1).msg, /恢复写入/);
  assert.match(h.toasts.at(-1).msg, /同步/);
});
