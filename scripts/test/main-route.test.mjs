// The main chat's address and its old name (web/main-route.js).
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";
import { readWeb } from "./kb-harness.mjs";
import { duomuMainRoute as route } from "./page-vm.mjs";

test("old main chat addresses are renamed with their parameters; other routes are untouched", () => {
  for (const rest of ["", "?entry=e12", "?delivery=tasks%2Fa%20b.md"]) {
    assert.equal(route.canonical("#/collie" + rest), "#/duomu" + rest);
    assert.equal(route.canonical("#/duomu" + rest), "#/duomu" + rest);
    assert.equal(route.compatible("#/duomu" + rest), "#/collie" + rest);
  }
  for (const hash of ["", "#/", "#/collie-x", "#/collie/x", "#/p/collie", "#/d/e1", undefined]) assert.equal(route.canonical(hash), hash);
  assert.equal(route.entryLink.exec(route.entry("e12"))[1], "e12");
});

test("index.html renames the address it opens at as the module does, before anything loads", () => {
  const page = readWeb("index.html");
  const script = page.match(/<script>([^]*?)<\/script>/)[1];
  assert.ok(page.indexOf(script) < page.search(/<link|<script [^>]*src=|<script id="early-api"/));
  for (const hash of ["", "#/", "#/collie", "#/collie?entry=e12", "#/collie?delivery=tasks%2Fa%20b.md", "#/collie-x", "#/collie/x", "#/duomu"]) {
    const location = { hash }, state = {};
    vm.runInNewContext(script, { location, history: { state, replaceState(kept, _title, to) { assert.equal(kept, state); location.hash = to; } } });
    assert.equal(location.hash, route.canonical(hash));
  }
  assert.ok(page.includes(`["", "#/", "${route.home}"].includes(location.hash)`));
  assert.equal(page.match(new RegExp(`href="${route.home}"`, "g")).length, 2);
  assert.doesNotMatch(page, /href="#\/collie/);
  // First of the scripts at the end of the body: in their bundle, not a request of its own.
  assert.match(page, /<body[^]*<script src="\/main-route\.js"><\/script>\n<script src="\/i18n\.js">/);
  assert.equal(page.match(/<script src="([^"]+)"/)[1], "/main-route.js");
});
