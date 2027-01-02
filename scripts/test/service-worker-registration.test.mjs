import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  let swRegistered = false;");
const end = app.indexOf("\n  // Offline hosts", start);
assert.ok(start >= 0 && end > start);

async function boot({ controller = null, active = controller, manifest = true, takeoverState = "activated" } = {}) {
  const calls = [];
  const listeners = {};
  let registered = null;
  let onWorkerState;
  const container = {
    controller,
    addEventListener(type, listener) {
      listeners[type] = listener;
    },
    async register(path) {
      calls.push(path);
      return { active, async update() { calls.push("update"); } };
    },
  };
  vm.runInNewContext(app.slice(start, end) + "\nregisterSW(); registerSW();", {
    navigator: { serviceWorker: container }, isSecureContext: true, console,
    $: () => manifest, offerReload: () => calls.push("offer reload"),
    noteControllerBuild: (_, build) => calls.push(build),
    setSWRegistration: (registration) => { registered = registration; },
  });
  await new Promise((resolve) => setImmediate(resolve));
  function takeOver(state = "activated") {
    onWorkerState = null;
    const next = {
      state,
      postMessage(message) { calls.push(message.type); },
      addEventListener(type, listener, options) {
        assert.equal(type, "statechange");
        assert.equal(options.once, true);
        onWorkerState = listener;
      },
    };
    container.controller = next;
    listeners.controllerchange?.();
    return next;
  }
  const next = takeOver(takeoverState);
  return {
    calls, registered, takeOver, next,
    finishActivation(state = "activated") { next.state = state; onWorkerState?.(); },
    reportBuild(source, build) { listeners.message({ source, data: { type: "web-build", build } }); },
  };
}

test("a cached Duomu page checks its existing service worker for updates once and shares the registration", async () => {
  const reg = await boot({ controller: {} });
  assert.deepEqual(reg.calls, ["/sw.js", "update", "get-web-build", "offer reload"]);
  assert.ok(reg.registered, "registerSW must expose the registration to app-core");
  assert.equal(typeof reg.registered.update, "function");
});

test("a hard refreshed page updates the previous registration without a second reload", async () => {
  const reg = await boot({ active: {} });
  assert.deepEqual(reg.calls, ["/sw.js", "update", "get-web-build"]);
});

test("a first claim keeps the page open and its next controller offers a reload", async () => {
  const reg = await boot();
  assert.deepEqual(reg.calls, ["/sw.js", "get-web-build"]);
  reg.takeOver();
  assert.deepEqual(reg.calls, ["/sw.js", "get-web-build", "get-web-build", "offer reload"]);
});

test("only the currently activated controller can report a build", async () => {
  const reg = await boot({ active: {}, takeoverState: "activating" });
  reg.reportBuild(reg.next, "activating-build");
  assert.deepEqual(reg.calls, ["/sw.js", "update"]);
  reg.finishActivation();
  const current = reg.takeOver();
  reg.reportBuild(reg.next, "stale-build");
  reg.reportBuild(current, "current-build");
  assert.deepEqual(reg.calls, ["/sw.js", "update", "get-web-build", "get-web-build", "offer reload", "current-build"]);
});

test("takeover offers the reload only after activation finishes", async () => {
  const reg = await boot({ controller: {}, takeoverState: "activating" });
  assert.deepEqual(reg.calls, ["/sw.js", "update"]);
  reg.finishActivation();
  assert.deepEqual(reg.calls, ["/sw.js", "update", "get-web-build", "offer reload"]);
});

test("an activating worker that becomes redundant does not offer a reload", async () => {
  const reg = await boot({ controller: {}, takeoverState: "activating" });
  reg.finishActivation("redundant");
  assert.deepEqual(reg.calls, ["/sw.js", "update"]);
});

