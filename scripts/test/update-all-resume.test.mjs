import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));

function createClassList() {
  const set = new Set();
  return {
    add(...names) { for (const n of names) if (n) set.add(n); },
    remove(...names) { for (const n of names) set.delete(n); },
    toggle(name, force) {
      if (force === undefined) {
        if (set.has(name)) { set.delete(name); return false; }
        set.add(name); return true;
      }
      if (force) set.add(name);
      else set.delete(name);
      return Boolean(force);
    },
    contains(name) { return set.has(name); },
    values() { return [...set]; },
  };
}

function createElement(id = "") {
  const listeners = new Map();
  return {
    id,
    hidden: true,
    textContent: "",
    innerHTML: "",
    title: "",
    classList: createClassList(),
    addEventListener(type, fn) { listeners.set(type, fn); },
    setAttribute() {},
    removeAttribute() {},
    matches() { return false; },
    listeners,
  };
}

function createStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem(k) { return map.has(k) ? map.get(k) : null; },
    setItem(k, v) { map.set(k, String(v)); },
    removeItem(k) { map.delete(k); },
    clear() { map.clear(); },
  };
}

function createHarness({ apiImpl, sessionStorage = createStorage(), lang = "zh", primarySSE = () => "online" } = {}) {
  const dom = new Map();
  const ensureEl = (sel) => {
    if (!dom.has(sel)) dom.set(sel, createElement(sel.replace(/^[#.]/, "")));
    return dom.get(sel);
  };
  for (const sel of ["#update-note", ".side-foot", ".foot-devices", "#nav-devices", "#version-tip", "#ha-pop"]) {
    ensureEl(sel);
  }

  const toasts = [];
  const plannedRestarts = [];
  const clearedRestarts = [];
  const scheduled = [];
  let nextTimerId = 1;
  let nowMs = Date.parse("2026-12-30T04:00:00Z");

  class FakeDate extends Date {
    constructor(...args) {
      if (args.length === 0) super(nowMs);
      else super(...args);
    }
    static now() { return nowMs; }
    static parse(s) { return Date.parse(s); }
    static UTC(...args) { return Date.UTC(...args); }
  }

  const shared = {
    $: (sel) => ensureEl(sel),
    esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
    toast: (msg, tone) => toasts.push({ msg: String(msg), tone: tone || "ok" }),
    sleep: async (ms) => { nowMs += ms; await Promise.resolve(); },
    api: (p, opts) => apiImpl(p, opts),
    primarySSEConnState: () => primarySSE(),
    notePlannedHubRestart: () => plannedRestarts.push(nowMs),
    clearPlannedHubRestart: () => clearedRestarts.push(nowMs),
    touchMQ: { matches: false, addEventListener() {} },
    state: { ok: true, machines: [] },
    initialPaneState: { __init: true },
    sup: { router: { machine: "router-node" } },
    haStatus: null,
    lastDevices: null,
    view: "devices",
    devTab: "machines",
    machineList: (r) => [
      { id: "", name: r.hub.name, hub: true, online: true, version: r.hub.version, conn_state: r.hub.conn_state || "online" },
      ...(r.devices || []).filter((d) => d.kind === "machine"),
    ],
    renderSideCalls: 0,
    renderHaPopoverCalls: 0,
    drawFleetUpCalls: 0,
    updateMobileBadgesCalls: 0,
    checkUpdatesCalls: 0,
    loadHAStatusCalls: 0,
    renderSide() { shared.renderSideCalls++; },
    renderHaPopover() { shared.renderHaPopoverCalls++; },
    drawFleetUp() { shared.drawFleetUpCalls++; },
    updateMobileBadges() { shared.updateMobileBadgesCalls++; },
    checkUpdates() { shared.checkUpdatesCalls++; },
    loadHAStatus() { shared.loadHAStatusCalls++; },
    loadDevices() {},
    deviceList: async () => shared.lastDevices,
    drawDevicesBody() {},
    DEV_VIEW: { machines: () => "" },
    scrollByRoute: new Map(),
    store: { set() {} },
  };

  const modules = [];
  const ctx = {
    window: {},
    globalThis: {},
    document: { hidden: false, addEventListener() {} },
    location: { hash: "" },
    sessionStorage,
    URLSearchParams,
    AbortController,
    Date: FakeDate,
    console,
    setTimeout(fn, ms = 0) {
      const id = nextTimerId++;
      const entry = { id, fn, at: nowMs + ms, cleared: false };
      scheduled.push(entry);
      return { id, unref() {} };
    },
    clearTimeout(handle) {
      const id = typeof handle === "object" ? handle?.id : handle;
      const hit = scheduled.find((x) => x.id === id);
      if (hit) hit.cleared = true;
    },
    setInterval() { return 0; },
    clearInterval() {},
    duomuApp: {
      register(gen) { modules.push(gen); },
    },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;

  vm.runInNewContext(readFileSync(path.join(root, "web/i18n.js"), "utf8"), ctx);
  for (const name of readdirSync(path.join(root, "web")).filter((f) => f.startsWith("i18n-") && f.endsWith(".js")).sort()) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang, { persist: false });
  vm.runInNewContext(readFileSync(path.join(root, "web/conn-state-model.js"), "utf8"), ctx);
  vm.runInNewContext(readFileSync(path.join(root, "web/app-devices-upgrades.js"), "utf8"), ctx);
  vm.runInNewContext(readFileSync(path.join(root, "web/app-conn-update.js"), "utf8"), ctx);

  for (const gen of modules) {
    const it = gen(shared);
    const first = it.next();
    if (first.value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(first.value));
    it.next();
  }

  return {
    shared,
    dom,
    i18n: ctx.DuomuI18n,
    model: ctx.duomuConnState,
    toasts,
    plannedRestarts,
    clearedRestarts,
    sessionStorage,
    get now() { return nowMs; },
    advance(ms) {
      nowMs += ms;
      for (const entry of [...scheduled]) {
        if (!entry.cleared && entry.at <= nowMs) {
          entry.cleared = true;
          entry.fn();
        }
      }
    },
    async flush(n = 8) {
      for (let i = 0; i < n; i++) await Promise.resolve();
    },
  };
}

function makeFleetCluster({
  oldVer = "v2026.1230.1",
  newVer = "v2026.1230.2",
  hubPostBehavior = "ok", // "ok" | "502_upgraded" | "502_unchanged_failed" | "502_unchanged_no_wave" | "502_update_failed" | "drop_upgraded" | "abort_slow_download"
  versionFailsDuringHubRestart = 0,
} = {}) {
  const machines = {
    "": { id: "", name: "hub-primary", local: true, online: true, version: oldVer, is_router: false, conn_state: "online" },
    "node-a": { id: "node-a", name: "node-a", local: false, online: true, version: oldVer, is_router: false, conn_state: "online" },
    "router-node": { id: "router-node", name: "router-node", local: false, online: true, version: oldVer, is_router: true, conn_state: "online" },
  };
  let wave = null;
  let versionFailBudget = 0;
  let hubDownloadPollsLeft = 0;
  let hubRestartingPollsLeft = 0;
  let hubFinishOutcome = null; // "done" | "failed" | null
  let activeInFlight = new Set();
  const events = [];

  function versionSnapshot() {
    const list = Object.values(machines).map((m) => ({
      ...m,
      outdated: m.online && m.version !== newVer,
    }));
    const resp = {
      version: machines[""].version,
      latest: newVer,
      outdated: list.filter((m) => m.outdated).map((m) => m.name),
      machines: list,
    };
    if (wave) {
      const done = wave.items.filter((i) => i.status === "done").length;
      const failed = wave.items.filter((i) => i.status === "failed").length;
      const active = wave.items.filter((i) => i.status === "downloading" || i.status === "restarting").length;
      const waiting = wave.items.filter((i) => i.status === "waiting").length;
      const total = wave.items.length;
      const running = active > 0 || (waiting > 0 && failed === 0);
      resp.upgrade = {
        target_version: newVer,
        active: true,
        running,
        between_steps: running && active === 0 && waiting > 0,
        done,
        total,
        failed,
        all_done: !running && failed === 0 && done === total,
        updated_at: new Date().toISOString(),
        items: wave.items.map((i) => ({ ...i })),
      };
    }
    return resp;
  }

  function ensureWave() {
    if (wave) return;
    wave = {
      target_version: newVer,
      items: [
        { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: oldVer, version: machines[""].version, status: machines[""].version === newVer ? "done" : "waiting", error: "", error_code: "" },
        { id: "node-a", name: "node-a", local: false, is_router: false, phase: 2, from_version: oldVer, version: machines["node-a"].version, status: machines["node-a"].version === newVer ? "done" : "waiting", error: "", error_code: "" },
        { id: "router-node", name: "router-node", local: false, is_router: true, phase: 3, from_version: oldVer, version: machines["router-node"].version, status: machines["router-node"].version === newVer ? "done" : "waiting", error: "", error_code: "" },
      ],
    };
  }

  async function api(p, opts = {}) {
    const u = new URL(p, "http://hub.local");
    const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();

    if (u.pathname === "/api/update/run" && method === "DELETE") {
      events.push({ kind: "release", run: u.searchParams.get("run") || "" });
      return { ok: true };
    }

    if (u.pathname === "/api/version") {
      events.push({ kind: "version", refresh: u.searchParams.get("refresh") === "1" });
      if (hubDownloadPollsLeft > 0) {
        hubDownloadPollsLeft--;
        if (hubDownloadPollsLeft === 0) {
          wave.items[0].status = "restarting";
          hubRestartingPollsLeft = 1;
        }
        return versionSnapshot();
      }
      if (hubRestartingPollsLeft > 0) {
        hubRestartingPollsLeft--;
        if (hubRestartingPollsLeft === 0) {
          versionFailBudget = versionFailsDuringHubRestart;
        }
        return versionSnapshot();
      }
      if (versionFailBudget > 0) {
        versionFailBudget--;
        if (versionFailBudget % 2 === 0) {
          throw Object.assign(new Error("HTTP 502"), { status: 502 });
        }
        throw new TypeError("连不上 hub，请检查网络后重试");
      }
      if (hubFinishOutcome === "done") {
        hubFinishOutcome = null;
        machines[""].version = newVer;
        if (wave) {
          wave.items[0].status = "done";
          wave.items[0].version = newVer;
        }
      } else if (hubFinishOutcome === "failed") {
        hubFinishOutcome = null;
        if (wave) {
          wave.items[0].status = "failed";
          wave.items[0].error_code = "version_unchanged";
          wave.items[0].error = "重启后仍为旧版本";
        }
      }
      return versionSnapshot();
    }

    if (u.pathname === "/api/update" && method === "POST") {
      const target = u.searchParams.get("machine") || "";
      const run = u.searchParams.get("run") || "";
      const concurrent = [...activeInFlight];
      events.push({ kind: "update", target: target || "hub", run, concurrent });
      activeInFlight.add(target || "hub");
      try {
        if (target === "") {
          if (hubPostBehavior === "502_unchanged_no_wave") {
            versionFailBudget = versionFailsDuringHubRestart;
            throw Object.assign(new Error("HTTP 502"), { status: 502 });
          }
          ensureWave();
          if (hubPostBehavior === "502_update_failed") {
            wave.items[0].status = "failed";
            wave.items[0].error = "更新失败：下载校验失败";
            throw Object.assign(new Error("更新失败：下载校验失败"), { status: 502, code: "update_failed" });
          }
          if (hubPostBehavior === "502_upgraded") {
            wave.items[0].status = "restarting";
            versionFailBudget = versionFailsDuringHubRestart;
            hubFinishOutcome = "done";
            throw Object.assign(new Error("HTTP 502"), { status: 502 });
          }
          if (hubPostBehavior === "drop_upgraded") {
            wave.items[0].status = "restarting";
            versionFailBudget = versionFailsDuringHubRestart;
            hubFinishOutcome = "done";
            throw new TypeError("连不上 hub，请检查网络后重试");
          }
          if (hubPostBehavior === "abort_slow_download") {
            wave.items[0].status = "downloading";
            hubDownloadPollsLeft = 2;
            hubFinishOutcome = "done";
            const abortErr = new Error("aborted");
            abortErr.name = "AbortError";
            throw abortErr;
          }
          if (hubPostBehavior === "502_unchanged_failed") {
            wave.items[0].status = "restarting";
            versionFailBudget = versionFailsDuringHubRestart;
            hubFinishOutcome = "failed";
            throw Object.assign(new Error("HTTP 502"), { status: 502 });
          }
          // Normal 200 OK
          wave.items[0].status = "restarting";
          versionFailBudget = versionFailsDuringHubRestart;
          hubFinishOutcome = "done";
          return { ok: true, from: oldVer, version: newVer };
        }

        // Remote node upgrade (node-a or router-node)
        ensureWave();
        const item = wave.items.find((i) => i.id === target);
        item.status = "done";
        item.version = newVer;
        machines[target].version = newVer;
        return { ok: true, from: oldVer, version: newVer };
      } finally {
        activeInFlight.delete(target || "hub");
      }
    }

    throw new Error(`unexpected api call: ${method} ${p}`);
  }

  return { api, events, machines, getWave: () => wave, versionSnapshot };
}

test("Issue 1a: normal return upgrades Hub -> non-Router node -> Router node in strict order", async () => {
  const cluster = makeFleetCluster({ hubPostBehavior: "ok", versionFailsDuringHubRestart: 1 });
  const h = createHarness({ apiImpl: cluster.api });

  h.shared.handleConnUpdateAction("update-all");
  await h.flush(60);

  const updates = cluster.events.filter((e) => e.kind === "update");
  assert.deepEqual(updates.map((e) => e.target), ["hub", "node-a", "router-node"]);
  assert.equal(new Set(updates.map((e) => e.run)).size, 1);
  assert.ok(updates.every((e) => e.concurrent.length === 0));
  assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 0);
  assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
});

test("Issue 1b: Hub POST 502 + /api/version failures during restart resumes remaining nodes once Hub returns upgraded", async () => {
  const cluster = makeFleetCluster({ hubPostBehavior: "502_upgraded", versionFailsDuringHubRestart: 3 });
  const h = createHarness({ apiImpl: cluster.api });

  h.shared.handleConnUpdateAction("update-all");
  await h.flush(80);

  const updates = cluster.events.filter((e) => e.kind === "update");
  assert.deepEqual(updates.map((e) => e.target), ["hub", "node-a", "router-node"],
    "must not re-trigger Hub and must continue to node-a then router-node");
  assert.equal(new Set(updates.map((e) => e.run)).size, 1, "must reuse the same run id");
  assert.ok(updates.every((e) => e.concurrent.length === 0), "must not overlap Hub and node upgrades");
  assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 0,
    `uncertain 502 followed by successful Hub upgrade must not show error toast: ${JSON.stringify(h.toasts)}`);
  assert.equal(cluster.machines[""].version, "v2026.1230.2");
  assert.equal(cluster.machines["node-a"].version, "v2026.1230.2");
  assert.equal(cluster.machines["router-node"].version, "v2026.1230.2");
  assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null, "dispatch owner clears after allDone");
});

test("Issue 1c: Hub stream drop and >90s download AbortError wait through downloading/restarting/version failures and continue", async () => {
  for (const mode of ["drop_upgraded", "abort_slow_download"]) {
    const cluster = makeFleetCluster({ hubPostBehavior: mode, versionFailsDuringHubRestart: 2 });
    const h = createHarness({ apiImpl: cluster.api });

    h.shared.handleConnUpdateAction("update-all");
    await h.flush(100);

    const updates = cluster.events.filter((e) => e.kind === "update");
    assert.deepEqual(updates.map((e) => e.target), ["hub", "node-a", "router-node"], `${mode} must continue in order`);
    assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 0, `${mode} must not pop error toast`);
  }
});

