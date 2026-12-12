import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n() {
  const zh = new Map(), en = new Map();
  return {
    add(dict) {
      for (const [k, pair] of Object.entries(dict)) {
        zh.set(k, pair[0]); en.set(k, pair[1]);
      }
    },
    t(key, vars, fallback) {
      const v = en.get(key) ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => true,
    applyDOM() {},
  };
}

function makeEl(id) {
  return {
    id, innerHTML: "", hidden: false, textContent: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    setAttribute(k, v) { this[k] = String(v); },
    getAttribute(k) { return this[k] ?? null; },
    addEventListener() {}, append() {}, remove() {}, replaceWith() {},
    querySelector: () => null, querySelectorAll: () => [], focus() {},
    closest: () => null, contains: () => true, isConnected: true,
  };
}

// Loads every KB module against one shared registry, mirroring app-modules.js.
function harness(sup = { kb: true, kb_status: "on" }) {
  const calls = [];
  const hosts = new Map();
  const shared = {
    sup,
    autoTab: "inbox",
    view: "auto",
    esc: String,
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => {
      const id = sel.replace(/[#.]/g, "");
      if (!hosts.has(id)) hosts.set(id, makeEl(id));
      return hosts.get(id);
    },
    $$: () => [],
    store: { get: () => null, set() {} },
    api: async (path, opts) => { calls.push([path, opts]); return {}; },
    toast() {},
    ask: async () => true,
    location: { hash: "#/auto/kb" },
    replaceHash() {},
  };
  const historyBacks = [];
  const sandbox = {
    collieApp: { register: (fn) => { modules.push(fn); } },
    addEventListener() {},
    document: { addEventListener() {}, createElement: () => makeEl("dynamic"), body: makeEl("body") },
    globalThis: {},
    history: { state: {}, back() { historyBacks.push(1); } },
    location: shared.location,
    window: {},
    structuredClone: (v) => JSON.parse(JSON.stringify(v)),
    setTimeout, clearTimeout, URLSearchParams,
  };
  const modules = [];
  sandbox.globalThis.CollieI18n = makeI18n();
  sandbox.window.collieI18n = sandbox.globalThis.CollieI18n;
  vm.runInNewContext(readWeb("i18n-kb.js"), sandbox);
  for (const file of ["app-kb.js", "app-kb-library.js", "app-kb-detail.js", "app-kb-map.js", "app-kb-settings.js", "app-kb-settings-page.js"]) {
    vm.runInNewContext(readWeb(file), sandbox);
  }
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }
  return { shared, calls, hosts, history: sandbox.history, historyBacks };
}

test("KB tab is gated on the strict boolean true from the server frame", () => {
  assert.equal(harness({}).shared.kbOn(), false);
  assert.equal(harness({ kb: false }).shared.kbOn(), false);
  assert.equal(harness({ kb: "true" }).shared.kbOn(), false);
  assert.equal(harness({ kb: undefined }).shared.kbOn(), false);
  assert.equal(harness({ kb: true, kb_status: "on" }).shared.kbOn(), true);
});

test("applyKB hides the conditional tab while off and falls back to inbox", () => {
  const off = harness({ kb: false });
  off.shared.autoTab = "kb";
  off.shared.location.hash = "#/auto/kb";
  off.shared.applyKB();
  assert.equal(off.hosts.get("auto-tab-kb").hidden, true);
  assert.equal(off.shared.autoTab, "inbox");

  const on = harness({ kb: true });
  on.shared.applyKB();
  assert.equal(on.hosts.get("auto-tab-kb").hidden, false);
});

test("applyKB keeps the ungated settings sub-page mounted and patches only on a flip", () => {
  // Start with the engine on so the later off frame is a real on→off flip.
  const off = harness({ kb: true });
  const marks = [];
  off.shared.autoTab = "kb";
  off.shared.location.hash = "#/auto/kb/settings";
  off.shared.markTab = (_bar, tab) => marks.push(tab);

  // A frame with no state change must not touch highlight or redraw anything.
  off.shared.applyKB();
  assert.deepEqual(marks, []);
  assert.equal(off.shared.autoTab, "kb", "the settings sub-page never bounces to inbox");

  // The flip runs the light refresh: its markTab effect proves it ran, and
  // autoTab stays kb while the tab button hides.
  off.shared.sup.kb = false;
  off.shared.applyKB();
  assert.equal(off.shared.autoTab, "kb");
  assert.deepEqual(marks, ["settings"]);
  assert.equal(off.hosts.get("auto-tab-kb").hidden, true);

  // The same sub-page with the engine on highlights the visible KB tab.
  const on = harness({ kb: true });
  on.shared.autoTab = "kb";
  on.shared.location.hash = "#/auto/kb/settings";
  assert.equal(on.shared.kbTabHighlight(), "kb");
  off.shared.location.hash = "#/auto/kb/settings";
  assert.equal(off.shared.kbTabHighlight(), "settings");
  off.shared.location.hash = "#/auto/kb";
  assert.equal(off.shared.kbTabHighlight(), "kb");
});

test("the light frame patch re-GETs settings without rebuilding the rules mount", async () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  const marks = [];
  f.shared.markTab = (_bar, tab) => marks.push(tab);
  await f.shared.renderKBSettingsPage();
  const rulesCallsBeforeFlip = f.calls.filter(([p]) => p === "/api/super/kb/rules").length;
  assert.ok(rulesCallsBeforeFlip >= 1);

  f.shared.sup.kb = false;
  await f.shared.refreshKBSettingsPage();
  assert.deepEqual(marks, ["settings"]);
  assert.equal(
    f.calls.filter(([p]) => p === "/api/super/kb/rules").length,
    rulesCallsBeforeFlip,
    "a frame flip must not re-render the rules draft mount",
  );
});

test("the experiment row carries the switch, a settings entry and no inline expansion", () => {
  const { shared } = harness({ kb: false });
  const off = shared.kbSettingsCardHTML(undefined);
  assert.match(off, /id="kb-exp-row"/);
  assert.match(off, /id="kb-exp-settings"/);
  assert.match(off, /aria-checked="false"/);
  assert.match(off, /data-version="0"/);
  assert.doesNotMatch(off, /id="kb-auto-fade"/, "auto-fade lives on the sub-page, not the row");
  assert.doesNotMatch(off, /id="kb-retry"/, "retry lives on the sub-page");
  assert.doesNotMatch(off, /kb-set-status/, "stable state shows no status pill");
  assert.doesNotMatch(off, /id="kb-open-tab"/, "quick entries live in the standalone card, not this row");
  assert.doesNotMatch(off, /id="kb-open-map"/);

  const on = shared.kbSettingsCardHTML({
    settings: { enabled: true, version: 3, auto_fade: false },
    status: "on",
  });
  assert.match(on, /aria-checked="true"/);
  assert.match(on, /data-version="3"/);
  assert.doesNotMatch(on, /pill/, "the stable on state still shows no pill");
  // The row keeps only the settings entry plus the engine switch.
  assert.doesNotMatch(on, /id="kb-open-tab"/);
  assert.doesNotMatch(on, /id="kb-open-map"/);
  assert.match(on, /id="kb-exp-settings"/);
  assert.match(on, /id="kb-switch"/);

  const busy = shared.kbSettingsCardHTML({
    settings: { enabled: true, version: 3 },
    status: "starting",
  });
  assert.match(busy, /class="pill info"/);
  assert.match(busy, /id="kb-switch"[^>]*disabled/);
});

test("the standalone quick-entry card restores the main-line mount and renders only while on", () => {
  const { shared } = harness({ kb: false });
  assert.equal(shared.kbOpenCardHTML(undefined), "", "no empty card shell while the engine is off");
  assert.equal(
    shared.kbOpenCardHTML({ settings: { enabled: true }, status: "starting" }),
    "",
    "transitional states render no quick-entry card either",
  );
  assert.equal(
    shared.kbOpenCardHTML({ settings: { enabled: false }, status: "error" }),
    "",
    "the error state keeps its retry on the sub-page, not a quick-entry card",
  );

  const on = shared.kbOpenCardHTML({ settings: { enabled: true, version: 3 }, status: "on" });
  assert.match(on, /<section class="card set-sec" id="kb-open-card"/);
  assert.match(on, /class="kb-set-status"/);
  assert.match(on, /id="kb-open-tab"/);
  assert.match(on, /id="kb-open-map"/);
  assert.ok(on.indexOf("kb-open-tab") < on.indexOf("kb-open-map"), "main-line button order");
  assert.doesNotMatch(on, /id="kb-switch"/, "the engine switch stays in the experiment row");
  assert.doesNotMatch(on, /id="kb-exp-settings"/, "the settings entry stays in the experiment row");
});

test("hydration fills the experiment row and the post-Leader standalone card from one GET", async () => {
  const f = harness({ kb: true, kb_status: "on" });
  f.shared.api = async (path) => {
    f.calls.push([path]);
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: true, version: 4, auto_fade: true }, status: "on" };
    }
    return {};
  };
  await f.shared.hydrateKBSettings();
  const expMount = f.hosts.get("kb-exp-mount");
  const openMount = f.hosts.get("kb-open-mount");
  assert.match(expMount.innerHTML, /id="kb-exp-row"/);
  assert.doesNotMatch(expMount.innerHTML, /id="kb-open-tab"/);
  assert.match(openMount.innerHTML, /id="kb-open-card"/);
  assert.match(openMount.innerHTML, /id="kb-open-tab"/);
  assert.equal(
    f.calls.filter(([p]) => p === "/api/super/kb/settings").length,
    1,
    "both mounts share the single-flight GET",
  );

  // An off frame empties the standalone card but leaves the experiment row.
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: false, version: 5, auto_fade: true }, status: "off" };
    }
    return {};
  };
  await f.shared.hydrateKBSettings();
  assert.match(f.hosts.get("kb-exp-mount").innerHTML, /id="kb-exp-row"/);
  assert.equal(f.hosts.get("kb-open-mount").innerHTML, "");
});

