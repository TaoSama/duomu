import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import path from "node:path";

const WEB_DIR = process.env.DUOMU_TEST_WEB_DIR
  ? path.resolve(process.env.DUOMU_TEST_WEB_DIR)
  : path.resolve(new URL("../../web", import.meta.url).pathname);

const readCss = (name) => readFileSync(path.join(WEB_DIR, name), "utf8");

test("item 13: iOS mobile fields and .composer-link-preview enforce >= 16px font-size without affecting desktop", () => {
  const css = readCss("app-responsive.css");
  const m = css.match(
    /@media\s*\(max-width:\s*599\.98px\),\s*\(max-height:\s*500px\)\s*and\s*\(pointer:\s*coarse\)\s*\{[^}]*:root\[data-mobile-platform="ios"\][^{]+\{[^}]*\}\s*\}/s
  );
  assert.ok(m, "expected iOS mobile 16px rule inside mobile media query");
  const block = m[0];
  assert.match(block, /input:not\(\[type=checkbox\],\s*\[type=radio\],\s*\[type=range\],\s*\[type=color\],\s*\[type=file\]\)/);
  assert.match(block, /\btextarea\b/);
  assert.match(block, /\bselect\b/);
  assert.match(block, /\.composer-link-preview\b/);
  assert.match(block, /:is\(\*,\s*#_\)/, "must boost specificity over component field rules");
  assert.match(block, /font-size:\s*max\(16px,\s*var\(--fs-lead\)\)/);
});

test("item 16: safe-area insets and keyboard lift across drawers, sheets, file viewer, and topic composer", () => {
  const settings = readCss("app-settings.css");
  assert.match(
    settings,
    /\.th-drawer\s*\{[^}]*padding-inline:\s*var\(--safe-l,\s*env\(safe-area-inset-left\)\)\s+env\(safe-area-inset-right\)/s,
    "timer history drawer respects horizontal safe areas with --safe-l override hook"
  );

  const wbTools = readCss("workbench-tools.css");
  assert.match(
    wbTools,
    /\.wb-assistant\[open\]\s*\{\s*padding-inline:\s*env\(safe-area-inset-left\)\s+env\(safe-area-inset-right\);\s*\}/,
    "workbench assistant sheet insets left/right safe areas on mobile"
  );

  const reader = readCss("app-reader.css");
  assert.match(
    reader,
    /\.runpane\s+\.composer\s*\{[^}]*max\(12px,\s*env\(safe-area-inset-right\)\)[^}]*max\(12px,\s*env\(safe-area-inset-left\)\)[^}]*padding-bottom:\s*max\(12px,\s*env\(safe-area-inset-bottom\)\)/s,
    "topic reader composer insets horizontal and bottom safe areas"
  );
  assert.match(
    reader,
    /#fv-path\s*\{\s*padding:\s*0\s+max\(16px,\s*env\(safe-area-inset-right\)\)\s+10px\s+max\(16px,\s*env\(safe-area-inset-left\)\)/,
    "file viewer path bar respects horizontal safe areas"
  );
  assert.match(
    reader,
    /\.fv-body\s*\{\s*padding:\s*4px\s+max\(16px,\s*env\(safe-area-inset-right\)\)\s+calc\(32px \+ env\(safe-area-inset-bottom\)\)\s+max\(16px,\s*env\(safe-area-inset-left\)\)/,
    "file viewer body respects horizontal and bottom safe areas"
  );
  assert.match(
    reader,
    /\.fv-body\.is-code\s*\{\s*padding:\s*0\s+env\(safe-area-inset-right\)\s+0\s+env\(safe-area-inset-left\)/,
    "code file viewer body respects horizontal safe areas"
  );

  const responsive = readCss("app-responsive.css");
  assert.match(
    responsive,
    /\.sheet\s*\{[^}]*max-height:\s*min\(92dvh,\s*calc\(var\(--vh\)\s*-\s*12px\s*-\s*env\(safe-area-inset-top\)\)\)/s,
    "mobile .sheet deducts top safe area from max-height"
  );

  const scope = readCss("app-project-scope.css");
  assert.match(
    scope,
    /dialog\.scope-sheet\s*\{[^}]*margin:\s*auto\s+0\s+max\(0px,\s*calc\(100dvh\s*-\s*var\(--vh\)\s*-\s*var\(--vtop,\s*0px\)\)\);[^}]*max-height:\s*min\(88dvh,\s*calc\(var\(--vh\)\s*-\s*12px\s*-\s*env\(safe-area-inset-top\)\)\)/s,
    "project scope sheet lifts above iOS keyboard and deducts top safe area"
  );

  const mob5tab = readCss("app-mobile-5tab.css");
  assert.match(
    mob5tab,
    /\.composer:not\(\.runpane \*\)\s*\{\s*padding-bottom:\s*8px;\s*\}/,
    "5-tab bottom-padding collapse excludes .runpane composer"
  );
});

