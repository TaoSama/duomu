import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  let swRegistered = false;");
const end = app.indexOf("\n  // Offline hosts", start);
assert.ok(start >= 0 && end > start);

async function boot({ controller = null, active = controller, manifest = true } = {}) {
  const calls = [];
  let onControllerChange;
  let registered = null;
  let takeoverMarked = 0;
  const container = {
    controller,
    addEventListener(type, listener) {
      assert.equal(type, "controllerchange");
      onControllerChange = listener;
    },
    async register(path) {
      calls.push(path);
      return { active, async update() { calls.push("update"); } };
    },
  };
  vm.runInNewContext(app.slice(start, end) + "\nregisterSW(); registerSW();", {
    navigator: { serviceWorker: container }, isSecureContext: true, console,
    $: () => manifest, offerReload: () => calls.push("offer reload"),
    setSWRegistration: (registration) => { registered = registration; },
    markSWControllerChange: () => { takeoverMarked += 1; },
  });
  await new Promise((resolve) => setImmediate(resolve));
  onControllerChange?.();
  return { calls, registered, takeoverMarked };
}

test("a cached Collie page checks its existing service worker for updates once and shares the registration", async () => {
  const reg = await boot({ controller: {} });
  assert.deepEqual(reg.calls, ["/sw.js", "update", "offer reload"]);
  assert.ok(reg.registered, "registerSW must expose the registration to app-core");
  assert.equal(typeof reg.registered.update, "function");
  assert.equal(reg.takeoverMarked, 1, "controllerchange must mark takeover in app-core");
});

test("a hard refreshed page updates the previous registration without a second reload", async () => {
  const reg = await boot({ active: {} });
  assert.deepEqual(reg.calls, ["/sw.js", "update"]);
  assert.equal(reg.takeoverMarked, 1, "the takeover seam runs even when offerReload is gated by had");
});

test("fresh installs and the demo keep their existing registration behavior", async () => {
  assert.deepEqual((await boot()).calls, ["/sw.js"]);
  assert.deepEqual((await boot({ manifest: false })).calls, []);
});

// ───────────────────────────── reload state machine (app-core)
const coreSource = readFileSync(new URL("../../web/app-core.js", import.meta.url), "utf8");
const coreStart = coreSource.indexOf("  const sleep = (ms)");
const coreEnd = coreSource.indexOf("  function refreshAllForLang()", coreStart);
assert.ok(coreStart >= 0 && coreEnd > coreStart, "reload state section must exist");
const coreSlice = coreSource.slice(coreStart, coreEnd);

function loadCore({ controller = null, timers = false, registration = undefined, cacheNames = null } = {}) {
  const reloads = [];
  const appended = [];
  const deletedCaches = [];
  const warnings = [];
  const overlay = { hidden: true };
  const globalListeners = {};
  const swListeners = {};
  const docListeners = {};
  let documentHidden = false;
  let bar = null;
  let timerFn = null;
  let timerMs = 0;
  let now = 0;
  const sw = {
    controller,
    addEventListener(type, listener) { (swListeners[type] ||= []).push(listener); },
    removeEventListener(type, listener) {
      swListeners[type] = (swListeners[type] || []).filter((fn) => fn !== listener);
    },
  };
  const sandbox = {
    console: { warn(...args) { warnings.push(args); } },
    caches: cacheNames ? {
      keys: async () => cacheNames,
      async delete(key) { deletedCaches.push(key); return true; },
    } : undefined,
    addEventListener(type, fn) { globalListeners[type] = fn; },
    document: {
      addEventListener(type, fn) { (docListeners[type] ||= []).push(fn); },
      get hidden() { return documentHidden; },
      getElementById: (id) => id === "hard-reload-overlay" ? overlay : bar,
      createElement: () => {
        bar = { id: "", type: "", textContent: "", onclick: null };
        return bar;
      },
      body: { append(el) { appended.push(el); }, classList: { add() {} } },
    },
    location: { reload() { reloads.push("reload"); } },
    navigator: { serviceWorker: sw },
    performance: { now: () => now },
    shared: { fleetUp: false },
    $$: () => [],
    setTimeout: timers ? (fn, ms) => { timerFn = fn; timerMs = ms; return 1; } : setTimeout,
    clearTimeout: timers ? () => { timerFn = null; } : clearTimeout,
  };
  const api = vm.runInNewContext(
    coreSlice + "\n;({ noteBuild, offerReload, reloadToLatest, hardReload, setSWRegistration, markSWControllerChange, get reloading(){ return reloading; }, get swUpdatePending(){ return swUpdatePending; } });",
    sandbox,
  );
  if (registration !== undefined) api.setSWRegistration(registration);
  return {
    api, reloads, appended, globalListeners, swListeners, deletedCaches, warnings, overlay,
    fireControllerChange: () => (swListeners.controllerchange || []).forEach((fn) => fn()),
    fireVisibility: () => (docListeners.visibilitychange || []).forEach((fn) => fn()),
    setHidden: (hidden) => { documentHidden = hidden; },
    fireTimer: () => { now += timerMs; timerFn?.(); },
    get timerMs() { return timerMs; },
    get timerPending() { return timerFn != null; },
    get bar() { return bar; },
  };
}

