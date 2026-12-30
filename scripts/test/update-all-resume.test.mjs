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
    renderSide() {
      shared.renderSideCalls++;
      // Mirror web/app-sidebar.js:822 — real renderSide() calls onConnUpdateStateFrame().
      if (!shared._inRenderSide) {
        shared._inRenderSide = true;
        try { shared.onConnUpdateStateFrame?.(); } finally { shared._inRenderSide = false; }
      }
    },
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

test("Issue 1c: Hub stream drop waits through restarting/version failures and continues remaining nodes", async () => {
  const cluster = makeFleetCluster({ hubPostBehavior: "drop_upgraded", versionFailsDuringHubRestart: 2 });
  const h = createHarness({ apiImpl: cluster.api });

  h.shared.handleConnUpdateAction("update-all");
  await h.flush(100);

  const updates = cluster.events.filter((e) => e.kind === "update");
  assert.deepEqual(updates.map((e) => e.target), ["hub", "node-a", "router-node"], "drop_upgraded must continue in order");
  assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 0, "drop_upgraded must not pop error toast");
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
      run: runId,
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

test("Review #1: devices page does not flash '全部更新' right after allDone before device list refreshes", () => {
  const h = createHarness({ apiImpl: async () => ({}) });
  const staleDevices = {
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.1" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.1" },
      // studio was online when devices page loaded earlier, then went offline before rollout
      { id: "studio", name: "studio", kind: "machine", online: true, version: "v2026.1230.1" },
    ],
  };
  h.shared.lastDevices = staleDevices;
  h.shared.syncUpdateNote(staleDevices);

  // Wave runs first, then transitions to allDone (hub + macbook done, studio skipped offline).
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1" },
      { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.1" },
    ],
    upgrade: {
      run: "web-r1",
      target_version: "v2026.1230.2",
      active: true,
      running: true,
      done: 1,
      total: 2,
      failed: 0,
      skipped: 1,
      updated_at: new Date(h.now).toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.2", status: "done" },
        { id: "macbook", name: "macbook", local: false, phase: 2, version: "v2026.1230.1", status: "restarting" },
        { id: "studio", name: "studio", local: false, phase: 2, version: "v2026.1230.1", status: "skipped" },
      ],
    },
  };
  h.shared.onConnUpdateStateFrame();

  // Wave finishes -> SSE delivers allDone while shared.lastDevices is STILL staleDevices (for ~350ms).
  h.advance(2000);
  h.shared.state = {
    ok: true,
    machines: [
      { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
      { id: "macbook", name: "macbook", local: false, online: true, version: "v2026.1230.2" },
    ],
    upgrade: {
      run: "web-r1",
      target_version: "v2026.1230.2",
      active: true,
      running: false,
      done: 2,
      total: 2,
      failed: 0,
      skipped: 1,
      all_done: true,
      updated_at: new Date(h.now).toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.2", status: "done" },
        { id: "macbook", name: "macbook", local: false, phase: 2, version: "v2026.1230.2", status: "done" },
        { id: "studio", name: "studio", local: false, phase: 2, version: "v2026.1230.1", status: "skipped" },
      ],
    },
  };
  h.shared.onConnUpdateStateFrame();

  // Before /api/devices returns, drawFleetUp renders with staleDevices: MUST show 完成, NEVER flash 全部更新!
  const beforeRefreshBanner = h.shared.fleetUpBar(staleDevices);
  assert.match(beforeRefreshBanner, /data-fleet-up="stop"/, `must not flash 全部更新 before device list refreshes: ${beforeRefreshBanner}`);
  assert.doesNotMatch(beforeRefreshBanner, /data-fleet-up="start"/);

  // 350ms later, fresh /api/devices returns with studio offline -> still 完成.
  h.advance(350);
  const freshDevices = {
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: false, version: "v2026.1230.1" },
    ],
  };
  h.shared.lastDevices = freshDevices;
  h.shared.syncUpdateNote(freshDevices);
  assert.match(h.shared.fleetUpBar(freshDevices), /data-fleet-up="stop"/);

  // Later, studio reconnects online on old version -> fresh devices list supersedes allDone immediately.
  h.advance(60_000);
  const afterStudioBack = {
    latest: "v2026.1230.2",
    hub: { name: "hub-primary", version: "v2026.1230.2" },
    devices: [
      { id: "macbook", name: "macbook", kind: "machine", online: true, version: "v2026.1230.2" },
      { id: "studio", name: "studio", kind: "machine", online: true, version: "v2026.1230.1" },
    ],
  };
  h.shared.lastDevices = afterStudioBack;
  h.shared.syncUpdateNote(afterStudioBack);
  assert.match(h.shared.fleetUpBar(afterStudioBack), /data-fleet-up="start"/);
  assert.equal(h.dom.get("#update-note").hidden, false);
});

