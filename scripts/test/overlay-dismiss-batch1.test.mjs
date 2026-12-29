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
  // 1) Attach popover
  const paneInput = readWeb("app-pane-input.js");
  const openAttachSrc = paneInput.slice(paneInput.indexOf("function openAttach("), paneInput.indexOf("function closeAttach("));
  const closeAttachSrc = paneInput.slice(paneInput.indexOf("function closeAttach("), paneInput.indexOf("attachPop.addEventListener"));
  assert.match(openAttachSrc, /shared\.trackOverlay\(attachPop,\s*null,\s*\(\)\s*=>\s*closeAttach\(true\)\)/);
  assert.match(closeAttachSrc, /shared\.untrackOverlay\(attachPop\)/);

  // 2) Pending list: track when open, untrack when closed AND on both early returns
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
    document: { ...doc, activeElement: null, documentElement: { lang: "zh", dataset: {} }, querySelectorAll: () => [] },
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

  // 3) Mobile session drawer
  const mobile5tab = readWeb("app-mobile-5tab.js");
  const openDrawerSrc = mobile5tab.slice(mobile5tab.indexOf("function openMobileDrawer("), mobile5tab.indexOf("function closeMobileDrawer("));
  const closeDrawerSrc = mobile5tab.slice(mobile5tab.indexOf("function closeMobileDrawer("), mobile5tab.indexOf("function syncMobileDrawerForRoute("));
  assert.match(openDrawerSrc, /shared\.trackOverlay\(side,\s*null,\s*\(\)\s*=>\s*closeMobileDrawer\(\)\)/);
  assert.match(closeDrawerSrc, /shared\.untrackOverlay\(side\)/);

  // 4) KB detail openMore: Esc, Back, outside click, listener cleanup & focus return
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

test("Item 17: scope-sheet footer sticks to the bottom with opaque background and preserves button sizing", () => {
  const css = readWeb("app-project-scope.css");
  const rule = css.match(/dialog\.scope-sheet\s+\.scopes-form-foot\s*\{([^}]*)\}/);
  assert.ok(rule, "dialog.scope-sheet .scopes-form-foot sticky rule must exist");
  assert.match(rule[1], /position:\s*sticky/);
  assert.match(rule[1], /bottom:\s*-16px/);
  assert.match(rule[1], /margin:\s*0\s+-16px\s+-16px/);
  assert.match(rule[1], /background:\s*var\(--bg\)/);
  assert.doesNotMatch(rule[1], /min-height:\s*44px|height:\s*44px/);
  // Mobile safe area support inside mobile media query
  assert.match(css, /padding-bottom:\s*max\(12px,\s*env\(safe-area-inset-bottom\)\)/);
});
