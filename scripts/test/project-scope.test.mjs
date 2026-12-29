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
  // Desktop topic config button sits on the 32px .btn.small / --input-h baseline.
  assert.match(css, /\.pt-row-cfg\s*\{[^}]*height:\s*(?:32px|var\(--input-h\));/);
  // Every 44px declaration must live inside @media (max-width: 599.98px) or @media (pointer: coarse).
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const firstMediaIdx = stripped.indexOf("@media (max-width: 599.98px)");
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

test("R1 contracts: tri-state topic strict, live draft preservation, authoritative bookmark filter, and Agent search boundary", () => {
  const scopeJs = readWeb("app-project-scope.js");
  const mainSearchJs = readWeb("app-main-chat-search.js");
  const globalSearchJs = readWeb("app-global-search.js");

  assert.match(scopeJs, /strict_project_scope_mode/);
  assert.match(scopeJs, /captureContainerDraft/);
  assert.match(scopeJs, /restoreContainerDraft/);
  assert.match(scopeJs, /inferUnambiguousTopicProject/);

  // Bookmark strict filter must NOT match tags or title/topic substrings.
  assert.doesNotMatch(mainSearchJs, /bm\.tags/);
  assert.match(mainSearchJs, /bm\.project/);

  // Global search must always show Agent session boundary and never emit redundant strictActiveHint on main chat.
  assert.match(globalSearchJs, /search\.strictAgentBoundary/);
  assert.doesNotMatch(globalSearchJs, /search\.strictActiveHint/);
});

test("app-main-chat-search strict bookmark filter trusts only authoritative server project attribution (R2 P0 #3)", async () => {
  const mainSearchSrc = readWeb("app-main-chat-search.js");
  const bookmarks = [
    { id: "bm-auth", title: "Alpha", project: "shop-api" },
    { id: "bm-decoy", title: "shop-api decoy title", tags: ["shop-api"], project: "", source_topic: "shop-api-chat" },
    { id: "bm-conflict", title: "Conflict", project: "", source_topic: "订单分页与发布", source_entry_id: "e-web" },
    { id: "bm-missing", title: "RemovedSource", project: "", source_status: "missing", source_topic: "订单分页与发布", source_entry_id: "e-gone" },
    { id: "bm-no-server-proj", title: "NoServerProject", project: "", source_topic: "订单分页与发布", source_entry_id: "e-api" },
  ];
  const shared = {
    esc: (s) => String(s ?? ""),
    ico: () => "",
    parseBookmarkSearchQuery: () => ({ onlyBookmark: true, cleanQ: "" }),
    matchBookmarksForSearch: () => bookmarks,
    projectScopeData: () => ({ topics: [{ name: "订单分页与发布", project: "shop-api" }] }),
    sup: {
      entries: [
        { id: "e-web", cwd: "/repo/shop-web" },
        { id: "e-api", cwd: "/repo/shop-api" },
      ],
    },
    repoOf: (p) => p,
    base: (p) => String(p || "").split("/").pop(),
  };
  let api;
  vm.runInNewContext(mainSearchSrc, {
    duomuApp: { register(gen) { const it = gen(shared); api = it.next().value; it.next(); } },
    duomuSearchTaskQuery: { parse: () => ({ status: "", textQuery: "" }) },
    DuomuI18n: { t: (k) => k },
    URLSearchParams,
  });
  const strictRes = await api.searchMainChat("", "bookmarks", null, "", { project: "shop-api", strict: true });
  assert.deepEqual(strictRes.hits.map((h) => h.bookmark.id), ["bm-auth"]);
  const looseRes = await api.searchMainChat("", "bookmarks", null, "", { project: "shop-api", strict: false });
  assert.equal(looseRes.hits.length, 5);
});

test("R2 P1 #6 & #7 and v4 contracts: touch 44px hit rules, no redundant inherit copy, and sidebar project menu wiring", () => {
  const scopeJs = readWeb("app-project-scope.js");
  const scopeCss = readWeb("app-project-scope.css");
  const citeCss = readWeb("app-memory-cite.css");
  const i18nSettings = readWeb("i18n-settings.js");
  const sideProjJs = readWeb("app-sidebar-projects.js");
  const ctxJs = readWeb("app-session-dialogs-menu.js");

  // P1 #7: redundant strictInheritedDesc subtitle removed.
  assert.doesNotMatch(scopeJs, /strictInheritedDesc/);
  assert.doesNotMatch(i18nSettings, /strictInheritedDesc/);

  // P1 #6: coarse-pointer 44px rules cover recall pill, recall popover links, recall sheet buttons, and topics manage-all footer.
  assert.match(citeCss, /\(pointer:\s*coarse\)[\s\S]*\.mem-cite::after/);
  assert.match(citeCss, /\.mem-cite-pop-link\s*\{[^}]*min-height:\s*44px/);
  assert.match(citeCss, /\.mem-cite-sheet \.mem-cite-pop-foot \.btn\s*\{[^}]*min-height:\s*44px/);
  assert.match(scopeCss, /\.tp-more\[data-scope-manage-all\]/);

  // v4 Entry A + Entry B + locked-dir-bar wiring.
  assert.match(sideProjJs, /data-proj-add=/);
  assert.match(sideProjJs, /data-proj-more=/);
  assert.match(sideProjJs, /buildProjectMenuHTML/);
  assert.match(ctxJs, /openProjectCtx/);
  assert.match(ctxJs, /data-ctx-proj/);
  assert.match(ctxJs, /"project-config"/);
});
