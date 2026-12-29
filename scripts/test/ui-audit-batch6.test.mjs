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

test("batch 6 #30: unfolded foldable long-press anchors beside the held row without backdrop, while phone stays centered", () => {
  const src = readWeb("app-session-dialogs-menu.js");
  assert.match(src, /const center = \(0, shared\.narrow\)\(\);/, "center must depend only on narrow(), not touchMQ");
  assert.match(src, /const held = returnSel && shared\.touchMQ\.matches \? document\.querySelector\(returnSel\)\?\.getBoundingClientRect\(\) : null;/);
  assert.match(src, /if \(held && \(held\.width \|\| held\.height\)\) \{ px = held\.right - 4; py = held\.top; \}/);
  assert.match(src, /document\.addEventListener\("pointerdown", \(e\) => \{ if \(!ctxPop\.hidden && ctxBack\.hidden && !ctxPop\.contains\(e\.target\)\) closeCtx\(false\); \}\);/);
});

test("batch 6 #31: phone landscape stats chart caps box width at 480px without affecting portrait", () => {
  const css = readWeb("stats.css");
  assert.match(css, /@media \(max-height: 500px\) and \(pointer: coarse\) \{\s*\.tu-chart-box \{\s*max-width: 480px;\s*\}\s*\}/);
});

test("batch 6 #32: all three more menus use existing icons, keep i18n off buttons, preserve icons on dynamic labels, and keep danger items last", () => {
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

  // app-menus.js replaces [data-menu-icon] using shared.ico.
  const replaced = [];
  const placeholder = { dataset: { menuIcon: "terminal" }, set outerHTML(v) { replaced.push(v); } };
  const menusCtx = {
    window: null, globalThis: null,
    document: { addEventListener() {}, querySelectorAll: (sel) => (sel === "[data-menu-icon]" ? [placeholder] : []) },
    duomuApp: {
      register(fn) {
        const g = fn({
          $: () => ({ addEventListener() {} }),
          $$: () => [],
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

test("batch 6 #34: workbench overview and empty-state Add Module buttons use wb-add instead of primary", () => {
  const js = readWeb("workbench-collage.js");
  assert.doesNotMatch(js, /class="btn(?:\s+small)?\s+primary"[^>]*data-wb-add-module/);
  const matches = [...js.matchAll(/class="btn(?:\s+small)?\s+wb-add"\s+data-wb-add-module/g)];
  assert.equal(matches.length, 2, "both Add Module buttons in workbench-collage.js must use wb-add");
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
