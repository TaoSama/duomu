import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { harness, makeEl } from "./kb-harness.mjs";

const SETTINGS_PATH = "/api/super/kb/settings";
const PROVIDERS_PATH = "/api/ext/small-model/providers";
const microtask = () => new Promise((resolve) => setTimeout(resolve, 0));

// Deterministic timer queue injected into the VM sandbox: poll ticks only run
// when a test flushes them, so no real 2.5s waiting is involved.
function makeFakeTimers() {
  let seq = 0;
  const queued = new Map();
  return {
    timers: {
      setTimeout(fn) {
        const id = ++seq;
        queued.set(id, { fn, cancelled: false });
        return id;
      },
      clearTimeout(id) {
        const entry = queued.get(id);
        if (entry) entry.cancelled = true;
      },
    },
    pendingCount() {
      let n = 0;
      for (const entry of queued.values()) if (!entry.cancelled) n++;
      return n;
    },
    async flush(rounds = Number.MAX_SAFE_INTEGER) {
      let round = 0;
      while (round++ < rounds) {
        const due = [...queued.values()].filter((entry) => !entry.cancelled);
        if (!due.length) return;
        for (const entry of due) {
          entry.cancelled = true;
          await entry.fn();
        }
      }
    },
    // Fires due timers without awaiting their completion, so a poll tick can
    // park on a deferred GET while the test keeps control of resolution.
    startDue() {
      for (const entry of [...queued.values()].filter((e) => !e.cancelled)) {
        entry.cancelled = true;
        entry.fn();
      }
    },
  };
}

// Element with a real querySelector registry so hydrateModelCard can reach
// the provider/name/save/retry/status controls inside the model card.
function makeRichEl(id) {
  const el = makeEl(id);
  const children = new Map();
  el.querySelector = (sel) => children.get(sel) ?? null;
  el.register = (sel, child) => { children.set(sel, child); return child; };
  return el;
}

function settingsHarness() {
  const clock = makeFakeTimers();
  const f = harness({ kb: true, kb_status: "on" }, { timers: clock.timers });
  f.shared.autoTab = "hooks";
  f.shared.location.hash = "#/auto/hooks/ext/kb";
  const card = makeRichEl("kb-model-card");
  for (const sel of ["#kb-model-provider", "#kb-model-name", "#kb-model-save", "#kb-model-retry", ".kb-model-status"]) {
    card.register(sel, makeRichEl(sel));
  }
  const mount = makeRichEl("kb-panel-mount");
  mount.register("#kb-model-card", card);
  mount.register("#kb-auto-fade", makeRichEl("kb-auto-fade"));
  const placement = makeRichEl("kb-placement");
  for (const sel of ["#kb-machine", "#kb-machine-move", "#kb-placement-status"]) {
    placement.register(sel, makeRichEl(sel));
  }
  mount.register("#kb-placement", placement);
  const group = makeRichEl("kb-group-card");
  for (const sel of ["#kb-group-departments", "#kb-group-enabled", "#kb-group-mentions", "#kb-group-names", "#kb-group-save", ".kb-group-status"]) {
    group.register(sel, makeRichEl(sel));
  }
  mount.register("#kb-group-card", group);
  f.mount = mount;
  f.card = card;
  f.clock = clock;
  const status = card.querySelector(".kb-model-status");
  f.statusText = () => status.textContent;
  // Gates park the next matching GET; the render GET stays fast so the
  // sub-page mounts deterministically.
  f.settingsGate = null;
  f.deferNextSettings = () => {
    let resolve, reject;
    f.settingsGate = new Promise((res, rej) => { resolve = res; reject = rej; });
    f._rejectSettings = reject;
    return resolve;
  };
  f.failNextSettings = (err) => f._rejectSettings(err);
  f.providerGate = null;
  f.deferNextProviders = () => {
    let resolve;
    f.providerGate = new Promise((r) => { resolve = r; });
    return resolve;
  };
  let version = 0;
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/group") return { enabled: false, version: 0, block: [] };
    f.calls.push([path]);
    if (path === PROVIDERS_PATH) {
      if (f.providerGate) {
        const gate = f.providerGate;
        f.providerGate = null;
        return gate;
      }
      // A non-empty provider list keeps the no-provider hint from masking
      // generation-state copy, so stale repaints actually move the status.
      return { providers: [{ id: "p", models: ["m"] }] };
    }
    if (path === SETTINGS_PATH) {
      if (f.settingsGate) {
        const gate = f.settingsGate;
        f.settingsGate = null;
        return gate;
      }
      version += 1;
      return { settings: { enabled: true, auto_fade: true, version }, status: "on", generation: { state: "ready" } };
    }
    return {};
  };
  f.settingsGets = () => f.calls.filter(([p]) => p === SETTINGS_PATH).length;
  f.providerGets = () => f.calls.filter(([p]) => p === PROVIDERS_PATH).length;
  return f;
}

