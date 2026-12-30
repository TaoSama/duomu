import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");
const shell = readWeb("shell-views.js");
const footer = shell.match(/<footer class="side-foot">[\s\S]*?<\/footer>/)?.[0] || "";
const layout = readWeb("app-layout.css");
const responsive = readWeb("app-responsive.css");
const devices = readWeb("app-devices.css");
const connUpdate = readWeb("app-conn-update.css");
const compact = readWeb("app-compact-layout.css");
const menus = readWeb("app-menus.js");
const sidebar = readWeb("app-sidebar.js");
const workbench = readWeb("app-workbench.js");

function attr(source, id, name) {
  const escaped = id.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const tag = source.match(new RegExp(`<(?:a|button)\\b[^>]*\\bid="${escaped}"[^>]*>`))?.[0] || "";
  return tag.match(new RegExp(`\\b${name}="([^"]*)"`))?.[1] || "";
}

test("footer keeps the four approved shortcuts followed by More", () => {
  const ids = ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"];
  const positions = ids.map((id) => footer.indexOf(`id="${id}"`));
  assert.ok(positions.every((pos) => pos >= 0), `missing footer action in ${ids.filter((_, i) => positions[i] < 0).join(", ")}`);
  assert.deepEqual(positions, [...positions].sort((a, b) => a - b));
  assert.equal(attr(footer, "nav-changelog", "href"), "#/changelog");
  assert.equal(attr(footer, "nav-changelog", "target"), "");
  assert.equal(attr(footer, "nav-changelog", "rel"), "");
  assert.equal(attr(footer, "nav-machines", "href"), "#/devices/machines");
  assert.equal(attr(footer, "nav-prefs", "href"), "#/settings/general");
  assert.equal(attr(footer, "foot-more", "aria-haspopup"), "menu");
  assert.equal(attr(footer, "foot-more", "aria-controls"), "foot-menu");
  assert.equal(attr(footer, "foot-more", "data-menu"), "foot-menu");
});

