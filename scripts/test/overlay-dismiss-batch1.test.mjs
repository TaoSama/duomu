import { tabShellStub } from "./tab-shell-stub.mjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeEventTarget() {
  const listeners = [];
  return {
    listeners,
    addEventListener(type, fn, opts) {
      listeners.push({ type, fn, capture: typeof opts === "boolean" ? opts : !!opts?.capture });
    },
    removeEventListener(type, fn, opts) {
      const capture = typeof opts === "boolean" ? opts : !!opts?.capture;
      const idx = listeners.findIndex((l) => l.type === type && l.fn === fn && l.capture === capture);
      if (idx >= 0) listeners.splice(idx, 1);
    },
    dispatch(type, ev = {}, { captureOnly = false, bubbleOnly = false } = {}) {
      for (const l of [...listeners]) {
        if (l.type !== type) continue;
        if (captureOnly && !l.capture) continue;
        if (bubbleOnly && l.capture) continue;
        l.fn(ev);
      }
    },
  };
}

function makeElement(attrs = {}) {
  const et = makeEventTarget();
  const classSet = new Set((attrs.className || "").split(/\s+/).filter(Boolean));
  const data = { ...(attrs.dataset || {}) };
  let focused = 0;
  return {
    ...et,
    id: attrs.id || "",
    hidden: !!attrs.hidden,
    isConnected: attrs.isConnected ?? true,
    offsetParent: attrs.offsetParent ?? {},
    offsetWidth: attrs.offsetWidth ?? 140,
    offsetHeight: attrs.offsetHeight ?? 150,
    dataset: data,
    style: {},
    classList: {
      add: (...cs) => cs.forEach((c) => classSet.add(c)),
      remove: (...cs) => cs.forEach((c) => classSet.delete(c)),
      toggle: (c, on) => (on ? classSet.add(c) : classSet.delete(c)),
      contains: (c) => classSet.has(c),
    },
    attributes: new Map(),
    setAttribute(k, v) { this.attributes.set(k, String(v)); },
    getAttribute(k) { return this.attributes.get(k) ?? null; },
    removeAttribute(k) { this.attributes.delete(k); },
    focus() { focused++; },
    get focusCount() { return focused; },
    querySelector: () => null,
    querySelectorAll: () => [],
    closest: () => null,
    contains: () => false,
    getBoundingClientRect: () => ({ top: 40, bottom: 72, left: 200, right: 232, width: 32, height: 32 }),
    remove() { this.isConnected = false; },
  };
}