async function renderOnce(f) {
  await f.shared.mountKBSettingsPanel(f.mount);
  for (let i = 0; i < 5; i++) await microtask();
}

test("the model card poll keeps the 2.5s cadence while the sub-page stays open", async () => {
  const f = settingsHarness();
  await renderOnce(f);
  assert.equal(f.settingsGets(), 1, "entry renders with one immediate settings GET");
  assert.equal(f.clock.pendingCount(), 1, "exactly one poll loop is scheduled");
  await renderOnce(f);
  assert.equal(f.settingsGets(), 1, "redrawing around the same mount does not reload the panel");

  await f.clock.flush(3);
  assert.equal(f.settingsGets(), 4, "each tick issues one more settings GET");
  assert.equal(f.clock.pendingCount(), 1, "the loop reschedules itself");
});

test("leaving the auto view stops the poll and clears its timer", async () => {
  const f = settingsHarness();
  await renderOnce(f);
  await f.clock.flush(2);
  assert.equal(f.settingsGets(), 3);

  f.shared.stopKBSettingsPoll();
  assert.equal(f.clock.pendingCount(), 0, "no timer survives the stop");

  await f.clock.flush(3);
  assert.equal(f.settingsGets(), 3, "a hidden sub-page issues no further requests");
  assert.equal(f.clock.pendingCount(), 0);
});

test("a settings GET that resolves after the stop is dropped and cannot restart the loop", async () => {
  const f = settingsHarness();
  await renderOnce(f);
  const resolveSettings = f.deferNextSettings();
  f.clock.startDue();
  await microtask();
  assert.equal(f.settingsGets(), 2, "render GET plus the poll GET now in flight");

  f.shared.stopKBSettingsPoll();
  const textBefore = f.statusText();
  resolveSettings({
    settings: { enabled: true, auto_fade: true, version: 99 },
    status: "on",
    generation: { state: "running" },
  });
  await microtask();
  await microtask();

  assert.equal(f.statusText(), textBefore, "the stale document must not repaint the card");
  assert.equal(f.clock.pendingCount(), 0, "a stale response must not reschedule a poll");
  await f.clock.flush(2);
  assert.equal(f.settingsGets(), 2, "no request follows the dropped response");
});

test("a response landing after the card root is detached is dropped without rescheduling", async () => {
  const f = settingsHarness();
  await renderOnce(f);
  const resolveSettings = f.deferNextSettings();
  f.clock.startDue();
  await microtask();
  const textBefore = f.statusText();

  // Another tab replaces #auto-body content: the old card disconnects.
  f.card.isConnected = false;
  resolveSettings({
    settings: { enabled: true, auto_fade: true, version: 99 },
    status: "on",
    generation: { state: "running" },
  });
  await microtask();
  await microtask();

  assert.equal(f.statusText(), textBefore, "the detached card is not painted");
  assert.equal(f.clock.pendingCount(), 0, "the detached loop never reschedules");
});