test("fresh installs and the demo keep their existing registration behavior", async () => {
  assert.deepEqual((await boot()).calls, ["/sw.js", "get-web-build"]);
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
  const docListeners = {};
  let documentHidden = false;
  let bar = null;
  let timerFn = null;
  let timerMs = 0;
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
        bar = {
          id: "", innerHTML: "", firstElementChild: {}, setAttribute() {},
          addEventListener(name, handler) { this[name] = handler; },
          remove() { bar = null; },
        };
        return bar;
      },
      body: { append(el) { appended.push(el); }, classList: { add() {}, remove() {} } },
    },
    location: { reload() { reloads.push("reload"); } },
    navigator: { serviceWorker: { controller } },
    shared: { fleetUp: false }, esc: String,
    $$: () => [],
    setTimeout: timers ? (fn, ms) => { timerFn = fn; timerMs = ms; return 1; } : setTimeout,
    clearTimeout: timers ? () => { timerFn = null; } : clearTimeout,
  };
  const api = vm.runInNewContext(
    coreSlice + "\n;({ noteBuild, noteControllerBuild, offerReload, reloadToLatest, hardReload, setSWRegistration });",
    sandbox,
  );
  if (registration !== undefined) api.setSWRegistration(registration);
  return {
    api, reloads, appended, globalListeners, deletedCaches, warnings, overlay,
    fireVisibility: () => (docListeners.visibilitychange || []).forEach((fn) => fn()),
    setHidden: (hidden) => { documentHidden = hidden; },
    fireTimer: () => { const fn = timerFn; timerFn = null; fn?.(); },
    get timerMs() { return timerMs; },
    get timerPending() { return timerFn != null; },
    get bar() { return bar; },
  };
}

test("closing the update bar removes it without reloading", () => {
  const core = loadCore();
  core.globalListeners.pointerdown();
  core.api.offerReload();
  core.bar.noticeclose();
  assert.equal(core.bar, null);
  assert.deepEqual(core.reloads, []);
});

test("a ready update reloads once without deleting caches", () => {
  const core = loadCore({ cacheNames: ["collie-shell-old", "collie-shell-new", "unrelated"], timers: true });
  core.globalListeners.pointerdown();
  core.api.offerReload();
  core.api.offerReload();
  assert.equal(core.appended.length, 1);
  assert.match(core.bar.innerHTML, /新版本/);
  core.bar.firstElementChild.onclick();
  core.bar.firstElementChild.onclick();
  core.api.offerReload();
  assert.equal(core.appended.length, 1);
  assert.deepEqual(core.reloads, ["reload"]);
  assert.deepEqual(core.deletedCaches, []);
  assert.equal(core.overlay.hidden, true);
  assert.equal(core.timerPending, false);
});

test("a changed build only checks for a new worker while a controller is active", async () => {
  let updates = 0;
  let finishUpdate;
  const registration = {
    active: {},
    update() {
      updates += 1;
      return new Promise((done) => { finishUpdate = done; });
    },
  };
  const core = loadCore({ controller: {}, registration });
  core.globalListeners.pointerdown();
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-1");
  assert.equal(updates, 0);
  core.api.noteBuild("build-2");
  core.api.noteBuild("build-2");
  assert.equal(updates, 1, "responses coalesce while update() is pending");
  registration.installing = {};
  finishUpdate();
  await new Promise((done) => setImmediate(done));
  core.api.noteBuild("build-2");
  registration.waiting = registration.installing;
  registration.installing = null;
  core.api.noteBuild("build-2");
  assert.equal(updates, 1, "don't restart an installing or waiting update");
  assert.deepEqual(core.reloads, []);
  assert.equal(core.appended.length, 0);
});

test("a changed build checks the registered worker even when the page bypasses it", () => {
  let updates = 0;
  const core = loadCore({ registration: { active: {}, async update() { updates += 1; } } });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  assert.equal(updates, 1);
  assert.equal(core.appended.length, 0);
  assert.deepEqual(core.reloads, []);
});

test("a late build header offers a reload only when it matches the controller", () => {
  let updates = 0;
  const controller = {};
  const core = loadCore({ controller, registration: { active: controller, async update() { updates += 1; } } });
  core.globalListeners.pointerdown();
  core.api.noteBuild("build-1");
  core.api.noteControllerBuild(controller, "build-2");
  assert.equal(core.appended.length, 0, "the first claim needs a matching header");
  core.api.noteBuild("build-2");
  core.api.noteBuild("build-2");
  assert.equal(core.appended.length, 1);
  assert.equal(updates, 0);
  core.api.noteBuild("build-3");
  assert.equal(updates, 1, "another build still gets checked");
});

test("a hard refresh already on the matching build never offers a second reload", () => {
  const controller = {};
  const core = loadCore({ controller });
  core.api.noteBuild("build-2");
  core.api.noteControllerBuild(controller, "build-2");
  assert.equal(core.appended.length, 0);
  assert.deepEqual(core.reloads, []);
});