test("Item 9.1 / 9.2 / 9.6: Escape closes any id menu with focus return, menu item click refocuses opener first, and #app binds click for iOS", () => {
  const doc = makeEventTarget();
  const appEl = makeElement({ id: "app" });
  const menus = ["duomu-menu", "more-menu", "x-more-menu"].map((id) => makeElement({ id, hidden: true }));
  const openers = new Map(menus.map((m) => [m.id, makeElement({ dataset: { menu: m.id } })]));
  const footMenu = makeElement({ id: "foot-menu", hidden: true });
  const footMore = makeElement({ id: "foot-more", dataset: { menu: "foot-menu" } });
  const routerPicker = makeElement({ id: "router-picker" });
  const tracked = [];
  const untracked = [];

  const shared = {
    $: (sel) => {
      if (sel === "#app") return appEl;
      if (sel === "#foot-menu") return footMenu;
      if (sel === "#foot-more") return footMore;
      if (sel === "#router-picker") return routerPicker;
      if (sel === "#router-picker-form" || sel === "#router-picker-go") return makeElement();
      if (sel === "dialog[open]") return null;
      if (sel === ".menu[id]:not([hidden])") return menus.find((m) => !m.hidden) || null;
      const dm = /^\[data-menu="([^"]+)"\]$/.exec(sel);
      if (dm) return openers.get(dm[1]) || null;
      return null;
    },
    $$: (sel) => (sel === ".menu" ? menus : []),
    trackOverlay: (key, show, hide) => tracked.push({ key, show, hide }),
    untrackOverlay: (key) => untracked.push(key),
    state: {},
    sup: {},
  };

  vm.runInNewContext(readWeb("app-menus.js"), {
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        it.next();
        it.next();
      },
    },
    document: doc,
    window: { innerWidth: 1440, innerHeight: 900 },
  });

  // 9.6: #app must have a click listener so iOS Safari emits click on blank header space.
  assert.ok(appEl.listeners.some((l) => l.type === "click"), "#app should bind click listener for iOS");

  // 9.1: Each id menu opens, closes on Escape, and restores focus to its opener.
  for (const menu of menus) {
    const opener = openers.get(menu.id);
    const beforeFocus = opener.focusCount;
    doc.dispatch("click", {
      target: { closest: (sel) => (sel === "[data-menu]" ? opener : null) },
    }, { bubbleOnly: true });
    assert.equal(menu.hidden, false, `${menu.id} should open`);
    let prevented = false;
    doc.dispatch("keydown", {
      key: "Escape",
      defaultPrevented: false,
      preventDefault() { prevented = true; },
    });
    assert.equal(prevented, true, `Escape should preventDefault for ${menu.id}`);
    assert.equal(menu.hidden, true, `Escape should close ${menu.id}`);
    assert.equal(opener.focusCount, beforeFocus + 1, `Escape should focus opener of ${menu.id}`);
  }

  // 9.2: Capture-phase click on a menu item refocuses the menu opener before item handlers run.
  const duomuMenu = menus[0];
  const duomuOpener = openers.get("duomu-menu");
  const focusBefore = duomuOpener.focusCount;
  const fakeItem = {
    closest: (sel) => (sel === ".menu button, .menu a" ? fakeItem : sel === ".menu[id]" ? duomuMenu : null),
  };
  doc.dispatch("click", { target: fakeItem }, { captureOnly: true });
  assert.equal(duomuOpener.focusCount, focusBefore + 1, "capture click on menu item should focus opener");
});

