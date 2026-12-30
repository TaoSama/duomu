import { readAppSource } from "./app-source.cjs";
// web/workbench.js: how the workbench orders its groups and modules, and
// names new ones. node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const ctx = { window: {}, URL };
vm.runInNewContext(readFileSync(new URL("../../web/workbench-edit.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/workbench.js", import.meta.url), "utf8"), ctx);
const { arrange, freeId, shift, LINKS } = ctx.window.duomuWorkbench;
const plain = (v) => JSON.parse(JSON.stringify(v));

const cfg = () => ({
  groups: [{ id: "fav", title: "收藏" }, { id: "life", title: "生活" }],
  modules: [
    { id: "a", group: "fav" }, { id: "books", group: "life" }, { id: "b", group: "fav" }, { id: "lost", group: "gone" },
  ],
});

test("arrange keeps group order, module order, and puts orphans first", () => {
  const g = plain(arrange(cfg()));
  assert.deepEqual(g.map((x) => x.id), ["fav", "life"]);
  assert.deepEqual(g[0].modules.map((m) => m.id), ["a", "b", "lost"]);
  assert.deepEqual(g[1].modules.map((m) => m.id), ["books"]);
  assert.deepEqual(plain(arrange({ groups: [], modules: [{ id: "x" }] })), []);
});

test("freeId comes from the host or the title and never repeats", () => {
  assert.equal(freeId("https://books.example.com/x", new Set()), "books");
  assert.equal(freeId("https://books.example.com/", new Set(["books", "books-2"])), "books-3");
  assert.equal(freeId("Homelab", new Set(), "g"), "homelab");
  assert.equal(freeId("读书", new Set(), "g"), "g");
  assert.equal(freeId("读书", new Set(["g"]), "g"), "g-2");
});

test("shift moves a module within its group only", () => {
  const ids = (c) => c.modules.map((m) => m.id);
  assert.deepEqual(ids(shift(cfg(), "b", -1)), ["b", "books", "a", "lost"]);
  assert.deepEqual(ids(shift(cfg(), "a", -1)), ["a", "books", "b", "lost"]); // first stays
  assert.deepEqual(ids(shift(cfg(), "books", 1)), ["a", "books", "b", "lost"]); // alone in its group
});

test("shortcut targets match the hub's list", () => {
  const go = readFileSync(new URL("../../internal/duomu/workbench.go", import.meta.url), "utf8");
  const hub = [...go.matchAll(/"((?:auto|devices):[a-z]+)": true/g)].map((m) => m[1]).sort();
  assert.deepEqual(Object.keys(LINKS).sort(), hub);
});

