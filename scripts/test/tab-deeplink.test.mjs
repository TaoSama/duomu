import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const navSource = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");
const shellViewsSource = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");

function navigationFixture({ autoTab = "inbox", devTab = "connect", hash = "#/collie", narrow = true } = {}) {
  const storeData = new Map([["autoTab", autoTab], ["devTab", devTab]]);
  const location = { hash, pathname: "/", search: "" };
  const pushCalls = [], replaceCalls = [];
  const history = {
    state: { collieIdx: 0 },
    replaceState(state, _title, url) {
      replaceCalls.push(url);
      this.state = state;
      if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#"));
    },
    pushState(state, _title, url) {
      pushCalls.push(url);
      this.state = state;
      if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#"));
    },
  };
  const els = new Map();
  const makeEl = () => ({
    hidden: false,
    classList: { contains: () => false, toggle: () => {} },
    querySelector: () => null,
    prepend: () => {},
    parentElement: null,
    scrollTop: 0,
    textContent: "",
    focus: () => {},
  });
  const $ = (sel) => {
    if (!els.has(sel)) els.set(sel, makeEl());
    return els.get(sel);
  };
  const calls = { openAuto: [], openDevices: [], changelog: [], closeChangelog: 0 };
  const shared = {
    $,
    store: {
      get: (k, d) => (storeData.has(k) ? storeData.get(k) : d),
      set: (k, v) => storeData.set(k, v),
    },
    view: null,
    current: null,
    extCur: null,
    autoTab,
    devTab,
    legacyInboxPath: "#/auto/inbox",
    memReveal: "",
    quietChatReveal: "",
    taskPanelLayer: null,
    hdrStatus: {},
    sidebarToggle: { parentElement: null },
    inboxLark: { close() {}, syncMenu() {} },
    sharePicker: { sync: async () => {}, refresh() {} },
    taskDelivery: { reset() {}, close() {} },
    quoteSelection: { clear() {} },
    machineDisk: { detach() {} },
    workbench: { close() {} },
    superRead: { reopen() {}, read: false },
    syncFileSwipeState() {},
    closeRouteOverlays() {},
    restoreRouteOverlays() {},
    inboxLink: () => null,
    wbOn: () => false,
    narrow: () => narrow,
    hideSessionCwdTips() {},
    hideDecided() {},
    closeBotWizard() {},
    workbenchInbox: () => false,
    hideSearchPanel() {},
    closeRun() {},
    hooksSub: () => (shared.current && shared.current.startsWith("hooks/") ? shared.current.slice(6) : ""),
    renderSide() {},
    renderPrefs() {},
    syncFile() {},
    syncRun() {},
    skipClosedPane: () => false,
    syncTaskPanel() {},
    syncMachineDetail() {},
    syncHeaderStatus() {},
    inboxOpen: () => false,
    fitHeaderStatus() {},
    maybeRefreshHeaderStatus() {},
    openAuto() { calls.openAuto.push(shared.autoTab); },
    openDevices() { calls.openDevices.push(shared.devTab); },
    renderChangelog(restore) { calls.changelog.push(restore || null); },
    closeChangelog() { calls.closeChangelog++; },
    activityLogsParseRoute: () => null,
    activityLogsApplyRoute: () => false,
    activityLogsOpen() {},
    prefetchTasks() {},
    renderSuper() {},
    renderTarget() {},
  };
  let api;
  const ctx = {
    collieApp: {
      register(gen) {
        const it = gen(shared);
        api = it.next().value;
        it.next();
      },
    },
    collieShare: { request: () => false },
    collieTaskDelivery: { deliveryLink: /^#\/collie\?delivery=/, deliveryPath: () => "" },
    location,
    history,
    document: { body: { classList: { toggle() {} } }, addEventListener() {} },
    performance: { now: () => 1000 },
    matchMedia: () => ({ matches: false }),
    addEventListener() {},
    URLSearchParams,
    clearInterval() {},
    requestAnimationFrame() {},
    cancelAnimationFrame() {},
  };
  vm.runInNewContext(navSource, ctx);
  return {
    shared,
    calls,
    storeData,
    location,
    history,
    pushCalls,
    replaceCalls,
    navigate(nextHash) {
      location.hash = nextHash;
      api.route();
    },
  };
}

test("tab deep links open timers and machines tabs regardless of stored tab state", () => {
  const { shared, calls, storeData, navigate } = navigationFixture({
    autoTab: "inbox",
    devTab: "connect",
  });

  navigate("#/auto/timers");
  assert.equal(shared.view, "auto");
  assert.equal(shared.autoTab, "timers");
  assert.equal(storeData.get("autoTab"), "timers");
  assert.deepEqual(calls.openAuto, ["timers"]);

  navigate("#/devices/machines");
  assert.equal(shared.view, "devices");
  assert.equal(shared.devTab, "machines");
  assert.equal(storeData.get("devTab"), "machines");
  assert.deepEqual(calls.openDevices, ["machines"]);
});

test("re-opening a tab deep link while already on the same view forces the requested tab", () => {
  const { shared, calls, navigate } = navigationFixture({
    autoTab: "inbox",
    devTab: "connect",
  });

  navigate("#/devices/machines");
  assert.equal(shared.devTab, "machines");
  // Simulate an in-page tab switch leaving hash on #/devices/machines
  shared.devTab = "connect";
  navigate("#/devices/machines");
  assert.equal(shared.devTab, "machines");
  assert.deepEqual(calls.openDevices, ["machines", "machines"]);

  navigate("#/auto/timers");
  shared.autoTab = "events";
  navigate("#/auto/timers");
  assert.equal(shared.autoTab, "timers");
  assert.deepEqual(calls.openAuto, ["timers", "timers"]);
});

test("bare #/auto and #/devices keep the user's previously selected tab", () => {
  const { shared, navigate } = navigationFixture({
    autoTab: "settings",
    devTab: "connect",
  });

  navigate("#/auto");
  assert.equal(shared.autoTab, "settings");

  navigate("#/devices");
  assert.equal(shared.devTab, "connect");
});

test("legacy #/auto/{inbox,memory?file=...,hooks/...} deep links select their tabs and reveal targets", () => {
  const { shared, storeData, navigate } = navigationFixture({
    autoTab: "timers",
    devTab: "machines",
  });

  navigate("#/auto/inbox");
  assert.equal(shared.view, "auto");
  assert.equal(shared.autoTab, "inbox");
  assert.equal(storeData.get("autoTab"), "inbox");

  navigate("#/auto/memory?file=tasks%2Fa.md");
  assert.equal(shared.view, "auto");
  assert.equal(shared.autoTab, "memory");
  assert.equal(shared.memReveal, "tasks/a.md");
  assert.equal(storeData.get("autoTab"), "memory");

  navigate("#/auto/hooks/ext/github");
  assert.equal(shared.view, "auto");
  assert.equal(shared.autoTab, "hooks");
  assert.equal(storeData.get("autoTab"), "hooks");
});

test("#/devices/stats deep link selects stats, and drawer jump preserves saved devTab", () => {
  const { shared, calls, storeData, navigate } = navigationFixture({
    autoTab: "inbox",
    devTab: "machines",
  });

  // Jump from header drawer should not overwrite stored devTab ("machines")
  shared.statsFromDrawer = true;
  navigate("#/devices/stats");
  assert.equal(shared.view, "devices");
  assert.equal(shared.devTab, "stats");
  assert.equal(shared.statsFromDrawer, true);
  assert.equal(storeData.get("devTab"), "machines");
  assert.deepEqual(calls.openDevices, ["stats"]);

  // Returning to bare #/devices restores the user's saved tab ("machines")
  navigate("#/devices");
  assert.equal(shared.devTab, "machines");
  assert.equal(shared.statsFromDrawer, false);

  // Direct #/devices/stats navigation persists devTab = "stats"
  navigate("#/devices/stats");
  assert.equal(shared.devTab, "stats");
  assert.equal(storeData.get("devTab"), "stats");
});

test("library and map KB deep links bounce to the inbox while the KB engine is off", () => {
  const off = navigationFixture({ autoTab: "inbox" });
  off.shared.kbTabAvailable = () => false;
  off.navigate("#/auto/kb");
  assert.equal(off.shared.view, "auto");
  assert.equal(off.shared.autoTab, "inbox");
  assert.equal(off.location.hash, "#/auto");

  const offMap = navigationFixture({ autoTab: "inbox" });
  offMap.shared.kbTabAvailable = () => false;
  offMap.navigate("#/auto/kb/map");
  assert.equal(offMap.shared.autoTab, "inbox");
  assert.equal(offMap.location.hash, "#/auto");
});

test("the KB settings sub-page keeps autoTab=kb and its hash while the engine is off", () => {
  const off = navigationFixture({ autoTab: "inbox" });
  off.shared.kbTabAvailable = () => false;
  off.navigate("#/auto/kb/settings");
  assert.equal(off.shared.view, "auto");
  // Render state stays kb so the existing KB render branches draw the sub-page
  // instead of the plain settings tab; the highlight override is asserted in
  // kb-flag-gate.test.mjs where the KB modules are loaded.
  assert.equal(off.shared.autoTab, "kb");
  assert.equal(off.storeData.get("autoTab"), "kb");
  assert.equal(off.location.hash, "#/auto/kb/settings");
});

test("canonical KB deep links open the KB tab while the engine is on", () => {
  const on = navigationFixture({ autoTab: "inbox" });
  on.shared.kbTabAvailable = () => true;
  on.navigate("#/auto/kb/map");
  assert.equal(on.shared.view, "auto");
  assert.equal(on.shared.autoTab, "kb");
  assert.equal(on.location.hash, "#/auto/kb/map");

  const onSettings = navigationFixture({ autoTab: "inbox" });
  onSettings.shared.kbTabAvailable = () => true;
  onSettings.navigate("#/auto/kb/settings");
  assert.equal(onSettings.shared.autoTab, "kb");
  assert.equal(onSettings.location.hash, "#/auto/kb/settings");
});

test("legacy KB rules links canonicalize the sub-page in place tagged direct, on and off", () => {
  const on = navigationFixture({ autoTab: "inbox" });
  on.shared.kbTabAvailable = () => true;
  on.navigate("#/kb/rules");
  assert.equal(on.shared.autoTab, "kb");
  assert.equal(on.location.hash, "#/auto/kb/settings");
  assert.equal(on.history.state.kbSettingsReturn, "direct");
  // The stale legacy hash must not survive as its own history entry, or a
  // browser back into it would map it onto the sub-page a second time.
  assert.deepEqual(on.pushCalls, [], "legacy links replace instead of pushing");
  assert.deepEqual(on.replaceCalls, ["#/auto/kb/settings"]);
  on.navigate("#/kb/map");
  assert.equal(on.shared.autoTab, "kb");
  assert.equal(on.location.hash, "#/auto/kb/map");

  // Browser back after leaving the sub-page lands on a normal page, and even
  // a second pass over the legacy address keeps canonicalizing in place: the
  // sub-page can never be reopened through the rewritten legacy entry.
  on.navigate("#/auto");
  assert.equal(on.location.hash, "#/auto");
  on.navigate("#/kb/review");
  assert.equal(on.location.hash, "#/auto/kb/settings");
  assert.equal(on.pushCalls.length, 0);
  assert.deepEqual(
    on.replaceCalls.filter((h) => h === "#/auto/kb/settings"),
    ["#/auto/kb/settings", "#/auto/kb/settings"],
  );
  assert.equal(on.history.state.kbSettingsReturn, "direct");

  // The settings sub-page is ungated: legacy rules links still reach it off.
  const off = navigationFixture({ autoTab: "inbox" });
  off.shared.kbTabAvailable = () => false;
  off.navigate("#/kb/review");
  assert.equal(off.shared.view, "auto");
  assert.equal(off.shared.autoTab, "kb");
  assert.equal(off.location.hash, "#/auto/kb/settings");
  assert.equal(off.history.state.kbSettingsReturn, "direct");
  assert.deepEqual(off.pushCalls, []);
  assert.deepEqual(off.replaceCalls, ["#/auto/kb/settings"]);

  const offHome = navigationFixture({ autoTab: "inbox" });
  offHome.shared.kbTabAvailable = () => false;
  offHome.navigate("#/kb");
  assert.equal(offHome.shared.view, "collie");
  assert.equal(offHome.location.hash, "#/collie");
});

test("the last path restores the KB settings sub-page on desktop even while off", () => {
  const f = navigationFixture({ narrow: false, hash: "" });
  f.shared.kbTabAvailable = () => false;
  f.storeData.set("last", "#/auto/kb/settings");
  f.navigate("");
  assert.equal(f.shared.view, "auto");
  assert.equal(f.shared.autoTab, "kb");
  assert.equal(f.location.hash, "#/auto/kb/settings");

  // Gated library paths still do not qualify for last-path restore while off.
  const blocked = navigationFixture({ narrow: false, hash: "" });
  blocked.shared.kbTabAvailable = () => false;
  blocked.storeData.set("last", "#/auto/kb");
  blocked.navigate("");
  assert.notEqual(blocked.location.hash, "#/auto/kb");
});

test("sidebar footer devices icon button always targets #/devices/machines and forces computers tab", () => {
  const m = shellViewsSource.match(/<a\b[^>]*class="icon-btn"[^>]*href="([^"]+)"[^>]*id="nav-machines"/);
  assert.ok(m, "sidebar footer devices icon button should exist in web/shell-views.js");
  const href = m[1];
  assert.equal(href, "#/devices/machines");

  // 1. Desktop & mobile: entering from another view with saved devTab = "connect" or "stats"
  for (const narrow of [false, true]) {
    for (const savedTab of ["connect", "stats"]) {
      const { shared, calls, storeData, navigate } = navigationFixture({
        devTab: savedTab,
        hash: narrow ? "#/" : "#/collie",
        narrow,
      });
      navigate(narrow ? "#/" : "#/collie");
      navigate(href);
      assert.equal(shared.view, "devices");
      assert.equal(shared.devTab, "machines");
      assert.equal(storeData.get("devTab"), "machines");
      assert.deepEqual(calls.openDevices, ["machines"]);
    }
  }

  // 2. Already on #/devices (connect tab) or #/devices/stats (including fromDrawer)
  const { shared, calls, storeData, navigate } = navigationFixture({
    devTab: "connect",
    hash: "#/devices",
    narrow: false,
  });
  navigate("#/devices");
  assert.equal(shared.view, "devices");
  assert.equal(shared.devTab, "connect");

  navigate(href);
  assert.equal(shared.view, "devices");
  assert.equal(shared.devTab, "machines");
  assert.equal(storeData.get("devTab"), "machines");

  shared.statsFromDrawer = true;
  navigate("#/devices/stats");
  assert.equal(shared.devTab, "stats");
  assert.equal(shared.statsFromDrawer, true);

  navigate(href);
  assert.equal(shared.view, "devices");
  assert.equal(shared.devTab, "machines");
  assert.equal(shared.statsFromDrawer, false);
  assert.equal(storeData.get("devTab"), "machines");
  assert.deepEqual(calls.openDevices, ["connect", "machines", "stats", "machines"]);
});

test("changelog deep link renders on desktop and mobile, restores on desktop, and closes cleanly", () => {
  for (const narrow of [false, true]) {
    const { shared, calls, storeData, navigate } = navigationFixture({ narrow });
    navigate(narrow ? "#/" : "#/collie");
    navigate("#/changelog");
    assert.equal(shared.view, "changelog");
    assert.equal(storeData.get("last"), "#/changelog");
    assert.deepEqual(calls.changelog, [null]);
    navigate("#/prefs");
    assert.equal(shared.view, "prefs");
    assert.equal(calls.closeChangelog, 1);
  }

  const { shared, storeData, navigate } = navigationFixture({ narrow: false, hash: "" });
  storeData.set("last", "#/changelog");
  navigate("");
  assert.equal(shared.view, "changelog");
});