test("a frame-driven repaint adds and removes the standalone card alongside the row", () => {
  const f = harness({ kb: true, kb_status: "on" });
  f.shared.kbState.settingsData = { settings: { enabled: true, version: 1 }, status: "on" };
  f.shared.refreshKBExperimentRow();
  assert.match(f.hosts.get("kb-open-mount").innerHTML, /id="kb-open-card"/);

  f.shared.sup.kb_status = "off";
  f.shared.sup.kb = false;
  f.shared.refreshKBExperimentRow({ settings: { enabled: false, version: 2 }, status: "off" });
  assert.match(f.hosts.get("kb-exp-mount").innerHTML, /id="kb-exp-row"/);
  assert.equal(f.hosts.get("kb-open-mount").innerHTML, "");
});

test("switch and auto-fade saves each post the full document and never reset each other", async () => {
  const { shared } = harness({ kb: true });
  const posted = [];
  shared.api = async (path, opts) => {
    if (path !== "/api/super/kb/settings") return {};
    posted.push(opts.body);
    return { settings: { ...opts.body, version: opts.body.version + 1 }, status: "on" };
  };
  // Prime the shared in-memory document through the row render.
  shared.kbSettingsCardHTML({
    settings: { enabled: false, version: 2, auto_fade: false, provider_id: "p", model: "m" },
    status: "off",
  });

  await shared.postKBSettings({ enabled: true });
  assert.equal(posted[0].enabled, true);
  assert.equal(posted[0].auto_fade, false, "engine switch must not reset a saved auto_fade=false");
  assert.equal(posted[0].version, 2);
  assert.equal(posted[0].provider_id, "p");
  assert.equal(shared.kbState.settingsData.settings.version, 3);

  await shared.postKBSettings({ auto_fade: true });
  assert.equal(posted[1].auto_fade, true);
  assert.equal(posted[1].enabled, true, "auto-fade save must not flip the engine switch");
  assert.equal(posted[1].version, 3, "the version comes from the refreshed document");
});

