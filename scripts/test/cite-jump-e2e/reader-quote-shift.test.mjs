// Real-browser check: selecting text in the reader and quoting it must not
// move the text. The "send to" row that appears once quoting starts sits
// below the body, so the first line keeps its offset and a drag selection
// lands where the pointer ends.
//
// Enable with COLLIE_TEST_PLAYWRIGHT (see cite-jump-e2e.test.mjs).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { launch, withServer } from "./harness-server.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!playwrightPath;

async function openReader(h, origin, scenario) {
  const page = h.page;
  await h.goto(origin);
  await page.evaluate((s) => window.__e2e.setFileScenario(s), scenario);
  await page.evaluate(() => {
    const e = window.__e2e;
    e.setEntries([e.talkEntry("user", e.quoteText("hub"), { ago: 2 }), e.talkEntry("collie", "收到，这就看。", { ago: 1 })]);
  });
  await page.locator("#super-thread a[data-cite-path]").first().click();
  await page.waitForSelector("#app.has-file #fv-body .fv-line", { timeout: 5000 });
  await page.waitForSelector("#fv-path .fv-ver", { timeout: 5000 });
  // The panel slides in; measure only once it has settled.
  await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {}))));
  await page.evaluate(() => window.__e2e.nextFrame());
}

const lineTop = (page, n) => page.evaluate((line) =>
  document.querySelector(`#fv-body .fv-line[data-source-line="${line}"]`).getBoundingClientRect().top, n);

const textPoint = (page, n, end = false) => page.evaluate(([line, atEnd]) => {
  const r = document.querySelector(`#fv-body .fv-line[data-source-line="${line}"] .fv-code-text`).getBoundingClientRect();
  return { x: atEnd ? r.left + 300 : r.left + 2, y: r.top + r.height / 2 };
}, [n, end]);

test("reader quote: drag-selecting and quoting keeps the text in place", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await openReader(h, origin, "match");
      assert.equal(await page.locator(".qt-row").isHidden(), true);
      const before = await lineTop(page, 1);
      const from = await textPoint(page, 3), to = await textPoint(page, 5, true);
      await page.evaluate(() => getSelection().removeAllRanges());
      await page.mouse.move(from.x, from.y);
      await page.mouse.down();
      await page.mouse.move(to.x, to.y - 10, { steps: 4 });
      // Hold mid-drag until the send-to row shows up.
      await page.waitForSelector(".qt-row:not([hidden])", { timeout: 3000 });
      assert.equal(await lineTop(page, 1), before, "first line stays put while the row appears");
      await page.mouse.move(to.x, to.y, { steps: 2 });
      await page.mouse.up();
      await page.evaluate(() => window.__e2e.nextFrame());
      const picked = await page.evaluate(() => getSelection().toString());
      assert.match(picked, /^func main\(\) \{[\s\S]*line 5/, "selection spans the dragged lines");
      assert.doesNotMatch(picked, /line 6/, "selection does not overshoot");
      await page.locator(".qbar:not(.chat-quote-bar) .q-main").click();
      await page.waitForFunction(() => /1/.test(document.querySelector(".qt-row .qt-n")?.textContent || ""), null, { timeout: 3000 });
      assert.equal(await lineTop(page, 1), before, "first line stays put after quoting");
      // The row now sits at the bottom, so its session menu opens upward, clear of the button.
      await page.locator(".qt-row .qt-to").click();
      await page.waitForSelector(".qt-menu:not([hidden])", { timeout: 3000 });
      const [menu, button] = await page.evaluate(() => [".qt-menu", ".qt-row .qt-to"].map((s) => document.querySelector(s).getBoundingClientRect().toJSON()));
      assert.ok(menu.bottom <= button.top, "menu does not cover its button");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("reader quote: a scrolled long file keeps its offset when the row toggles", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 390, height: 844 }, true);
    const page = h.page;
    try {
      await openReader(h, origin, "truncated");
      await page.evaluate(() => { document.querySelector("#fv-body").scrollTop = 600; });
      await page.evaluate(() => window.__e2e.nextFrame());
      const line = await page.evaluate(() => {
        const box = document.querySelector("#fv-body").getBoundingClientRect();
        return [...document.querySelectorAll("#fv-body .fv-line")].find((el) => el.getBoundingClientRect().top >= box.top).dataset.sourceLine;
      });
      const before = await lineTop(page, line);
      await page.evaluate((n) => {
        const text = document.querySelector(`#fv-body .fv-line[data-source-line="${n}"] .fv-code-text`);
        const range = document.createRange();
        range.selectNodeContents(text);
        getSelection().removeAllRanges();
        getSelection().addRange(range);
      }, line);
      await page.waitForSelector(".qt-row:not([hidden])", { timeout: 3000 });
      assert.equal(await lineTop(page, line), before, "row appearing does not push the text");
      await page.evaluate(() => getSelection().removeAllRanges());
      await page.waitForSelector(".qt-row", { state: "hidden", timeout: 3000 });
      assert.equal(await lineTop(page, line), before, "row leaving does not pull the text");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

// On a phone the selection bar, the "quoted" toast and the session menu are
// all pinned to the bottom, where the send-to row now lives: each must clear it.
const clearsRow = (page, selector) => page.evaluate((sel) => {
  const over = document.querySelector(sel).getBoundingClientRect();
  const row = document.querySelector(".qt-row").getBoundingClientRect();
  const to = document.querySelector(".qt-row .qt-to").getBoundingClientRect();
  const hit = document.elementFromPoint(to.left + to.width / 2, to.top + to.height / 2);
  return { gap: row.top - over.bottom, buttonOnTop: !!hit?.closest(".qt-to") };
}, selector);

test("reader quote: phone bottom overlays stay clear of the send-to row", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 390, height: 844 }, true);
    const page = h.page;
    try {
      await openReader(h, origin, "match");
      await page.evaluate(() => {
        const range = document.createRange();
        range.selectNodeContents(document.querySelector('#fv-body .fv-line[data-source-line="3"] .fv-code-text'));
        getSelection().removeAllRanges();
        getSelection().addRange(range);
      });
      await page.waitForSelector(".qt-row:not([hidden])", { timeout: 3000 });
      const bar = ".qbar:not(.chat-quote-bar)";
      await page.waitForSelector(bar + ":not([hidden])", { timeout: 3000 });
      let r = await clearsRow(page, bar);
      assert.ok(r.gap >= 0 && r.buttonOnTop, `selection bar clears the row: ${JSON.stringify(r)}`);
      await page.locator(bar + " .q-main").click();
      await page.waitForSelector(".toast.for-file", { timeout: 3000 });
      r = await clearsRow(page, ".toast.for-file");
      assert.ok(r.gap >= 0 && r.buttonOnTop, `toast clears the row: ${JSON.stringify(r)}`);
      await page.locator(".qt-row .qt-to").click();
      await page.waitForSelector(".qt-menu:not([hidden])", { timeout: 3000 });
      r = await clearsRow(page, ".qt-menu");
      assert.ok(r.gap >= 0, `menu clears the row: ${JSON.stringify(r)}`);
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});
