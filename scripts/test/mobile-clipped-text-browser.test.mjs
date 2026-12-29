// Text and fields that a small screen used to cut off:
// - a phone on its side still names what each pending item is about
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

async function withPage(shape, hash, run) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash });
  page.setDefaultTimeout(8000);
  try { await run(page); } finally { await context.close(); }
}

test("a phone on its side names each pending item", () => withPage({ width: 844, height: 390, mobile: true }, "#/collie", async (page) => {
  await page.locator("#pending-bar .pending-main").click();
  const titles = page.locator("#pending-list .pending-sum");
  await titles.first().waitFor({ state: "visible" });
  assert.ok((await titles.evaluateAll((list) => list.map((el) => el.clientWidth))).every((width) => width > 100));
}));
