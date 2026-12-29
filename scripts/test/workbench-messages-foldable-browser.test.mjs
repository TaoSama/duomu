// Workbench messages where the list and a conversation cannot sit side by side (up to 960px):
// the list fills the page, a conversation covers it with a readable title, Back returns to the list.
// Wider, both columns stay and the first conversation is previewed.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function openMessages(shape) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: "#/wb/_/messages" });
  page.setDefaultTimeout(8000);
  await page.locator("#wb-messages .inbox-item").first().waitFor({ state: "visible" });
  const width = (selector) => page.locator(selector).first().evaluate((el) => el.getBoundingClientRect().width);
  return { context, page, width };
}

for (const shape of [{ width: 710, height: 790, mobile: true }, { width: 884, height: 780, mobile: true }]) {
  test(`${shape.width}px foldable: one column, and Back returns to the list`, async () => {
    const { context, page, width } = await openMessages(shape);
    try {
      const split = await width("#wb-messages .inbox-split");
      assert.ok(await width("#wb-messages .inbox-col") >= split - 1, "the list fills the page");
      await page.locator("#wb-messages .inbox-item").first().click();
      await page.locator("#inbox-detail .conv-title-name").waitFor({ state: "visible" });
      assert.ok(await width("#inbox-detail") >= split - 1, "the conversation fills the page");
      // A preview card comes first; the title has to fit beside the actions of the real one.
      await page.waitForFunction(() => {
        const title = document.querySelector("#inbox-detail [data-conv-id] .conv-title-name");
        return title?.clientWidth > 0 && title.clientWidth >= title.scrollWidth;
      });
      await page.evaluate(() => history.back());
      await page.locator("#wb-messages .inbox-item").first().waitFor({ state: "visible" });
      assert.equal(await page.evaluate(() => location.hash), "#/wb/_/messages");
    } finally { await context.close(); }
  });
}

test("a conversation switched while unfolded leaves one step after folding again", async () => {
  const folded = { width: 710, height: 790 };
  const { context, page } = await openMessages({ ...folded, mobile: true });
  try {
    const step = () => page.evaluate(() => history.state.duomuIdx);
    const rows = page.locator("#wb-messages .inbox-row");
    const title = page.locator("#inbox-detail .conv-title-name");
    const start = await step();
    await rows.nth(0).click();
    await title.waitFor({ state: "visible" });
    const first = await title.textContent();
    await page.setViewportSize({ width: 1100, height: 800 });
    await rows.nth(1).click();
    await page.waitForFunction((name) => document.querySelector("#inbox-detail .conv-title-name")?.textContent !== name, first);
    await page.setViewportSize(folded);
    await page.locator("#inbox-detail .conv-back").click();
    await rows.first().waitFor({ state: "visible" });
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, start);
    assert.equal(await page.locator("#inbox-detail .conv-title-name").filter({ visible: true }).count(), 0);
  } finally { await context.close(); }
});

test("desktop keeps both columns and previews the first conversation", async () => {
  const { context, page, width } = await openMessages({ width: 1440, height: 900 });
  try {
    await page.locator("#inbox-detail .conv-title-name").waitFor({ state: "visible" });
    assert.equal(await width("#wb-messages .inbox-col"), 372);
    assert.ok(await width("#inbox-detail") > 372);
  } finally { await context.close(); }
});
