import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const readWeb = (file) => fs.readFileSync(path.join(WEB_DIR, file), "utf8");

function loadIcons() {
  const ctx = { window: null, globalThis: null };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("icons.js"), ctx, { filename: "icons.js" });
  return ctx.window.duomuIcons;
}

function makeFakeElement(tag = "div") {
  const listeners = [];
  const classes = new Set();
  const attrs = new Map();
  let focused = 0;
  return {
    tagName: tag.toUpperCase(),
    id: "",
    className: "",
    hidden: false,
    isConnected: true,
    innerHTML: "",
    textContent: "",
    offsetWidth: 200,
    offsetHeight: 220,
    style: { cssText: "" },
    dataset: {},
    classList: {
      add: (...cs) => cs.forEach((c) => classes.add(c)),
      remove: (...cs) => cs.forEach((c) => classes.delete(c)),
      toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
      contains: (c) => classes.has(c),
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    addEventListener(type, fn, opts) { listeners.push({ type, fn, capture: typeof opts === "boolean" ? opts : !!opts?.capture }); },
    dispatch(type, ev = {}) {
      for (const l of [...listeners]) {
        if (l.type === type) l.fn(ev);
      }
    },
    dispatchEvent(ev) {
      this.dispatch(ev.type, ev);
      return true;
    },
    remove() { this.isConnected = false; },
    querySelectorAll: () => [],
    querySelector: () => null,
    contains: () => false,
    closest: () => null,
    focus() { focused++; },
    get focusCount() { return focused; },
    get listeners() { return listeners; },
  };
}

test("batch 6 #30: unfolded foldable anchors beside held row without scrim (preserving desktop mousedown/wheel), while phone stays centered with scrim", () => {
  const appended = [];
  const docListeners = [];
  const sideBox = makeFakeElement("div");
  const askDlg = makeFakeElement("dialog");
  const askInput = makeFakeElement("input");
  const rowRect = { left: 10, right: 270, top: 140, bottom: 184, width: 260, height: 44 };
  const rowEl = Object.assign(makeFakeElement("a"), {
    dataset: { row: "p1" },
    getBoundingClientRect: () => rowRect,
  });
  let isNarrow = false;
  let isTouch = true;
  let scheduledHold = null;

  const doc = {
    body: { append(...els) { appended.push(...els); } },
    activeElement: null,
    createElement(tag) { return makeFakeElement(tag); },
    querySelector(sel) {
      if (sel.includes('data-row="p1"')) return rowEl;
      return null;
    },
    addEventListener(type, fn, opts) { docListeners.push({ type, fn, capture: typeof opts === "boolean" ? opts : !!opts?.capture }); },
  };

  const row = { id: "p1", name: "demo-session", src: "pane", kind: "codex", session: "s1", key: "k1" };
  const shared = {
    $: (sel) => ({ "#ask": askDlg, "#ask-input": askInput, "#side-groups": sideBox }[sel] || makeFakeElement()),
    $$: () => [],
    narrow: () => isNarrow,
    touchMQ: { get matches() { return isTouch; } },
    ICON_PIN: "<svg></svg>",
    ico: () => "<svg></svg>",
    esc: (s) => String(s ?? ""),
    offlineReadOnly: () => false,
    closePick() {},
    closeAttach() {},
    closeProjMore() {},
    isDuomuArchived: () => false,
    isArchivedHistory: () => false,
    trackOverlay() {},
    untrackOverlay() {},
    sideByRow: new Map([["p1", row]]),
    view: "collie",
    renderSessions() {},
  };

  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    innerWidth: 884,
    innerHeight: 1104,
    addEventListener() {},
    requestAnimationFrame: (fn) => fn(),
    setTimeout: (fn) => { scheduledHold = fn; return 1; },
    clearTimeout() { scheduledHold = null; },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        it.next();
        it.next();
      },
    },
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-session-dialogs-menu.js"), ctx, { filename: "app-session-dialogs-menu.js" });

  const [ctxBack, ctxPop] = appended;
  assert.equal(ctxBack.id, "ctx-back");
  assert.equal(ctxPop.id, "ctx-pop");
  assert.equal(docListeners.some((l) => l.type === "mousedown"), true,
    "desktop mousedown dismissal must stay intact (same as main)");

  // 1) Unfolded foldable (884x1104, touch, !narrow): long-press opens beside held row without blocking scrim.
  let touchEndPrevented = false;
  const target = makeFakeElement("span");
  target.closest = (sel) => (sel === ".item[data-row]" ? rowEl : null);
  sideBox.dispatch("pointerdown", { pointerType: "touch", clientX: 80, clientY: 160, target });
  assert.ok(scheduledHold, "touch pointerdown must schedule long-press hold timer");
  scheduledHold();

  assert.equal(ctxPop.hidden, false, "ctxPop opens after hold");
  assert.equal(ctxPop.classList.contains("center"), false, "unfolded foldable must not center ctxPop");
  assert.equal(ctxBack.hidden, true, "unfolded foldable must not dim or block scrolling with ctxBack");
  assert.equal(ctxPop.style.left, "266px", "unfolded ctxPop anchors at held.right - 4");
  assert.equal(ctxPop.style.top, "140px", "unfolded ctxPop anchors at held.top");

  // Lifting finger after hold cancels synthetic click and keeps menu open.
  target.dispatch("touchend", { preventDefault() { touchEndPrevented = true; } });
  assert.equal(touchEndPrevented, true, "touchend after hold must preventDefault to keep menu open");
  assert.equal(ctxPop.hidden, false, "ctxPop stays open after finger lift");

  // Desktop mousedown outside closes ctxPop (matching main).
  for (const l of docListeners) {
    if (l.type === "mousedown") l.fn({ target: makeFakeElement("button") });
  }
  assert.equal(ctxPop.hidden, true, "desktop mousedown outside closes ctxPop");

  // 2) Phone (narrow): stays centered over dimmed scrim.
  isNarrow = true;
  sideBox.dispatch("pointerdown", { pointerType: "touch", clientX: 80, clientY: 160, target });
  scheduledHold();
  assert.equal(ctxPop.classList.contains("center"), true, "phone keeps centered ctxPop");
  assert.equal(ctxBack.hidden, false, "phone keeps scrim backdrop");
  ctxBack.dispatch("click", {});
  assert.equal(ctxPop.hidden, true, "phone scrim click closes ctxPop");
  assert.equal(rowEl.focusCount, 1, "phone scrim click restores focus to held row");
});