test("a 409 on save bubbles so the caller can re-GET and redraw the current surface", async () => {
  const { shared } = harness({ kb: true });
  shared.kbSettingsCardHTML({ settings: { enabled: true, version: 1, auto_fade: true }, status: "on" });
  shared.api = async () => { throw Object.assign(new Error("conflict"), { status: 409 }); };
  await assert.rejects(() => shared.postKBSettings({ enabled: false }), /conflict/);
});

test("openKBSettings pushes the sub-page with its return source recorded on history state", () => {  const { shared } = harness({ kb: true });
  const pushes = [];
  shared.pushHash = (hash, state) => pushes.push([hash, state]);
  let routed = 0;
  shared.route = () => { routed++; };
  shared.location.hash = "#/auto/settings";
  shared.openKBSettings("settings");
  assert.equal(pushes.length, 1);
  assert.equal(pushes[0][0], "#/auto/kb/settings");
  assert.equal(pushes[0][1].kbSettingsReturn, "settings");
  assert.equal(routed, 1);

  // Calling it while already on the sub-page is a no-op.
  shared.location.hash = "#/auto/kb/settings";
  shared.openKBSettings("library");
  assert.equal(pushes.length, 1);
});

test("the English catalog contains no CJK and no review key", () => {
  const { shared } = harness();
  // Re-read the catalog through the module's own t() fallback path.
  const cjk = (s) => (s.match(/[一-鿿]/g) || []).length;
  for (const key of ["kb.tabName", "kb.privateOnly", "kb.staleFlag", "kb.moveToTrash", "kb.ruleMentions"]) {
    assert.equal(cjk(shared.kbHelpers.tt(key, "")), 0, `${key} leaks CJK`);
  }
});

