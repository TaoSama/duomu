// A conversation that cannot be read stays open on a phone, says why, and opens on 重试.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const ORIGIN = "http://collie-test.local";
const LAST_FETCH_SCRIPT = "machine-monitor-demo.js"; // the last demo script to wrap window.fetch

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page: conversation reads fail while window.convDown is set. The preview still answers.
function failConvReads() {
  const demoFetch = window.fetch;
  window.convDown = false;
  window.convReads = 0;
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname === "/api/inbox/conv" && !url.searchParams.has("preview") && (init?.method || "GET") === "GET") {
      window.convReads++;
      if (window.convDown) return new Response(JSON.stringify({ error: "网关超时" }), { status: 504, headers: { "Content-Type": "application/json" } });
    }
    return demoFetch(input, init);
  };
}

test("a failed read keeps the conversation open with its reason, and 重试 opens it", async (t) => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${failConvReads})();`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.addStyleTag({ content: ".demo-badge { display: none; }" }); // only the demo has it
  const row = page.locator('#inbox-rows .inbox-row[data-conv^="larkx:"]:not([data-conv^="larkx:doc:"])').first();
  await row.waitFor({ state: "visible" });
  await page.evaluate(() => { window.convDown = true; window.convReads = 0; });
  await row.click();

  const retry = page.locator("#inbox-detail [data-conv-retry]");
  await retry.waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => window.convReads), 2, "it is tried once more by itself");
  assert.equal(await page.locator("#inbox-detail .conv-banner.warn span").textContent(), "网关超时");
  assert.ok((await page.locator("#inbox-detail .conv-title-name").textContent()).trim());
  const box = await retry.boundingBox();
  assert.ok(box.x + box.width <= 390 && box.y + box.height <= 844, "the button is on the screen");
  if (process.env.COLLIE_TEST_SHOTS) await page.screenshot({ path: path.join(process.env.COLLIE_TEST_SHOTS, "inbox-load-failure.png") });

  await page.evaluate(() => { window.convDown = false; });
  await retry.click();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
  assert.equal(await retry.count(), 0);

  // A poll that fails later leaves the messages and the text being written alone.
  await page.evaluate(() => { window.convDown = true; window.convReads = 0; });
  const input = page.locator("#inbox-detail [data-conv-input]");
  const typed = await input.count() ? "写到一半" : "";
  if (typed) await input.fill(typed);
  await page.waitForFunction(() => window.convReads > 0);
  assert.ok(await page.locator("#inbox-detail .conv-msgs [data-msg-id]").count());
  if (typed) assert.equal(await input.inputValue(), typed);
});
