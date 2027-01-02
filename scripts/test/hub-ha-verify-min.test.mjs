import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));

function createRouterAlertHarness({ lang = "zh", apiImpl } = {}) {
  const storage = new Map();
  const docListeners = new Map();
  const toasts = [];
  const elements = new Map();

  function makeEl(id, extra = {}) {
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
      setAttribute() {},
      getAttribute() { return null; },
      removeAttribute() {},
      addEventListener() {},
      querySelector() { return null; },
      querySelectorAll() { return []; },
      closest(sel) { return extra.closest ? extra.closest(sel) : null; },
      replaceWith(next) { if (next && next.id) elements.set("#" + next.id, next); },
      ...extra,
    };
    if (id) elements.set("#" + id, el);
    return el;
  }

  const routerAlert = makeEl("ha-router-alert");
  makeEl("ha-connect-card", { hidden: false });
  const topAlert = makeEl("dev-top-alert");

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
            return { firstElementChild: makeEl("ha-connect-card", { hidden: false, innerHTML: html }) };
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
    deviceLatencyHTML: () => "",
  };

  let exportsObj = null;
  const ctx = {
    console, URL, AbortController, TextEncoder, Date, Math, JSON, Object, Array, String, Number, Boolean, Promise, Error, RegExp, Map, Set,
    document,
    duomuMarkdown: { esc: shared.esc },
    duomuIcons: { svg: shared.ico },
    location: { host: "primary.example.com", origin: "https://primary.example.com" },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    setInterval() { return 1; },
    clearInterval() {},
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        exportsObj = it.next().value;
        it.next();
      },
    },
    addEventListener() {},
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;

  for (const name of ["i18n.js", "i18n-core.js", "i18n-settings.js", "i18n-ha.js", "i18n-automation.js", "top-alert-model.js", "xfer-sha256.js", "app-inline-notices.js"]) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang, { persist: false });
  vm.runInNewContext(readFileSync(path.join(root, "web/app-ha.js"), "utf8"), ctx);

  async function clickAct(act) {
    const actEl = makeEl("", {
      dataset: { haAct: act },
      closest(sel) { return sel === "[data-ha-act]" ? actEl : null; },
    });
    for (const h of docListeners.get("click") || []) {
      await h({ target: actEl, preventDefault() {}, stopPropagation() {} });
    }
  }

  return {
    exports: exportsObj,
    i18n: ctx.DuomuI18n,
    toasts,
    routerAlert,
    topAlert,
    get haCard() { return elements.get("#ha-connect-card"); },
    setApi(fn) { currentApi = fn; },
    clickAct,
  };
}