test("stopping while the provider list is in flight leaves no timer and no dead-card refresh", async () => {
  const f = settingsHarness();
  const resolveProviders = f.deferNextProviders();
  const render = f.shared.mountKBSettingsPanel(f.mount);
  await microtask();
  await microtask();
  assert.equal(f.providerGets(), 1, "hydration is parked on the provider GET");

  f.shared.stopKBSettingsPoll();
  assert.equal(f.clock.pendingCount(), 0, "no timer exists before the first tick is scheduled");
  const textBefore = f.statusText();
  resolveProviders({ providers: [{ id: "p", models: ["m"] }] });
  await render;
  for (let i = 0; i < 5; i++) await microtask();

  assert.equal(f.clock.pendingCount(), 0, "a stop during hydration must not schedule the first tick");
  assert.equal(f.statusText(), textBefore, "the stopped card is not refreshed when providers settle");
});

test("a settings GET that rejects after the stop is swallowed without an error repaint or reschedule", async () => {
  const f = settingsHarness();
  await renderOnce(f);
  f.deferNextSettings();
  f.clock.startDue();
  await microtask();
  assert.equal(f.settingsGets(), 2, "render GET plus the poll GET now in flight");

  f.shared.stopKBSettingsPoll();
  const textBefore = f.statusText();
  f.failNextSettings(Object.assign(new Error("boom"), { status: 500 }));
  await microtask();
  await microtask();

  assert.equal(f.statusText(), textBefore, "the rejected GET must not paint an error on the stopped card");
  assert.equal(f.clock.pendingCount(), 0, "the rejected path must not reschedule a poll");
  await f.clock.flush(2);
  assert.equal(f.settingsGets(), 2);
});

test("re-entering the sub-page refreshes immediately with one GET and only the newest loop survives", async () => {
  const f = settingsHarness();
  for (let round = 0; round < 5; round++) {
    f.card.isConnected = true;
    await renderOnce(f);
    assert.equal(f.settingsGets(), round + 1, "every entry adds exactly one immediate GET");
    assert.equal(f.clock.pendingCount(), 1, "rapid re-entry leaves a single scheduled loop");
    f.shared.stopKBSettingsPoll();
    assert.equal(f.clock.pendingCount(), 0);
  }
  // Re-enter and flush: only the newest loop can fire, never the stopped ones.
  f.card.isConnected = true;
  await renderOnce(f);
  const getsBeforeFlush = f.settingsGets();
  await f.clock.flush(2);
  assert.equal(f.settingsGets(), getsBeforeFlush + 2);
});

test("the poll lifecycle is wired through shared and the auto-view leave hook", () => {
  const navigation = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");
  const page = readFileSync(new URL("../../web/app-kb-settings-page.js", import.meta.url), "utf8");
  assert.match(page, /get stopKBSettingsPoll\(\) \{ return stopKBSettingsPoll; \}/);
  assert.match(
    navigation,
    /shared\.view === "auto" && next !== "auto"[\s\S]{0,320}shared\.stopKBSettingsPoll\?\.\(\)/,
    "leaving the auto view must stop the KB settings poll",
  );
  assert.doesNotMatch(page, /setTimeout\(poll,\s*2500\)/, "the interval is a named constant, not a bare literal");
  assert.match(page, /await loadProviders\(\);[\s\S]{0,260}?if \(!live\(\)\) return;/,
    "hydration must bail before the first tick when stopped during the provider GET");
  const hooks = readFileSync(new URL("../../web/app-automation-hooks.js", import.meta.url), "utf8");
  assert.match(hooks, /kbMount\.replaceWith\(prevKBMount\)/, "poll redrawing the extension shell keeps the same panel");
  const views = readFileSync(new URL("../../web/app-automation-views.js", import.meta.url), "utf8");
  assert.match(views, /"ext\/kb"\) shared\.stopKBSettingsPoll/, "switching automation tabs stops the poll");
});