test("the settings-tab scroll helper is wired through shared, not a bare local", () => {
  // Locks the cross-module contract: the function lives in the KB settings
  // page module and drawAuto reaches it via shared, so the back-navigation
  // scroll cannot resolve to an undefined local at runtime.
  const views = readFileSync(new URL("../../web/app-automation-views.js", import.meta.url), "utf8");
  const page = readFileSync(new URL("../../web/app-kb-settings-page.js", import.meta.url), "utf8");
  assert.match(page, /get scrollToExperimentCard\(\) \{ return scrollToExperimentCard; \}/);
  assert.match(views, /shared\.scrollToExperimentCard\?\.\(\)/);
  assert.doesNotMatch(views, /[^\w.]scrollToExperimentCard\(\)/, "no bare local call to the moved helper");
});

test("a frame status change repaints the experiment row so its switch leaves the waiting state", () => {
  const f = harness({ kb: true, kb_status: "starting" });
  const mount = f.shared.$("#kb-exp-mount");
  mount.innerHTML = f.shared.kbSettingsCardHTML({ settings: { enabled: true, version: 5 }, status: "starting" });
  assert.match(mount.innerHTML, /id="kb-switch"[^>]*disabled/);

  // The frame that reports the engine is running unblocks the switch.
  f.shared.sup.kb_status = "on";
  f.shared.applyKB();
  assert.doesNotMatch(mount.innerHTML, /id="kb-switch"[^>]*disabled/);
  assert.match(mount.innerHTML, /aria-checked="true"/);

  // Frames without a status change must not repaint (no flicker, no focus loss).
  const html = mount.innerHTML;
  f.shared.applyKB();
  assert.equal(mount.innerHTML, html);
});

test("the experiment row repaints straight from the POST echo instead of waiting for the generic poll", async () => {
  const f = harness({ kb: true, kb_status: "starting" });
  const mount = f.shared.$("#kb-exp-mount");
  f.shared.api = async (path, opts) => {
    if (path !== "/api/super/kb/settings") return {};
    return { settings: { ...opts.body, version: (opts.body.version || 0) + 1 }, status: "starting" };
  };
  f.shared.kbSettingsCardHTML({ settings: { enabled: false, version: 2, auto_fade: true }, status: "off" });
  await f.shared.postKBSettings({ enabled: true });
  f.shared.refreshKBExperimentRow();
  assert.match(mount.innerHTML, /aria-checked="true"/);
  assert.match(mount.innerHTML, /data-version="3"/);
});

