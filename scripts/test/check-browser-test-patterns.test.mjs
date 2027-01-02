import assert from "node:assert/strict";
import test from "node:test";
import {
  buildBaseline,
  findBrowserTestPatternViolations,
  formatViolation,
  withoutBaseline,
} from "../check-browser-test-patterns.mjs";

test("rejects waitUntil: networkidle and waitForLoadState('networkidle') and names the harness helpers", () => {
  const src = [
    '// waitUntil: "networkidle" in a comment is ignored',
    '/* waitForLoadState("networkidle") in a block comment is ignored */',
    'await page.goto("http://collie-test.local/#/duomu", { waitUntil: "networkidle" });',
    'await page.reload({ waitUntil: \'networkidle\' });',
    'await page.waitForLoadState("networkidle");',
    'await gotoApp(page, "http://collie-test.local/#/duomu");',
    'await reloadApp(page);',
  ].join("\n");

  const hits = findBrowserTestPatternViolations(src, "scripts/test/sample-browser.test.mjs");
  assert.deepEqual(
    hits.map(({ rule, line }) => ({ rule, line })),
    [
      { rule: "no-networkidle", line: 3 },
      { rule: "no-networkidle", line: 4 },
      { rule: "no-networkidle", line: 5 },
    ],
  );
  const msg = formatViolation(hits[0]);
  assert.match(msg, /gotoApp/);
  assert.match(msg, /reloadApp/);
  assert.match(msg, /openDemoPage/);
  assert.match(msg, /activity-log-browser-harness\.mjs/);
});

test("rejects direct browser context creation inside loops when contexts stay open across iterations", () => {
  const bad = [
    "test('matrix', async (t) => {",
    "  for (const vp of viewports) {",
    "    const ctx = await browser.newContext({ viewport: vp });",
    "    t.after(() => ctx.close());",
    "    const page = await ctx.newPage();",
    "  }",
    "  for (const h of hashes) {",
    "    const { page } = await openDemoPage(browser, { hash: h });",
    "    assert.ok(page);",
    "  }",
    "  for (const lang of ['zh', 'en']) {",
    "    const ctx = await browser.newContext({ locale: lang });",
    "    t.after(async () => {",
    "      await ctx.close();",
    "    });",
    "  }",
    "});",
  ].join("\n");

  const hits = findBrowserTestPatternViolations(bad, "scripts/test/loop-leak-browser.test.mjs");
  assert.deepEqual(
    hits.map(({ rule, line }) => ({ rule, line })),
    [
      { rule: "no-loop-context-leak", line: 2 },
      { rule: "no-loop-context-leak", line: 7 },
      { rule: "no-loop-context-leak", line: 11 },
    ],
  );
  const msg = formatViolation(hits[0]);
  assert.match(msg, /withDemoPage/);
  assert.match(msg, /activity-log-browser-harness\.mjs/);
});

test("allows properly closed loop contexts, top-level test loops, and sequential subtests with own cleanup", () => {
  const good = [
    "test('closed per iteration', async () => {",
    "  for (const vp of viewports) {",
    "    const ctx = await browser.newContext({ viewport: vp });",
    "    try { await ctx.newPage(); } finally { await ctx.close(); }",
    "  }",
    "  for (const hash of hashes) {",
    "    await withDemoPage(browser, { hash }, async ({ page }) => { assert.ok(page); });",
    "  }",
    "});",
    "for (const lang of ['zh', 'en']) {",
    "  test(`top-level ${lang}`, async (t) => {",
    "    const ctx = await browser.newContext({ locale: lang });",
    "    t.after(() => ctx.close());",
    "  });",
    "}",
    "test('subtests', async (t) => {",
    "  for (const lang of ['zh', 'en']) {",
    "    await t.test(lang, async (st) => {",
    "      const ctx = await browser.newContext({ locale: lang });",
    "      st.after(() => ctx.close());",
    "    });",
    "  }",
    "});",
  ].join("\n");

  assert.deepEqual(findBrowserTestPatternViolations(good, "scripts/test/clean-browser.test.mjs"), []);
});

test("baseline permits existing counts and reductions while failing on any new addition", () => {
  const existing = [
    { rule: "no-networkidle", file: "scripts/test/a.test.mjs", line: 10, snippet: "a" },
    { rule: "no-networkidle", file: "scripts/test/a.test.mjs", line: 20, snippet: "b" },
  ];
  const baseline = buildBaseline(existing);
  assert.deepEqual(withoutBaseline(existing, baseline), []);
  // Removing one occurrence (e.g. from a conversion branch) must not fail.
  assert.deepEqual(withoutBaseline([existing[0]], baseline), []);
  // Adding a third occurrence in the same file or a first in a new file must fail.
  const added = [
    ...existing,
    { rule: "no-networkidle", file: "scripts/test/a.test.mjs", line: 30, snippet: "c" },
    { rule: "no-networkidle", file: "scripts/test/new.test.mjs", line: 5, snippet: "d" },
  ];
  assert.deepEqual(
    withoutBaseline(added, baseline).map((v) => `${v.file}:${v.line}`),
    ["scripts/test/a.test.mjs:30", "scripts/test/new.test.mjs:5"],
  );
});