test("a rejected update can retry on the next new build response", async () => {
  let updates = 0;
  const core = loadCore({ controller: {}, registration: {
    active: {},
    async update() {
      updates += 1;
      if (updates === 1) throw new Error("offline");
    },
  } });
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  await new Promise((done) => setImmediate(done));
  assert.match(core.warnings[0][1].message, /offline/);
  core.api.noteBuild("build-2");
  assert.equal(updates, 2);
  assert.deepEqual(core.reloads, []);
  assert.equal(core.appended.length, 0);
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

function makeFakeWorker(state = "installing") {
  const listeners = [];
  const messages = [];
  const worker = {
    state,
    messages,
    postMessage(msg) { messages.push(msg.type); },
    addEventListener(type, fn) { if (type === "statechange") listeners.push(fn); },
    setState(next) { worker.state = next; for (const fn of [...listeners]) fn(); },
  };
  return worker;
}

function makeFakeRegistration({ active = {}, installing = null, waiting = null } = {}) {
  const listeners = [];
  let updates = 0;
  const registration = {
    active,
    installing,
    waiting,
    get updates() { return updates; },
    async update() { updates += 1; },
    addEventListener(type, fn) { if (type === "updatefound") listeners.push(fn); },
    fireUpdateFound() { for (const fn of [...listeners]) fn(); },
  };
  return registration;
}

test("an already-waiting worker on registration is promoted immediately and retries until it leaves installed", () => {
  const waiting = makeFakeWorker("installed");
  const registration = makeFakeRegistration({ waiting });
  const core = loadCore({ controller: registration.active, registration, timers: true });
  assert.deepEqual(waiting.messages, ["skip-waiting"]);
  assert.equal(core.timerPending, true);
  assert.equal(core.timerMs, 200);

  core.fireTimer();
  assert.equal(waiting.messages.length, 2);
  assert.equal(core.timerPending, true);

  waiting.setState("activating");
  assert.equal(core.timerPending, false, "activating cancels further waiting retries");
});

test("updatefound does not nudge a worker that activates before the grace window, and nudges one stuck in waiting", () => {
  const registration = makeFakeRegistration();
  const core = loadCore({ controller: registration.active, registration, timers: true });

  // Normal case: transitions to activating before the 200ms timer fires -> 0 skip-waiting messages.
  const fast = makeFakeWorker("installing");
  registration.installing = fast;
  registration.fireUpdateFound();
  registration.waiting = fast;
  registration.installing = null;
  fast.setState("installed");
  assert.deepEqual(fast.messages, []);
  assert.equal(core.timerPending, true);
  fast.setState("activating");
  registration.waiting = null;
  assert.deepEqual(fast.messages, []);
  assert.equal(core.timerPending, false);

  // Stuck case: remains waiting in installed past the 200ms grace window -> promoted by timer.
  const stuck = makeFakeWorker("installing");
  registration.installing = stuck;
  registration.fireUpdateFound();
  registration.waiting = stuck;
  registration.installing = null;
  stuck.setState("installed");
  assert.deepEqual(stuck.messages, []);
  core.fireTimer();
  assert.deepEqual(stuck.messages, ["skip-waiting"]);
  stuck.setState("activated");
  registration.waiting = null;
  assert.equal(core.timerPending, false);
});

test("noteBuild and visibilitychange promote a stuck waiting worker without restarting update() and coalesce while retrying", () => {
  const waiting = makeFakeWorker("installed");
  const registration = makeFakeRegistration({ waiting });
  const core = loadCore({ controller: registration.active, registration, timers: true });
  assert.equal(waiting.messages.length, 1);

  // Exhaust retry budget so the timer stops.
  for (let i = 0; i < 15; i++) core.fireTimer();
  assert.equal(core.timerPending, false);
  const countAtCap = waiting.messages.length;
  assert.equal(countAtCap, 12);

  // A new build header promotes immediately without calling registration.update(), and coalesces repeats.
  core.api.noteBuild("build-1");
  core.api.noteBuild("build-2");
  core.api.noteBuild("build-2");
  assert.equal(registration.updates, 0);
  assert.equal(waiting.messages.length, countAtCap + 1);
  assert.equal(core.timerPending, true);

  // Exhaust again, then returning to the visible tab promotes immediately.
  for (let i = 0; i < 15; i++) core.fireTimer();
  assert.equal(core.timerPending, false);
  const beforeVisible = waiting.messages.length;
  core.setHidden(true);
  core.fireVisibility();
  assert.equal(waiting.messages.length, beforeVisible);
  core.setHidden(false);
  core.fireVisibility();
  assert.equal(waiting.messages.length, beforeVisible + 1);
  waiting.setState("redundant");
  assert.equal(core.timerPending, false);
});