test("Issue 1d: Hub POST 502 when Hub truly did NOT upgrade reports failure, clears owner, and stops remaining nodes", async () => {
  for (const mode of ["502_unchanged_failed", "502_unchanged_no_wave", "502_update_failed"]) {
    for (const lang of ["zh", "en"]) {
      const cluster = makeFleetCluster({
        hubPostBehavior: mode,
        versionFailsDuringHubRestart: mode === "502_update_failed" ? 0 : 2,
      });
      const h = createHarness({ apiImpl: cluster.api, lang });

      h.shared.handleConnUpdateAction("update-all");
      await h.flush(80);

      const updates = cluster.events.filter((e) => e.kind === "update");
      assert.deepEqual(updates.map((e) => e.target), ["hub"], `${mode} (${lang}) must not upgrade remaining nodes`);
      const errToasts = h.toasts.filter((x) => x.tone === "attn");
      assert.ok(errToasts.length >= 1, `${mode} (${lang}) must surface a failure toast`);
      if (lang === "en" && mode === "502_unchanged_failed") {
        assert.equal(/[\u4e00-\u9fff]/.test(errToasts[0].msg), false, `EN toast must not leak CJK: ${errToasts[0].msg}`);
      }
      assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null, `${mode} must clear dispatch owner on real failure`);
      assert.equal(cluster.machines["node-a"].version, "v2026.1230.1");
      assert.equal(cluster.machines["router-node"].version, "v2026.1230.1");
    }
  }
});