test("Item 9.3: attach popover, pending list, mobile drawer, and KB detail more menu integrate with overlay tracking", () => {
  // 1) Attach popover (execute real openAttach / closeAttach from app-pane-input.js)
  {
    const paneSrc = readWeb("app-pane-input.js");
    const attachSrc = paneSrc.slice(
      paneSrc.indexOf('  // The "+" menu of a message box.'),
      paneSrc.indexOf("  // A photo from a computer's camera:"),
    );
    const doc = makeEventTarget();
    let pop = null;
    const item = makeElement();
    const tracked = [];
    const untracked = [];
    doc.body = { append(el) { pop = el; } };
    doc.createElement = () => makeElement();
    const shared = {
      $: (sel, root) => (root === pop ? item : null),
      $$: () => [],
      touchMQ: { matches: true, addEventListener() {} },
      closePick() {},
      closeCtx() {},
      trackOverlay(key, show, hide) { tracked.push({ key, show, hide }); },
      untrackOverlay(key) { untracked.push(key); },
    };
    const ctx = vm.createContext({
      shared,
      document: doc,
      window: {},
      navigator: {},
      Element: class {},
      innerWidth: 390,
      innerHeight: 844,
    });
    vm.runInContext(`${attachSrc}\nglobalThis.openAttach = openAttach;\nglobalThis.closeAttach = closeAttach;`, ctx);

    const btn = makeElement();
    ctx.openAttach(btn, { camera() {}, photos() {}, files() {} });
    assert.equal(pop.hidden, false);
    assert.equal(btn.getAttribute("aria-expanded"), "true");
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].key, pop);
    assert.equal(tracked[0].show, null);

    // Back invokes overlay hide callback -> closes popover, untracks, and refocuses "+" button
    tracked[0].hide();
    assert.equal(pop.hidden, true);
    assert.equal(btn.getAttribute("aria-expanded"), "false");
    assert.equal(btn.focusCount, 1);
    assert.deepEqual(untracked, [pop]);
  }

  // 2) Pending list: track when open, untrack when closed AND on both early returns,
  //    and Esc restores focus to [data-toggle-pending] (P2-1)
  {
    const doc = makeEventTarget();
    const wrap = makeElement({ id: "pending-wrap" });
    const bar = makeElement({ id: "pending-bar" });
    const toggleBtn = makeElement();
    bar.querySelector = (sel) => (sel === "[data-toggle-pending]" ? toggleBtn : null);
    const listEl = makeElement({ id: "pending-list", hidden: true });
    const tracked = [];
    const untracked = [];
    let linked = false;
    let pendingItems = [
      { id: "p1", summary: "First", at: "10:00", check: true },
      { id: "p2", summary: "Second", at: "10:01", check: true },
    ];
    const shared = {
      $: (sel) => ({ "#pending-wrap": wrap, "#pending-bar": bar, "#pending-list": listEl }[sel] || null),
      $$: () => [],
      sup: { get pending() { return pendingItems; }, pinned: [], inbox_pending: [], entries: [], workers: [] },
      state: { agents: [] },
      pinnedLocal: new Map(),
      view: "collie",
      superRead: { unread: 0, stage: () => "bottom" },
      readingHistory: false,
      optCompose: { isLinked: () => linked },
      KIND_LABEL: { claude: "Claude" },
      title: (a) => a.name,
      machineName: (m) => m || "",
      esc: String,
      sepTime: String,
      plainLine: String,
      superDraft: () => ({ reply: null }),
      setReply() {},
      renderSide() {},
      renderSuper() {},
      toast() {},
      trackOverlay(key, show, hide) { tracked.push({ key, show, hide }); },
      untrackOverlay(key) { untracked.push(key); },
    };
    const ctx = {
      duomuApp: {
        register(gen) {
          const it = gen(shared);
          Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value));
          it.next();
        },
      },
      duomuThreads: { group: () => ({ folded: new Set() }) },
      duomuIcons: { svg: () => "" },
      localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
      document: { ...doc, activeElement: null, documentElement: { lang: "zh", dataset: {} }, querySelector: () => null, querySelectorAll: () => [] },
      setTimeout,
      clearTimeout,
    };
    ctx.globalThis = ctx;
    ctx.window = ctx;
    vm.runInNewContext(readWeb("app-main-chat-history.js"), ctx);

    shared.pendingOpen = true;
    shared.renderPendingBar();
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].key, listEl);
    assert.equal(tracked[0].show, null);

    // Back dismisses pending list and restores focus to toggle button
    tracked[0].hide();
    assert.equal(shared.pendingOpen, false);
    assert.equal(toggleBtn.focusCount, 1);
    assert.ok(untracked.includes(listEl));

    // P2-1: Esc handler in app-main-chat-composer.js closes pending list and focuses toggle button
    const compDoc = makeEventTarget();
    compDoc.querySelector = () => null;
    const superThread = makeElement({ id: "super-thread" });
    const runThread = makeElement({ id: "run-thread" });
    const compShared = {
      ...shared,
      $: (sel) => ({
        "#super-thread": superThread,
        "#run-thread": runThread,
        "#pending-wrap": wrap,
        "#pending-bar": bar,
        "#pending-list": listEl,
        "#super-input": makeElement(),
        "#super-composer": makeElement(),
      }[sel] || null),
      $$: () => [],
      bindComposerLinkPreview() {},
      bindComposer() {},
      drawReply() {},
    };
    Object.defineProperty(compShared, "pendingOpen", {
      get: () => shared.pendingOpen,
      set: (v) => { shared.pendingOpen = v; },
    });
    vm.runInNewContext(readWeb("app-main-chat-composer.js"), {
      duomuApp: {
        register(gen) {
          const it = gen(compShared);
          it.next();
          it.next();
        },
      },
      document: compDoc,
      window: {},
    });
    shared.pendingOpen = true;
    shared.renderPendingBar();
    const beforeEscFocus = toggleBtn.focusCount;
    let escPrevented = false;
    compDoc.dispatch("keydown", {
      key: "Escape",
      defaultPrevented: false,
      preventDefault() { escPrevented = true; },
    });
    assert.equal(escPrevented, true, "Esc should preventDefault when closing pending list");
    assert.equal(shared.pendingOpen, false, "Esc should close pending list");
    assert.equal(toggleBtn.focusCount, beforeEscFocus + 1, "Esc should restore focus to [data-toggle-pending]");

    // Early return 1 (optCompose linked) must still untrackOverlay
    untracked.length = 0;
    linked = true;
    shared.renderPendingBar();
    assert.deepEqual(untracked, [listEl]);

    // Early return 2 (total === 0) must still untrackOverlay
    linked = false;
    pendingItems = [];
    untracked.length = 0;
    shared.renderPendingBar();
    assert.deepEqual(untracked, [listEl]);
  }

  // 3) Mobile session drawer (execute real openMobileDrawer / closeMobileDrawer from app-mobile-5tab.js)
  {
    const src = readWeb("app-mobile-5tab.js");
    const block = src.slice(
      src.indexOf("  function openMobileDrawer("),
      src.indexOf("  function syncMobileDrawerForRoute("),
    );
    const side = makeElement({ id: "session-sidebar" });
    const scrim = makeElement({ id: "mob-drawer-scrim", hidden: true });
    const mainEl = { inert: false };
    const opener = makeElement();
    const closeBtn = makeElement();
    const body = makeElement();
    const tracked = [];
    const untracked = [];
    const shared = {
      $: () => null,
      normHash: (h) => h,
      trackOverlay(key, show, hide) { tracked.push({ key, show, hide }); },
      untrackOverlay(key) { untracked.push(key); },
      renderSide() {},
      setInert(part, on) { part.inert = on; },
      tabShell: tabShellStub(),
    };
    const api = vm.runInNewContext(
      `(function(shared, isMobile5Tab, side, scrim, mainEl, duomuBack, drawerCloseBtn, syncDuomuHeaderButton, document, location, requestAnimationFrame) {
        let drawerOpen = false, drawerOpener = null, drawerRouteHash = "";
        ${block}
        return { openMobileDrawer, closeMobileDrawer, isOpen: () => drawerOpen };
      })`,
      {},
    )(
      shared,
      () => true,
      side,
      scrim,
      mainEl,
      opener,
      closeBtn,
      () => {},
      { body, activeElement: opener },
      { hash: "#/collie" },
      (fn) => fn(),
    );

    api.openMobileDrawer(opener);
    assert.equal(api.isOpen(), true);
    assert.equal(mainEl.inert, true);
    assert.equal(scrim.hidden, false);
    assert.equal(tracked.length, 1);
    assert.equal(tracked[0].key, side);
    assert.equal(tracked[0].show, null);

    // Back dismisses drawer, releases main.inert, untracks overlay, and restores opener focus
    tracked[0].hide();
    assert.equal(api.isOpen(), false);
    assert.equal(mainEl.inert, false);
    assert.equal(scrim.hidden, true);
    assert.equal(opener.focusCount, 1);
    assert.deepEqual(untracked, [side]);
  }

  // 4) KB detail openMore: Esc, Back, outside click, listener cleanup & focus return
  {
    const kbDoc = makeEventTarget();
    const kbTimers = [];
    const created = [];
    const kbTracked = [];
    const kbUntracked = [];
    kbDoc.body = { append(el) { el.isConnected = true; created.push(el); } };
    kbDoc.createElement = () => {
      const el = makeElement({ isConnected: false });
      const btns = new Map();
      el.querySelector = (s) => {
        if (!btns.has(s)) btns.set(s, makeElement());
        return btns.get(s);
      };
      return el;
    };
    kbDoc.querySelector = () => null;
    const kbShared = {
      trackOverlay(key, show, hide) { kbTracked.push({ key, show, hide }); },
      untrackOverlay(key) { kbUntracked.push(key); },
      kbHelpers: () => ({
        tt: (_k, d) => d,
        esc: String,
        ico: () => "",
        state: { map: {} },
      }),
    };
    const detailSrc = readWeb("app-kb-detail.js");
    const openMoreSrc = detailSrc.slice(detailSrc.indexOf("  function openMore("), detailSrc.indexOf("  function openPromote("));
    const runOpenMore = vm.runInNewContext(
      `(function(shared, h, esc, ico, confirmDelete) {\n${openMoreSrc}\nreturn openMore;\n})`,
      {
        document: kbDoc,
        innerHeight: 900,
        innerWidth: 1440,
        setTimeout: (fn) => kbTimers.push(fn),
      },
    )(kbShared, kbShared.kbHelpers, String, () => "", () => {});

    // Escape closes, cleans up listeners, untracks overlay, and focuses anchor
    const anchor1 = makeElement();
    runOpenMore(anchor1, { object_id: "o1", kind: "project" });
    kbTimers.splice(0).forEach((fn) => fn());
    assert.equal(kbTracked.length, 1);
    assert.ok(kbDoc.listeners.some((l) => l.type === "keydown"));
    assert.ok(kbDoc.listeners.some((l) => l.type === "click"));
    let prevented = false;
    kbDoc.dispatch("keydown", { key: "Escape", defaultPrevented: false, preventDefault() { prevented = true; } });
    assert.equal(prevented, true);
    assert.equal(created[0].isConnected, false);
    assert.equal(anchor1.focusCount, 1);
    assert.equal(kbUntracked.length, 1);
    assert.equal(kbDoc.listeners.length, 0, "all document listeners must be removed on close");

    // Back (via overlay hide callback) closes and focuses anchor
    const anchor2 = makeElement();
    runOpenMore(anchor2, { object_id: "o2", kind: "topic" });
    kbTimers.splice(0).forEach((fn) => fn());
    kbTracked[1].hide();
    assert.equal(created[1].isConnected, false);
    assert.equal(anchor2.focusCount, 1);
    assert.equal(kbDoc.listeners.length, 0);
  }
});