test("workbench home links delegate to goHome and keep modifier clicks native", async () => {
  const listeners = new Map();
  const makeEl = (id = "") => ({
    id,
    innerHTML: "",
    textContent: "",
    hidden: false,
    open: false,
    classList: { toggle() {} },
    addEventListener(type, fn) { listeners.set(`${id}:${type}`, fn); },
    removeEventListener() {},
    querySelector(selector) { return id === "wb-main" ? null : makeEl(); },
    querySelectorAll() { return []; },
  });
  const nodes = {
    "#v-wb": makeEl("v-wb"),
    "#wb-name": makeEl("wb-name"),
    "#wb-meta": makeEl("wb-meta"),
    "#wb-acts": makeEl("wb-acts"),
    "#wb-nav": makeEl("wb-nav"),
    "#wb-main": makeEl("wb-main"),
    "#wb-edit": makeEl("wb-edit"),
  };
  const mctx = {
    window: { addEventListener() {}, removeEventListener() {} },
    URL, AbortController, setInterval: () => 0, clearInterval() {}, setTimeout: () => 0, clearTimeout() {},
    document: { querySelector: (s) => nodes[s] || makeEl(s), querySelectorAll: () => [], addEventListener() {} },
    location: { hash: "#/wb/books", replace() {} },
  };
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-edit.js", "workbench.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), mctx);
  }
  const calls = [];
  let wb;
  wb = mctx.window.duomuWorkbench.mount({
    narrowViewport: { addEventListener() {} },
    api: async () => ({
      groups: [{ id: "life", title: "生活" }],
      modules: [{ id: "books", title: "读书", group: "life", kind: "web", url: "https://example.com", embed: "tab", share: "off" }],
    }),
    toast() {},
    esc: (s) => String(s ?? ""),
    ask: async () => false,
    openLink() {},
    inboxCount: () => 0,
    review: { read: () => null, write() {} },
    goHome(replace = false) { calls.push(replace); wb.open(""); },
  });

  await wb.open("books");
  assert.match(nodes["#wb-name"].innerHTML, /class="wb-crumb[^"]*"[^>]*data-wb-home/);
  assert.match(nodes["#wb-nav"].innerHTML, /href="#\/wb"[^>]*data-wb-home/);

  const onClick = listeners.get("v-wb:click");
  let prevented = false;
  onClick({
    button: 0,
    defaultPrevented: false,
    target: { closest: (sel) => (sel === "[data-wb-home]" ? { hasAttribute: () => false } : null) },
    preventDefault() { prevented = true; },
  });
  assert.equal(prevented, true);
  assert.deepEqual(calls, [false]);

  // Modifier click (open in new tab) should not be hijacked.
  let modPrevented = false;
  onClick({
    button: 0,
    metaKey: true,
    defaultPrevented: false,
    target: { closest: (sel) => (sel === "[data-wb-home]" ? { hasAttribute: () => false } : null) },
    preventDefault() { modPrevented = true; },
  });
  assert.equal(modPrevented, false);
  assert.deepEqual(calls, [false]);

  // Unknown module replaces instead of pushing.
  await wb.open("missing");
  assert.deepEqual(calls, [false, true]);
});