test("Issue 1e: same-tab refresh after Hub 502/restart resumes remaining nodes via preserved dispatch owner", async () => {
  const sharedSession = createStorage();
  const runId = "web-resume-run-1";
  sharedSession.setItem("duomu.upgradeDispatch.v1", JSON.stringify({
    target: "v2026.1230.2",
    run: runId,
    startedAt: Date.parse("2026-12-30T04:00:00Z"),
  }));

  const cluster = makeFleetCluster({ hubPostBehavior: "ok" });
  cluster.machines[""].version = "v2026.1230.2";
  // Pre-seed Hub-persisted wave: Hub is already done, node-a & router-node waiting.
  let initialProbeFailed = false;
  const resumedUpdates = [];
  const api = async (p, opts = {}) => {
    const u = new URL(p, "http://hub.local");
    const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
    if (u.pathname === "/api/version") {
      // Simulate initial 200ms boot probe failing while Hub is still restarting
      if (!initialProbeFailed) {
        initialProbeFailed = true;
        throw Object.assign(new Error("HTTP 502"), { status: 502 });
      }
      return cluster.versionSnapshot();
    }
    if (u.pathname === "/api/update" && method === "POST") {
      resumedUpdates.push({ target: u.searchParams.get("machine") || "hub", run: u.searchParams.get("run") });
    }
    return cluster.api(p, opts);
  };

  const h = createHarness({ apiImpl: api, sessionStorage: sharedSession });
  // 200ms boot probe fails during restart — must NOT clear dispatch owner
  h.advance(250);
  await h.flush(10);
  assert.ok(sharedSession.getItem("duomu.upgradeDispatch.v1"), "transient /api/version failure on reload must keep dispatch owner");

  // Hub finishes restarting and SSE state frame delivers authoritative wave
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
      { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1" },
      { id: "router-node", name: "router-node", local: false, online: true, version: "v2026.1230.1" },
    ],
    upgrade: {
      target_version: "v2026.1230.2",
      active: true,
      running: true,
      between_steps: true,
      done: 1,
      total: 3,
      failed: 0,
      items: [
        { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.2", status: "done" },
        { id: "node-a", name: "node-a", local: false, phase: 2, version: "v2026.1230.1", status: "waiting" },
        { id: "router-node", name: "router-node", local: false, is_router: true, phase: 3, version: "v2026.1230.1", status: "waiting" },
      ],
    },
  };
  h.shared.onConnUpdateStateFrame();
  await h.flush(60);

  assert.deepEqual(resumedUpdates, [
    { target: "node-a", run: runId },
    { target: "router-node", run: runId },
  ]);
  assert.equal(sharedSession.getItem("duomu.upgradeDispatch.v1"), null);
});