test("writable primary with router sync error shows verify button without claiming read-only", async () => {
  const writableErrStatus = {
    mode: "ha",
    sys: "lagging",
    role: "primary",
    primary: { name: "hub-main", url: "https://primary.example.com" },
    warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: false }],
    active_warm_id: "ws-1",
    grace_min: 10,
    lease: { epoch: 1, holder: "hub-main", holder_id: "primary" },
    router: {
      supported: true,
      verified: false,
      read_only: false,
      error: "capture router: Router file \"memory/tasks/t1.md\" missing without a deletion record",
    },
    machines: [],
  };
  const cleanStatus = {
    ...writableErrStatus,
    sys: "healthy",
    router: { supported: true, verified: true, read_only: false, error: "" },
  };

  let verifyCalls = 0;
  const h = createRouterAlertHarness({
    lang: "zh",
    apiImpl: async (p, opts) => {
      if (p === "/api/ha/status") return writableErrStatus;
      if (p === "/api/ha/router/verify" && opts?.method === "POST") {
        verifyCalls += 1;
        return { ok: true, status: cleanStatus };
      }
      throw new Error("unexpected " + p);
    },
  });

  await h.exports.loadHAStatus();
  assert.equal(h.routerAlert.hidden, false, "router alert must be visible on writable primary with sync error");
  assert.doesNotMatch(h.routerAlert.innerHTML, /只读/, "writable primary alert must not claim read-only");
  assert.doesNotMatch(h.routerAlert.innerHTML, /请重新核验/, "writable primary alert must not promise verify will resolve it");
  assert.match(h.routerAlert.innerHTML, /Router 目录同步已暂停/, "zh alert must truthfully state sync is paused");
  assert.match(h.routerAlert.innerHTML, /missing without a deletion record/, "zh alert must include existing error reason");
  assert.match(h.haCard.innerHTML, /data-ha-act="verify-router"/, "verify button must be rendered on writable primary with sync error");

  // EN parity check without read-only wording or verify-to-resume promise.
  h.i18n.setLang("en", { persist: false });
  h.exports.renderHaTopAlert();
  assert.equal(/[\u4e00-\u9fff]/.test(h.routerAlert.innerHTML), false, "EN router alert leaked CJK");
  assert.doesNotMatch(h.routerAlert.innerHTML, /read-only/i, "EN writable primary alert must not claim read-only");
  assert.doesNotMatch(h.routerAlert.innerHTML, /verify again to resume/i, "EN alert must not promise verify will resolve it");
  assert.match(h.routerAlert.innerHTML, /Router directory sync is paused\./, "EN alert must truthfully state sync is paused");
  assert.match(h.routerAlert.innerHTML, /missing without a deletion record/, "EN alert must include existing error reason");

  // Clicking verify-router triggers POST /api/ha/router/verify and clears the alert.
  h.i18n.setLang("zh", { persist: false });
  await h.clickAct("verify-router");
  assert.equal(verifyCalls, 1, "clicking verify-router must call /api/ha/router/verify on writable primary");
  assert.equal(h.routerAlert.hidden, true, "router alert must hide after successful verify");
  assert.doesNotMatch(h.toasts.at(-1).msg, /恢复写入/, "writable verify toast should not falsely say writable again");
  assert.equal(h.toasts.at(-1).msg, "Router 核验通过，目录同步可以恢复", "zh toast must match EN 'can resume' meaning");
});

test("writable single primary without warm standby hides top router sync alert after standby removal", async () => {
  const singleErrStatus = {
    mode: "single",
    sys: "single",
    role: "primary",
    primary: { name: "hub-main", url: "https://primary.example.com" },
    warm_standbys: [],
    active_warm_id: "",
    grace_min: 10,
    lease: { epoch: 1, holder: "hub-main", holder_id: "primary" },
    router: {
      supported: true,
      verified: false,
      read_only: false,
      error: "capture router: Router file \"memory/notes/lost.md\" missing without a deletion record",
    },
    machines: [],
  };
  const h = createRouterAlertHarness({
    lang: "zh",
    apiImpl: async () => singleErrStatus,
  });

  await h.exports.loadHAStatus();
  assert.equal(h.routerAlert.hidden, true, "single writable primary without standby must not show top router sync alert");
  assert.equal(h.routerAlert.innerHTML, "", "hidden top alert must stay empty");
  assert.doesNotMatch(h.haCard.innerHTML, /data-ha-act="verify-router"/, "single writable primary without standby must not show verify button");

  // Read-only single primary must still show the alert and verify button so it can unlock.
  h.setApi(async () => ({
    ...singleErrStatus,
    router: { ...singleErrStatus.router, read_only: true },
  }));
  await h.exports.loadHAStatus();
  assert.equal(h.routerAlert.hidden, false, "read-only single primary must still show top alert");
  assert.match(h.haCard.innerHTML, /data-ha-act="verify-router"/, "read-only single primary must still show verify button");
});

test("writable primary with disabled warm standby keeps verify button and recovers on click", async () => {
  const disabledWarmErrStatus = {
    mode: "single",
    sys: "single",
    role: "primary",
    primary: { name: "hub-main", url: "https://primary.example.com" },
    warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: false }],
    active_warm_id: "",
    grace_min: 10,
    lease: { epoch: 1, holder: "hub-main", holder_id: "primary" },
    router: {
      supported: true,
      verified: false,
      read_only: false,
      error: "capture router: Router file \"memory/tasks/t1.md\" missing without a deletion record",
    },
    machines: [],
  };
  const recoveredStatus = {
    ...disabledWarmErrStatus,
    router: { supported: true, verified: true, read_only: false, error: "" },
  };
  let verifyCalls = 0;
  const h = createRouterAlertHarness({
    lang: "zh",
    apiImpl: async (p, opts) => {
      if (p === "/api/ha/status") return disabledWarmErrStatus;
      if (p === "/api/ha/router/verify" && opts?.method === "POST") {
        verifyCalls += 1;
        return { ok: true, status: recoveredStatus };
      }
      throw new Error("unexpected " + p);
    },
  });

  await h.exports.loadHAStatus();
  assert.equal(h.routerAlert.hidden, false, "disabled warm standby must still surface router sync alert");
  assert.match(h.haCard.innerHTML, /data-ha-act="verify-router"/, "disabled warm standby must keep verify button");

  await h.clickAct("verify-router");
  assert.equal(verifyCalls, 1, "clicking verify-router with disabled warm standby must call /api/ha/router/verify");
  assert.equal(h.routerAlert.hidden, true, "router alert must hide after recovery");
  assert.equal(h.toasts.at(-1).msg, "Router 核验通过，目录同步可以恢复");
});

