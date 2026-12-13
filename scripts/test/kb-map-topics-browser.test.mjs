// The knowledge map's topics view in a real browser: double click, arrow keys and focus across redraws, the view
// switch, the panel's width threshold and the phone toggle target, on docs/demo. Opt-in: set COLLIE_TEST_PLAYWRIGHT
// to the playwright package (and COLLIE_TEST_CHROMIUM to a browser binary if needed).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

async function withPage(browser, options, fn) {
  const { context, page } = await openDemoPage(browser, { hash: "#/auto/kb/map", ...options });
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  try {
    await page.waitForSelector("svg[data-map] [data-kbm-node]");
    await fn(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

const expanded = (page, id) => page.getAttribute(`[data-kbm-node="${id}"]`, "aria-expanded");
const focusedId = (page) => page.evaluate(() => document.activeElement?.getAttribute("data-kbm-node") || document.activeElement?.tagName);

test("topics map keeps nodes, focus and the view across clicks, keys and the view switch", { skip: !playwrightPath, timeout: 120000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    await withPage(browser, { width: 1440, height: 900 }, async (page) => {
      // Open the first closed subtopic, then a double click on it closes it and another opens it again.
      const toggle = page.locator('[data-kbm-toggle][aria-label^="展开"]').first();
      const id = await toggle.getAttribute("data-kbm-toggle");
      await toggle.click();
      assert.equal(await expanded(page, id), "true");
      await page.dblclick(`[data-kbm-node="${id}"]`);
      assert.equal(await expanded(page, id), "false", "a double click on an open subtopic closes it");
      await page.dblclick(`[data-kbm-node="${id}"]`);
      assert.equal(await expanded(page, id), "true");
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true", "and selects it");

      // Left closes, Right opens again, and the focus stays on the node through both redraws.
      await page.focus(`[data-kbm-node="${id}"]`);
      await page.keyboard.press("ArrowLeft");
      assert.equal(await expanded(page, id), "false");
      assert.equal(await focusedId(page), id);
      await page.keyboard.press("ArrowRight");
      assert.equal(await expanded(page, id), "true");
      assert.equal(await focusedId(page), id);

      // Picking the view shown keeps the zoom; leaving and coming back starts with the root selected.
      await page.click("#kb-z-in");
      const zoom = await page.textContent("#kb-zoom-label");
      await page.click('[data-kb-map-mode="topics"]');
      assert.equal(await page.textContent("#kb-zoom-label"), zoom);
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true");
      await page.click('[data-kb-map-mode="tree"]');
      await page.click('[data-kb-map-mode="topics"]');
      await page.waitForSelector("svg[data-map] [data-kbm-node]");
      assert.equal(await page.locator('svg[data-map] [aria-pressed="true"]').count(), 1);
      assert.match(await page.locator('svg[data-map] [aria-pressed="true"]').getAttribute("aria-label"), / · /);
      assert.equal(await page.locator(`[data-kbm-node="${id}"][aria-pressed="true"]`).count(), 0);
    });

    await withPage(browser, { width: 900, height: 800 }, async (page) => {
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector("#kb-map-inspector")).display), "none", "no panel below 1024px");
    });

    await withPage(browser, { width: 390, height: 844, mobile: true }, async (page) => {
      const sizes = await page.$$eval("[data-kbm-toggle] .kbm-toggle-hit", (els) => els.map((e) => { const r = e.getBoundingClientRect(); return [r.width, r.height]; }));
      assert.ok(sizes.length);
      for (const [w, h] of sizes) assert.ok(w >= 43.5 && h >= 43.5, `toggle target ${w}×${h}`);
      // A tap on a toggle's button toggles it; a tap just off the button, on its own node's shape, picks the node.
      const toggle = page.locator('[data-kbm-toggle][aria-label^="展开"]').first();
      const id = await toggle.getAttribute("data-kbm-toggle");
      await toggle.locator("rect:not(.kbm-toggle-hit)").tap();
      assert.equal(await expanded(page, id), "true");
      const node = await page.locator(`[data-kbm-node="${id}"] rect`).first().boundingBox();
      const button = await toggle.locator("rect:not(.kbm-toggle-hit)").boundingBox();
      const onNode = button.x > node.x ? node.x + node.width - 2 : node.x + 2;
      await page.touchscreen.tap(onNode, node.y + node.height / 2);
      assert.equal(await expanded(page, id), "true");
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true");
    });
  } finally {
    await browser.close();
  }
});
