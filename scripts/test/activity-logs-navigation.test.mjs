// app-navigation.js wiring for the events/logs deep link: cold start applies
// the route and opens the events tab; re-routing the same view/id with a
// changed log route reopens the logs surface. Parse/serialization itself is
// covered in activity-logs-unit.test.mjs and the full stack in the CDP suite.
// node --test scripts/test/activity-logs-navigation.test.mjs
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const navSource = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");

// Minimal faithful mirror of activityLogsParseRoute for the wiring test.
function parseRoute(id) {
  if (typeof id !== "string") return null;
  const m = /^events\/(events|threads|logs)(?:\?(.*))?$/.exec(id);
  if (!m) return null;
  const params = new URLSearchParams(m[2] || "");
  const cat = params.get("cat") || "all";
  return {
    sub: m[1],
    cat: ["all", "alert", "saved", "auto"].includes(cat) ? cat : "all",
    machine: params.get("machine") || "",
    q: params.get("q") || "",
    days: [7, 30].includes(Number(params.get("days") || 30)) ? Number(params.get("days") || 30) : 30,
  };
}

function fixture({ hash = "#/duomu" } = {}) {
  const storeData = new Map([["autoTab", "events"], ["eventsSub", "logs"]]);
  const location = { hash, pathname: "/", search: "" };
  const history = {
    state: { duomuIdx: 0 },
    replaceState(state, _t, url) {
      this.state = state;
      if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#"));
    },
    pushState(state, _t, url) {
      this.state = state;
      if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#"));
    },
  };
  const calls = { openAuto: [], activityOpen: [] };
  const makeEl = () => ({
    hidden: false, classList: { contains: () => false, toggle() {} },
    querySelector: () => null, prepend() {}, parentElement: null, scrollTop: 0,
    textContent: "", focus() {},
  });
  const shared = {
    $: () => makeEl(),
    store: { get: (k, d) => (storeData.has(k) ? storeData.get(k) : d), set: (k, v) => storeData.set(k, v) },
    view: null, current: null, extCur: null, autoTab: "events", devTab: "machines",
    eventsSub: "logs", legacyInboxPath: "#/auto/inbox", memReveal: "", quietChatReveal: "",
    taskPanelLayer: null, hdrStatus: {}, sidebarToggle: { parentElement: null },
    inboxLark: { close() {}, syncMenu() {} },
    sharePicker: { sync: async () => {}, refresh() {} },
    taskDelivery: { reset() {}, close() {} }, quoteSelection: { clear() {} },
    machineDisk: { detach() {} }, workbench: { close() {} },
    superRead: { reopen() {}, read: false },
    syncFileSwipeState() {}, closeRouteOverlays() {}, restoreRouteOverlays() {},
    inboxLink: () => null, wbOn: () => false, narrow: () => false,
    hideSessionCwdTips() {}, hideDecided() {}, closeBotWizard() {},
    workbenchInbox: () => false, hideSearchPanel() {}, closeRun() {},
    hooksSub: () => "", renderSide() {}, syncFile() {}, syncRun() {},
    skipClosedPane: () => false, syncTaskPanel() {}, syncMachineDetail() {},
    syncHeaderStatus() {}, inboxOpen: () => false, fitHeaderStatus() {},
    maybeRefreshHeaderStatus() {}, prefetchTasks() {}, renderSuper() {}, renderTarget() {},
    openAuto: (mem, force) => calls.openAuto.push({ tab: shared.autoTab, force }),
    openDevices() {}, drawAuto() {},
    activityLogsParseRoute: parseRoute,
    activityLogsApplyRoute(route) {
      if (!route) return false;
      const before = [shared.eventsSub, shared.logCat ?? "all", shared.logQ ?? ""];
      shared.eventsSub = route.sub;
      storeData.set("eventsSub", route.sub);
      shared.logCat = route.cat; shared.logQ = route.q;
      const after = [shared.eventsSub, route.cat, route.q];
      return JSON.stringify(before) !== JSON.stringify(after);
    },
    activityLogsOpen: () => calls.activityOpen.push({ cat: shared.logCat }),
  };
  let api;
  const ctx = {
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        api = it.next().value;
        it.next();
      },
    },
    duomuShare: { request: () => false },
    duomuTaskDelivery: { deliveryLink: /^#\/duomu\?delivery=/, deliveryPath: () => "" },
    location, history,
    document: { body: { classList: { toggle() {} } }, addEventListener() {} },
    performance: { now: () => 1000 },
    matchMedia: () => ({ matches: false }),
    addEventListener() {}, URLSearchParams, clearInterval() {},
    requestAnimationFrame() {}, cancelAnimationFrame() {},
  };
  vm.runInNewContext(navSource, ctx);
  return {
    shared, calls,
    navigate(nextHash) {
      location.hash = nextHash;
      api.route();
    },
  };
}

test("cold navigation to a logs deep link selects events tab and applies the route", () => {
  const { shared, calls, navigate } = fixture({ hash: "#/duomu" });
  navigate("#/auto/events/logs?cat=alert&q=oom");
  assert.equal(shared.view, "auto");
  assert.equal(shared.autoTab, "events");
  assert.equal(shared.eventsSub, "logs");
  assert.equal(shared.logCat, "alert");
  assert.equal(shared.logQ, "oom");
  assert.deepEqual(calls.openAuto, [{ tab: "events", force: true }]);
});

test("same view/id re-route with a changed log filter reopens logs", () => {
  const f = fixture({ hash: "#/auto/events/logs?cat=alert" });
  f.navigate("#/auto/events/logs?cat=alert");
  f.calls.openAuto.length = 0;
  f.calls.activityOpen.length = 0;

  // Diverge the applied filter from the URL, then re-run the same route id.
  f.shared.logCat = "saved";
  f.navigate("#/auto/events/logs?cat=alert");
  assert.equal(f.shared.logCat, "alert");
  assert.equal(f.calls.activityOpen.length, 1);
  assert.deepEqual(f.calls.activityOpen, [{ cat: "alert" }]);
  // The same-id shortcut does not reopen the whole auto tab.
  assert.equal(f.calls.openAuto.length, 0);
});

test("navigating from logs to threads applies the sub without opening logs", () => {
  const f = fixture();
  f.navigate("#/auto/events/logs");
  f.calls.activityOpen.length = 0;
  f.navigate("#/auto/events/threads");
  assert.equal(f.shared.eventsSub, "threads");
  assert.equal(f.calls.activityOpen.length, 0);
});