test("read-only primary keeps read-only alert copy in zh and en", async () => {
  const roStatus = {
    mode: "ha",
    sys: "lagging",
    role: "primary",
    primary: { name: "hub-main", url: "https://primary.example.com" },
    warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: false }],
    active_warm_id: "ws-1",
    grace_min: 10,
    lease: { epoch: 1, holder: "hub-main", holder_id: "primary" },
    router: {
      supported: true,
      verified: false,
      read_only: true,
      error: "missing file",
    },
    machines: [],
  };
  const h = createRouterAlertHarness({
    lang: "zh",
    apiImpl: async () => roStatus,
  });
  await h.exports.loadHAStatus();
  assert.equal(h.routerAlert.hidden, false);
  assert.match(h.routerAlert.innerHTML, /只读/);
  h.i18n.setLang("en", { persist: false });
  h.exports.renderHaTopAlert();
  assert.match(h.routerAlert.innerHTML, /read-only/i);
});

test("a switch that did not finish shows the state of both hubs and what to click", async () => {
  const status = (failover) => ({
    mode: "ha",
    sys: "switching",
    role: "fenced",
    primary: { name: "hub-main", url: "https://primary.example.com" },
    warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: true }],
    active_warm_id: "ws-1",
    grace_min: 10,
    lease: { epoch: 2, holder: "hub-main", holder_id: "primary", fenced: true },
    router: { supported: true, verified: true },
    failover: { step: 3, error: "no answer", ...failover },
    machines: [],
  });
  const h = createRouterAlertHarness();
  const acts = (html) => [...html.matchAll(/data-ha-act="(ask-[^"]+)"([^>]*)>/g)].map((m) => m[1] + m[2]);
  for (const [failover, text, buttons] of [
    [{ state: "uncertain", action: "drill", standby_role: "standby", actions: ["failback", "drill"] }, /hub-main 和 standby-a 都已停止写入/, ["ask-failback", "ask-switch"]],
    [{ state: "uncertain", action: "drill", standby_old: true, actions: ["drill"] }, /standby-a 还没有确认是否在写入/, ["ask-switch"]],
    [{ state: "uncertain", action: "drill", standby_role: "primary", actions: ["failback"] }, /standby-a 正在写入，hub-main 已停止写入/, ["ask-failback"]],
    [{ state: "uncertain", action: "failback", standby_role: "standby", actions: ["failback"] }, /hub-main 和 standby-a 都已停止写入/, ["ask-failback"]],
  ]) {
    h.setApi(async () => status(failover));
    await h.exports.loadHAStatus();
    for (const html of [h.topAlert.innerHTML, h.haCard.innerHTML]) {
      assert.match(html, /切换没有完成/);
      assert.match(html, text);
      assert.match(html, /备站修不好时，按运维文档「备站永久损坏，主服停写」处理/);
      assert.deepEqual(acts(html), buttons);
      assert.doesNotMatch(html, /切换中|loader-circle/);
    }
    assert.match(h.haCard.innerHTML, /no answer/);
    assert.equal(h.topAlert.hidden, false);
    assert.match(h.topAlert.innerHTML, /data-notice-close="ha-devices"/);
  }

  h.setApi(async () => status({ state: "switching", action: "drill", error: "" }));
  await h.exports.loadHAStatus();
  assert.match(h.haCard.innerHTML, /切换中 3\/4/);
  assert.deepEqual(acts(h.haCard.innerHTML), []);
});

