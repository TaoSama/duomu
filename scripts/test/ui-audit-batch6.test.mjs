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
    querySelectorAll: () => [],
    querySelector: () => null,
    contains: () => false,
    closest: () => null,
    focus() { focused++; },
    get focusCount() { return focused; },
    get listeners() { return listeners; },
  };
}

test("batch 6 #30: unfolded foldable long-press anchors beside held row with clear backdrop, blocks click-through, while phone stays centered with scrim", () => {
  const created = [];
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
    createElement(tag) {
      const el = makeFakeElement(tag);
      created.push(el);
      return el;
    },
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
  assert.equal(docListeners.some((l) => l.type === "pointerdown" || l.type === "mousedown"), false,
    "ctxPop must dismiss via ctxBack click, not document pointerdown/mousedown (which leaks click-through)");

  // 1) Unfolded foldable (884x1104, touch, !narrow): long-press opens beside held row with transparent backdrop.
  let touchEndPrevented = false;
  const target = makeFakeElement("span");
  target.closest = (sel) => (sel === ".item[data-row]" ? rowEl : null);
  sideBox.dispatch("pointerdown", { pointerType: "touch", clientX: 80, clientY: 160, target });
  assert.ok(scheduledHold, "touch pointerdown must schedule long-press hold timer");
  scheduledHold();

  assert.equal(ctxPop.hidden, false, "ctxPop opens after hold");
  assert.equal(ctxPop.classList.contains("center"), false, "unfolded foldable must not center ctxPop");
  assert.equal(ctxBack.hidden, false, "unfolded foldable must keep ctxBack mounted to block click-through");
  assert.equal(ctxBack.classList.contains("clear"), true, "unfolded foldable ctxBack must be transparent (.clear)");
  assert.equal(ctxPop.style.left, "266px", "unfolded ctxPop anchors at held.right - 4");
  assert.equal(ctxPop.style.top, "140px", "unfolded ctxPop anchors at held.top");

  // Lifting finger after hold cancels synthetic click and keeps menu open.
  target.dispatch("touchend", { preventDefault() { touchEndPrevented = true; } });
  assert.equal(touchEndPrevented, true, "touchend after hold must preventDefault to keep menu open");
  assert.equal(ctxPop.hidden, false, "ctxPop stays open after finger lift");

  // Tapping outside hits ctxBack, stops event propagation, closes menu, and clears .clear class.
  let prevented = false;
  let stopped = false;
  ctxBack.dispatch("click", {
    preventDefault() { prevented = true; },
    stopPropagation() { stopped = true; },
  });
  assert.equal(prevented, true, "ctxBack click must preventDefault");
  assert.equal(stopped, true, "ctxBack click must stopPropagation");
  assert.equal(ctxPop.hidden, true, "ctxPop closes on ctxBack click");
  assert.equal(ctxBack.hidden, true, "ctxBack hides on close");
  assert.equal(ctxBack.classList.contains("clear"), false, "ctxBack clears .clear on close");
  assert.equal(rowEl.focusCount, 1, "closing ctx via backdrop restores focus to held row");

  // 2) Phone (narrow): stays centered over dimmed scrim (not .clear).
  isNarrow = true;
  sideBox.dispatch("pointerdown", { pointerType: "touch", clientX: 80, clientY: 160, target });
  scheduledHold();
  assert.equal(ctxPop.classList.contains("center"), true, "phone keeps centered ctxPop");
  assert.equal(ctxBack.hidden, false, "phone keeps scrim backdrop");
  assert.equal(ctxBack.classList.contains("clear"), false, "phone scrim must not be transparent");

  // 3) CSS defines .pick-back.clear as transparent without fade animation.
  const pickersCss = readWeb("app-pickers.css");
  assert.match(pickersCss, /\.pick-back\.clear \{ background: transparent; animation: none; \}/);
});

test("batch 6 #31: phone landscape stats chart caps box width at 480px without affecting portrait", () => {
  const css = readWeb("stats.css");
  assert.match(css, /@media \(max-height: 500px\) and \(pointer: coarse\) \{\s*\.tu-chart-box \{\s*max-width: 480px;\s*\}\s*\}/);
});

test("batch 6 #32: all three more menus use existing icons, keep i18n off buttons, swap pause/play icon, use shared.$$, and prevent outside click-through", () => {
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

  // app-menus.js uses shared.$$("[data-menu-icon]") (never document.querySelectorAll, staying compatible with overlay-dismiss tests)
  // AND blocks outside click-through via capture-phase click listener.
  const replaced = [];
  const placeholder = { dataset: { menuIcon: "terminal" }, set outerHTML(v) { replaced.push(v); } };
  const openMenu = { id: "duomu-menu", hidden: false };
  const opener = { setAttribute() {} };
  const docClicks = [];
  const menusCtx = {
    window: null, globalThis: null,
    document: {
      addEventListener(type, fn, opts) {
        if (type === "click") docClicks.push({ fn, capture: typeof opts === "boolean" ? opts : !!opts?.capture });
      },
    },
    duomuApp: {
      register(fn) {
        const g = fn({
          $: (sel) => (sel === '[data-menu="duomu-menu"]' ? opener : { addEventListener() {} }),
          $$: (sel) => (sel === "[data-menu-icon]" ? [placeholder] : sel === ".menu" ? [openMenu] : []),
          ico: (name) => icons.svg(name),
          trackOverlay() {},
          untrackOverlay() {},
        });
        g.next();
        g.next();
      },
    },
    console,
  };
  menusCtx.window = menusCtx;
  menusCtx.globalThis = menusCtx;
  vm.createContext(menusCtx);
  vm.runInContext(readWeb("app-menus.js"), menusCtx, { filename: "app-menus.js" });
  assert.equal(replaced.length, 1);
  assert.match(replaced[0], /^<svg class="ico" viewBox="0 0 24 24"/);

  const captureListeners = docClicks.filter((l) => l.capture);
  assert.ok(captureListeners.length > 0, "app-menus.js must register a capture-phase click listener to block click-through");
  let outsidePrevented = false;
  let outsideStopped = false;
  for (const l of captureListeners) {
    l.fn({
      target: { closest: () => null },
      preventDefault() { outsidePrevented = true; },
      stopPropagation() { outsideStopped = true; },
    });
  }
  assert.equal(openMenu.hidden, true, "outside click closes open menu");
  assert.equal(outsidePrevented, true, "outside click prevents default action underneath");
  assert.equal(outsideStopped, true, "outside click stops propagation to controls underneath");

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
    "mobile 44px rule must stay scoped to .wb-manage .wb-add.btn, not global .wb-add.btn");
  assert.match(css, /\.wb-manage \.wb-add\.btn \{ min-width: 44px; min-height: 44px; \}/);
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
