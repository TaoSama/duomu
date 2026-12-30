// Deterministic CSS contract tests for landscape filtered topic + pending layout.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { findDesktopTouchSizes } from "../check-design-system.mjs";

const landscapeCSS = readFileSync(new URL("../../web/app-mobile-landscape.css", import.meta.url), "utf8");
const composerCSS = readFileSync(new URL("../../web/app-composer.css", import.meta.url), "utf8");
const taskDockJS = readFileSync(new URL("../../web/app-task-dock.js", import.meta.url), "utf8");

test("filtered landscape rules stay inside the sideways-phone touch media query with zero desktop 44px leaks", () => {
  assert.deepEqual(findDesktopTouchSizes(landscapeCSS), []);
  const landscapeStart = landscapeCSS.indexOf("@media (min-width: 560px) and (max-width: 1000px) and (max-height: 500px) and (pointer: coarse)");
  const portraitStart = landscapeCSS.indexOf("@media (max-width: 559.98px) and (pointer: coarse)");
  assert.ok(landscapeStart >= 0 && portraitStart > landscapeStart);
  const block = landscapeCSS.slice(landscapeStart, portraitStart);

  // Scoped strictly to filtered topic (#ptx-bar:not([hidden]) > .ptx-bar-note) without display: contents on #ptx-bar.
  assert.match(block, /html:not\(\.kb-open\)\s+#super-composer:has\(#ptx-bar:not\(\[hidden\]\)\s*>\s*\.ptx-bar-note\)\s*\{[^}]*display:\s*grid/);
  assert.doesNotMatch(block, /#ptx-bar[^{]*\{[^}]*display:\s*contents/);
  // #ptx-bar row 2 shares the row with #pending-wrap only when #pending-wrap is visible.
  assert.match(block, /:has\(>\s*#pending-wrap:not\(\[hidden\]\)\)\s*>\s*#ptx-bar\s*>\s*\.ptx-bar-row\s*\{[^}]*width:\s*calc\(50%\s*-\s*4px\)/);
  assert.match(block, /> #pending-wrap\s*\{[^}]*grid-column:\s*2;[^}]*grid-row:\s*3;[^}]*align-self:\s*center;[^}]*margin-top:\s*0/);
  // Beats app-composer.css:154 (#super-composer:has(#ptx-bar:not([hidden]) .ptx-bar-note) #pending-list, specificity 3-2-0) with 4-2-0.
  assert.match(block, /#super-composer:has\(#ptx-bar:not\(\[hidden\]\)\s*>\s*\.ptx-bar-note\)\s*>\s*#pending-wrap\s*>\s*#pending-list\s*\{[^}]*bottom:\s*calc\(100%\s*\+\s*6px\)/);
  assert.match(composerCSS, /#super-composer:has\(#ptx-bar:not\(\[hidden\]\)\s+\.ptx-bar-note\)\s+#pending-list\s*\{[^}]*--pending-list-lift/);
  // Topic destination strip stays above composer-editor (order: -1 when writing) and quick buttons scroll inline without clipping 44px hit expansion.
  assert.match(block, /> \.cbox\s*>\s*#super-topic-draft\s*\{\s*order:\s*-2;\s*\}/);
  assert.match(block, /> \.cbox\s*>\s*\.prompt-buttons-dock\s*\{[^}]*flex-wrap:\s*nowrap;[^}]*overflow-x:\s*auto;[^}]*max-width:\s*min\(34%,\s*max\(72px,\s*calc\(100%\s*-\s*360px\)\)\);[^}]*padding-block:\s*6px/);
  assert.match(block, /> \.cbox\s*>\s*\.prompt-buttons-dock\s*>\s*\.pb-overflow-btn\s*\{[^}]*position:\s*sticky;[^}]*right:\s*0/);
  assert.match(block, /:not\(\.is-writing,\s*:has\(textarea:not\(:placeholder-shown\)\)\)\s*>\s*\.cbox\s*>\s*\.composer-editor\s*\{\s*flex:\s*1\s+1\s+88px;\s*\}/);
  // #notify-stash-wrap overlay cap adjustment in app-task-dock.js is strictly gated to filtered touch landscape.
  assert.match(taskDockJS, /const landscapeFiltered = !!\([\s\S]*?\.ptx-bar-note[\s\S]*?\(min-width: 560px\) and \(max-width: 1000px\) and \(max-height: 500px\) and \(pointer: coarse\)/);
  assert.match(taskDockJS, /landscapeFiltered && notifyVisible/);
  // Single-line ellipsis on long topic names in note and active chip.
  assert.match(block, /\.ptx-bar-note\s+\.ptx-bar-note-t\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap/);
  assert.match(block, /\.ptx-chip\.on\s*>\s*\.ptx-pill\s*>\s*span:not\(\.pt-dot,\s*\.ptx-chip-x\)\s*\{[^}]*text-overflow:\s*ellipsis/);
});
