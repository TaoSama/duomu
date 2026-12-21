import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM;
const require = createRequire(import.meta.url);
const selectors = ["#side-search-fulltext", "#side-select-btn", "#side-batch-read"];

async function withSidebar(run, options = {}) {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true });
  try {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      locale: "zh-CN",
      serviceWorkers: "block",
      ...options,
    });
    await installDemoRoute(context);
    const page = await context.newPage();
    await page.goto("http://collie-test.local/#/");
    await page.waitForSelector("#side-groups .item[data-row]");
    await run(page);
  } finally {
    await browser.close();
  }
}

test("sidebar full-text search uses the matching Lucide icon and button size", { skip: !executablePath }, async () => {
  for (const [width, height, mobile] of [[1440, 900, false], [390, 844, true]]) {
    await withSidebar(async (page) => {
      const buttons = page.locator(selectors.join(","));
      assert.deepEqual(await buttons.evaluateAll((els) => els.map((el) => el.id)), selectors.map((s) => s.slice(1)));
      const icon = page.locator("#side-search-fulltext svg");
      assert.equal(await icon.count(), 1, "the search button has an SVG");
      assert.equal(await icon.getAttribute("viewBox"), "0 0 24 24");
      assert.equal(await icon.locator('path[d="M21 5H3"]').count(), 1, "text-search glyph");
      assert.equal(await icon.locator('circle[cx="17"][cy="15"][r="3"]').count(), 1, "text-search lens");
      const metrics = await buttons.evaluateAll((els) => els.map((el) => {
        const svg = getComputedStyle(el.querySelector("svg"));
        return [el.offsetWidth, el.offsetHeight, svg.width, svg.height, svg.stroke, svg.strokeWidth];
      }));
      assert.equal(metrics[0][0], mobile ? 44 : 32);
      assert.equal(metrics[0][1], mobile ? 44 : 32);
      assert.deepEqual(metrics[0], metrics[1]);
      assert.deepEqual(metrics[0], metrics[2]);
    }, { viewport: { width, height }, isMobile: mobile, hasTouch: mobile });
  }
});

test("each sidebar search action has a labeled, viewport-safe tooltip", { skip: !executablePath }, async () => {
  await withSidebar(async (page) => {
    for (const selector of selectors) {
      const button = page.locator(selector);
      const description = await button.getAttribute("aria-describedby");
      assert.ok(description);
      const tooltip = page.locator(`#${description}[role="tooltip"]`);
      assert.ok(await button.getAttribute("aria-label"));
      assert.equal(await button.getAttribute("title"), null, "only the styled tooltip is used");
      assert.equal(await tooltip.isVisible(), false);
      await button.hover();
      await tooltip.waitFor({ state: "visible" });
      const tip = await tooltip.boundingBox();
      const trigger = await button.boundingBox();
      assert.ok(tip.y >= trigger.y + trigger.height, "tooltip opens below its trigger");
      assert.ok(tip.x >= 0 && tip.x + tip.width <= page.viewportSize().width);
      assert.ok(tip.y + tip.height <= page.viewportSize().height);
      const withinScroller = await tooltip.evaluate((el) => {
        const tipRect = el.getBoundingClientRect();
        const scrollRect = el.closest(".side-scroll").getBoundingClientRect();
        return tipRect.left >= scrollRect.left && tipRect.right <= scrollRect.right && tipRect.bottom <= scrollRect.bottom;
      });
      assert.ok(withinScroller, "the sidebar scroll container does not clip the tooltip");
      await page.mouse.move(0, 0);
      await tooltip.waitFor({ state: "hidden" });
    }
    await page.locator("#side-search-input").focus();
    await page.keyboard.press("Tab");
    await page.locator("#side-search-fulltext-tip").waitFor({ state: "visible" });
  });
});

