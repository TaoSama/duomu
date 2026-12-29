// What a page says while it loads or cannot reach the hub:
// - a lost connection reads in the page's language, not the browser's "Failed to fetch"
// - the knowledge base shows it is loading instead of a blank page
// - an ended session that failed to load can be retried in place
// - the knowledge map opens without a blank side while the other side is cut off
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const PHONE = { width: 390, height: 844, mobile: true };
const FOLDABLE = { width: 710, height: 790, mobile: true };
const LOST = { "zh-CN": "连不上 hub，请检查网络后重试", "en-US": "Can't reach the hub. Check your connection and try again" };
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

// Start on a page that needs nothing, break the API, then open the page under test.
async function withPage(options, hash, mode, run) {
  const { context, page } = await openDemoPage(browser, { ...options, hash: "#/changelog" });
  page.setDefaultTimeout(8000);
  try {
    await page.evaluate((state) => {
      const real = window.fetch;
      window.apiMode = state;
      window.fetch = async (...args) => {
        if (!String(args[0]?.url || args[0]).includes("/api/") || window.apiMode === "up") return real(...args);
        if (window.apiMode === "lost") throw new TypeError("Failed to fetch");
        return new Promise(() => {});
      };
    }, mode);
    await page.evaluate((to) => { location.hash = to; }, hash);
    await run(page);
  } finally { await context.close(); }
}

for (const [locale, text] of Object.entries(LOST)) {
  test(`${locale}: a lost connection reads in the page's language`, () => withPage({ ...PHONE, locale }, "#/auto/kb", "lost", async (page) => {
    await page.locator("#auto-body .kb-empty").getByText(text, { exact: true }).waitFor({ state: "visible" });
    assert.equal(await page.getByText("Failed to fetch").filter({ visible: true }).count(), 0);
  }));
}

test("the knowledge base shows that it is loading", () => withPage(PHONE, "#/auto/kb", "loading", async (page) => {
  await page.locator('#auto-body [role="status"]').first().waitFor({ state: "visible" });
}));

test("an ended session can be retried in place", () => withPage(PHONE, "#/h/h2", "lost", async (page) => {
  const retry = page.locator("#x-thread .thread-empty button");
  await retry.waitFor({ state: "visible" });
  await page.evaluate(() => { window.apiMode = "up"; });
  await retry.click();
  await retry.waitFor({ state: "detached" });
  assert.equal(await page.getByText(LOST["zh-CN"]).filter({ visible: true }).count(), 0);
}));

for (const shape of [PHONE, FOLDABLE]) {
  test(`${shape.width}px: the knowledge map uses the width it has`, () => withPage(shape, "#/auto/kb/map", "up", async (page) => {
    await page.locator("svg[data-map] .kbm-node").first().waitFor({ state: "visible" });
    await page.waitForTimeout(400);
    const { left, right } = await page.evaluate(() => {
      const host = document.querySelector("#kb-map-canvas").getBoundingClientRect();
      const boxes = [...document.querySelectorAll("svg[data-map] .kbm-node")].map((el) => el.getBoundingClientRect());
      return { left: Math.min(...boxes.map((b) => b.left)) - host.left, right: host.right - Math.max(...boxes.map((b) => b.right)) };
    });
    const blank = 40;
    assert.ok(!(left > blank && right < 0) && !(right > blank && left < 0), JSON.stringify({ left, right }));
  }));
}
