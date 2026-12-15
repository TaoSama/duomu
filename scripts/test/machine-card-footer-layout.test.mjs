// Always-on node regressions for the machine card footer: the version column
// must never be squeezed narrower than its longest version (overflow: hidden
// would cut it), the buttons beside it keep one line, and cramped cards move
// the versions to a line of their own.
// node --test scripts/test/machine-card-footer-layout.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const css = readFileSync(new URL("../../web/app-devices.css", import.meta.url), "utf8");

const rule = (selector) => {
  const at = css.indexOf(`\n${selector} {`);
  assert.ok(at >= 0, `missing rule ${selector}`);
  return css.slice(at, css.indexOf("}", at));
};
const containerWidth = (selector) => {
  const at = css.indexOf(selector);
  assert.ok(at >= 0, `missing ${selector}`);
  const queries = [...css.slice(0, at).matchAll(/@container \(max-width: (\d+)px\) \{/g)];
  assert.ok(queries.length, `no container query moves ${selector}`);
  return Number(queries.at(-1)[1]);
};

test("version column keeps its longest version instead of being clipped", () => {
  const ver = rule(".mc-ver");
  assert.match(ver, /overflow: hidden/);
  assert.match(ver, /min-width: min-content/);
  assert.doesNotMatch(ver, /min-width: 0/);
});

test("agent summary and footer buttons do not shrink into the versions", () => {
  assert.match(rule(".mc-stat"), /min-width: min-content/);
  const buttons = rule(".mc-f > button");
  assert.match(buttons, /flex: none/);
  assert.match(buttons, /white-space: nowrap/);
});

test("cramped cards give the versions a line of their own", () => {
  assert.ok(containerWidth(".mc-ver { order: 2; flex-basis: 100%") >= 640);
});