test("sidebar tooltips leave the toolbar and session list fixed when swept or focused", { skip: !executablePath }, async () => {
  for (const [width, locale] of [[1440, "zh-CN"], [960, "zh-CN"], [960, "en-US"]]) {
    await withSidebar(async (page) => {
      const layout = () => page.locator(".side-filter-row, #side-groups, #side-groups .item[data-row]")
        .evaluateAll((els) => els.map((el) => el.getBoundingClientRect().y));
      const start = await layout();
      const buttons = selectors.map((selector) => page.locator(selector));
      const tooltips = await Promise.all(buttons.map(async (button) =>
        page.locator(`#${await button.getAttribute("aria-describedby")}`)));
      const boxes = await Promise.all(buttons.map((button) => button.boundingBox()));
      const y = boxes[0].y + boxes[0].height / 2;

      for (const [index, box] of boxes.entries()) {
        if (index) {
          const previous = boxes[index - 1];
          await page.mouse.move((previous.x + previous.width + box.x) / 2, y);
          assert.deepEqual(await layout(), start, `${width} ${locale}: gap ${index}`);
          for (const tooltip of tooltips) assert.equal(await tooltip.isVisible(), false);
        }
        await page.mouse.move(box.x + box.width / 2, y);
        assert.equal(await tooltips[index].isVisible(), true);
        assert.deepEqual(await layout(), start, `${width} ${locale}: hover ${selectors[index]}`);
      }

      await page.mouse.move(0, y);
      assert.deepEqual(await layout(), start, `${width} ${locale}: mouse leaves the buttons`);
      await page.locator("#side-search-input").focus();
      for (const [index, tooltip] of tooltips.entries()) {
        await page.keyboard.press("Tab");
        assert.equal(await tooltip.isVisible(), true);
        assert.deepEqual(await layout(), start, `${width} ${locale}: focus ${selectors[index]}`);
      }

      await buttons[0].click();
      await page.locator("#duomu-tsearch").waitFor({ state: "visible" });
      const searchTip = tooltips[0];
      await searchTip.waitFor({ state: "visible" });
      assert.equal(await searchTip.evaluate((el) => {
        const style = getComputedStyle(el);
        const verticalInsets = ["paddingTop", "paddingBottom", "borderTopWidth", "borderBottomWidth"];
        const singleLineHeight = verticalInsets.reduce((sum, name) => sum + parseFloat(style[name]), parseFloat(style.lineHeight));
        return el.getBoundingClientRect().height <= singleLineHeight;
      }), true, `${width} ${locale}: expanded search tooltip fits on one line`);
      assert.deepEqual(await layout(), start, `${width} ${locale}: expanded search tooltip`);
    }, { viewport: { width, height: 900 }, locale });
  }
});

test("full-text search toggles by mouse and keyboard and restores focus", { skip: !executablePath }, async () => {
  await withSidebar(async (page) => {
    const button = page.locator("#side-search-fulltext");
    const search = page.locator("#duomu-tsearch");
    const input = search.locator('input[type="search"]');
    await button.click();
    await search.waitFor({ state: "visible" });
    assert.equal(await input.evaluate((el) => el === document.activeElement), true);
    await button.click();
    assert.equal(await search.isVisible(), false, "second click closes search");
    assert.equal(await button.getAttribute("aria-expanded"), "false");
    assert.equal(await button.getAttribute("aria-pressed"), "false");
    assert.equal(await button.evaluate((el) => el === document.activeElement), true);

    await button.press("Enter");
    await search.waitFor({ state: "visible" });
    assert.equal(await button.getAttribute("aria-expanded"), "true");
    assert.equal(await button.getAttribute("aria-pressed"), "true");
    await button.press("Space");
    assert.equal(await search.isVisible(), false, "Space closes search from the same button");
    assert.equal(await button.evaluate((el) => el === document.activeElement), true);

    await page.keyboard.press("Control+Shift+F");
    await search.waitFor({ state: "visible" });
    assert.equal(await button.getAttribute("aria-expanded"), "true");
    await page.keyboard.press("Escape");
    assert.equal(await search.isVisible(), false);
    assert.equal(await button.getAttribute("aria-expanded"), "false");
  });
});

test("the sidebar icon also toggles full-text search on a narrow touch screen", { skip: !executablePath }, async () => {
  await withSidebar(async (page) => {
    const button = page.locator("#side-search-fulltext");
    const search = page.locator("#duomu-tsearch");
    await button.tap();
    await search.waitFor({ state: "visible" });
    assert.equal(await button.isVisible(), true, "the same icon stays available while search is open");
    assert.equal(await button.getAttribute("aria-expanded"), "true");
    await button.tap();
    assert.equal(await search.isVisible(), false);
    assert.equal(await button.getAttribute("aria-expanded"), "false");
    assert.equal(await button.evaluate((el) => el === document.activeElement), true);
  }, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
});
