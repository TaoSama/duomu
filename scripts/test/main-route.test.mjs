// The main chat's address and its old name (web/main-route.js).
import assert from "node:assert/strict";
import { test } from "node:test";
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

test("index.html, which runs before the module, uses the same address and loads it before painting", () => {
  const page = readWeb("index.html");
  assert.ok(page.includes(`["", "#/", "${route.home}", "#/collie"].includes(location.hash)`));
  assert.equal(page.match(new RegExp(`href="${route.home}"`, "g")).length, 2);
  assert.doesNotMatch(page, /href="#\/collie/);
  assert.ok(page.indexOf('<script src="/main-route.js"></script>') < page.indexOf('rel="stylesheet"'));
});