test("More contains iconed Connect and Stats before hard reload, then a separated danger logout", () => {
  const ids = ["menu-connect", "menu-stats", "menu-hard-reload", "logout"];
  const positions = ids.map((id) => footer.indexOf(`id="${id}"`));
  assert.ok(positions.every((pos) => pos >= 0));
  assert.deepEqual(positions, [...positions].sort((a, b) => a - b));
  assert.equal(attr(footer, "menu-connect", "href"), "#/devices/connect");
  assert.equal(attr(footer, "menu-stats", "href"), "#/devices/stats");
  for (const id of ids) {
    const tag = footer.match(new RegExp(`<(?:a|button)\\b[^>]*\\bid="${id}"[^>]*>`))?.[0] || "";
    assert.match(tag, /role="menuitem"/, id);
    const end = footer.indexOf(id === "logout" ? "</button>" : id === "menu-hard-reload" ? "</button>" : "</a>", positions[ids.indexOf(id)]);
    assert.match(footer.slice(positions[ids.indexOf(id)], end), /<svg\b[\s\S]*<span\b[^>]*data-i18n="/, `${id} needs an icon and translated label`);
  }
  const shortcutsMatch = footer.match(/<a\b[^>]*href="#\/settings\/shortcuts"[^>]*>([\s\S]*?)<\/a>/);
  assert.ok(shortcutsMatch, "shortcuts menu item exists in foot-menu");
  assert.match(shortcutsMatch[0], /role="menuitem"/);
  assert.match(shortcutsMatch[1], /<svg\b[^>]*viewBox="0 0 24 24"[\s\S]*<span\b[^>]*data-i18n="settings\.shortcuts"[\s\S]*<kbd class="shortcut-key">\?<\/kbd>/, "shortcuts item needs a leading 24x24 icon and trailing ? keycap");
  assert.match(footer, /id="menu-hard-reload"[\s\S]*?<hr>[\s\S]*?class="foot-menu-item danger"[^>]*id="logout"/);
  assert.doesNotMatch(footer, /id="menu-devices"/, "the approved menu replaces the ambiguous combined device entry");
});

test("footer layout stays compact on desktop, shortens status in a narrow container, and grows only for touch", () => {
  assert.match(layout, /\.foot-actions\s*\{[^}]*flex:\s*none/);
  assert.match(layout, /\.foot-devices\s*\{[^}]*container-type:\s*inline-size/);
  assert.match(layout, /\.side-foot \.icon-btn\s*\{\s*width:\s*(?:32px|var\(--icon-btn-h\));\s*height:\s*(?:32px|var\(--icon-btn-h\));/);
  assert.match(layout, /\.foot-menu\s*\{[^}]*top:\s*auto;[^}]*bottom:\s*calc\(100% \+ 10px\)/);
  assert.match(layout, /\.foot-menu-item\.danger\s*\{[^}]*color:\s*var\(--danger\)/);
  assert.match(responsive, /@container \(max-width:\s*118px\)\s*\{[\s\S]*?\.status-text-full\s*\{\s*display:\s*none;[\s\S]*?\.status-text-short\s*\{\s*display:\s*inline;/);
  assert.match(devices, /@media \(min-width:\s*600px\) and \(max-width:\s*1000px\) and \(min-height:\s*501px\) and \(pointer: coarse\)\s*\{[\s\S]*?\.side-foot \.icon-btn\s*\{[^}]*width:\s*(?:32px|var\(--icon-btn-h\));\s*height:\s*(?:32px|var\(--icon-btn-h\));/);
  assert.match(devices, /@media \(min-width:\s*600px\) and \(max-width:\s*1000px\) and \(min-height:\s*501px\) and \(pointer: coarse\)\s*\{[\s\S]*?\.side-foot \.icon-btn::after\s*\{[^}]*inset:\s*-6px 0 max\(-8px, -1 \* max\(8px, env\(safe-area-inset-bottom\)\)\)/);
  assert.match(devices, /@media \(pointer: coarse\)\s*\{[\s\S]*?\.menu \.foot-menu-item\s*\{[^}]*min-height:\s*44px;/);
  assert.match(compact, /\.side \.side-foot,[\s\S]*?flex-wrap:\s*nowrap;[\s\S]*?container-name:\s*side-foot;/);
  assert.match(compact, /\.side-foot \.foot-actions > #nav-changelog\s*\{\s*display:\s*none;\s*\}/);
  assert.match(compact, /\.side-foot \.foot-menu-folded > #menu-fold-changelog\s*\{\s*display:\s*flex;\s*\}/);
  assert.match(compact, /@container side-foot \(min-width:\s*312px\)\s*\{[\s\S]*?\.side-foot \.foot-actions > #nav-changelog:not\(\[hidden\]\)\s*\{\s*display:\s*inline-grid;\s*\}[\s\S]*?\.side-foot \.foot-menu-folded,[\s\S]*?\.side-foot \.foot-menu-folded-sep\s*\{\s*display:\s*none;\s*\}/);
  assert.match(connUpdate, /@container side-foot \(min-width:\s*312px\)\s*\{[\s\S]*?\.side-foot\.has-wide-foot \.foot-actions > #nav-changelog:not\(\[hidden\]\)\s*\{\s*display:\s*inline-grid;\s*\}[\s\S]*?\.side-foot\.has-wide-foot \.foot-menu-folded,[\s\S]*?\.side-foot\.has-wide-foot \.foot-menu-folded-sep\s*\{\s*display:\s*none;\s*\}/);
});

test("computer highlight follows both route changes and in-page tab clicks", () => {
  assert.match(sidebar, /#nav-machines"\)\.classList\.toggle\("on", shared\.view === "devices" && shared\.devTab === "machines"\)/);
  assert.match(workbench, /devTab = t;[\s\S]*?#nav-machines"\)\.classList\.toggle\("on", t === "machines"\)/);
});

test("changelog entry highlights its internal route", () => {
  assert.match(sidebar, /#nav-changelog"\)\.classList\.toggle\("on", shared\.view === "changelog"\)/);
});

test("More uses the shared overlay lifecycle and exposes its expanded state", () => {
  assert.match(menus, /\(0, shared\.\$\)\(`\[data-menu="\$\{menu\.id\}"\]`\)/);
  assert.match(menus, /opener\?\.setAttribute\("aria-expanded", String\(open\)\)/);
  assert.match(menus, /e\.key === "Escape"[\s\S]*?setMenu\(footMenu, false\)[\s\S]*?focus\(\{ preventScroll: true \}\)/);
  assert.match(menus, /e\.key === "ArrowDown"[\s\S]*?e\.key === "ArrowUp"[\s\S]*?items\[next\]\.focus\(\{ preventScroll: true \}\)/);
  assert.match(footer, /id="foot-menu"[^>]*role="menu"[^>]*data-i18n-aria="common.more"[^>]*aria-label="更多"/);
  assert.match(menus, /#menu-hard-reload[\s\S]*?shared\.hardReload/);
});