test("returning from a workbench module pops its parent route or replaces the deep link", () => {
  const src = readAppSource();
  const start = src.indexOf("const normHash =");
  const end = src.indexOf("function fallbackHash()");
  assert.ok(start > 0 && end > start, "expected routing helpers in web/app.js");
  // Extract only the history helpers we need.
  const normBlock = src.slice(start, src.indexOf("let booted = false;") + "let booted = false;".length);
  const helperBlock = src.slice(src.indexOf("function discardForwardFiles()"), end);

  function createHarness(initialEntries, initialPos, bootedInit = true) {
    const entries = initialEntries.map((e) => ({ hash: e.hash, state: e.state ? { ...e.state } : null }));
    let pos = initialPos;
    let routeCalls = 0;
    const location = {
      get hash() { return entries[pos].hash; },
      set hash(v) {
        entries.splice(pos + 1);
        entries.push({ hash: v, state: null });
        pos = entries.length - 1;
        runRoute();
      },
    };
    const history = {
      get state() { return entries[pos].state; },
      replaceState(st, _t, url) {
        entries[pos].state = st ? { ...st } : null;
        if (typeof url === "string") entries[pos].hash = url;
      },
      pushState(st, _t, url) {
        entries.splice(pos + 1);
        entries.push({ hash: typeof url === "string" ? url : entries[pos].hash, state: st ? { ...st } : null });
        pos = entries.length - 1;
      },
      back() {
        assert.ok(pos > 0, "history.back() called at start of history");
        pos -= 1;
        runRoute();
      },
    };
    const sandbox = { location, history, Map };
    vm.runInNewContext(`${normBlock}\n${helperBlock}\nfunction route() { _onRoute(); }\nthis.api = { syncHistoryIndex, replaceHash, prevHistoryHash, goWbHome, setBooted: (v) => { booted = v; }, setTrail: (k, v) => navTrail.set(k, v), onRouteSync: () => { navHash = normHash(location.hash); navTrail.set(navCur, navHash); }, getNavCur: () => navCur };`, sandbox);
    function runRoute() {
      routeCalls += 1;
      sandbox.api.syncHistoryIndex();
      sandbox.api.onRouteSync();
    }
    sandbox._onRoute = runRoute;
    sandbox.api.setBooted(bootedInit);
    return { api: sandbox.api, location, history, entries, pos: () => pos, routeCalls: () => routeCalls, runRoute };
  }

  // 1) Normal mobile journey: #/ -> #/wb -> #/wb/books -> goWbHome -> system back -> #/
  const h1 = createHarness([{ hash: "#/", state: null }], 0, false);
  h1.runRoute();
  h1.api.setBooted(true);
  h1.location.hash = "#/wb";
  h1.location.hash = "#/wb/books";
  assert.equal(h1.entries.length, 3);
  assert.equal(h1.entries[2].state.duomuPrev, "#/wb");

  h1.api.goWbHome();
  assert.equal(h1.location.hash, "#/wb");
  assert.equal(h1.pos(), 1);
  // System back goes to #/, never back to #/wb/books!
  h1.history.back();
  assert.equal(h1.location.hash, "#/");
  assert.equal(h1.pos(), 0);

  // 2) Repeated visits to different modules never accumulate loop entries.
  h1.location.hash = "#/wb";
  h1.location.hash = "#/wb/books";
  h1.api.goWbHome();
  assert.equal(h1.location.hash, "#/wb");
  assert.equal(h1.pos(), 1);
  h1.location.hash = "#/wb/ledger";
  h1.api.goWbHome();
  assert.equal(h1.location.hash, "#/wb");
  assert.equal(h1.pos(), 1);
  h1.history.back();
  assert.equal(h1.location.hash, "#/");

  // 3) Deep link on mobile: padded [#/ (0), #/wb/books (1, duomuPrev: "#/")] -> goWbHome replaces!
  const h2 = createHarness([
    { hash: "#/", state: { duomuIdx: 0 } },
    { hash: "#/wb/books", state: { duomuIdx: 1, duomuPrev: "#/" } },
  ], 1, true);
  h2.api.setTrail(0, "#/");
  h2.runRoute();
  h2.api.goWbHome();
  assert.equal(h2.location.hash, "#/wb");
  assert.equal(h2.entries.length, 2);
  assert.equal(h2.pos(), 1);
  h2.history.back();
  assert.equal(h2.location.hash, "#/");

  // 4) Reload inside #/wb/books (navTrail lacks index 1, falls back to history.state.duomuPrev).
  const h3 = createHarness([
    { hash: "#/", state: { duomuIdx: 0 } },
    { hash: "#/wb", state: { duomuIdx: 1, duomuPrev: "#/" } },
    { hash: "#/wb/books", state: { duomuIdx: 2, duomuPrev: "#/wb" } },
  ], 2, false);
  h3.runRoute();
  h3.api.setBooted(true);
  h3.api.goWbHome();
  assert.equal(h3.location.hash, "#/wb");
  assert.equal(h3.pos(), 1);
  h3.history.back();
  assert.equal(h3.location.hash, "#/");

  // 5) Jump directly from #/duomu to #/wb/books -> goWbHome replaces, then back goes to #/duomu.
  const h4 = createHarness([{ hash: "#/", state: null }], 0, false);
  h4.runRoute();
  h4.api.setBooted(true);
  h4.location.hash = "#/duomu";
  h4.location.hash = "#/wb/books";
  h4.api.goWbHome();
  assert.equal(h4.location.hash, "#/wb");
  assert.equal(h4.entries.length, 3);
  h4.history.back();
  assert.equal(h4.location.hash, "#/duomu");

  // 6) Mobile module list remembers its history entry, even after opening a detail.
  const h5 = createHarness([{ hash: "#/wb", state: null }], 0, false);
  h5.runRoute();
  h5.api.setBooted(true);
  h5.location.hash = "#/wb/_/modules";
  h5.location.hash = "#/wb/books";
  h5.api.goWbHome(false, true);
  assert.equal(h5.location.hash, "#/wb/_/modules");
  assert.equal(h5.pos(), 1);
  h5.history.back();
  assert.equal(h5.location.hash, "#/wb");

  // 7) A fresh mobile module link has no workbench parent, so default to the module list.
  const h6 = createHarness([
    { hash: "#/", state: { duomuIdx: 0 } },
    { hash: "#/wb/books", state: { duomuIdx: 1, duomuPrev: "#/" } },
  ], 1);
  h6.runRoute();
  h6.api.goWbHome(false, true);
  assert.equal(h6.location.hash, "#/wb/_/modules");
  assert.equal(h6.entries.length, 2);
  h6.history.back();
  assert.equal(h6.location.hash, "#/");
});