test("reloadToLatest reloads immediately without a controller and ignores re-entrant calls", () => {
  const core = loadCore();
  core.api.reloadToLatest();
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal(core.api.reloading, true);
});

test("with a waiting worker, reloadToLatest waits for controllerchange then reloads, and blocks a second offer while in flight", () => {
  const core = loadCore({ controller: {}, registration: { waiting: {} } });
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, [], "must wait for the new worker to take over");
  assert.equal(core.swListeners.controllerchange.length, 1);

  // The controllerchange listener in app.js calls offerReload(); the lock must
  // swallow it instead of stacking another bar.
  core.api.offerReload();
  assert.equal(core.appended.length, 0, "no second update bar while reloading");

  core.fireControllerChange();
  assert.deepEqual(core.reloads, ["reload"]);
  // A duplicate event and another reload request cannot reload twice.
  core.fireControllerChange();
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("with an installing worker, reloadToLatest also waits for takeover", () => {
  const core = loadCore({ controller: {}, registration: { installing: {} } });
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, []);
  assert.equal(core.swListeners.controllerchange.length, 1);
  core.fireControllerChange();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("a missing controllerchange for an in-flight worker falls back to a 2.5s timeout and still reloads", () => {
  const core = loadCore({ controller: {}, timers: true, registration: { waiting: {} } });
  core.api.reloadToLatest();
  assert.equal(core.timerPending, true);
  assert.equal(core.timerMs, 2500);
  assert.deepEqual(core.reloads, []);
  core.fireTimer();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("after controllerchange was observed, reloadToLatest reloads immediately without waiting (path A)", () => {
  const core = loadCore({ controller: {}, registration: { waiting: {} } });
  // app.js's controllerchange callback marks takeover before offerReload runs.
  core.api.markSWControllerChange();
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal((core.swListeners.controllerchange || []).length, 0, "no listener for a second event");
  assert.equal(core.timerPending, false);
});

test("clicking the update bar after takeover reloads even if the worker is still activating", () => {
  const active = { state: "activating" };
  const core = loadCore({ controller: active, registration: { active } });
  core.globalListeners.pointerdown(); // the user touched the page
  core.api.offerReload();
  assert.ok(core.bar, "touched page gets the update bar");
  // clients.claim() delivered controllerchange before activation finished.
  core.api.markSWControllerChange();
  core.bar.onclick();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal((core.swListeners.controllerchange || []).length, 0);
});

test("with a controller but no installing or waiting worker, reloads immediately", () => {
  const core = loadCore({ controller: {}, registration: { active: {} } });
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal((core.swListeners.controllerchange || []).length, 0);
});

test("with a controller and no shared registration, reloads immediately", () => {
  const core = loadCore({ controller: {} });
  core.api.reloadToLatest();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("the update bar click goes through reloadToLatest", () => {
  const core = loadCore();
  core.globalListeners.pointerdown(); // the user touched the page
  core.api.offerReload();
  assert.ok(core.bar, "touched page gets the update bar");
  assert.equal(typeof core.bar.onclick, "function");
  core.bar.onclick();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("a manual update reloads once on takeover without deleting caches", () => {
  const core = loadCore({
    controller: {}, timers: true, registration: { installing: {} },
    cacheNames: ["collie-shell-old", "collie-shell-new", "unrelated"],
  });
  core.globalListeners.pointerdown();
  core.api.offerReload();
  core.bar.onclick();
  core.fireTimer();
  assert.deepEqual(core.reloads, []);
  core.fireControllerChange();
  core.fireTimer();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.deepEqual(core.deletedCaches, []);
  assert.equal(core.overlay.hidden, true);
});

test("a manual update still reloads at 12s when installation is stalled", () => {
  const core = loadCore({
    controller: {}, timers: true, registration: { installing: {} },
    cacheNames: ["collie-shell-old", "collie-shell-new", "unrelated"],
  });
  core.globalListeners.pointerdown();
  core.api.offerReload();
  core.bar.onclick();
  for (let elapsed = 0; elapsed < 10_000; elapsed += 2500) core.fireTimer();
  assert.deepEqual(core.reloads, []);
  assert.equal(core.timerMs, 2000);
  core.fireTimer();
  core.fireControllerChange();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.deepEqual(core.deletedCaches, []);
  assert.equal(core.overlay.hidden, true);
});

test("noteBuild kicks registration.update once per new build only when an active registration exists", async () => {
  const core = loadCore();
  let updates = 0;
  const registration = { active: {}, update: async () => { updates += 1; } };
  core.api.setSWRegistration(registration);
  core.api.noteBuild("build-1"); // first sighting only records the build
  core.api.noteBuild("build-1");
  assert.equal(updates, 0);
  core.api.noteBuild("build-2");
  assert.equal(updates, 1);
  core.api.noteBuild("build-3");
  assert.equal(updates, 2);

  const noActive = { update: () => { throw new Error("must not be called"); } };
  core.api.setSWRegistration(noActive);
  assert.doesNotThrow(() => core.api.noteBuild("build-4"));
  assert.equal(updates, 2);
});

// update() is asynchronous: when noteBuild triggers it, the installing/waiting
// worker does not exist within the same synchronous tick. The pending flag must
// keep the automatic reload waiting for takeover instead of reloading the old
// cached shell (regression found in review).
test("noteBuild's pending update waits for takeover while installing/waiting are still null", async () => {
  let resolveUpdate;
  const registration = {
    active: {}, installing: null, waiting: null,
    update: () => new Promise((resolve) => { resolveUpdate = resolve; }),
  };
  const core = loadCore({ controller: {}, timers: true, registration });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2"); // update() and the automatic reload run in this tick
  assert.equal(core.api.swUpdatePending, true, "the update is in flight before its promise settles");
  assert.deepEqual(core.reloads, [], "the old cached shell must not be reloaded before takeover");
  assert.equal((core.swListeners.controllerchange || []).length, 1, "it waits for the takeover event");
  assert.equal(core.timerPending, true, "the 2.5s fallback timer is armed");
  resolveUpdate();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(core.api.swUpdatePending, false, "the flag clears once update() settles");
});

test("after update() settles without a new worker, a later reload runs immediately", async () => {
  let resolveUpdate;
  const registration = {
    active: {}, installing: null, waiting: null,
    update: () => new Promise((resolve) => { resolveUpdate = resolve; }),
  };
  const core = loadCore({ controller: {}, registration });
  core.api.noteBuild("build-1");
  core.globalListeners.pointerdown(); // touched page: noteBuild shows the bar instead of auto-reloading
  core.api.noteBuild("build-2");
  resolveUpdate();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(core.api.swUpdatePending, false);
  assert.deepEqual(core.reloads, []);
  core.api.reloadToLatest(); // no waiting/installing worker remains: nothing to wait for
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal((core.swListeners.controllerchange || []).length, 0);
});

test("a controllerchange during a pending update clears the flag before the takeover reload", async () => {
  let resolveUpdate;
  const registration = {
    active: {}, installing: null, waiting: null,
    update: () => new Promise((resolve) => { resolveUpdate = resolve; }),
  };
  const core = loadCore({ controller: {}, timers: true, registration });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  assert.equal(core.api.swUpdatePending, true);
  // app.js marks the takeover (then calls offerReload, which the reload lock blocks).
  core.api.markSWControllerChange();
  assert.equal(core.api.swUpdatePending, false);
  core.fireControllerChange(); // the waiting listener finishes the reload
  assert.deepEqual(core.reloads, ["reload"]);
  resolveUpdate();
  await new Promise((r) => setTimeout(r, 0));
});

test("a rejected update() clears the pending flag without surfacing an unhandled rejection", async () => {
  const registration = {
    active: {}, installing: null, waiting: null,
    update: () => Promise.reject(new Error("offline")),
  };
  const core = loadCore({ controller: {}, timers: true, registration });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  assert.equal(core.api.swUpdatePending, true);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(core.api.swUpdatePending, false, "the flag clears on rejection too");
});

// Hidden installed-app windows must not reload on a release: several of them
// reloading together is what floods the hub. The offer waits until the window
// comes back to the front, and repeated offers while hidden collapse to one.
test("a hidden window defers the automatic reload until it becomes visible again", () => {
  const core = loadCore();
  core.api.noteBuild("build-1");
  core.setHidden(true);
  core.api.noteBuild("build-2");
  assert.deepEqual(core.reloads, [], "hidden windows never reload on noteBuild");
  assert.equal(core.appended.length, 0, "and do not show the update bar either");

  core.api.offerReload();
  core.api.offerReload(); // repeated offers collapse to a single deferred one
  assert.deepEqual(core.reloads, []);

  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, ["reload"], "the deferred offer replays once on return");
});

test("a hidden controllerchange defers its reload and replays on visibility", () => {
  const core = loadCore({ controller: {} });
  core.setHidden(true);
  core.api.offerReload(); // app.js's controllerchange handler calls offerReload
  assert.deepEqual(core.reloads, []);
  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("a visible window still reloads immediately after a build change", () => {
  const core = loadCore();
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  assert.deepEqual(core.reloads, ["reload"]);
});

test("a reload already in flight is not deferred again while hidden", () => {
  const core = loadCore();
  core.api.reloadToLatest(); // no SW controller: reloads at once and takes the lock
  assert.deepEqual(core.reloads, ["reload"]);
  core.setHidden(true);
  core.api.offerReload(); // the reloading lock returns before arming deferral
  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, ["reload"], "no second reload after becoming visible");
});

test("a hidden touched window shows no bar and reloads once it returns to front", () => {
  const core = loadCore();
  core.globalListeners.pointerdown();
  core.setHidden(true); // the page's own visibilitychange listener resets touched
  core.fireVisibility();
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  assert.deepEqual(core.reloads, []);
  assert.equal(core.appended.length, 0, "no update bar in a hidden window");
  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, ["reload"]);
});

// A reload waiting for the SW takeover can still be overtaken by the window
// going hidden. Neither completion channel may refresh a background window:
// the in-flight lock is released and the same visibility replay reloads once.
function waitingWorkerCore(timers = false) {
  const core = loadCore({
    controller: {}, timers,
    registration: { active: {}, waiting: {}, update: async () => {} },
  });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2"); // visible: arms the controllerchange/timeout wait
  assert.deepEqual(core.reloads, [], "the visible window waits for takeover");
  return core;
}

test("a takeover landing while the window is hidden defers the reload until visible", () => {
  const core = waitingWorkerCore();
  core.setHidden(true);
  core.fireVisibility();
  // app.js marks the takeover before its controllerchange offerReload runs.
  core.api.markSWControllerChange();
  core.fireControllerChange(); // the takeover arrives in the background
  assert.deepEqual(core.reloads, [], "hidden windows never reload on takeover");
  assert.equal(core.api.reloading, false, "the in-flight lock is released for the replay");

  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, ["reload"], "the deferred reload replays once on return");
});

test("the takeover timeout firing while hidden also defers the reload until visible", () => {
  const core = waitingWorkerCore(true);
  core.setHidden(true);
  core.fireVisibility();
  core.fireTimer(); // the 2.5s fallback fires in the background
  assert.deepEqual(core.reloads, [], "hidden windows never reload on timeout either");
  assert.equal(core.api.reloading, false);

  core.setHidden(false);
  core.fireVisibility();
  assert.deepEqual(core.reloads, [], "the visible replay re-arms the wait rather than reloading in place");
  core.fireTimer(); // the fresh wait now completes in the foreground
  assert.deepEqual(core.reloads, ["reload"]);
});

test("a takeover completing while still visible reloads immediately as before", () => {
  const core = waitingWorkerCore();
  core.fireControllerChange();
  assert.deepEqual(core.reloads, ["reload"]);
});

test("hard reload shows progress, clears only shell caches, checks for an update, and reloads once", async () => {
  let updates = 0;
  const registration = { active: {}, async update() { updates += 1; } };
  const core = loadCore({
    controller: {}, registration,
    cacheNames: ["collie-shell-old", "collie-shell-new", "collie-images", "unrelated"],
  });
  await Promise.all([core.api.hardReload(), core.api.hardReload()]);
  assert.equal(core.overlay.hidden, false);
  assert.deepEqual(core.deletedCaches, ["collie-shell-old", "collie-shell-new"]);
  assert.equal(updates, 1);
  assert.deepEqual(core.reloads, ["reload"]);
  assert.deepEqual(core.warnings, []);
});

test("hard reload still reloads when the service worker update check fails", async () => {
  const registration = { active: {}, update: async () => { throw new Error("offline"); } };
  const core = loadCore({ controller: {}, registration, cacheNames: [] });
  await core.api.hardReload();
  assert.deepEqual(core.reloads, ["reload"]);
  assert.equal(core.warnings.length, 1);
  assert.match(core.warnings[0][1].message, /offline/);
});

test("hard reload does not wait forever for a stalled service worker update", async () => {
  const registration = { active: {}, update: () => new Promise(() => {}) };
  const core = loadCore({ controller: {}, timers: true, registration, cacheNames: [] });
  const pending = core.api.hardReload();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(core.timerPending, true);
  assert.equal(core.timerMs, 2500);
  assert.deepEqual(core.reloads, []);
  core.fireTimer();
  await pending;
  assert.deepEqual(core.reloads, ["reload"]);
});