test("Issue 2a: within 15m of allDone, an offline old-version computer reconnecting restores sidebar '有新版' and '全部更新' immediately", async () => {
  const h = createHarness({ apiImpl: async () => ({}) });
  const doneAt = new Date(h.now - 2 * 60 * 1000).toISOString(); // 2m ago (>30s pill, <15m TTL)
  const allDoneWave = {
    target_version: "v2026.1230.2",
    active: true,
    running: false,
    done: 2,
    total: 2,
    failed: 0,
    skipped: 1,
    all_done: true,
    updated_at: doneAt,
    items: [
      { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.2", status: "done" },
      { id: "macbook", name: "macbook", local: false, phase: 2, version: "v2026.1230.2", status: "done" },
      { id: "studio", name: "studio", local: false, phase: 2, version: "v2026.1230.1", status: "skipped" },
    ],
  };

  // Baseline: studio is offline -> allDone stands, sidebar note hidden, popover & devices show 完成.
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
      { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", local: false, online: false, version: "v2026.1230.1" },
    ],
    upgrade: allDoneWave,
  };
  h.shared.onConnUpdateStateFrame();
  h.shared.syncUpdateNote({
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: false, version: "v2026.1230.1" },
    ],
  });

  const updNote = h.dom.get("#update-note");
  assert.equal(updNote.hidden, true, "baseline: no online outdated computer -> sidebar note stays hidden");
  const basePop = h.shared.renderHaPopFooterHTML({ primary: { version: "v2026.1230.2", latest: "v2026.1230.2" } }, !updNote.hidden);
  assert.match(basePop.html, /update-done-dismiss/, "baseline: popover shows 完成");
  const baseBanner = h.shared.fleetUpBar({
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: false, version: "v2026.1230.1" },
    ],
  });
  assert.match(baseBanner, /data-fleet-up="stop"/, "baseline: devices page shows 完成");

  // Now studio comes back online on v2026.1230.1 while Hub's upgrade snapshot is still allDone!
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
      { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", local: false, online: true, version: "v2026.1230.1" },
    ],
    upgrade: allDoneWave,
  };
  h.shared.onConnUpdateStateFrame();
  h.shared.syncUpdateNote({
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: true, version: "v2026.1230.1" },
    ],
  });

  assert.equal(updNote.hidden, false, "offline old computer returning must immediately show sidebar #update-note");
  assert.equal(updNote.classList.contains("is-done"), false);
  assert.equal(updNote.textContent, "有新版");

  const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: "v2026.1230.2", latest: "v2026.1230.2" } }, !updNote.hidden);
  assert.match(popFoot.html, /data-ha-act="update-all"/, "popover must show 全部更新 immediately");
  assert.doesNotMatch(popFoot.html, /update-done-dismiss/, "popover must not stay stuck on 完成");

  const devBanner = h.shared.fleetUpBar({
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: true, version: "v2026.1230.1" },
    ],
  });
  assert.match(devBanner, /data-fleet-up="start"/, "devices page must show 全部更新 immediately");
  assert.doesNotMatch(devBanner, /data-fleet-up="stop"/, "devices page must not stay stuck on 完成");

  // Switching language to EN updates text cleanly with zero CJK leak
  h.i18n.setLang("en", { persist: false });
  assert.equal(updNote.hidden, false);
  assert.equal(/[\u4e00-\u9fff]/.test(updNote.textContent), false);
});