test("batch 6 #31: phone landscape stats chart caps box width at 480px without affecting portrait", () => {
  const css = readWeb("stats.css");
  assert.match(css, /@media \(max-height: 500px\) and \(pointer: coarse\) \{\s*\.tu-chart-box \{\s*max-width: 480px;\s*\}\s*\}/);
});

test("batch 6 #32 & R2 unified touch guard: menu icons, shared.$$, pause/play swap, and window-capture touch-only dismissal across all popup menus", () => {
  const icons = loadIcons();
  const indexHtml = readWeb("index.html");
  const viewsJs = readWeb("shell-views.js");

  const duomuMenu = indexHtml.match(/<div class="menu" id="duomu-menu" hidden>([\s\S]*?)<\/div>/)?.[1];
  const moreMenu = viewsJs.match(/<div class="menu" id="more-menu" hidden>([\s\S]*?)<\/div>/)?.[1];
  const xMoreMenu = viewsJs.match(/<div class="menu" id="x-more-menu" hidden>([\s\S]*?)<\/div>/)?.[1];
  assert.ok(duomuMenu && moreMenu && xMoreMenu, "all three menus must exist");

  for (const [name, markup] of [["#duomu-menu", duomuMenu], ["#more-menu", moreMenu], ["#x-more-menu", xMoreMenu]]) {
    const buttons = [...markup.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)];
    assert.ok(buttons.length > 0, `${name} must have buttons`);
    for (const [, attrs, inner] of buttons) {
      assert.doesNotMatch(attrs, /\bdata-i18n=/, `${name} button must not put data-i18n on <button> directly`);
      const iconMatch = inner.match(/data-menu-icon="([^"]+)"/) || inner.match(/data-feedback-icon/);
      assert.ok(iconMatch, `${name} button must carry an icon slot: ${inner}`);
      if (iconMatch[1]) {
        assert.ok(icons.svg(iconMatch[1]).includes("<svg"), `${name} icon "${iconMatch[1]}" must exist in icons.js`);
      }
    }
  }
  assert.ok(icons.svg("play").includes("<svg"), "play icon must exist in icons.js for resume delivery");

  // Danger items in #more-menu must stay after <hr> and close workspace must be last.
  const hrIdx = moreMenu.indexOf("<hr>");
  const closeIdx = moreMenu.indexOf('data-act="close"');
  const stopIdx = moreMenu.indexOf('data-act="stop-worker"');
  assert.ok(hrIdx > 0 && stopIdx > hrIdx && closeIdx > stopIdx, "#more-menu danger items must sit after <hr> with close last");

  // Delegated tasks button inserts before <hr> with list-checks icon and inner data-i18n span.
  const delegSrc = readWeb("app-delegated-tasks.js");
  assert.ok(icons.svg("list-checks").includes("<svg"), "list-checks must exist in icons.js");
  assert.match(delegSrc, /icon\("list-checks"\)\}<span data-i18n="delegated\.title">/);
  assert.match(delegSrc, /const rule = \$\(parent\)\.querySelector\("hr"\);\s*if \(rule\) rule\.before\(button\); else \$\(parent\)\.append\(button\);/);

  // i18n.js updates [data-menu-label] on router-restart without clobbering the icon SVG.
  const labelSpan = { textContent: "强制重启 Duomu" };
  const svgStub = { tagName: "SVG" };
  const restartBtn = {
    children: [svgStub, labelSpan],
    textContent: "should-not-overwrite-button",
    querySelector: (sel) => (sel === "[data-menu-label]" ? labelSpan : null),
  };
  const doc = {
    documentElement: { lang: "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    querySelectorAll: () => [],
    querySelector: (sel) => (sel === '#duomu-menu [data-act="router-restart"]' ? restartBtn : null),
  };
  const i18nCtx = {
    window: null, globalThis: null, document: doc,
    navigator: { language: "zh-CN", languages: ["zh-CN"] },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    Intl, console, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise,
  };
  i18nCtx.window = i18nCtx;
  i18nCtx.globalThis = i18nCtx;
  vm.createContext(i18nCtx);
  vm.runInContext(readWeb("i18n.js"), i18nCtx, { filename: "i18n.js" });
  vm.runInContext(readWeb("i18n-chat.js"), i18nCtx, { filename: "i18n-chat.js" });
  i18nCtx.DuomuI18n.setLang("en");
  assert.equal(labelSpan.textContent, "Force restart Duomu");
  assert.equal(restartBtn.textContent, "should-not-overwrite-button", "button textContent itself must not be overwritten");
  assert.equal(restartBtn.children[0], svgStub, "icon node must remain intact");

  // app-menus.js: shared.$$("[data-menu-icon]") + unified window-capture touch guard.
  const replaced = [];
  const placeholder = { dataset: { menuIcon: "terminal" }, set outerHTML(v) { replaced.push(v); } };
  const openMenu = Object.assign(makeFakeElement("div"), { id: "duomu-menu", hidden: false });
  const kbMenu = makeFakeElement("div");
  kbMenu.classList.add("menu", "kb-more-menu");
  kbMenu.hidden = true;
  let kbEscapes = 0;
  kbMenu.addEventListener("keydown", (ev) => { if (ev.key === "Escape") { kbEscapes++; kbMenu.remove(); } });
  let bmClosed = 0;
  const bmMenu = makeFakeElement("div");
  bmMenu.hidden = true;
  bmMenu._touchClose = () => { bmClosed++; bmMenu.hidden = true; };
  bmMenu._closeOnScroll = true;
  const ctxPop = Object.assign(makeFakeElement("div"), { id: "ctx-pop", hidden: true });
  let ctxClosed = 0;

  const opener = { setAttribute() {} };
  const winListeners = [];
  const win = {
    addEventListener(type, fn, opts) {
      winListeners.push({ type, fn, capture: typeof opts === "boolean" ? opts : !!opts?.capture });
    },
    dispatch(type, ev) {
      for (const l of winListeners) if (l.type === type) l.fn(ev);
    },
  };
  const menusCtx = {
    window: win, globalThis: null,
    KeyboardEvent: class KeyboardEvent { constructor(type, init) { this.type = type; Object.assign(this, init); } },
    document: { addEventListener() {} },
    duomuApp: {
      register(fn) {
        const g = fn({
          $: (sel) => (sel === '[data-menu="duomu-menu"]' ? opener : sel === "#ctx-pop" ? ctxPop : { addEventListener() {} }),
          $$: (sel) => (sel === "[data-menu-icon]" ? [placeholder] : sel === ".menu" ? [openMenu, kbMenu, bmMenu] : []),
          ico: (name) => icons.svg(name),
          closeCtx() { ctxClosed++; ctxPop.hidden = true; },
          closeProjMore() {},
          trackOverlay() {},
          untrackOverlay() {},
        });
        g.next();
        g.next();
      },
    },
    console,
  };
  menusCtx.globalThis = menusCtx;
  vm.createContext(menusCtx);
  vm.runInContext(readWeb("app-menus.js"), menusCtx, { filename: "app-menus.js" });
  assert.equal(replaced.length, 1);
  assert.match(replaced[0], /^<svg class="ico" viewBox="0 0 24 24"/);

  const outsideTarget = makeFakeElement("button");
  const mkEv = (extra = {}) => {
    const state = { prevented: false, stopped: false };
    return {
      ...extra,
      target: outsideTarget,
      preventDefault() { state.prevented = true; },
      stopPropagation() { state.stopped = true; },
      state,
    };
  };

  // 1) Mouse click outside is NEVER blocked (desktop parity with main).
  const mouseDown = mkEv({ pointerType: "mouse", pointerId: 1, clientX: 50, clientY: 50 });
  const mouseUp = mkEv({ pointerType: "mouse", pointerId: 1, clientX: 50, clientY: 50 });
  const mouseClick = mkEv({ detail: 1 });
  win.dispatch("pointerdown", mouseDown);
  win.dispatch("pointerup", mouseUp);
  win.dispatch("click", mouseClick);
  assert.equal(mouseDown.state.stopped, false, "mouse pointerdown must not be blocked");
  assert.equal(mouseClick.state.prevented, false, "mouse click must not be blocked");
  assert.equal(openMenu.hidden, false, "desktop dismissal stays on existing bubble/mousedown listeners");

  // 2) Touch tap outside blocks pointerdown (no Send on pointerup), closes menu on pointerup, and swallows synthetic click.
  const td = mkEv({ pointerType: "touch", pointerId: 2, clientX: 60, clientY: 60 });
  const tu = mkEv({ pointerType: "touch", pointerId: 2, clientX: 60, clientY: 60 });
  const tc = mkEv({ detail: 1 });
  win.dispatch("pointerdown", td);
  assert.equal(td.state.stopped, true, "touch pointerdown outside menu must stopPropagation (blocks mobile send-tap)");
  assert.equal(td.state.prevented, false, "touch pointerdown must NOT preventDefault (keeps native scroll working)");
  win.dispatch("pointerup", tu);
  assert.equal(tu.state.stopped, true, "touch pointerup must stopPropagation");
  assert.equal(tu.state.prevented, true, "touch pointerup must preventDefault");
  assert.equal(openMenu.hidden, true, "touch tap outside closes #duomu-menu");
  win.dispatch("click", tc);
  assert.equal(tc.state.prevented, true, "synthetic touch click must be swallowed");
  assert.equal(tc.state.stopped, true, "synthetic touch click must stopPropagation");

  // 3) Keyboard click (detail === 0) is NEVER swallowed even right after a touch tap.
  openMenu.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 3, clientX: 60, clientY: 60 }));
  win.dispatch("pointerup", mkEv({ pointerType: "touch", pointerId: 3, clientX: 60, clientY: 60 }));
  const kbClick = mkEv({ detail: 0 });
  win.dispatch("click", kbClick);
  assert.equal(kbClick.state.prevented, false, "keyboard Enter (detail === 0) must not be swallowed");

  // 4) KB .kb-more-menu closes via Escape dispatch on touch tap outside.
  kbMenu.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 4, clientX: 80, clientY: 80 }));
  win.dispatch("pointerup", mkEv({ pointerType: "touch", pointerId: 4, clientX: 80, clientY: 80 }));
  assert.equal(kbEscapes, 1, "kb-more-menu must close via Escape hook (compatible with main and batch 1)");
  assert.equal(kbMenu.isConnected, false, "kb-more-menu removed from DOM");

  // 5) Bookmark popover closes on touch swipe (> 10px) without blocking scroll.
  bmMenu.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 5, clientX: 80, clientY: 100 }));
  win.dispatch("pointermove", mkEv({ pointerType: "touch", pointerId: 5, clientX: 80, clientY: 130 }));
  assert.equal(bmClosed, 1, "bookmark popover must close when finger swipes to scroll");
  const swipeUp = mkEv({ pointerType: "touch", pointerId: 5, clientX: 80, clientY: 130 });
  win.dispatch("pointerup", swipeUp);
  assert.equal(swipeUp.state.prevented, false, "swipe pointerup must not arm click swallowing");

  // 6) Non-center #ctx-pop (unfolded foldable) closes via shared.closeCtx on touch tap outside.
  ctxPop.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 6, clientX: 300, clientY: 300 }));
  win.dispatch("pointerup", mkEv({ pointerType: "touch", pointerId: 6, clientX: 300, clientY: 300 }));
  assert.equal(ctxClosed, 1, "unfolded #ctx-pop closes via shared.closeCtx");

  // 7) P2-2: 12px drift (> TOUCH_DISMISS_SLOP=10) still swallows a browser-synthesized click and closes menu,
  //    while a subsequent fresh pointerdown clears swallowTouchClick (so real scrolls never eat the next tap).
  openMenu.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 7, clientX: 60, clientY: 60 }));
  win.dispatch("pointermove", mkEv({ pointerType: "touch", pointerId: 7, clientX: 60, clientY: 72 }));
  const driftUp = mkEv({ pointerType: "touch", pointerId: 7, clientX: 60, clientY: 72 });
  win.dispatch("pointerup", driftUp);
  assert.equal(driftUp.state.prevented, false, "drifted pointerup does not preventDefault");
  const driftClick = mkEv({ detail: 1 });
  win.dispatch("click", driftClick);
  assert.equal(driftClick.state.prevented, true, "browser-synthesized click after 12px drift must be swallowed");
  assert.equal(driftClick.state.stopped, true, "browser-synthesized click after 12px drift must stopPropagation");
  assert.equal(openMenu.hidden, true, "swallowing drifted synthetic click also closes the menu");
  // After a real scroll (no click synthesized), the next tap starts with pointerdown and works normally.
  openMenu.hidden = false;
  win.dispatch("pointerdown", mkEv({ pointerType: "touch", pointerId: 8, clientX: 60, clientY: 60 }));
  win.dispatch("pointermove", mkEv({ pointerType: "touch", pointerId: 8, clientX: 60, clientY: 120 }));
  win.dispatch("pointerup", mkEv({ pointerType: "touch", pointerId: 8, clientX: 60, clientY: 120 }));
  openMenu.hidden = true;
  win.dispatch("pointerdown", mkEv({ pointerType: "mouse", pointerId: 9, clientX: 60, clientY: 60 }));
  const nextClick = mkEv({ detail: 1 });
  win.dispatch("click", nextClick);
  assert.equal(nextClick.state.prevented, false, "next pointerdown clears swallowTouchClick so subsequent taps work");

  // syncPauseMenuLabel swaps pause <-> play icon alongside text.
  const chatRenderSrc = readWeb("app-main-chat-render.js");
  assert.match(chatRenderSrc, /const iconName = paused \? "play" : "pause";/);

  // CSS rules align 16px icons, 10px gap, danger color inheritance, and feedback-menu parity.
  const layoutCss = readWeb("app-layout.css");
  const fbCss = readWeb("app-feedback.css");
  assert.match(layoutCss, /\.menu > button:not\(\[hidden\]\):has\(> \.ico\) \{ display: flex; align-items: center; gap: 10px; \}/);
  assert.match(layoutCss, /\.menu > button > \.ico \{ flex: none; width: 16px; height: 16px; color: var\(--t-icon\); \}/);
  assert.match(layoutCss, /\.menu > button\.danger > \.ico \{ color: inherit; \}/);
  assert.match(fbCss, /#feedback-menu \{ display: flex; align-items: center; gap: 10px; \}/);
  assert.match(fbCss, /#feedback-menu svg \{ width: 16px; height: 16px; color: var\(--t-icon\); \}/);
});