test("Review #2: definite failure (update_failed) surfaces toast immediately even when status lags 400ms or stays stuck on downloading", async () => {
  for (const mode of ["lag_400ms", "stuck_downloading"]) {
    let versionCalls = 0;
    const postTargets = [];
    let failedAt = Infinity;
    let h;

    const api = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
      if (u.pathname === "/api/version") {
        versionCalls++;
        if (u.searchParams.get("refresh") === "1") {
          return {
            version: "v2026.1230.1",
            latest: "v2026.1230.2",
            outdated: ["hub-primary", "node-a"],
            machines: [
              { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
              { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
            ],
          };
        }
        const isFailed = mode === "lag_400ms" && h.now >= failedAt;
        return {
          version: "v2026.1230.1",
          latest: "v2026.1230.2",
          outdated: ["hub-primary", "node-a"],
          machines: [
            { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
            { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
          ],
          upgrade: {
            run: "web-fail-1",
            target_version: "v2026.1230.2",
            active: true,
            running: !isFailed,
            done: 0,
            total: 2,
            failed: isFailed ? 1 : 0,
            updated_at: new Date(h.now).toISOString(),
            items: [
              {
                id: "", name: "hub-primary", local: true, phase: 1,
                version: "v2026.1230.1", status: isFailed ? "failed" : "downloading",
                error: isFailed ? "更新失败：下载的文件校验不对，再试一次" : "",
              },
              { id: "node-a", name: "node-a", local: false, phase: 2, version: "v2026.1230.1", status: "waiting" },
            ],
          },
        };
      }
      if (u.pathname === "/api/update" && method === "POST") {
        postTargets.push(u.searchParams.get("machine") || "hub");
        failedAt = h.now + 400;
        throw Object.assign(new Error("更新失败：下载的文件校验不对，再试一次"), { status: 502, code: "update_failed" });
      }
      throw new Error(`unexpected ${method} ${p}`);
    };

    h = createHarness({ apiImpl: api });
    const startNow = h.now;
    h.shared.handleConnUpdateAction("update-all");
    await h.flush(40);

    assert.deepEqual(postTargets, ["hub"], `${mode}: must not continue to node-a`);
    assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 1, `${mode}: definite failure must surface toast`);
    assert.match(h.toasts[0].msg, /校验不对/);
    assert.ok(h.now - startNow < 5000, `${mode}: must fail promptly instead of waiting 3m (elapsed=${h.now - startNow}ms)`);
    assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
    if (mode === "stuck_downloading") {
      // Must not stay stuck in "升级中" when backend status never leaves downloading.
      assert.equal(h.dom.get("#update-note").classList.contains("is-updating"), false,
        "stuck downloading after definite failure must exit updating pill");
    }
  }
});

test("Review #3: Hub never returns after 502 -> plain-language timeout toast (ZH & EN), footer exits updating, Update all re-enables", async () => {
  for (const lang of ["zh", "en"]) {
    let hubPosted = false;
    let h;
    const api = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update/run" && method === "DELETE") {
        throw Object.assign(new Error("HTTP 502"), { status: 502 });
      }
      if (u.pathname === "/api/version") {
        if (!hubPosted) {
          return {
            version: "v2026.1230.1",
            latest: "v2026.1230.2",
            outdated: ["hub-primary", "node-a"],
            machines: [
              { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
              { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
            ],
          };
        }
        throw Object.assign(new Error("HTTP 502"), { status: 502 });
      }
      if (u.pathname === "/api/update" && method === "POST") {
        hubPosted = true;
        // Hub pushed updating snapshot right before dying/restarting and never came back.
        h.shared.state = {
          ok: true,
          machines: [
            { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1" },
            { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1" },
          ],
          upgrade: {
            run: "web-never-back",
            target_version: "v2026.1230.2",
            active: true,
            running: true,
            done: 0,
            total: 2,
            failed: 0,
            updated_at: new Date(h.now).toISOString(),
            items: [
              { id: "", name: "hub-primary", local: true, phase: 1, version: "v2026.1230.1", status: "restarting" },
              { id: "node-a", name: "node-a", local: false, phase: 2, version: "v2026.1230.1", status: "waiting" },
            ],
          },
        };
        h.shared.onConnUpdateStateFrame();
        throw Object.assign(new Error("HTTP 502"), { status: 502 });
      }
      throw new Error(`unexpected ${method} ${p}`);
    };

    h = createHarness({ apiImpl: api, lang });
    h.shared.handleConnUpdateAction("update-all");
    await h.flush(1500);

    const errToasts = h.toasts.filter((x) => x.tone === "attn");
    assert.equal(errToasts.length, 1, `${lang}: expected 1 timeout toast`);
    assert.notEqual(errToasts[0].msg, "HTTP 502", `${lang}: must use plain-language timeout wording, not bare HTTP 502`);
    if (lang === "zh") {
      assert.match(errToasts[0].msg, /超时/);
    } else {
      assert.match(errToasts[0].msg, /Timed out/i);
      assert.equal(/[\u4e00-\u9fff]/.test(errToasts[0].msg), false, `EN toast leaked CJK: ${errToasts[0].msg}`);
    }

    // Footer & popover must exit "升级中 0/2" and re-enable "全部更新"
    const updNote = h.dom.get("#update-note");
    assert.equal(updNote.classList.contains("is-updating"), false, `${lang}: sidebar pill must exit is-updating`);
    assert.equal(h.shared.isFleetRolloutActive(), false, `${lang}: stale hubUpgrade must clear on timeout`);
    const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: "v2026.1230.1", latest: "v2026.1230.2" } }, true);
    assert.equal(popFoot.progress, false, `${lang}: popover footer must exit progress bar`);
    assert.match(popFoot.html, /data-ha-act="update-all"/, `${lang}: Update all button must return`);
    assert.doesNotMatch(popFoot.html, /data-ha-act="update-all"[^>]*disabled/, `${lang}: Update all button must be clickable`);
    assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
  }
});

test("R2 scope: slow download (>90s AbortError) fails like main and re-enables Update all without resuming", async () => {
  const oldVer = "v2026.1230.1";
  const newVer = "v2026.1230.2";
  const machines = {
    "": { id: "", name: "hub-primary", local: true, online: true, version: oldVer, is_router: false, conn_state: "online" },
    "node-a": { id: "node-a", name: "node-a", local: false, online: true, version: oldVer, is_router: false, conn_state: "online" },
  };
  const posts = [];
  let h;

  const api = async (p, opts = {}) => {
    const u = new URL(p, "http://hub.local");
    const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
    if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
    if (u.pathname === "/api/version") {
      const list = Object.values(machines).map((m) => ({ ...m, outdated: m.online && m.version !== newVer }));
      return { version: oldVer, latest: newVer, outdated: list.map((m) => m.name), machines: list };
    }
    if (u.pathname === "/api/update" && method === "POST") {
      posts.push(u.searchParams.get("machine") || "hub");
      return await new Promise((_resolve, reject) => {
        opts.signal?.addEventListener("abort", () => {
          const abortErr = new Error("aborted");
          abortErr.name = "AbortError";
          reject(abortErr);
        });
        h.advance(90_000);
      });
    }
    throw new Error(`unexpected ${method} ${p}`);
  };

  h = createHarness({ apiImpl: api });
  h.shared.handleConnUpdateAction("update-all");
  await h.flush(60);

  assert.deepEqual(posts, ["hub"], "90s download abort must not continue to node-a");
  assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 1);
  assert.match(h.toasts[0].msg, /超时/);
  assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
  const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: oldVer, latest: newVer } }, true);
  assert.match(popFoot.html, /data-ha-act="update-all"/);
  assert.doesNotMatch(popFoot.html, /data-ha-act="update-all"[^>]*disabled/);
});

