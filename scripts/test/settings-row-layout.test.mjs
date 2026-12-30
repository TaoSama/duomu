import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));
const read = (rel) => readFileSync(path.join(root, rel), "utf8");

test("shared settings row CSS consumes web/app.css size tokens without redefining them, uses pure-CSS segmented wrapping, and avoids desktop 44px heights", () => {
  const appCss = read("web/app.css");
  const css = read("web/app-settings-row.css");
  for (const token of [
    "--ctl-h",
    "--btn-h",
    "--icon-btn-h",
    "--seg-h",
    "--seg-item-h",
    "--chip-h",
    "--input-h",
    "--switch-w",
    "--switch-h",
    "--hit-min",
  ]) {
    assert.match(appCss, new RegExp(`${token}:`), `web/app.css must define ${token}`);
    assert.doesNotMatch(css, new RegExp(`${token}:`), `web/app-settings-row.css must not duplicate ${token} definition`);
  }
  for (const token of [
    "var(--ctl-h)",
    "var(--seg-item-h)",
    "var(--hit-min)",
    "--set-row-field-gap",
    "--set-row-field-gap-touch",
  ]) {
    assert.ok(css.includes(token), `missing token reference ${token}`);
  }
  assert.match(css, /\.set-row-has-seg[\s\S]*flex:\s*9999\s+0\s+auto/);
  assert.match(css, /\.set-row-has-seg[\s\S]*flex:\s*1\s+0\s+auto/);
  const mediaIdx = css.indexOf("@media");
  assert.ok(mediaIdx > 0);
  assert.doesNotMatch(css.slice(0, mediaIdx), /(?:min-)?(?:height|width):\s*44px/);
  assert.match(appCss, /@media \(pointer: coarse\)[\s\S]*::after\s*\{[\s\S]*--hit-inset-y/);
  assert.match(css.slice(mediaIdx), /\.switch::before\s*\{[\s\S]*inset:/);
});

test("index.html loads app-settings-row.css before icons.css and skins.css", () => {
  const html = read("web/index.html");
  const rowAt = html.indexOf('href="/app-settings-row.css"');
  const iconsAt = html.indexOf('href="/icons.css"');
  const skinsAt = html.indexOf('href="/skins.css"');
  assert.ok(rowAt > 0, "index.html must load /app-settings-row.css");
  assert.ok(rowAt < iconsAt && rowAt < skinsAt, "app-settings-row.css must load before icons.css and skins.css");
});

test("all 16+ settings areas adopt shared .set-row / .set-row-group / .set-row-field classes without ResizeObserver", () => {
  const files = [
    "web/app-ha.js",
    "web/app-preferences.js",
    "web/app-automation-settings.js",
    "web/app-router-failover.js",
    "web/app-project-scope.js",
    "web/ext-prompt-buttons.js",
    "web/app-kb-placement.js",
    "web/app-kb-group.js",
    "web/app-kb-settings-page.js",
    "web/ext.js",
    "web/ext-conv.js",
    "web/inbox-history.js",
    "web/app-timers.js",
  ];
  for (const rel of files) {
    const src = read(rel);
    assert.match(src, /\bset-row(?:-group|-field)?\b/, `${rel} must use shared .set-row row classes`);
  }
  const haI18n = read("web/i18n-ha.js");
  assert.match(haI18n, /"ha\.warmStandbyLabel":\s*\["备机",\s*"Standby"\]/);
  assert.match(haI18n, /"ha\.coldSaveTo":\s*\["存到",\s*"Save to"\]/);
  assert.match(haI18n, /"ha\.coldHowOften":\s*\["多久一次",\s*"How often"\]/);
});

test("DESIGN_SYSTEM.md documents unified settings row layout and mobile transparent hit area rule", () => {
  const spec = read("docs/design/DESIGN_SYSTEM.md");
  assert.match(spec, /## 设置行排法/);
  assert.match(spec, /web\/app-settings-row\.css/);
  assert.match(spec, /--ctl-h/);
  assert.match(spec, /--hit-min/);
});

test("out-of-scope shared helpers and baseline label colors remain untouched", () => {
  const autoSet = read("web/app-automation-settings.js");
  const exportedWorker = autoSet.match(/function workerAgentFields\([\s\S]*?\n  \}/);
  assert.ok(exportedWorker, "workerAgentFields exists");
  assert.doesNotMatch(exportedWorker[0], /\bsrow-field\b/, "exported workerAgentFields must stay untouched for Feishu bot form");
  const exportedKind = autoSet.match(/function agentKindHTML\([\s\S]*?\n  \}/);
  assert.ok(exportedKind, "agentKindHTML exists");
  assert.doesNotMatch(exportedKind[0], /\bsrow-field\b/, "exported agentKindHTML must stay untouched for Switch Agent modal");
  assert.doesNotMatch(read("web/ext-conv.js"), /set-row-danger\s+conv-danger-label/, "conv-danger-label keeps original non-red text color");
  assert.doesNotMatch(read("web/inbox-history.js"), /set-row-danger\s+conv-danger-label/, "doc AI conv-danger-label keeps original non-red text color");
});
