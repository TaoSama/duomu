import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

test("workbench-shell renders platform-appropriate search shortcut hint (⌘K on Mac, Ctrl K elsewhere)", () => {
  for (const [platform, expected] of [["MacIntel", "⌘K"], ["Linux x86_64", "Ctrl K"], ["Win32", "Ctrl K"]]) {
    const ctx = {
      window: null,
      globalThis: null,
      navigator: { platform },
      duomuWorkbenchShell: null,
    };
    ctx.window = ctx;
    ctx.globalThis = ctx;
    vm.createContext(ctx);
    vm.runInContext(readWeb("workbench-shell.js"), ctx, { filename: "workbench-shell.js" });
    const els = new Map();
    const mk = () => ({
      innerHTML: "", textContent: "", hidden: false, open: false,
      dataset: {},
      classList: { toggle() {}, add() {}, remove() {} },
      addEventListener() {},
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    const $ = (sel) => {
      if (!els.has(sel)) els.set(sel, mk());
      return els.get(sel);
    };
    const layout = ctx.duomuWorkbenchShell.shell({
      $,
      esc: String,
      ico: () => "",
      icon: () => "",
      href: () => "#/",
      linkAttr: () => "",
      host: () => "",
      arrange: () => [],
      navigationConfig: (c) => c,
      share: {},
      links: {},
      states: {},
      canRead: () => false,
      readable: () => false,
    });
    layout.update({ groups: [], modules: [] }, "", null, {});
    assert.ok(els.get("#wb-nav").innerHTML.includes(`<kbd class="wb-key">${expected}</kbd>`), `expected ${expected} in #wb-nav for ${platform}`);
    assert.ok(els.get("#wb-acts").innerHTML.includes(`<kbd class="wb-key">${expected}</kbd>`), `expected ${expected} in #wb-acts for ${platform}`);
  }
});

test("imgedit undo/redo titles adapt to platform and language without hardcoded title attributes in shell-dialogs", () => {
  const dialogs = readWeb("shell-dialogs.js");
  assert.doesNotMatch(dialogs, /data-ie="undo"[^>]*title=/);
  assert.doesNotMatch(dialogs, /data-ie="redo"[^>]*title=/);
  assert.doesNotMatch(dialogs, /data-i18n-title="ie\.(?:undo|redo)Title"/);

  for (const [platform, undoEn, redoEn, undoZh] of [
    ["MacIntel", "Undo (⌘Z)", "Redo (⇧⌘Z)", "撤销 (⌘Z)"],
    ["Linux x86_64", "Undo (Ctrl Z)", "Redo (Ctrl Shift Z)", "撤销 (Ctrl Z)"],
  ]) {
    const els = new Map();
    const mkEl = () => ({
      title: "", disabled: false, hidden: false, value: "", innerHTML: "",
      dataset: {},
      setAttribute() {}, toggleAttribute() {},
      addEventListener() {}, dispatchEvent() {},
      classList: { toggle() {} },
      querySelectorAll: () => [],
      getContext: () => ({ setTransform() {}, clearRect() {}, save() {}, beginPath() {}, rect() {}, clip() {}, translate() {}, scale() {}, transform() {}, drawImage() {}, restore() {} }),
    });
    const dlg = {
      open: false,
      querySelector(sel) {
        if (!els.has(sel)) els.set(sel, mkEl());
        return els.get(sel);
      },
      querySelectorAll: () => [],
      addEventListener() {},
      setAttribute() {},
      toggleAttribute() {},
    };
    const ctx = {
      window: null,
      globalThis: null,
      document: { documentElement: { lang: "zh-CN", dataset: {} }, getElementById: () => dlg, querySelectorAll: () => [], querySelector: () => null },
      navigator: { platform, language: "zh-CN", languages: ["zh-CN"] },
      localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
      ResizeObserver: class { observe() {} },
      Event: class { constructor(t) { this.type = t; } },
      Intl, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
    };
    ctx.window = ctx;
    ctx.globalThis = ctx;
    vm.createContext(ctx);
    vm.runInContext(readWeb("i18n.js"), ctx, { filename: "i18n.js" });
    vm.runInContext(readWeb("i18n-reader.js"), ctx, { filename: "i18n-reader.js" });
    vm.runInContext(readWeb("imgedit.js"), ctx, { filename: "imgedit.js" });

    assert.equal(els.get('[data-ie="undo"]').title, undoZh);
    ctx.DuomuI18n.setLang("en");
    assert.equal(els.get('[data-ie="undo"]').title, undoEn);
    assert.equal(els.get('[data-ie="redo"]').title, redoEn);
  }
});

test("touch CSS hides keyboard hints on touch-only devices and load-err styles are wired", () => {
  const wbCss = readWeb("workbench.css");
  assert.match(wbCss, /@media\s*\(hover:\s*none\)\s*and\s*\(pointer:\s*coarse\)\s*\{\s*#v-wb\s+\.wb-key\s*\{\s*display:\s*none;\s*\}\s*\}/);
  assert.match(wbCss, /#wb-main\s*>\s*\.load-err\s*\{\s*margin:\s*24px;\s*\}/);
  assert.match(wbCss, /#wb-main\s*>\s*\.panel-intro\s*\{\s*padding:\s*24px;\s*\}/);

  const fbCss = readWeb("app-feedback.css");
  assert.match(fbCss, /@media\s*\(hover:\s*none\)\s*and\s*\(pointer:\s*coarse\)\s*\{\s*\.feedback-key\s*\{\s*display:\s*none;\s*\}\s*\}/);

  const mobCss = readWeb("app-mobile-5tab-views.css");
  assert.match(mobCss, /#v-auto\[data-mob-root="1"\]\s+#auto-body\s*>\s*\.load-err\s*\{\s*margin-top:\s*12px;\s*\}/);

  const stCss = readWeb("stats.css");
  assert.match(stCss, /\.st-page\s+\.skel-err\s+b\s*\{\s*display:\s*block;\s*\}/);
});

test("transcript reader strips paired memory citations in rendered view but preserves them in rawMode", () => {
  const src = readWeb("app-transcript-reader.js");
  assert.match(src, /window\.duomuMemoryCite\?\.strip/);
  // Verify rawMode branch does NOT call strip while user and assistant branches do
  const rawIdx = src.indexOf("else if (readerState.rawMode)");
  const userIdx = src.indexOf('else if (item.role === "user")', rawIdx);
  const asstIdx = src.indexOf("} else {", userIdx);
  const chunkIdx = src.indexOf("let chunkHTML", asstIdx);
  assert.ok(rawIdx > 0 && userIdx > rawIdx && asstIdx > userIdx && chunkIdx > asstIdx);
  assert.doesNotMatch(src.slice(rawIdx, userIdx), /strip/);
  assert.match(src.slice(userIdx, asstIdx), /strip/);
  assert.match(src.slice(asstIdx, chunkIdx), /strip/);
});

test("workbench load error card updates language live and keeps focus on Retry across failures", () => {
  const wbSrc = readWeb("workbench.js");
  assert.match(wbSrc, /function renderLoadError\(/);
  assert.match(wbSrc, /else if \(loadErr !== null && !#\("?#v-wb"\)?\?\.hidden\)|else if \(loadErr !== null && !\$\("#v-wb"\)\?\.hidden\)/);
  assert.match(wbSrc, /restoreRetryFocus/);
  assert.match(wbSrc, /\[data-wb-retry\]"\)\?\.focus\(/);
});