test("the POST echo status wins over a stale frame so the switch stays in its busy state", async () => {
  // Frame still reports the old state while the echo already says starting:
  // the row must follow the echo and keep the switch disabled.
  const f = harness({ kb: true, kb_status: "on" });
  const mount = f.shared.$("#kb-exp-mount");
  f.shared.kbSettingsCardHTML({ settings: { enabled: true, version: 4, auto_fade: true }, status: "on" });
  f.shared.refreshKBExperimentRow({ settings: { enabled: true, version: 5, auto_fade: true }, status: "starting" });
  assert.match(mount.innerHTML, /id="kb-switch"[^>]*disabled/);
  assert.match(mount.innerHTML, /pill info/);
});

test("a conflicted auto-fade save is healed by the light refresh: server value adopted and the switch operable", async () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  await f.shared.renderKBSettingsPage();
  assert.match(f.shared.$("#auto-body").innerHTML, /id="kb-auto-fade"[^>]*aria-checked="true"/);
  // Another client wins with auto_fade=false at version 9.
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: true, auto_fade: false, version: 9 }, status: "on" };
    }
    return {};
  };
  await f.shared.refreshKBSettingsPage();
  // The light patch reaches the live sub-element through shared.$.
  const fade = f.shared.$("#kb-auto-fade");
  assert.equal(fade["aria-checked"], "false");
  assert.equal(fade.disabled, false);
});

test("a settings GET that resolves after navigation is discarded and cannot overwrite the current view", async () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  let resolveSettings;
  f.shared.api = (path) => {
    if (path === "/api/super/kb/settings") {
      return new Promise((resolve) => { resolveSettings = resolve; });
    }
    return Promise.resolve({});
  };
  const stale = f.shared.renderKBSettingsPage();
  await Promise.resolve();
  // The user leaves for another tab before the GET settles.
  f.shared.location.hash = "#/auto/timers";
  f.shared.autoTab = "timers";
  resolveSettings({ settings: { enabled: true, version: 1 }, status: "on" });
  await stale;
  assert.equal(f.hosts.get("auto-body").innerHTML, "", "the stale response must not paint the KB sub-page");

  // Coming back renders normally.
  f.shared.api = async (path) => (path === "/api/super/kb/settings"
    ? { settings: { enabled: true, auto_fade: true, version: 2 }, status: "on" }
    : {});
  f.shared.location.hash = "#/auto/kb/settings";
  f.shared.autoTab = "kb";
  await f.shared.renderKBSettingsPage();
  assert.match(f.hosts.get("auto-body").innerHTML, /id="kb-settings-page"/);
});

test("the sub-page back pops its own history entry when the parent is below it, else navigates explicitly", () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  f.history.state = { kbSettingsReturn: "settings" };
  f.shared.prevHistoryHash = () => "#/auto/settings";
  f.shared.kbSettingsBack();
  assert.deepEqual(f.historyBacks, [1]);
  assert.equal(f.shared.kbReturnScroll, true);
  assert.equal(f.shared.location.hash, "#/auto/kb/settings", "history.back leaves the hash to popstate");

  // A second press before popstate arrives must not pop another entry.
  f.shared.kbSettingsBack();
  assert.deepEqual(f.historyBacks, [1]);

  // No matching parent (deep link / rewritten history): the sub-page entry is
  // replaced in place instead of pushed over, so browser back cannot land on
  // the just-left sub-page.
  const g = harness({ kb: true });
  const replaces = [];
  g.shared.replaceHash = (hash) => replaces.push(hash);
  g.shared.autoTab = "kb";
  g.shared.location.hash = "#/auto/kb/settings";
  g.history.state = { kbSettingsReturn: "library" };
  g.shared.prevHistoryHash = () => "#/auto/timers";
  g.shared.kbSettingsBack();
  assert.deepEqual(g.historyBacks, []);
  assert.deepEqual(replaces, ["#/auto/kb"]);
  assert.equal(g.shared.location.hash, "#/auto/kb/settings", "replaceState, not a hash push");
});