test("workbench keeps mobile navigation, the grouped search and the add-module source picker", () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  const shell = readFileSync(new URL("../../web/workbench-shell.js", import.meta.url), "utf8");
  assert.match(html, /id="wb-tabs"/);
  assert.match(html, /id="wb-switcher"[\s\S]*?id="wb-mobile-nav"/);
  assert.match(shell, /data-wb-search-group/);
  assert.match(html, /data-wb-add-source="web"[\s\S]*data-wb-add-source="extension"[\s\S]*data-wb-add-source="link"/);
});

test("navigation projects the same legacy config for multiple devices and keeps stable routes", () => {
  const inbox = { id: "inbox", kind: "link", url: "auto:inbox" };
  const website = { id: "ha-web", kind: "web", title: "Home Assistant", group: "life", hub_login: true, sensitive: true };
  const extension = { id: "ha", kind: "extension", extension: "homeassistant:overview", title: "Home Assistant", group: "fav", open_web_id: website.id };
  const dashboard = { id: "other", kind: "web", title: "Other dashboard", group: "life" };
  const stored = { groups: [{ id: "fav" }, { id: "life" }], modules: [extension, inbox, website, dashboard] };
  const expected = JSON.stringify(stored);
  for (let i = 0; i < 2; i++) {
    const device = { window: {} };
    for (const file of ["workbench-shell.js", "workbench.js"]) {
      vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), device);
    }
    const { duomuWorkbench, duomuWorkbenchShell } = device.window;
    const projected = duomuWorkbench.navigationConfig(stored);
    assert.deepEqual(Array.from(projected.modules, (m) => m.id), ["ha", "other"]);
    assert.equal(projected.modules[0].open_web_id, website.id);
    assert.equal(duomuWorkbench.moduleHref(website), "#/wb/ha-web");
    assert.equal(duomuWorkbench.moduleHref(inbox), duomuWorkbenchShell.messagesPath);
    assert.equal(JSON.stringify(stored), expected);
    const ambiguous = duomuWorkbench.navigationConfig({ ...stored, modules: [{ ...extension, open_web_id: "" }, inbox, website, dashboard] });
    assert.deepEqual(Array.from(ambiguous.modules, (m) => [m.id, !!m.showKind]), [["ha", true], ["ha-web", true], ["other", false]]);
  }
});