test("item 23: workbench messages list header is at least 48px and vertically centered on mobile", () => {
  const css = readCss("workbench-messages.css");
  assert.match(
    css,
    /#v-wb\.wb-messages-open:not\(\.inbox-detail-open\)\s+\.wb-head\s*\{\s*min-height:\s*48px;\s*align-items:\s*center;\s*\}/
  );
});

test("item 26: unified settings tabs stay single-row and horizontally scrollable on mobile", () => {
  const css = readCss("app-unified-settings.css");
  assert.match(css, /#settings-tabs\s*\{\s*overflow-x:\s*auto;\s*scrollbar-width:\s*none;\s*\}/);
  assert.match(css, /#settings-tabs\s+a\s*\{\s*flex:\s*none;\s*white-space:\s*nowrap;\s*\}/);
});

test("item 27: prompt button editor and import sheets span 100vw on mobile while keeping desktop widths", () => {
  const css = readCss("ext-prompt-buttons.css");
  assert.match(css, /\.pb-editor-sheet\s*\{\s*width:\s*min\(680px,\s*calc\(100vw - 24px\)\)/);
  assert.match(css, /\.pb-import-sheet\s*\{\s*width:\s*min\(560px,\s*calc\(100vw - 24px\)\)/);
  assert.match(
    css,
    /@media\s*\(max-width:\s*599\.98px\),\s*\(max-height:\s*500px\)\s*and\s*\(pointer:\s*coarse\)\s*\{\s*\.pb-editor-sheet,\s*\.pb-import-sheet\s*\{\s*width:\s*100vw;\s*max-width:\s*100vw;\s*\}\s*\}/
  );
});

test("item 28: document comment choice preview caps height to exactly two lines", () => {
  const css = readCss("app-inbox-doc.css");
  assert.match(
    css,
    /\.doc-choice\s*>\s*span\s*\{\s*max-height:\s*calc\(var\(--fs-small\)\s*\*\s*var\(--lh-ui\)\s*\*\s*2\);\s*\}/
  );
});

test("item 36: timer weekday selector uses 7-column grid on mobile and keeps 32px desktop buttons", () => {
  const css = readCss("app-settings.css");
  assert.match(css, /\.tm-days button\s*\{\s*width:\s*32px;\s*height:\s*32px;/, "desktop weekday buttons stay 32x32");
  assert.match(
    css,
    /\.tm-form\s+\.tm-days-wrap\s*\{\s*width:\s*100%;\s*\}\s*\.tm-form\s+\.tm-days\s*\{\s*display:\s*grid;\s*grid-template-columns:\s*repeat\(7,\s*minmax\(0,\s*44px\)\);\s*justify-content:\s*space-between;\s*width:\s*100%;\s*\}\s*\.tm-form\s+\.tm-days button\s*\{\s*width:\s*100%;\s*height:\s*44px;\s*\}/s
  );
});
