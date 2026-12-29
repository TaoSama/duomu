import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const cases = JSON.parse(read("./search-snippet-cases.json"));

function load(entries = []) {
  const shared = { sup: { entries }, signOutVersion: 0 };
  let module;
  vm.runInNewContext(read("../../web/app-search-instant.js"), { duomuApp: { register(init) { module = init(shared); } } });
  const instant = module.next().value;
  module.next();
  return { shared, instant };
}
const plain = (value) => JSON.parse(JSON.stringify(value));
const entry = (id, text, extra) => ({ id, role: "collie", at: "2026-12-29T00:00:00Z", text, ...extra });

test("rows read like the hub's, so its answer does not change them", () => {
  for (const { name, role, text, query, snippet } of cases) {
    const hits = load([entry("e1", text, { role })]).instant.searchLocalEntries(query, 10);
    assert.equal(hits[0]?.snippet, snippet, name);
  }
});

test("only visible chat messages match, newest first, every word required", () => {
  const { instant } = load([
    entry("e1", "alpha beta"), entry("e2", "alpha"), entry("e3", "beta alpha", { removed: true }),
    entry("e4", "alpha beta", { role: "event" }), entry("", "alpha beta"), entry("e5", "Beta ALPHA", { role: "user" }),
  ]);
  assert.deepEqual(plain(instant.searchLocalEntries("alpha beta", 10)).map((hit) => hit.id), ["e5", "e1"]);
  assert.deepEqual(plain(instant.searchLocalEntries("alpha", 1)).map((hit) => hit.id), ["e5"]);
  assert.deepEqual(plain(instant.searchLocalEntries("gamma", 10)), []);
});

test("an edited message is searched by its new text", () => {
  const { shared, instant } = load([entry("e1", "draft")]);
  assert.equal(instant.searchLocalEntries("draft", 10).length, 1);
  shared.sup.entries[0].text = "final";
  assert.equal(instant.searchLocalEntries("draft", 10).length, 0);
  assert.equal(instant.searchLocalEntries("final", 10).length, 1);
});

test("the preview uses messages in the page only when enough come before the hit", () => {
  const { instant } = load(Array.from({ length: 6 }, (_, i) => entry("e" + i, "text")));
  assert.equal(instant.localSearchContext("e1", 3), null);
  assert.equal(instant.localSearchContext("missing", 0), null);
  assert.equal(instant.localSearchContext("e3", 3), null, "whether older messages exist is the hub's to say");
  assert.equal(instant.localSearchContext("e4", 3).length, 6);
});

test("typing further keeps only session rows that still contain every word", () => {
  const { instant } = load();
  const rows = [{ snippet: "Fix the Pager" }, { snippet: "pager count" }, {}];
  assert.deepEqual(plain(instant.narrowSearchHits(rows, "pager co", false)), [{ snippet: "pager count" }]);
  assert.equal(instant.narrowSearchHits(rows, "pager", false).length, 2);
  assert.equal(instant.narrowSearchHits(rows, "Pager", true).length, 1);
  assert.equal(instant.narrowSearchHits(rows, " ", false).length, 0);
});

test("remembered answers are bounded and never outlive a sign-out", () => {
  const { shared, instant } = load();
  for (let i = 0; i < 40; i++) instant.rememberSearch("k" + i, i);
  assert.equal(instant.recallSearch("k0"), undefined);
  assert.equal(instant.recallSearch("k39"), 39);
  shared.signOutVersion++;
  assert.equal(instant.recallSearch("k39"), undefined);
});