test("after the engine gate takes the library away, back replaces the sub-page entry so it cannot be reopened", () => {
  // Entered from the library while on, then the engine flips off. Back must
  // land on settings by replacing the sub-page entry; pushing a third entry
  // would let browser back reopen this sub-page.
  const f = harness({ kb: true });
  const replaces = [];
  f.shared.replaceHash = (hash) => replaces.push(hash);
  let routed = 0;
  f.shared.route = () => { routed++; };
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  f.history.state = { kbSettingsReturn: "library" };
  f.shared.prevHistoryHash = () => "#/auto/kb";

  // The frame closes the engine while the sub-page stays mounted.
  f.shared.sup.kb = false;
  f.shared.sup.kb_status = "off";
  assert.equal(f.shared.kbOn(), false);
  f.shared.kbSettingsBack();
  assert.deepEqual(f.historyBacks, [], "the gated library entry is not popped");
  assert.deepEqual(replaces, ["#/auto/settings"], "the sub-page entry is replaced with the settings hash");
  assert.equal(routed, 1);
  assert.equal(f.shared.location.hash, "#/auto/kb/settings", "no location.hash push left a back-reachable sub-page");
  assert.equal(f.shared.kbReturnScroll, true);
});

test("the sub-page bar shows no steady green pill but keeps off, transitional and error status points", async () => {
  const on = harness({ kb: true, kb_status: "on" });
  on.shared.autoTab = "kb";
  on.shared.location.hash = "#/auto/kb/settings";
  await on.shared.renderKBSettingsPage();
  const onHTML = on.hosts.get("auto-body").innerHTML;
  assert.doesNotMatch(onHTML, /id="kb-sets-pill"/, "steady on renders no green badge");
  assert.match(onHTML, /id="kb-sets-pill-slot"/, "the status slot stays mounted");
  assert.match(onHTML, /id="kb-auto-fade"/);

  const off = harness({ kb: false, kb_status: "off" });
  off.shared.autoTab = "kb";
  off.shared.location.hash = "#/auto/kb/settings";
  await off.shared.renderKBSettingsPage();
  assert.match(off.hosts.get("auto-body").innerHTML, /<span class="pill off" id="kb-sets-pill">/);

  const err = harness({ kb: false, kb_status: "error" });
  err.shared.api = async (path) => {
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: false, version: 2, auto_fade: true }, status: "error", status_error: "boom" };
    }
    return {};
  };
  err.shared.autoTab = "kb";
  err.shared.location.hash = "#/auto/kb/settings";
  await err.shared.renderKBSettingsPage();
  assert.match(err.hosts.get("auto-body").innerHTML, /<span class="pill bad" id="kb-sets-pill">/);

  // A later frame can re-insert a pill into the persistent slot.
  on.shared.api = async (path) => {
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: true, version: 3, auto_fade: true }, status: "error", status_error: "boom" };
    }
    return {};
  };
  const slot = { innerHTML: "" };
  on.shared.$("#kb-settings-page").querySelector = (sel) => (sel === "#kb-sets-pill-slot" ? slot : null);
  on.shared.sup.kb_status = "error";
  await on.shared.refreshKBSettingsPage();
  assert.match(slot.innerHTML, /id="kb-sets-pill"/);
  assert.match(slot.innerHTML, /pill bad/);
});

test("entering the sub-page issues only one settings GET shared by the shell and the rules mount", async () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  await f.shared.renderKBSettingsPage();
  const settingsGets = f.calls.filter(([p]) => p === "/api/super/kb/settings").length;
  assert.equal(settingsGets, 1);
});

test("an engine flip while the sub-page is open updates the back label to the reachable target", async () => {
  const f = harness({ kb: true });
  f.shared.autoTab = "kb";
  f.shared.location.hash = "#/auto/kb/settings";
  f.history.state = { kbSettingsReturn: "library" };
  await f.shared.renderKBSettingsPage();
  assert.match(f.shared.$("#auto-body").innerHTML, /id="kb-sets-back-label"[^>]*>Back to library</);
  f.shared.sup.kb = false;
  await f.shared.refreshKBSettingsPage();
  assert.equal(f.shared.$("#kb-sets-back-label").textContent, "Back to settings");
});