test("a primary that does not write since its restart says why", async () => {
  const h = createRouterAlertHarness();
  for (const [wait, zh, en] of [
    [{ reason: "unreachable", standby: "standby-a" }, /联系不上备站 standby-a.*「备站永久损坏，主服停写」/, /standby standby-a cannot be reached.*Standby gone for good, primary stopped/],
    [{ reason: "owned", standby: "standby-a", owner: "hub-b" }, /备站 standby-a 现在归主服 hub-b 控制.*「换主服」/, /belongs to primary hub-b.*Change the primary/],
    [{ reason: "refused", standby: "standby-a" }, /归属记录丢了.*「换主服」/, /the record of its primary is gone.*Change the primary/],
    [{ reason: "config" }, /「主服的备站记录丢失」/, /Record of the standby lost/],
  ]) {
    h.setApi(async () => ({
      mode: "single", sys: "single", role: "primary", primary: { name: "hub-main" }, warm_standbys: [], active_warm_id: "",
      router: { supported: true, verified: true }, failover: { state: "idle" }, machines: [], boot_wait: wait,
    }));
    for (const [lang, text] of [["zh", zh], ["en", en]]) {
      h.i18n.setLang(lang, { persist: false });
      await h.exports.loadHAStatus();
      assert.equal(h.topAlert.hidden, false);
      assert.match(h.topAlert.innerHTML.replaceAll("&quot;", '"'), text);
    }
    const doc = readFileSync(new URL("../../docs/runbook/ha-router.md", import.meta.url), "utf8");
    const [, title] = zh.source.match(/「(.*)」/);
    assert.ok(doc.includes(`## ${title}（`), title);
  }
});

test("pre-transfer gives immediate feedback, survives a refresh and releases the button on failure", async () => {
  for (const back of [false, true]) {
    const h = createRouterAlertHarness();
    const status = {
      mode: "ha", sys: back ? "standby" : "healthy", role: back ? "fenced" : "primary",
      primary: { name: "hub-main" }, active_warm_id: "s",
      warm_standbys: [{ id: "s", name: "standby-a", reachable: true, synced: true }],
      lease: { holder_id: back ? "s" : "primary" }, machines: [],
    };
    let finish, posts = 0;
    h.setApi(async (path, opts) => {
      if (path === "/api/ha/status") return status;
      assert.equal(path, "/api/ha/failover");
      assert.equal(opts.body.keep_alive, true);
      posts++;
      return new Promise((resolve) => { finish = resolve; });
    });
    const action = back ? "ask-failback" : "ask-switch";
    await h.exports.loadHAStatus();
    await h.clickAct(action);
    assert.match(h.topAlert.innerHTML, /正在准备切换，仍可写入/);
    await h.exports.loadHAStatus();
    assert.match(h.haCard.innerHTML, /disabled aria-busy="true">正在准备切换/);
    await h.clickAct(action);
    assert.equal(posts, 1);
    finish({ ok: false, prepare_error: "disk full", error: "not switched" });
    await new Promise(setImmediate);
    assert.match(h.toasts.at(-1).msg, /未切换.*再点一次.*disk full/);
    assert.ok(h.haCard.innerHTML.includes(back ? "ask-failback" : "ask-drill"));
    status.failover = { state: "preparing" };
    await h.exports.loadHAStatus();
    assert.match(h.topAlert.innerHTML, /仍可写入/);
    assert.doesNotMatch(h.haCard.innerHTML, /data-ha-act="ask-(drill|failback)"/);
  }
});