test("Issue 2b: within 15m of allDone (both inside 30s pill and after), a newer release restores '有新版' and '全部更新' immediately", async () => {
  for (const ageMs of [5 * 1000, 3 * 60 * 1000]) {
    const h = createHarness({ apiImpl: async () => ({}) });
    const allDoneWave = {
      target_version: "v2026.1230.2",
      active: true,
      running: false,
      done: 2,
      total: 2,
      failed: 0,
      all_done: true,
      updated_at: new Date(h.now - ageMs).toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.2", status: "done" },
        { id: "macbook", name: "macbook", local: false, phase: 2, version: "v2026.1230.2", status: "done" },
      ],
    };

    h.shared.state = {
      ok: true,
      machines: [
        { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
        { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.2" },
      ],
      upgrade: allDoneWave,
    };
    h.shared.onConnUpdateStateFrame();

    // Newer version v2026.1230.3 released while Hub's upgrade snapshot is still allDone for .2!
    const devResp = {
      latest: "v2026.1230.3",
      hub: { name: "hub-primary", version: "v2026.1230.2" },
      devices: [
        { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      ],
    };
    h.shared.syncUpdateNote(devResp);

    const updNote = h.dom.get("#update-note");
    assert.equal(updNote.hidden, false, `age=${ageMs}: newer release must immediately show #update-note`);
    assert.equal(updNote.classList.contains("is-done"), false, `age=${ageMs}: must clear is-done class`);
    assert.equal(updNote.textContent, "有新版");

    const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: "v2026.1230.2", latest: "v2026.1230.3" } }, !updNote.hidden);
    assert.match(popFoot.html, /data-ha-act="update-all"/, `age=${ageMs}: popover must show 全部更新`);
    assert.match(popFoot.html, /→ \.3/, `age=${ageMs}: popover must show new target .3`);
    assert.doesNotMatch(popFoot.html, /update-done-dismiss/);

    const devBanner = h.shared.fleetUpBar(devResp);
    assert.match(devBanner, /data-fleet-up="start"/, `age=${ageMs}: devices banner must show 全部更新`);
    assert.match(devBanner, /v2026\.1230\.3/);
    assert.doesNotMatch(devBanner, /data-fleet-up="stop"/);
  }
});