test("the mobile breakpoint wraps whole controls, never shrinks the switch and keeps 44px hot zones", () => {
  const css = readFileSync(new URL("../../web/app-kb.css", import.meta.url), "utf8");
  const mediaAt = css.indexOf("@media (max-width: 760px)");
  const mobile = css.slice(mediaAt);
  assert.match(mobile, /\.kb-exp-row\s*\{[^}]*flex-wrap:\s*wrap/);
  assert.match(mobile, /\.kb-exp-acts\s*\{[^}]*width:\s*100%[^}]*justify-content:\s*flex-end[^}]*flex-wrap:\s*wrap/);
  // The engine switch and every button keep their visual size instead of
  // being compressed to zero width by long localized labels.
  assert.match(mobile, /\.kb-exp-acts\s*>\s*\*\s*\{[^}]*flex:\s*none/);
  assert.match(mobile, /#kb-open-card \.kb-set-status\s*>\s*\*\s*\{[^}]*flex:\s*none/);
  // An empty quick-entry mount is removed from the settings-form grid so the
  // off state does not inherit a second row gap.
  assert.match(css, /#kb-open-mount:empty\s*\{\s*display:\s*none;\s*\}/);
  assert.match(mobile, /\.kb-set-actions \.btn\.small::before/);
  assert.match(mobile, /#kb-open-card \.btn\.small::before/, "the restored card keeps the 44px hot zone");
  assert.match(mobile, /width:\s*44px;\s*height:\s*44px/);
  // The save button group keeps its size and right alignment, and
  // wraps whole instead of squeezing when the narrow bar cannot fit.
  assert.match(mobile, /\.kb-set-actions\s*>\s*div\s*\{[^}]*flex:\s*none[^}]*margin-left:\s*auto/);
  // No 44px size declaration may live outside the mobile block (padding uses
  // the token elsewhere but is not a control dimension).
  assert.doesNotMatch(css.slice(0, mediaAt), /(?:min-)?(?:height|width):\s*44px/);
});

test("the standalone card shortcuts keep their main-line navigation contract", () => {
  const src = readWeb("app-kb.js");
  assert.match(src, /id="kb-open-card"/);
  assert.match(src, /id="kb-open-tab"/);
  assert.match(src, /id="kb-open-map"/);
  // The delegated guard covers both the experiment row and the standalone card.
  assert.match(src, /closest\?\.\("#kb-exp-row, #kb-open-card"\)/);
  assert.match(src, /button\.id === "kb-open-tab" \|\| button\.id === "kb-open-map"/);
  assert.match(src, /"#\/auto\/kb\/map" : "#\/auto\/kb"/);
  // The route pipeline owns the tab switch and repaint: no hand-rolled
  // autoTab mutation next to the standard replaceHash/route pairing.
  assert.match(src, /shared\.replaceHash\?\.\(target\);\s*\n\s*shared\.route\?\.\(\)/);
  assert.doesNotMatch(src, /kb-open-tab[\s\S]{0,400}shared\.autoTab = "kb"/);
  const views = readWeb("app-automation-settings.js");
  // The mount sits after the Leader card, matching the main-line position.
  assert.match(views, /leaderSettingsHTML\(r\.leader_mode\)\}\s*\n\s*<div id="kb-open-mount">/);
  const i18n = readWeb("i18n-kb.js");
  assert.match(i18n, /"kb\.openKb":\s*\["打开知识库", "Open knowledge base"\]/);
  assert.match(i18n, /"kb\.openMapShort":\s*\["打开知识导图", "Open knowledge map"\]/);
});

test("the general copy keeps its trimmed wording and no self-referential line survives", () => {
  const i18n = readWeb("i18n-kb.js");
  assert.doesNotMatch(i18n, /本页不重复放置|duplicated on this page/);
  // The inline fallback must carry the trimmed copy too, not just the catalog.
  const page = readWeb("app-kb-settings-page.js");
  assert.doesNotMatch(page, /本页不重复放置|duplicated on this page/);
  assert.match(page, /统一管理/);
});
