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

for (const viewport of [
  { width: 1440, height: 900 },
  { width: 390, height: 844, mobile: true },
]) {
  test(`topics map retries a partial portrait response at ${viewport.width}px`,
    { skip: !playwrightPath, timeout: 20000 }, async (t) => {
      const { chromium } = createRequire(import.meta.url)(playwrightPath);
      const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
      try {
        const { page } = await openDemoPage(browser, viewport);
        page.setDefaultTimeout(3500);
        const errors = [];
        page.on("pageerror", (error) => errors.push(error.message));
        page.on("console", (event) => { if (event.type() === "error") errors.push(event.text()); });
        await page.evaluate(() => {
          const fetchDemo = window.fetch;
          let reads = 0;
          window.fetch = async (input, options) => {
            const response = await fetchDemo(input, options);
            if (new URL(input, location.href).pathname !== "/api/kb/map") return response;
            const data = await response.json();
            document.body.dataset.mapFixtureReads = String(++reads);
            const source = data.topics[0].links[0];
            source.portrait = reads === 1 ? {} : { avatar: "/icon.svg", chat_kind: "group" };
            return new Response(JSON.stringify({ ...data, ...(reads === 1 ? { partial: true } : {}) }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          };
          location.hash = "#/auto/kb/map";
        });

        const selectPoint = async () => {
          const group = page.locator('[data-kbm-node][aria-label="判定 · 2"]');
          await group.press("ArrowRight");
          const point = page.locator('[data-kbm-node][aria-label$="：置顶档案不淡出"], [data-kbm-node][aria-label$=": 置顶档案不淡出"]');
          await point.press("Enter");
          await page.locator(".kbm-point-h").getByText("置顶档案不淡出", { exact: true }).waitFor({ state: "attached" });
          assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
        };
        const switchMode = (mode) => page.locator(`[data-kb-map-mode="${mode}"]`).click();
        const avatar = page.locator('.kbm-sources .inbox-ava img[src="/icon.svg"]');
        await selectPoint();
        assert.equal(await avatar.count(), 0);
        await switchMode("tree");
        await switchMode("topics");
        await selectPoint();
        await avatar.waitFor({ state: viewport.mobile ? "attached" : "visible" });
        await page.waitForFunction(() => document.querySelector('.kbm-sources img[src="/icon.svg"]')?.naturalWidth > 0);
        await switchMode("tree");
        await switchMode("topics");
        await selectPoint();
        assert.equal(await page.locator("body").getAttribute("data-map-fixture-reads"), "2");
        assert.equal(await avatar.count(), 1);
        assert.deepEqual(errors, []);
        t.diagnostic("initial map usable without portrait, same-page retry loaded actual image, complete response reused, 0 errors and 0 overflow");
      } finally {
        await browser.close();
      }
    });
}