test("Item 9.5: kbNavigate pushes map onto history and uses history.back() when returning to duomuPrev", async () => {
  const src = readWeb("app-kb.js");
  const block = src.slice(src.indexOf("  function hashWantsMap("), src.indexOf("  function onKBHistory("));
  const location = { hash: "#/auto/kb" };
  let historyState = { duomuPrev: "#/more" };
  let backs = 0;
  const replaced = [];
  let opened = 0;
  const fn = vm.runInNewContext(
    `(function(shared, location, history, openKB) {\n${block}\nreturn kbNavigate;\n})`,
    {},
  )(
    { replaceHash(h) { replaced.push(h); location.hash = h; } },
    location,
    {
      get state() { return historyState; },
      back() { backs++; location.hash = historyState.duomuPrev; },
    },
    async () => { opened++; },
  );

  // Going to map sets location.hash (new history entry) instead of replaceHash
  await fn("#/auto/kb/map");
  assert.equal(location.hash, "#/auto/kb/map");
  assert.equal(replaced.length, 0);

  // Returning from map when duomuPrev matches target calls history.back()
  historyState = { duomuPrev: "#/auto/kb" };
  await fn("#/auto/kb");
  assert.equal(backs, 1);
  assert.equal(location.hash, "#/auto/kb");
  assert.equal(replaced.length, 0);

  // Navigating to another hash when not returning to duomuPrev falls back to replaceHash + openKB
  location.hash = "#/auto/kb";
  await fn("#/auto/kb/obj1");
  assert.deepEqual(replaced, ["#/auto/kb/obj1"]);
  assert.equal(opened, 1);
});
