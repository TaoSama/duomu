import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const readWeb = (file) => fs.readFileSync(path.join(WEB_DIR, file), "utf8");

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    clear: () => map.clear(),
    _map: map,
  };
}

function makeMediaQuery(matches = false) {
  const listeners = [];
  return {
    get matches() { return matches; },
    set matches(v) { matches = !!v; },
    addEventListener(type, fn) { if (type === "change") listeners.push(fn); },
    fireChange(next) {
      matches = !!next;
      for (const fn of listeners) fn({ matches });
    },
  };
}

function loadAppCore({ userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", userAgentData = null, maxTouchPoints = 0, touch = false, stored = {} } = {}) {
  const storage = makeStorage(stored);
  const touchMQ = makeMediaQuery(touch);
  const shared = {};
  const ctx = {
    window: null,
    globalThis: null,
    document: {
      hidden: false,
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      getElementById: () => null,
    },
    navigator: { userAgent, userAgentData, maxTouchPoints },
    localStorage: storage,
    matchMedia: (q) => (q.includes("hover: none") ? touchMQ : makeMediaQuery(false)),
    addEventListener() {},
    duomuIcons: { svg: () => "", title: () => "" },
    duomuMarkdown: {
      createRenderer: () => () => "",
      esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
      unesc: (s) => String(s ?? ""),
      inboxLink: () => false,
      replaceBareLinks: (s) => s,
      replaceBareURLs: (s) => s,
    },
    duomuFileQuotes: {},
    duomuExt: { logo: () => "" },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Intl, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, Proxy, console, setTimeout,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-core.js"), ctx, { filename: "app-core.js" });
  return { ctx, shared, storage, touchMQ };
}

function createRenderHarness({ mobile = false, touch = false, stored = {}, workers = [] } = {}) {
  const storage = makeStorage(stored);
  const touchMQ = makeMediaQuery(touch);
  const storageListeners = [];
  let isMobile = mobile;
  let crewSetCount = 0;
  let crewRaw = "";
  const attrs = new Map([["aria-checked", "true"]]);
  const crewBtn = {
    getAttribute: (k) => attrs.get(k) ?? null,
    setAttribute: (k, v) => attrs.set(k, String(v)),
  };
  const crewBox = { hidden: false };
  const crew = {
    parentElement: crewBox,
    closest: (sel) => (sel === ".crew-strip" ? crewBox : null),
    clientWidth: 320,
    scrollWidth: 480,
    scrollLeft: 40,
    _more: false,
    toggleAttribute(k, v) { if (k === "data-more") this._more = !!v; },
    addEventListener() {},
    // Simulate real browser HTML serialization: quotes inside text/attrs come back decoded.
    get innerHTML() {
      return crewRaw.replace(/&#39;/g, "'").replace(/&quot;/g, '"');
    },
    set innerHTML(v) {
      crewSetCount++;
      crewRaw = String(v);
    },
  };
  const scroller = {
    scrollHeight: 500,
    clientHeight: 500,
    scrollTop: 0,
    getBoundingClientRect: () => ({ top: 0, bottom: 500, height: 500 }),
    addEventListener() {},
  };
  const superThread = {
    parentElement: scroller,
    classList: { toggle() {}, add() {}, remove() {} },
    querySelectorAll: () => [],
    querySelector: () => null,
  };
  const makeNode = (extra = {}) => ({
    hidden: false,
    textContent: "",
    innerHTML: "",
    className: "",
    title: "",
    disabled: false,
    classList: { toggle() {}, add() {}, remove() {} },
    addEventListener() {},
    querySelectorAll: () => [],
    querySelector: () => null,
    ...extra,
  });
  const nodes = {
    "#crew": crew,
    "#duomu-menu [data-act=\"crew-strip\"]": crewBtn,
    "#super-thread": superThread,
    "#super-working": makeNode({ hidden: true }),
    "#router-kind": makeNode(),
    '[data-router-picker="switch"]': makeNode(),
    "#router-where": makeNode(),
    "#router-status": makeNode(),
    "#router-queue": makeNode(),
    "#router-ctx": makeNode(),
    "#receipt-banner": makeNode({ hidden: true }),
  };
  const store = {
    get(k, d) {
      try { const v = storage.getItem("duomu." + k); return v == null ? d : JSON.parse(v); } catch { return d; }
    },
    set(k, v) { storage.setItem("duomu." + k, JSON.stringify(v)); },
    del(k) { storage.removeItem("duomu." + k); },
  };
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const shared = {
    ...withMainChatStubs(),
    $: (sel) => nodes[sel] || null,
    $$: () => [],
    store,
    touchMQ,
    isMobileDevice: () => isMobile,
    esc,
    view: "collie",
    sup: { router: { status: "idle", kind: "codex" }, workers, entries: [], offline_receipts: [] },
    state: { agents: [], machines: [] },
    superRead: { unread: 0, read: {}, waterline: () => ({ firstUnread: "", unread: 0 }) },
    flashEntry: { until: 0, id: "" },
    AT_BOTTOM_PX: 40,
    KIND_LABEL: { claude: "claude", codex: "codex", agy: "antigravity" },
    STATUS_LABEL: { working: "工作中", idle: "空闲", blocked: "等你确认", retrying: "重试中", error: "运行出错" },
    holdChatQuoteRender: () => false,
    leaveHistory() {},
    captureDuomuAnchor: () => null,
    applyDuomuAnchor() {},
    machineName: () => "",
    quietRouterBackground: () => false,
    duomuDot: () => "idle",
    duomuStatus: () => "空闲",
    routerQueueSummary: () => "",
    ctxHTML: () => "",
    renderRouterModel() {},
    renderTarget() {},
    renderResourceAlerts() {},
    discardCoveredDraw() {},
    liveWorkerPane: (w) => (w.pane_id ? { pane_id: w.pane_id } : null),
    workerStatus: (w) => w.status || "working",
    workerLabel: (w) => w.title || w.name,
    recoveryStatus: (s) => s === "retrying" || s === "error",
    crewStripHTML(active) {
      const tier = (st) => (st === "blocked" || st === "error" ? 0 : ["working", "compacting", "starting", "retrying", "waiting"].includes(st) ? 1 : 2);
      const sorted = [...active].sort((a, b) => tier(shared.workerStatus(a)) - tier(shared.workerStatus(b)) || String(a.name || "").localeCompare(String(b.name || "")));
      let prevTier = -1;
      return sorted.map((w, i) => {
        const pane = shared.liveWorkerPane(w)?.pane_id || "";
        const st = shared.workerStatus(w);
        const t = tier(st);
        const gap = i > 0 && t !== prevTier ? " tier-gap" : "";
        prevTier = t;
        const cls = st === "blocked" ? " tier-attn" : st === "error" ? " tier-error" : t === 2 ? " tier-rest" : "";
        const stTitle = shared.STATUS_LABEL[st] || "";
        const tag = shared.recoveryStatus(st) || st === "blocked" ? stTitle : (shared.KIND_LABEL[w.kind] || w.kind);
        return `<a class="chip${cls}${gap}"${pane ? ` href="#/p/${encodeURIComponent(pane)}"` : ""}><span class="dot ${esc(st)}" title="${esc(stTitle)}"></span>${esc(shared.workerLabel(w))}<span class="k">${esc(tag)}</span></a>`;
      }).join("");
    },
    renderTaskPanel() {},
    chatEntries: () => [],
    drawn: { allEntries: [] },
    renderPendingBar() {},
    historyPagingHTML: (h) => h,
    replaceThreadPreservingOptWrite(box, h) { box.innerHTML = h; },
    markProgrammaticScroll() {},
    updateSuperJump() {},
    renderRun() {},
    paintTopics() {},
    canLoadOlder: () => false,
    chatSelectionActive: () => false,
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: { fonts: null },
    performance: { now: () => 0 },
    addEventListener(type, fn) { if (type === "storage") storageListeners.push(fn); },
    matchMedia: () => makeMediaQuery(false),
    duomuDeliveryReceipts: { banner: () => "" },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, encodeURIComponent, console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-main-chat-render.js"), ctx, { filename: "app-main-chat-render.js" });
  return {
    shared,
    storage,
    touchMQ,
    crew,
    crewBox,
    crewBtn,
    get crewSetCount() { return crewSetCount; },
    get crewRaw() { return crewRaw; },
    setMobile(v) { isMobile = !!v; },
    fireStorage(key) { for (const fn of storageListeners) fn({ key }); },
  };
}

test("HTML menu placement and CSS rules remove auto-hiding while reinforcing crew-strip flex layout", () => {
  const html = readWeb("index.html");
  const menu = html.match(/<div class="menu" id="duomu-menu" hidden>([\s\S]*?)<\/div>/)?.[1];
  assert.ok(menu, "#duomu-menu must exist");
  const restartIdx = menu.indexOf('data-act="router-restart"');
  const crewIdx = menu.indexOf('data-act="crew-strip"');
  const pauseIdx = menu.indexOf('data-act="pause"');
  assert.ok(restartIdx >= 0 && crewIdx > restartIdx && pauseIdx > crewIdx,
    "crew-strip toggle must sit between router-restart and pause");
  assert.match(menu, /data-act="crew-strip"[^>]*role="switch"[^>]*aria-checked="true"/);
  assert.match(menu, /data-i18n="collie\.menuCrewStrip">顶部显示派出的 Agent<\/span><span class="menu-switch"/);

  const devicesCss = readWeb("app-devices.css");
  const quotesCss = readWeb("app-chat-quotes.css");
  const responsiveCss = readWeb("app-responsive.css");
  const decisionsCss = readWeb("app-decisions-search.css");
  assert.doesNotMatch(devicesCss, /\.crew-strip\s*\{[^}]*display:\s*none/);
  assert.doesNotMatch(quotesCss, /\.crew-strip\s*\{[^}]*display:\s*none/);
  assert.doesNotMatch(responsiveCss, /\.crew-strip/);
  assert.match(responsiveCss, /#router-model\s*\{\s*display:\s*none;\s*\}/);
  assert.match(decisionsCss, /\.crew-strip\s*\{[^}]*flex:\s*none;/);
});

test("i18n dictionary provides exact bilingual labels and updates only the label span", () => {
  const storage = makeStorage();
  const labelSpan = { getAttribute: (k) => (k === "data-i18n" ? "collie.menuCrewStrip" : null), textContent: "顶部显示派出的 Agent" };
  const doc = {
    documentElement: { lang: "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    querySelectorAll: (sel) => (sel === "[data-i18n]" ? [labelSpan] : []),
    querySelector: () => null,
  };
  const ctx = {
    window: null, globalThis: null, document: doc,
    navigator: { language: "zh-CN", languages: ["zh-CN"] },
    localStorage: storage, Intl, console, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("i18n.js"), ctx, { filename: "i18n.js" });
  vm.runInContext(readWeb("i18n-chat.js"), ctx, { filename: "i18n-chat.js" });

  assert.equal(ctx.DuomuI18n.t("collie.menuCrewStrip"), "顶部显示派出的 Agent");
  ctx.DuomuI18n.setLang("en");
  assert.equal(ctx.DuomuI18n.t("collie.menuCrewStrip"), "Show spawned agents at the top");
  assert.equal(labelSpan.textContent, "Show spawned agents at the top");
  ctx.DuomuI18n.setLang("zh");
  assert.equal(labelSpan.textContent, "顶部显示派出的 Agent");
});

test("isMobileDevice classifies real devices independently of viewport width or desktop zoom", () => {
  const desktopWin = loadAppCore({ userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0.0.0", userAgentData: { mobile: false }, maxTouchPoints: 0, touch: false });
  assert.equal(desktopWin.shared.isMobileDevice(), false);

  const desktopMac = loadAppCore({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15", maxTouchPoints: 0, touch: false });
  assert.equal(desktopMac.shared.isMobileDevice(), false);

  const iPhone = loadAppCore({ userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148", touch: false });
  assert.equal(iPhone.shared.isMobileDevice(), true);

  const android = loadAppCore({ userAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36", touch: false });
  assert.equal(android.shared.isMobileDevice(), true);

  const iPadDesktopUA = loadAppCore({ userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15", maxTouchPoints: 5, touch: false });
  assert.equal(iPadDesktopUA.shared.isMobileDevice(), true);

  const clientHintsMobile = loadAppCore({ userAgent: "Mozilla/5.0 (X11; Linux x86_64)", userAgentData: { mobile: true }, touch: false });
  assert.equal(clientHintsMobile.shared.isMobileDevice(), true);

  const pureTouchFallback = loadAppCore({ userAgent: "Mozilla/5.0 (X11; Linux x86_64)", touch: true });
  assert.equal(pureTouchFallback.shared.isMobileDevice(), true);
});

test("mobile starts off, remembers opt-in and leaves the desktop default untouched", () => {
  const h = createRenderHarness({ mobile: true });
  function check(shown) {
    assert.equal(h.crewBox.hidden, !shown);
    assert.equal(h.crewBtn.getAttribute("aria-checked"), String(shown));
  }
  check(false);
  h.setMobile(false);
  h.touchMQ.fireChange(false);
  check(true);
  h.setMobile(true);
  h.touchMQ.fireChange(true);
  check(false);
  assert.equal(h.storage.getItem("duomu.crewStrip.mobile"), null);
  h.shared.toggleCrewStrip();
  check(true);
  assert.equal(h.storage.getItem("duomu.crewStrip.mobile"), "true");
  assert.equal(h.storage.getItem("duomu.crewStrip.desktop"), null);
  const reload = createRenderHarness({ mobile: true, stored: Object.fromEntries(h.storage._map) });
  assert.equal(reload.crewBox.hidden, false);
  assert.equal(reload.crewBtn.getAttribute("aria-checked"), "true");
});

test("crewStrip preference persists independently per device, prevents first-paint flash, and syncs across tabs", () => {
  // Desktop defaults to shown without writing a preference.
  const fresh = createRenderHarness({ mobile: false });
  assert.equal(fresh.crewBox.hidden, false);
  assert.equal(fresh.crewBtn.getAttribute("aria-checked"), "true");

  // Desktop toggle writes only duomu.crewStrip.desktop
  fresh.shared.toggleCrewStrip();
  assert.equal(fresh.crewBox.hidden, true);
  assert.equal(fresh.crewBtn.getAttribute("aria-checked"), "false");
  assert.equal(fresh.storage.getItem("duomu.crewStrip.desktop"), "false");
  assert.equal(fresh.storage.getItem("duomu.crewStrip.mobile"), null);

  // Mobile defaults to hidden independently of the desktop preference.
  fresh.setMobile(true);
  fresh.shared.syncCrewStripVisibility();
  assert.equal(fresh.crewBox.hidden, true);
  assert.equal(fresh.crewBtn.getAttribute("aria-checked"), "false");

  // First-paint hidden state applies immediately during module init when stored false
  const preHidden = createRenderHarness({ mobile: true, stored: { "duomu.crewStrip.mobile": "false" } });
  assert.equal(preHidden.crewBox.hidden, true);
  assert.equal(preHidden.crewBtn.getAttribute("aria-checked"), "false");

  // Cross-tab storage sync ignores the other endpoint's key and reacts to own key & clear
  preHidden.storage.setItem("duomu.crewStrip.desktop", "false");
  preHidden.fireStorage("duomu.crewStrip.desktop");
  assert.equal(preHidden.crewBox.hidden, true);

  preHidden.storage.setItem("duomu.crewStrip.mobile", "true");
  preHidden.fireStorage("duomu.crewStrip.mobile");
  assert.equal(preHidden.crewBox.hidden, false);
  assert.equal(preHidden.crewBtn.getAttribute("aria-checked"), "true");

  preHidden.storage.setItem("duomu.crewStrip.mobile", "false");
  preHidden.fireStorage("duomu.crewStrip.mobile");
  assert.equal(preHidden.crewBox.hidden, true);

  preHidden.storage.clear();
  preHidden.fireStorage(null);
  assert.equal(preHidden.crewBox.hidden, true);
  assert.equal(preHidden.crewBtn.getAttribute("aria-checked"), "false");

  // Hybrid device switching touchMQ updates visibility to match the active device class
  const hybrid = createRenderHarness({ mobile: false, stored: { "duomu.crewStrip.desktop": "true", "duomu.crewStrip.mobile": "false" } });
  assert.equal(hybrid.crewBox.hidden, false);
  hybrid.setMobile(true);
  hybrid.touchMQ.fireChange(true);
  assert.equal(hybrid.crewBox.hidden, true);
});

test("repeated SSE renders with unchanged workers perform zero #crew DOM rebuilds", () => {
  const workers = [
    { name: "w1", title: "Check 'quotes' & \"escaping\"", kind: "codex", status: "working", pane_id: "" },
    { name: "w2", title: "Live worker", kind: "claude", status: "idle", pane_id: "p:2" },
  ];
  const h = createRenderHarness({ mobile: true, workers });
  h.shared.renderSuper();
  assert.equal(h.crewSetCount, 1);
  assert.match(h.crewRaw, /<a class="chip"><span class="dot working"/, "no trailing space when pane is empty");
  assert.match(h.crewRaw, /<a class="chip tier-rest tier-gap" href="#\/p\/p%3A2">/);

  // Subsequent unchanged renders must not rewrite crew.innerHTML despite decoded quotes
  h.shared.renderSuper();
  h.shared.renderSuper();
  assert.equal(h.crewSetCount, 1, "unchanged SSE snapshots must not rebuild #crew");

  // Changing worker status updates #crew once
  workers[0].status = "blocked";
  h.shared.renderSuper();
  assert.equal(h.crewSetCount, 2);
});

test("clicking the menu toggle closes #duomu-menu and invokes toggleCrewStrip", async () => {
  const docListeners = [];
  let toggleCalls = 0;
  const menu = { id: "duomu-menu", hidden: false };
  const opener = { setAttribute(name, value) { this[name] = value; } };
  const btn = {
    dataset: { act: "crew-strip" },
    closest: (sel) => (sel === "[data-act]" ? btn : null),
  };
  const shared = {
    $: (sel) => sel === '[data-menu="duomu-menu"]' ? opener : { addEventListener() {} },
    $$: (sel) => (sel === ".menu" ? [menu] : []),
    trackOverlay() {},
    untrackOverlay() {},
    find: () => null,
    toast() {},
    toggleCrewStrip() { toggleCalls++; },
  };
  const ctx = {
    window: null, globalThis: null,
    document: { addEventListener(type, fn) { if (type === "click") docListeners.push(fn); }, querySelectorAll: () => [] },
    location: { hash: "#/collie" },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        g.next();
        g.next();
      },
    },
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-menus.js"), ctx, { filename: "app-menus.js" });

  for (const fn of docListeners) await fn({ target: btn });
  assert.equal(menu.hidden, true, "clicking toggle must close #duomu-menu");
  assert.equal(opener["aria-expanded"], "false");
  assert.equal(toggleCalls, 1, "clicking toggle must invoke toggleCrewStrip once");
});
