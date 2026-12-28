import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

test("index.html and shell-views register project scope assets, routes, and menu entries cleanly", () => {
  const index = readWeb("index.html");
  const shell = readWeb("shell-views.js");
  const nav = readWeb("app-navigation.js");
  const unified = readWeb("app-unified-settings.js");

  assert.match(index, /<link rel="stylesheet" href="\/app-project-scope\.css">/);
  assert.match(index, /<script src="\/app-project-scope\.js"><\/script>/);
  assert.match(index, /id="duomu-menu"[\s\S]*data-scope-sheet-open[\s\S]*data-scope-manage-all/);

  assert.match(shell, /id="settings-tabs"[\s\S]*href="#\/settings\/scopes"[^>]*data-settings-tab="scopes"/);
  assert.match(shell, /id="scopes-settings-body"/);
  assert.match(shell, /id="foot-menu"[\s\S]*id="menu-project-scopes"[^>]*data-scope-sheet-open/);

  assert.match(nav, /settingsRoute\s*=\s*\/\^#\\\/settings\\\/\(general\|duomu\|scopes\|shortcuts\)\$\//);
  assert.match(unified, /scopes:\s*shared\.\$\("#scopes-settings-body"\)/);
});

test("app-project-scope.css uses design tokens only and scopes 44px touch heights inside mobile/coarse media queries", () => {
  const css = readWeb("app-project-scope.css");
  // No raw hex color literals.
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b/);
  // Desktop topic config button sits on the 32px .btn.small baseline.
  assert.match(css, /\.pt-row-cfg\s*\{[^}]*height:\s*32px;/);
  // Every 44px declaration must live inside @media (max-width: 760px) or @media (pointer: coarse).
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const firstMediaIdx = stripped.indexOf("@media (max-width: 760px)");
  assert.ok(firstMediaIdx > 0);
  const desktopSection = stripped.slice(0, firstMediaIdx);
  assert.doesNotMatch(desktopSection, /\b44px\b/);
  const touchSection = stripped.slice(firstMediaIdx);
  assert.match(touchSection, /min-height:\s*44px/);
});

test("topics.js renders topic config buttons without putting topic completion actions on project items", () => {
  const ctx = vm.createContext({
    window: {
      duomuIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
    },
    globalThis: {},
    TextEncoder,
  });
  ctx.globalThis = ctx;
  vm.runInContext(readWeb("topics.js"), ctx);
  const T = ctx.window.duomuTopics;
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;" }[c]));
  const topics = new Map([
    ["订单分页与发布", { name: "订单分页与发布", color: 1, state: "doing", count: 3, ids: ["e1"], latestChatEntry: { text: "分页稳定排序" } }],
  ]);

  const tabHtml = T.topicsTabHTML(topics, { filter: "订单分页与发布" }, esc);
  assert.match(tabHtml, /class="btn small pt-row-cfg" data-scope-sheet-open="topic:订单分页与发布"/);
  assert.match(tabHtml, /data-pt-close="订单分页与发布"/);
  assert.match(tabHtml, /data-scope-manage-all/);

  const barHtml = T.barHTML(topics, { filter: "订单分页与发布", shown: 3 }, esc);
  assert.match(barHtml, /class="pt-link" data-scope-sheet-open="topic:订单分页与发布"/);
});

test("app-navigation routes #/settings/scopes and restores it on reload", () => {
  const navSource = readWeb("app-navigation.js");
  const storeData = new Map();
  const location = { hash: "#/settings/scopes", pathname: "/", search: "" };
  const history = {
    state: { duomuIdx: 0 },
    replaceState(state, _t, url) { this.state = state; if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#")); },
    pushState(state, _t, url) { this.state = state; if (typeof url === "string" && url.includes("#")) location.hash = url.slice(url.indexOf("#")); },
  };
  const openedSettings = [];
  const els = new Map();
  const makeEl = () => ({
    hidden: false, classList: { contains: () => false, toggle: () => {} },
    querySelector: () => null, prepend: () => {}, parentElement: null, scrollTop: 0, textContent: "", focus: () => {},
  });
  const shared = {
    $: (sel) => (els.has(sel) ? els.get(sel) : (els.set(sel, makeEl()), els.get(sel))),
    store: { get: (k, d) => (storeData.has(k) ? storeData.get(k) : d), set: (k, v) => storeData.set(k, v) },
    view: null, current: null, extCur: null, autoTab: "inbox", devTab: "machines",
    legacyInboxPath: "#/auto/inbox", memReveal: "", quietChatReveal: "", taskPanelLayer: null,
    hdrStatus: {}, sidebarToggle: { parentElement: null },
    inboxLark: { close() {}, syncMenu() {} }, sharePicker: { sync: async () => {}, refresh() {} },
    taskDelivery: { reset() {}, close() {} }, quoteSelection: { clear() {} },
    machineDisk: { detach() {} }, workbench: { close() {} }, superRead: { reopen() {}, read: false },
    syncFileSwipeState() {}, closeRouteOverlays() {}, restoreRouteOverlays() {},
    inboxLink: () => null, wbOn: () => false, narrow: () => false,
    hideSessionCwdTips() {}, hideDecided() {}, closeBotWizard() {}, workbenchInbox: () => false,
    hideSearchPanel() {}, closeRun() {}, hooksSub: () => "", renderSide() {},
    openSettings(tab) { openedSettings.push(tab); }, closeSettings() {},
    syncFile() {}, syncRun() {}, skipClosedPane: () => false, syncTaskPanel() {},
    syncMachineDetail() {}, syncHeaderStatus() {}, inboxOpen: () => false,
    fitHeaderStatus() {}, maybeRefreshHeaderStatus() {}, openAuto() {}, openDevices() {},
    renderChangelog() {}, closeChangelog() {}, activityLogsParseRoute: () => null,
    activityLogsApplyRoute: () => false, activityLogsOpen() {}, prefetchTasks() {},
    renderSuper() {}, renderTarget() {},
  };
  let api;
  vm.runInNewContext(navSource, {
    duomuApp: { register(gen) { const it = gen(shared); api = it.next().value; it.next(); } },
    duomuShare: { request: () => false },
    duomuTaskDelivery: { deliveryLink: /^#\/collie\?delivery=/, deliveryPath: () => "" },
    location, history,
    document: { body: { classList: { toggle() {} } }, addEventListener() {} },
    performance: { now: () => 1000 }, matchMedia: () => ({ matches: false }),
    addEventListener() {}, URLSearchParams, clearInterval() {}, requestAnimationFrame() {}, cancelAnimationFrame() {},
  });

  api.route();
  assert.equal(shared.view, "settings");
  assert.equal(shared.current, "scopes");
  assert.deepEqual(openedSettings, ["scopes"]);
  assert.equal(storeData.get("last"), "#/settings/scopes");
});