test("workbench separates domain overview from module settings and keeps all configured modules", async (t) => {
  const listeners = new Map(), writes = new Map();
  const makeEl = (id = "") => ({
    id, html: "", textContent: "", hidden: false, open: false, disabled: false,
    get innerHTML() { return this.html; },
    set innerHTML(value) { this.html = value; writes.set(id, (writes.get(id) || 0) + 1); },
    classList: { toggle() {} },
    addEventListener(type, listener) { if (id) listeners.set(`${id}:${type}`, listener); },
    removeEventListener() {},
    showModal() { this.open = true; }, close() { this.open = false; },
    replaceChildren() { this.innerHTML = ""; },
    querySelector(selector) { return selector?.startsWith("[name=") || selector === "form" ? makeEl() : null; },
    querySelectorAll() { return []; },
  });
  const nodes = {
    "#v-wb": makeEl("v-wb"), "#wb-name": makeEl("wb-name"), "#wb-meta": makeEl("wb-meta"),
    "#wb-acts": makeEl("wb-acts"), "#wb-nav": makeEl("wb-nav"), "#wb-main": makeEl("wb-main"),
    "#wb-edit": makeEl("wb-edit"), "#wb-side-foot": makeEl("wb-side-foot"),
    "#wb-tabs": makeEl("wb-tabs"), "#wb-switcher": makeEl("wb-switcher"), "#wb-mobile-nav": makeEl("wb-mobile-nav"),
  };
  const commandQuery = { ...makeEl("wb-module-query"), focus() {} };
  nodes["#wb-switcher"].querySelector = (s) => s === "#wb-module-query" ? commandQuery : nodes[s];
  nodes["#wb-mobile-nav"].querySelector = () => makeEl();
  const inboxBadges = [makeEl(), makeEl()];
  const mctx = {
    window: { addEventListener() {}, removeEventListener() {}, duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` } },
    URL, AbortController, setInterval: () => 0, clearInterval() {}, setTimeout: () => 0, clearTimeout() {},
    document: {
      querySelector: (s) => nodes[s] || makeEl(s),
      querySelectorAll: (s) => s === "#v-wb [data-wb-inbox-count]" ? inboxBadges : [],
      addEventListener() {},
    },
    location: { hash: "#/wb", replace() {} },
  };
  for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-edit.js", "workbench.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), mctx);
  }
  let snapshots = 0, titles = 0;
  const formatTitle = mctx.window.duomuWorkbenchText.title;
  mctx.window.duomuWorkbenchText.title = (...args) => { titles++; return formatTitle(...args); };
  const stamp = new Date().toISOString();
  const alerts = Array.from({ length: 200 }, (_, i) => ({
    id: "alert-" + i, role: "event", tone: "error", text: "示例告警", at: stamp,
  }));
  let refreshes = 0, progressRequests = 0, summaryRequests = 0, cardRequests = 0;
  const progressDetail = "已完成第一批核对";
  let pendingProgress, progressSignal;
  let groups = [{ id: "fav", title: "项目" }, { id: "collie", title: "Duomu" }];
  let convs = [{ unread: 5 }, { unread: 1 }];
  const wb = mctx.window.duomuWorkbench.mount({
    narrowViewport: { addEventListener() {} },
    api: async (path, { signal }) => {
      if (path === "/api/wb/worker-progress") {
        progressRequests++;
        progressSignal = signal;
        return pendingProgress || { workers: { job: { last_report: progressDetail } } };
      }
      if (path === "/api/wb/cards") {
        cardRequests++;
        return { cards: {}, reading: [] };
      }
      if (path.startsWith("/api/wb/home-summaries?")) {
        summaryRequests++;
        return { summaries: path.endsWith("=feed") ? { gw: { text: "首页模块摘要" } } : {} };
      }
      return {
        groups,
        modules: [
          { id: "gw", title: "网关", group: groups[0].id, kind: "web", url: "https://gw.example.com", embed: "tab", share: "keep", snap_err: "timeout" },
          { id: "inbox", title: "收件箱快捷方式", icon: "📥", group: "collie", kind: "link", url: "auto:inbox", share: "off" },
        ],
      };
    },
    toast() {}, esc: (s) => String(s ?? ""), ask: async () => false, openLink() {},
    agenda: (progress) => {
      snapshots++;
      return {
        inbox: { convs },
        entries: alerts,
        router: { context: 42 },
        pending: [{ id: "decision", summary: "待核对事项", at: stamp }],
        activity: [{ title: "核对任务", detail: progress?.job?.last_report || "等待进展", href: "#/p/pane" }],
      };
    },
    inbox: () => ({ convs }),
    refreshMessages: async () => { refreshes++; },
    review: { read: () => null, write() {} },
  });
  await wb.open("");
  await new Promise(setImmediate);
  const today = nodes["#wb-main"].innerHTML;
  assert.equal(today.includes("<span>上下文</span>"), false, "Today glance omits the Router context");
  assert.equal((today.match(/<span>待你确认<\/span>/g) || []).length, 2);
  assert.equal((today.match(/<span>正在运行<\/span>/g) || []).length, 2);
  assert.match(today, /wb-agenda-head[\s\S]*wb-agenda-sub[\s\S]*wb-agenda-capture[\s\S]*wb-agenda-brief[\s\S]*wb-today-grid[\s\S]*wb-agenda-timeline/);
  assert.match(today, /wb-today-attention[\s\S]*wb-today-activity[\s\S]*wb-today-outcomes/);
  assert.match(today, /id="wb-today-attention">\s*<div class="card-h"><h2 tabindex="-1">需要我处理或关注<\/h2><\/div>/);
  assert.match(today, /id="wb-today-activity">\s*<div class="card-h"><h2 tabindex="-1">我正在做的<\/h2><\/div>/);
  assert.doesNotMatch(today, /wb-today-modules/);
  assert.doesNotMatch(nodes["#wb-main"].innerHTML, /存档没成功|嵌入网页/);
  assert.match(nodes["#wb-main"].innerHTML, /<a href="#\/wb\/_\/messages">消息<\/a>有 2 个未读会话/);
  const nav = nodes["#wb-nav"].innerHTML;
  assert.match(nav, /href="#\/wb\/_\/messages"[^>]*>.*>消息<\/span>.*data-wb-inbox-count>2<[\s\S]*<h2>项目<\/h2>[\s\S]*网关[\s\S]*<h2>Duomu<\/h2>/);
  assert.doesNotMatch(nav, /<h2>收藏<\/h2>|收件箱快捷方式|#\/auto\/inbox/);
  assert.equal((nav.match(/href="#\/wb\/_\/messages"/g) || []).length, 1);
  assert.match(nav, /class="wb-dot err" title="存档没成功"/);
  assert.match(nodes["#wb-side-foot"].innerHTML, /设置/);
  assert.doesNotMatch(nodes["#wb-side-foot"].innerHTML, /data-wb-switch|快捷键/);

  assert.ok(today.includes(progressDetail));
  assert.match(today, /首页模块摘要/);
  const homeSummaries = summaryRequests;
  const shellNodes = ["wb-name", "wb-nav", "wb-side-foot", "wb-tabs", "wb-acts"];
  const before = shellNodes.map((id) => writes.get(id));
  const beforeBody = writes.get("wb-main");
  snapshots = titles = 0;
  await wb.open("");
  assert.equal(snapshots, 1);
  assert.equal(titles, 0);
  assert.deepEqual(shellNodes.map((id) => writes.get(id)), before);
  assert.equal(writes.get("wb-main"), beforeBody);

  let finishProgress;
  pendingProgress = new Promise((resolve) => { finishProgress = resolve; });
  await wb.open("_/item/decision");
  const drawer = nodes["#wb-main"].innerHTML;
  assert.match(drawer, /class="wb-triage"/);
  assert.ok(drawer.includes(progressDetail));
  assert.doesNotMatch(drawer, /首页模块摘要|等待进展/);
  assert.equal(summaryRequests, homeSummaries);

  const drawerProgress = progressSignal;
  await wb.open("_/messages");
  assert.equal(drawerProgress.aborted, true);
  finishProgress({ workers: { job: { last_report: "旧请求" } } });
  pendingProgress = null;
  assert.equal(nodes["#wb-meta"].textContent, "");
  for (const selector of ["#wb-nav", "#wb-tabs"]) {
    assert.match(nodes[selector].innerHTML, /class="wb-item on" aria-current="page" href="#\/wb\/_\/messages"[^>]*>.*data-wb-inbox-count>2</);
  }
  assert.match(nodes["#wb-nav"].innerHTML, /class="wb-item on" aria-current="page" href="#\/wb\/_\/messages"/);
  assert.match(nodes["#wb-tabs"].innerHTML, /class="wb-item" href="#\/wb\/_\/modules"/);
  assert.equal(nodes["#wb-acts"].innerHTML, "");
  const click = (selector, target) => listeners.get("v-wb:click")({ target: { closest: (s) => s === selector ? target : null } });
  click("[data-wb-refresh-messages]", { hasAttribute: () => false });
  assert.equal(refreshes, 1);
  snapshots = 0;
  wb.refreshInboxCount();
  assert.equal(snapshots, 0);
  assert.deepEqual(inboxBadges.map(({ textContent, hidden }) => [textContent, hidden]), [["2", false], ["2", false]]);
  convs = [];
  wb.refreshInboxCount();
  assert.ok(inboxBadges.every((badge) => badge.hidden));
  click("[data-wb-switch]", {});
  const picker = nodes["#wb-mobile-nav"].innerHTML;
  assert.match(picker, /<h2[^>]*>动作<\/h2>[\s\S]*问 Duomu…[\s\S]*添加模块[\s\S]*<h2[^>]*>跳转<\/h2>/);
  assert.doesNotMatch(picker, /data-wb-command="module"/);
  assert.equal((picker.match(/href="#\/wb\/_\/messages"/g) || []).length, 1);
  assert.match(picker, /href="#\/wb\/_\/messages" aria-current="page" class="wb-command-row" data-wb-search-result="消息"/);
  assert.doesNotMatch(picker, /#\/auto\/inbox|收件箱快捷方式/);

  const progressBeforeOverview = progressRequests;
  await wb.open("_/modules");
  await new Promise(setImmediate);
  assert.equal(progressRequests, progressBeforeOverview);
  assert.match(nodes["#wb-main"].innerHTML, /wb-glance-lede/);
  assert.doesNotMatch(nodes["#wb-main"].innerHTML, /#\/auto\/inbox|收件箱快捷方式/);
  assert.match(nodes["#wb-main"].innerHTML, /<a data-tone="" href="#\/wb\/_\/messages">未读会话 0<\/a>/);
  assert.equal(cardRequests, 1, "the overview reads its cards, not the home page's summaries");
  assert.equal(summaryRequests, homeSummaries);
  assert.doesNotMatch(nodes["#wb-main"].innerHTML, /<h2>收藏<\/h2>|data-wb-link="auto:inbox"/);
  assert.doesNotMatch(nodes["#wb-main"].innerHTML, /data-wb-edit/);

  await t.test("module menu closes on its current history entry before opening settings", () => {
    const modulesHash = "#/wb/_/modules";
    const settingsHash = "#/wb/_/settings";
    const selector = "#wb-acts [data-menu][aria-expanded='true']";
    mctx.location.hash = modulesHash;
    nodes[selector] = { click() {
      assert.equal(mctx.location.hash, modulesHash);
      delete nodes[selector];
    } };
    click("[data-wb-settings]", {});
    assert.equal(nodes[selector], undefined);
    assert.equal(mctx.location.hash, settingsHash);
  });

  await wb.open("_/settings");
  const settings = nodes["#wb-main"].innerHTML;
  assert.equal((settings.match(/data-wb-add-module/g) || []).length, 1);
  assert.match(settings, /data-wb-edit="gw"/);
  assert.match(settings, /data-wb-edit="inbox"/);
  assert.match(settings, /data-ico="inbox"/);
  assert.doesNotMatch(settings, /📥/);
  assert.match(settings, /wb-module-status.*每天存档.*存档没成功/);

  groups = [{ id: "projects", title: "项目" }, { id: "collie", title: "Duomu" }];
  await wb.open("_/modules");
  assert.match(nodes["#wb-nav"].innerHTML, /href="#\/wb\/_\/messages"[^>]*>[^\n]*>消息<\/span>[\s\S]*<h2>项目<\/h2>/);
  assert.match(nodes["#wb-main"].innerHTML, /wb-mobile-modules[^>]*>[\s\S]*href="#\/wb\/gw"/);
  assert.doesNotMatch(nodes["#wb-nav"].innerHTML + nodes["#wb-main"].innerHTML, /<h2>收藏<\/h2>/);

  const progressBeforeDetail = progressRequests;
  await wb.open("_/item/decision");
  assert.equal(progressRequests, progressBeforeDetail + 1);
  await new Promise(setImmediate);
  assert.ok(nodes["#wb-main"].innerHTML.includes(progressDetail));
  assert.doesNotMatch(nodes["#wb-main"].innerHTML, /旧请求/);
  assert.equal(summaryRequests, homeSummaries);
});