test("batch 6 #33: connect pair-card hints drop extra 16px padding while non-pair cards keep it", () => {
  const css = readWeb("app-responsive.css");
  assert.match(css, /\.card:not\(\.pair-card\) > \.pair-hint \{ padding: 12px 16px 4px; \}/);
  assert.match(css, /\.card:not\(\.pair-card\) > \.pair-hint\.muted \{ padding: 0 16px 12px; \}/);
  assert.match(css, /\.card > \.pair-hint\.muted \{ color: var\(--t-desc\); font-size: var\(--fs-small\); \}/);
});

test("batch 6 #34: workbench overview and empty-state Add Module buttons use wb-add without enlarging mobile empty-state button to 44px", () => {
  const js = readWeb("workbench-collage.js");
  const css = readWeb("workbench.css");
  assert.doesNotMatch(js, /class="btn(?:\s+small)?\s+primary"[^>]*data-wb-add-module/);
  const matches = [...js.matchAll(/class="btn(?:\s+small)?\s+wb-add"\s+data-wb-add-module/g)];
  assert.equal(matches.length, 2, "both Add Module buttons in workbench-collage.js must use wb-add");
  assert.doesNotMatch(css, /,\s*\.wb-add\.btn\s*\{\s*min-width:\s*44px;\s*min-height:\s*44px;\s*\}/,
    "mobile 44px rule must never enlarge .wb-add.btn visible height to 44px");
  assert.doesNotMatch(css, /\.wb-manage \.wb-add\.btn\s*\{[^}]*min-height:\s*44px/,
    "mobile workbench Add Module buttons stay compact 32px with transparent ::after hit area");
});