test("Issue 2c: dev Hub does not falsely supersede an allDone wave when all release nodes are current", () => {
  const h = createHarness({ apiImpl: async () => ({}) });
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "dev" },
      { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.2" },
    ],
    upgrade: {
      target_version: "v2026.1230.2",
      active: true,
      running: false,
      done: 1,
      total: 1,
      failed: 0,
      all_done: true,
      updated_at: new Date(h.now - 5 * 1000).toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, phase: 1, version: "dev", status: "up_to_date" },
        { id: "macbook", name: "macbook", local: false, phase: 2, version: "v2026.1230.2", status: "done" },
      ],
    },
  };
  h.shared.onConnUpdateStateFrame();
  assert.equal(h.shared.isFleetRolloutActive(), true);
  const updNote = h.dom.get("#update-note");
  assert.equal(updNote.hidden, false, "within 30s green completion pill is visible");
  assert.equal(updNote.classList.contains("is-done"), true);
  const hasRealUpdate = Boolean(!updNote.hidden && !updNote.classList.contains("is-done") && !updNote.classList.contains("is-updating") && !updNote.classList.contains("is-failed"));
  const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: "dev", latest: "v2026.1230.2" } }, hasRealUpdate);
  assert.match(popFoot.html, /update-done-dismiss/);
});