test("boot_load_error, auto_wait_reason, and unknown role show localized alerts and never leak raw op IDs or English internals", async () => {
  const h = createRouterAlertHarness();
  for (const [patch, zhRe, enRe] of [
    [
      { sys: "switching", role: "standby", boot_load_error: "installed database digest mismatch before restart", failover: { state: "uncertain", error: "installed database digest mismatch before restart" } },
      /数据库未通过启动校验[\s\S]*已停止写入/,
      /Database startup check failed[\s\S]*Writes are disabled/,
    ],
    [
      { sys: "switching", role: "standby", auto_wait_reason: "auto-promote failed: arbiter unavailable", failover: { state: "uncertain", action: "auto-promote", error: "auto-promote failed: arbiter unavailable" } },
      /自动切备已暂停[\s\S]*暂停对当前副本重试/,
      /Auto-failover paused[\s\S]*stopped retrying/,
    ],
    [
      { sys: "switching", role: "unknown", config_lost: true, failover: { state: "uncertain", standby_role: "unknown", error: "missing ha_local_state.json on a configured or switched hub" } },
      /主服没有写入[\s\S]*备站的记录丢失/,
      /The primary is not writing[\s\S]*record of its standby is missing/,
    ],
    [
      { sys: "switching", role: "fenced", failover: { state: "uncertain", standby_role: "unknown", error: "promotion outcome unknown (op abcdef123456): reconnect with standby to settle", actions: [] } },
      /切主指令已发出[\s\S]*无法确认备站是否已写入或回滚/,
      /Promotion was already sent[\s\S]*cannot prove it never wrote/,
    ],
    [
      { sys: "switching", role: "fenced", failover: { state: "uncertain", standby_role: "unknown", error: 'standby instance changed ("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"): cannot verify whether the previous standby promoted', actions: [] } },
      /备站实例已变化[\s\S]*人工核对/,
      /The standby instance changed[\s\S]*Verify data on both hubs/,
    ],
    [
      { sys: "switching", role: "fenced", failover: { state: "uncertain", standby_role: "unknown", error: "the peer cannot prove its HA role because its local switch record is missing or unreadable: standby lacks persistent instance identity (old pairing upgraded while standby is serving)", actions: [] } },
      /备站缺少实例标识[\s\S]*运维文档/,
      /no instance ID yet[\s\S]*upgrade runbook/,
    ],
    [
      { sys: "switching", role: "fenced", failover: { state: "uncertain", standby_role: "unknown", error: 'step 3 promote standby: Put "http://127.0.0.1:34703/api/ha/promote": EOF\nPost "http://127.0.0.1:34703/api/ha/switch": EOF', actions: ["failback"] } },
      /联系不上备站[\s\S]*运维文档/,
      /Cannot reach the standby[\s\S]*runbook/,
    ],
    [
      { sys: "switching", role: "fenced", failover: { state: "uncertain", standby_role: "unknown", error: 'Post "http://127.0.0.1:34703/api/ha/switch": dial tcp 127.0.0.1:34703: connect: connection refused', actions: ["failback"] } },
      /联系不上备站[\s\S]*运维文档/,
      /Cannot reach the standby[\s\S]*runbook/,
    ],
  ]) {
    const base = {
      mode: "ha",
      primary: { name: "hub-main", url: "https://primary.example.com" },
      warm_standbys: [{ id: "ws-1", name: "standby-a", url: "https://standby-a.example.com", reachable: true, synced: true }],
      active_warm_id: "ws-1",
      lease: { epoch: 2, holder: "hub-main", holder_id: "primary", fenced: true },
      router: { supported: true, verified: true },
      machines: [],
      ...patch,
    };
    h.setApi(async () => base);
    h.i18n.setLang("zh", { persist: false });
    await h.exports.loadHAStatus();
    assert.equal(h.topAlert.hidden, false);
    const zhCombined = `${h.topAlert.innerHTML}\n${h.haCard.innerHTML}`;
    assert.match(zhCombined, zhRe);
    assert.doesNotMatch(zhCombined, /abcdef123456|installed database|auto-promote failed|ha_local_state\.json|aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa|bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb|standby instance changed|lacks persistent instance identity|http:\/\/|127\.0\.0\.1|\/api\/ha\/|\bEOF\b|Put "|Post "/i);
    assert.doesNotMatch(h.haCard.innerHTML, /在线 ·/);

    h.i18n.setLang("en", { persist: false });
    await h.exports.loadHAStatus();
    const enCombined = `${h.topAlert.innerHTML}\n${h.haCard.innerHTML}`;
    assert.match(enCombined, enRe);
    assert.doesNotMatch(enCombined, /abcdef123456|aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa|bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb|http:\/\/|127\.0\.0\.1|\/api\/ha\/|\bEOF\b|Put "|Post "/i);
  }

  // Direct POST /api/ha/failover error toast must also localize without leaking raw IDs.
  {
    const h = createRouterAlertHarness();
    h.i18n.setLang("zh", { persist: false });
    const st = {
      mode: "ha", sys: "standby", role: "fenced",
      primary: { name: "hub-main" }, active_warm_id: "s",
      warm_standbys: [{ id: "s", name: "standby-a", reachable: true, synced: true }],
      lease: { holder_id: "s", epoch: 2, fenced: true }, machines: [],
    };
    h.setApi(async (path) => {
      if (path === "/api/ha/status") return st;
      return { ok: false, error: 'standby instance changed ("11111111111111111111111111111111" != "22222222222222222222222222222222")' };
    });
    await h.exports.loadHAStatus();
    await h.clickAct("ask-failback");
    await new Promise((r) => setTimeout(r, 30));
    assert.match(h.toasts.at(-1).msg, /备站实例已变化/);
    assert.doesNotMatch(h.toasts.at(-1).msg, /1111111111111111|2222222222222222|standby instance changed/i);
  }
});

