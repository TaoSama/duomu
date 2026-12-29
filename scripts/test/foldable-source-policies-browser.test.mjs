// Source policies stay complete beside an open sidebar on an unfolded phone.
// - every field and the delete button of a policy are inside the card
// - a wide page keeps the policy on one line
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

async function measure({ expand, ...shape }) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: "#/auto/hooks" });
  try {
    page.setDefaultTimeout(8000);
    await page.locator("#policies .policy").first().waitFor();
    if (expand) {
      await page.locator(".sidebar-toggle").click();
      await page.waitForFunction(() => document.querySelector(".sidebar-toggle").getAttribute("aria-expanded") === "true");
    }
    return await page.locator("#policies").evaluate((list) => {
      const card = list.getBoundingClientRect();
      return [...list.querySelectorAll(".policy")].map((row) => {
        const fields = [...row.children].filter((field) => field.checkVisibility()).map((field) => field.getBoundingClientRect());
        return {
          inside: fields.every((field) => field.left >= card.left && field.right <= card.right),
          lines: new Set(fields.map((field) => Math.round(field.top + field.height / 2))).size,
        };
      });
    });
  } finally { await context.close(); }
}

for (const width of [610, 710]) {
  test(`${width}px with the sidebar open keeps every policy field in the card`, async () => {
    const rows = await measure({ width, height: 790, mobile: true, expand: true });
    assert.ok(rows.length);
    for (const row of rows) assert.deepEqual(row, { inside: true, lines: 2 });
  });
}

test("a wide page keeps a policy on one line", async () => {
  for (const row of await measure({ width: 1440, height: 900 })) assert.deepEqual(row, { inside: true, lines: 1 });
});
