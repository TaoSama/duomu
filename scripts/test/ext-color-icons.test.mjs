import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const ctx = { window: {} };
for (const file of ["icons.js", "machines.js", "ext.js"]) {
  vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
}
const ext = ctx.window.duomuExt;
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
ext.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });

test("reply and market navigation use the selected color SVGs at extension-logo size", () => {
  const html = ext.hooksList({ extensions: [], machines: [] }, { convs: [] }, { markets: [] });
  const reply = html.match(/<a class="row ext-row" href="#\/auto\/hooks\/reply">[\s\S]*?<\/a>/)?.[0];
  const market = html.match(/<a class="row ext-row" href="#\/auto\/hooks\/markets">[\s\S]*?<\/a>/)?.[0];
  assert.ok(reply);
  assert.ok(market);
  assert.match(reply, /<span class="ext-icon\s+logo" aria-hidden="true"><img src="\/nav-reply\.svg" alt=""><\/span>/);
  assert.match(market, /<span class="ext-icon\s+logo" aria-hidden="true"><img src="\/nav-market\.svg" alt=""><\/span>/);
  assert.doesNotMatch(reply, /ext-icon sym|message-square-reply/);
  assert.doesNotMatch(market, /ext-icon sym|<svg/);
  assert.equal((html.match(/\/nav-(?:reply|market)\.svg/g) || []).length, 2);
});