test("Review #5: refresh only resumes own run; mismatched or missing run stays read-only bystander", async () => {
  for (const tc of [
    { name: "mismatched_run", ownerRun: "web-tab-A", waveRun: "script-other-B", wantPosts: [] },
    { name: "missing_wave_run", ownerRun: "web-tab-A", waveRun: "", wantPosts: [] },
    { name: "missing_owner_run", ownerRun: "", waveRun: "web-tab-A", wantPosts: [] },
    { name: "matching_run", ownerRun: "web-tab-A", waveRun: "web-tab-A", wantPosts: ["node-a", "router-node"] },
  ]) {
    const sess = createStorage();
    sess.setItem("duomu.upgradeDispatch.v1", JSON.stringify({
      target: "v2026.1230.2",
      ...(tc.ownerRun ? { run: tc.ownerRun } : {}),
      startedAt: Date.parse("2026-12-30T04:00:00Z"),
    }));
    const posts = [];
    const cluster = makeFleetCluster({ hubPostBehavior: "ok" });
    cluster.machines[""].version = "v2026.1230.2";
    const api = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update" && method === "POST") {
        posts.push({ target: u.searchParams.get("machine") || "hub", run: u.searchParams.get("run") });
      }
      return cluster.api(p, opts);
    };
    const h = createHarness({ apiImpl: api, sessionStorage: sess });
    h.shared.state = {
      ok: true,
      machines: [
        { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.2" },
        { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1" },
        { id: "router-node", name: "router-node", local: false, online: true, version: "v2026.1230.1" },
      ],
      upgrade: {
        ...(tc.waveRun ? { run: tc.waveRun } : {}),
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

    assert.deepEqual(posts.map((x) => x.target), tc.wantPosts, `${tc.name}: unexpected resume POSTs`);
    if (tc.wantPosts.length > 0) {
      assert.ok(posts.every((x) => x.run === tc.ownerRun));
    }
  }
});

test("Review #6 (P2): failover to standby reports promptly without 3m wait; manually upgraded machine is skipped without POST", async () => {
  // Part A-1: POST /api/update returns 503 ha_fenced -> immediate friendly toast, no 3m wait.
  for (const lang of ["zh", "en"]) {
    const posts = [];
    const api = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
      if (u.pathname === "/api/version") {
        return {
          version: "v2026.1230.1",
          latest: "v2026.1230.2",
          ha_role: posts.length ? "standby" : undefined,
          outdated: ["hub-primary", "node-a"],
          machines: [
            { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
            { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
          ],
        };
      }
      if (u.pathname === "/api/update" && method === "POST") {
        posts.push(u.searchParams.get("machine") || "hub");
        throw Object.assign(new Error("hub is fenced or in standby mode"), { status: 503, code: "ha_fenced" });
      }
      throw new Error(`unexpected ${method} ${p}`);
    };
    const h = createHarness({ apiImpl: api, lang });
    const startNow = h.now;
    h.shared.handleConnUpdateAction("update-all");
    await h.flush(40);

    assert.deepEqual(posts, ["hub"]);
    assert.ok(h.now - startNow < 5000, `503 ha_fenced (${lang}) must fail immediately, elapsed=${h.now - startNow}ms`);
    assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 1);
    if (lang === "en") assert.equal(/[\u4e00-\u9fff]/.test(h.toasts[0].msg), false);
    assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
  }

  // Part A-2: Hub POST 200 (or 502) -> during wait, Hub fails over to standby (/api/version reports ha_role: "standby") -> stops promptly, no 3m wait!
  {
    let posted = false;
    const api = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
      if (u.pathname === "/api/version") {
        if (!posted) {
          return {
            version: "v2026.1230.1",
            latest: "v2026.1230.2",
            outdated: ["hub-primary", "node-a"],
            machines: [
              { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
              { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
            ],
          };
        }
        return {
          version: "v2026.1230.1",
          latest: "v2026.1230.2",
          ha_role: "standby",
          outdated: ["hub-primary", "node-a"],
          machines: [
            { id: "", name: "hub-primary", local: true, online: true, version: "v2026.1230.1", outdated: true },
            { id: "node-a", name: "node-a", local: false, online: true, version: "v2026.1230.1", outdated: true },
          ],
        };
      }
      if (u.pathname === "/api/update" && method === "POST") {
        posted = true;
        return { ok: true, from: "v2026.1230.1", version: "v2026.1230.2" };
      }
      throw new Error(`unexpected ${method} ${p}`);
    };
    const h = createHarness({ apiImpl: api, lang: "zh" });
    const startNow = h.now;
    h.shared.handleConnUpdateAction("update-all");
    await h.flush(60);

    assert.ok(h.now - startNow < 10_000, `failover to standby during wait must exit promptly, elapsed=${h.now - startNow}ms`);
    assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 1, "must notify user on standby failover");
    assert.equal(h.sessionStorage.getItem("duomu.upgradeDispatch.v1"), null);
  }

  // Part B: node-a is manually upgraded while Hub is restarting -> phase 2 skips node-a with 0 POSTs and still upgrades router-node.
  {
    const cluster = makeFleetCluster({ hubPostBehavior: "502_upgraded", versionFailsDuringHubRestart: 1 });
    const origApi = cluster.api;
    let hubReturned = false;
    const wrappedApi = async (p, opts = {}) => {
      const res = await origApi(p, opts);
      if (p.startsWith("/api/version") && !hubReturned && cluster.machines[""].version === "v2026.1230.2") {
        hubReturned = true;
        // Meanwhile user manually upgraded node-a!
        cluster.machines["node-a"].version = "v2026.1230.2";
        const wave = cluster.getWave();
        if (wave) {
          const it = wave.items.find((x) => x.id === "node-a");
          if (it) { it.status = "done"; it.version = "v2026.1230.2"; }
        }
        return cluster.versionSnapshot();
      }
      return res;
    };
    const h = createHarness({ apiImpl: wrappedApi });
    h.shared.handleConnUpdateAction("update-all");
    await h.flush(80);

    const updates = cluster.events.filter((e) => e.kind === "update");
    assert.deepEqual(updates.map((e) => e.target), ["hub", "router-node"],
      "manually upgraded node-a must be skipped without sending POST /api/update");
  }
});

test("R2 #1: full flow — finish wave (.1 -> .2), newer release (.3) arrives, clicking Update all upgrades entire fleet to .3", async () => {
  const v1 = "v2026.1230.1";
  const v2 = "v2026.1230.2";
  const v3 = "v2026.1230.3";
  let latest = v2;
  const machines = {
    "": { id: "", name: "hub-primary", local: true, online: true, version: v1, is_router: false, conn_state: "online" },
    "node-a": { id: "node-a", name: "node-a", local: false, online: true, version: v1, is_router: false, conn_state: "online" },
    "router-node": { id: "router-node", name: "router-node", local: false, online: true, version: v1, is_router: true, conn_state: "online" },
  };
  let wave = null;
  const posts = [];
  let h;

  const snap = () => {
    const list = Object.values(machines).map((m) => ({ ...m, outdated: m.online && m.version !== latest }));
    const res = {
      version: machines[""].version,
      latest,
      outdated: list.filter((m) => m.outdated).map((m) => m.name),
      machines: list,
    };
    if (wave) {
      const done = wave.items.filter((i) => i.status === "done").length;
      const total = wave.items.length;
      const running = done < total;
      res.upgrade = {
        run: wave.run,
        target_version: wave.target_version,
        active: true,
        running,
        done,
        total,
        failed: 0,
        all_done: done === total,
        updated_at: new Date(h.now).toISOString(),
        items: wave.items.map((i) => ({ ...i })),
      };
    }
    return res;
  };

  const api = async (p, opts = {}) => {
    const u = new URL(p, "http://hub.local");
    const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
    if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
    if (u.pathname === "/api/version") return snap();
    if (u.pathname === "/api/update" && method === "POST") {
      const target = u.searchParams.get("machine") || "";
      const tag = u.searchParams.get("tag") || latest;
      const run = u.searchParams.get("run") || "";
      posts.push({ target: target || "hub", tag, run });
      if (!wave || wave.target_version !== tag) {
        wave = {
          run,
          target_version: tag,
          items: Object.values(machines).map((m) => ({
            id: m.id,
            name: m.name,
            local: m.local,
            is_router: m.is_router,
            phase: m.local ? 1 : (m.is_router ? 3 : 2),
            version: m.version,
            status: "waiting",
          })),
        };
      }
      machines[target].version = tag;
      const it = wave.items.find((x) => x.id === target);
      if (it) { it.version = tag; it.status = "done"; }
      return { ok: true, version: tag };
    }
    throw new Error(`unexpected ${method} ${p}`);
  };

  h = createHarness({ apiImpl: api });
  // Wave 1: .1 -> .2
  h.shared.handleConnUpdateAction("update-all");
  await h.flush(80);
  assert.deepEqual(posts.map((x) => `${x.target}@${x.tag}`), [`hub@${v2}`, `node-a@${v2}`, `router-node@${v2}`]);

  // Within 15m, newer release .3 is published: Hub clears old wave (/api/version omits upgrade),
  // while browser's shared.state.upgrade still holds the previous .2 all_done snapshot.
  h.advance(2 * 60 * 1000);
  h.shared.state = {
    ok: true,
    machines: Object.values(machines),
    upgrade: snap().upgrade,
  };
  wave = null;
  latest = v3;
  h.shared.syncUpdateNote({
    latest: v3,
    hub: { name: "hub-primary", version: v2 },
    devices: [
      { id: "node-a", name: "node-a", kind: "machine", online: true, version: v2 },
      { id: "router-node", name: "router-node", kind: "machine", online: true, version: v2 },
    ],
  });
  const updNote = h.dom.get("#update-note");
  assert.equal(updNote.hidden, false, "newer release .3 must reveal sidebar update-note");
  const popFoot = h.shared.renderHaPopFooterHTML({ primary: { version: v2, latest: v3 } }, true);
  assert.match(popFoot.html, /data-ha-act="update-all"/, "popover must show Update all for .3");

  // Click Update all again -> must NOT skip machines due to previous wave's done status!
  posts.length = 0;
  h.shared.handleConnUpdateAction("update-all");
  await h.flush(80);

  assert.deepEqual(posts.map((x) => `${x.target}@${x.tag}`), [`hub@${v3}`, `node-a@${v3}`, `router-node@${v3}`],
    "second wave to .3 must upgrade hub -> node-a -> router-node without skipping");
  assert.equal(machines[""].version, v3);
  assert.equal(machines["node-a"].version, v3);
  assert.equal(machines["router-node"].version, v3);
});

test("R2 P2: 502 while SSE stream is stalled and first /api/version hits pre-restart old process still waits and resumes", async () => {
  const oldVer = "v2026.1230.1";
  const newVer = "v2026.1230.2";
  const machines = {
    "": { id: "", name: "hub-primary", local: true, online: true, version: oldVer, is_router: false, conn_state: "online" },
    "node-a": { id: "node-a", name: "node-a", local: false, online: true, version: oldVer, is_router: false, conn_state: "online" },
    "router-node": { id: "router-node", name: "router-node", local: false, online: true, version: oldVer, is_router: true, conn_state: "online" },
  };
  let hubPosted = false;
  let postPolls = 0;
  const posts = [];

  const api = async (p, opts = {}) => {
    const u = new URL(p, "http://hub.local");
    const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
    if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
    if (u.pathname === "/api/version") {
      if (hubPosted && machines[""].version !== newVer) {
        postPolls++;
        if (postPolls === 1) {
          // SSE stream is stalled (no restarting state), and first immediate poll
          // hits the old process during its 800ms pre-exec window (still oldVer, no upgrade).
          const list = Object.values(machines).map((m) => ({ ...m, outdated: m.online && m.version !== newVer }));
          return { version: oldVer, latest: newVer, outdated: list.map((m) => m.name), machines: list };
        }
        if (postPolls === 2) {
          throw Object.assign(new Error("HTTP 502"), { status: 502 });
        }
        machines[""].version = newVer;
      }
      const list = Object.values(machines).map((m) => ({ ...m, outdated: m.online && m.version !== newVer }));
      return { version: machines[""].version, latest: newVer, outdated: list.filter((m) => m.outdated).map((m) => m.name), machines: list };
    }
    if (u.pathname === "/api/update" && method === "POST") {
      const target = u.searchParams.get("machine") || "";
      posts.push(target || "hub");
      if (!target) {
        hubPosted = true;
        throw Object.assign(new Error("HTTP 502"), { status: 502 });
      }
      machines[target].version = newVer;
      return { ok: true, version: newVer };
    }
    throw new Error(`unexpected ${method} ${p}`);
  };

  // SSE stream reports stalled "online" (never "restarting")
  const h = createHarness({ apiImpl: api, primarySSE: () => "online" });
  h.shared.handleConnUpdateAction("update-all");
  await h.flush(100);

  assert.deepEqual(posts, ["hub", "node-a", "router-node"],
    "stalled SSE + pre-restart 0ms /api/version must not misreport 502 failure");
  assert.equal(h.toasts.filter((x) => x.tone === "attn").length, 0);
  assert.equal(machines[""].version, newVer);
  assert.equal(machines["node-a"].version, newVer);
  // Also test P2-1 exact repro from review: SSE stream stalled before upgrade
  // (shared.state has no upgrade), Hub POST returns 502, /api/version returns
  // Hub online + oldVer + upgrade.restarting for 10s, then newVer.
  {
    let posted = false;
    let polls = 0;
    const p2Posts = [];
    const m2 = {
      "": { id: "", name: "hub-primary", local: true, online: true, version: oldVer, is_router: false, conn_state: "online" },
      "node-a": { id: "node-a", name: "node-a", local: false, online: true, version: oldVer, is_router: false, conn_state: "online" },
      "router-node": { id: "router-node", name: "router-node", local: false, online: true, version: oldVer, is_router: true, conn_state: "online" },
    };
    const api2 = async (p, opts = {}) => {
      const u = new URL(p, "http://hub.local");
      const method = (opts.method || (opts.body ? "POST" : "GET")).toUpperCase();
      if (u.pathname === "/api/update/run" && method === "DELETE") return { ok: true };
      if (u.pathname === "/api/version") {
        const list = Object.values(m2).map((m) => ({ ...m, outdated: m.online && m.version !== newVer }));
        if (!posted) return { version: oldVer, latest: newVer, outdated: list.map((m) => m.name), machines: list };
        polls++;
        if (polls <= 6) {
          return {
            version: oldVer,
            latest: newVer,
            outdated: list.map((m) => m.name),
            machines: list,
            upgrade: {
              run: "web-p2-1",
              target_version: newVer,
              active: true,
              running: true,
              done: 0,
              total: 3,
              failed: 0,
              items: [
                { id: "", name: "hub-primary", local: true, phase: 1, version: oldVer, status: "restarting" },
                { id: "node-a", name: "node-a", local: false, phase: 2, version: oldVer, status: "waiting" },
                { id: "router-node", name: "router-node", local: false, is_router: true, phase: 3, version: oldVer, status: "waiting" },
              ],
            },
          };
        }
        m2[""].version = newVer;
        const list2 = Object.values(m2).map((m) => ({ ...m, outdated: m.online && m.version !== newVer }));
        return { version: newVer, latest: newVer, outdated: list2.filter((m) => m.outdated).map((m) => m.name), machines: list2 };
      }
      if (u.pathname === "/api/update" && method === "POST") {
        const target = u.searchParams.get("machine") || "";
        p2Posts.push(target || "hub");
        if (!target) { posted = true; throw Object.assign(new Error("HTTP 502"), { status: 502 }); }
        m2[target].version = newVer;
        return { ok: true, version: newVer };
      }
      throw new Error(`unexpected ${method} ${p}`);
    };
    const h2 = createHarness({ apiImpl: api2, primarySSE: () => "online" });
    // Stalled SSE frame from before upgrade started: no upgrade field on shared.state.
    h2.shared.state = { ok: true, machines: Object.values(m2) };
    h2.shared.handleConnUpdateAction("update-all");
    await h2.flush(120);
    assert.deepEqual(p2Posts, ["hub", "node-a", "router-node"],
      "P2-1: stalled SSE (no upgrade) must not wipe /api/version restarting status and abort 502 wait");
    assert.equal(h2.toasts.filter((x) => x.tone === "attn").length, 0);
  }
});