test("batch 6 #35: desktop settings header keeps min-height 68px across tab switches", () => {
  const css = readWeb("app-layout.css");
  assert.match(css, /@media \(min-width: 761px\) \{\s*#v-settings > \.d-head \{\s*min-height: 68px;\s*\}\s*\}/);
});

test("batch 6 #37 & #39: memory note tag does not stretch on mobile and search bar uses 14px bottom margin", () => {
  const css = readWeb("app-memory.css");
  assert.match(css, /\.mem-search-bar \{ display: flex; align-items: center; gap: 10px; margin: 14px 0; \}/);
  assert.match(css, /\.mem-fold > summary > \.mem-note-tag \{ justify-self: start; \}/);
});

test("batch 6 #38: switches unify to 38x22 via shared --switch-w/--switch-h fallback tokens", () => {
  const layoutCss = readWeb("app-layout.css");
  const respCss = readWeb("app-responsive.css");
  const setCss = readWeb("app-settings.css");
  const inboxCss = readWeb("app-inbox-list.css");

  assert.match(layoutCss, /\.menu-switch \{[^}]*width: var\(--switch-w, 38px\); height: var\(--switch-h, 22px\); margin-block: -2px;/);
  assert.match(respCss, /\.switch \{[^}]*width: var\(--switch-w, 38px\); height: var\(--switch-h, 22px\);/);
  assert.doesNotMatch(setCss, /\.switch\.tm-switch\s*\{[^}]*width:\s*34px/);
  assert.doesNotMatch(inboxCss, /\.conv-ai-pill \.switch\s*\{[^}]*scale\(\.86\)/);
});