test("failback restart polling only succeeds on matching op_id and exits immediately on terminal failure", async () => {
  const mkStatus = (extra = {}) => ({
    mode: "ha", sys: "standby", role: "fenced",
    primary: { name: "hub-main" }, active_warm_id: "s",
    warm_standbys: [{ id: "s", name: "standby-a", reachable: true, synced: true }],
    lease: { holder_id: "s", epoch: 2, fenced: true }, machines: [],
    ...extra,
  });

  // Case 1: Matching op_id returns terminal failed -> exits immediately (1 poll),
  // NEVER retries as network error, and NEVER announces switchedPrimary.
  {
    const h = createRouterAlertHarness();
    let sentOpId = "";
    let statusPolls = 0;
    h.setApi(async (path, opts) => {
      if (path === "/api/ha/status") {
        if (!sentOpId) return mkStatus();
        statusPolls++;
        return mkStatus({
          sys: "switching",
          failover: { state: "uncertain", action: "failback", error: "promotion outcome unknown (op deadbeef)" },
          last_op: { id: sentOpId, action: "failback", state: "failed", error: "promotion outcome unknown (op deadbeef)" },
        });
      }
      sentOpId = opts.body.op_id;
      return { ok: true, restarting: true, op_id: sentOpId };
    });
    await h.exports.loadHAStatus();
    await h.clickAct("ask-failback");
    // Wait > 2 poll intervals (750ms) to prove polling exited immediately after the
    // terminal failed op (1 poll + 1 post-failure catch-block refresh = 2 total, NOT looping!).
    await new Promise((r) => setTimeout(r, 750));
    assert.equal(statusPolls, 2, `terminal business failure must exit polling immediately (1 poll + 1 refresh), got ${statusPolls}`);
    assert.doesNotMatch(h.toasts.at(-1).msg, /已切回/, "must NOT announce switch success on failed op");
    assert.doesNotMatch(h.toasts.at(-1).msg, /deadbeef/, "must NOT leak internal op ID");
  }

  // Case 2: Different op_id with role="primary" MUST NOT be treated as success;
  // only when matching op_id reaches state="done" does polling succeed.
  {
    const h = createRouterAlertHarness();
    let sentOpId = "";
    let pollIdx = 0;
    h.setApi(async (path, opts) => {
      if (path === "/api/ha/status") {
        if (!sentOpId) return mkStatus();
        pollIdx++;
        if (pollIdx === 1) {
          // Transient 503 transport error -> must retry!
          const e = new Error("restarting");
          e.status = 503;
          throw e;
        }
        if (pollIdx === 2) {
          // Different op_id reporting primary -> MUST NOT conclude success!
          return mkStatus({
            sys: "healthy", role: "primary",
            lease: { holder_id: "primary", epoch: 3, fenced: false },
            last_op: { id: "other-op-999", action: "failback", state: "done" },
          });
        }
        return mkStatus({
          sys: "healthy", role: "primary",
          lease: { holder_id: "primary", epoch: 3, fenced: false },
          last_op: { id: sentOpId, action: "failback", state: "done" },
        });
      }
      sentOpId = opts.body.op_id;
      return { ok: true, restarting: true, op_id: sentOpId };
    });
    await h.exports.loadHAStatus();
    await h.clickAct("ask-failback");
    await new Promise((r) => setTimeout(r, 1200));
    assert.equal(pollIdx, 3, `must ignore mismatched op_id and wait for matching op_id done, got ${pollIdx} polls`);
    assert.match(h.toasts.at(-1).msg, /已切回.*hub-main/);
  }
});
