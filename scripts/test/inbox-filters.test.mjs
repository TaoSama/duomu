import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";
import { assertTappable } from "./touch-hit-assert.mjs";

const endpoint = process.env.COLLIE_TEST_CDP;
const origin = "https://collie-inbox-filter-test.example";
const types = { html: "text/html", js: "text/javascript", css: "text/css", svg: "image/svg+xml", png: "image/png", woff2: "font/woff2" };

function pollFixture() {
  const demoFetch = window.fetch;
  window.fetch = async (input, init) => {
    const response = await demoFetch(input, init);
    if (!window.pinInboxFixture || new URL(input, location.href).pathname !== "/api/inbox") return response;
    const data = await response.json();
    const first = data.convs.find((c) => c.ext === "larkx" && !c.hidden);
    first.pinned = true;
    return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  };
}

async function openInbox(context) {
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const path = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    const contentType = types[path.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(path) || path.includes("..")) return route.fulfill({ status: 404 });
    try {
      const body = await readFile(new URL("../../docs/demo/" + path, import.meta.url));
      return route.fulfill({
        contentType: contentType + "; charset=utf-8",
        body: path === "demo.js" ? body.toString() + "\n(" + pollFixture.toString() + ")();" : body,
      });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  await page.goto(origin + "/#/auto");
  await page.locator("[data-inbox-filters=larkx][data-overflow-right]").waitFor();
  return page;
}

async function checkLayout(page) {
  const chips = page.locator(".inbox-filter-rail .inbox-chips");
  assert.deepEqual(await chips.locator("button").evaluateAll((buttons) => buttons.map((b) => b.dataset.inboxSub)),
    ["", "pinned", "unread", "dm", "at", "group", "doc"]);
  assert.equal(await chips.locator("button").evaluateAll((buttons) => new Set(buttons.map((b) => b.offsetTop)).size), 1);
  const readAll = page.locator(".inbox-search-actions .inbox-read-all");
  assert.equal(await readAll.locator("span").innerText(), "全部已读");
  assert.equal(await readAll.locator("svg").count(), 1);
  assert(await page.locator("#auto-body").evaluate((body) => body.scrollWidth <= body.clientWidth));
  return { chips, readAll };
}

test("inbox filters scroll without moving the bulk read action", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  t.after(() => browser.close());
  const opts = { locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" };

  await t.test("desktop arrows, wheel, drag, keyboard and selection redraw", async (subtest) => {
    const context = await browser.newContext({ ...opts, viewport: { width: 1440, height: 900 } });
    subtest.after(() => context.close());
    const page = await openInbox(context);
    const { chips, readAll } = await checkLayout(page);
    const rail = page.locator("[data-inbox-filters]");
    const left = page.getByRole("button", { name: "向左滚动筛选" });
    const right = page.getByRole("button", { name: "向右滚动筛选" });
    const fixed = await readAll.boundingBox();
    const scrollLeft = () => chips.evaluate((node) => node.scrollLeft);
    // The arrows update on the scroll event, a frame after the click that moved the row.
    const arrowsSynced = () => page.waitForFunction(() => {
      const row = document.querySelector("[data-inbox-filters]"), node = row.querySelector(".inbox-chips");
      return row.hasAttribute("data-overflow-left") === node.scrollLeft > 1 &&
        row.hasAttribute("data-overflow-right") === node.scrollLeft < node.scrollWidth - node.clientWidth - 1;
    });

    assert.equal(await left.getAttribute("aria-disabled"), "true");
    await right.click();
    await rail.and(page.locator("[data-overflow-left]")).waitFor();
    while (await right.isEnabled()) {
      const before = await scrollLeft();
      await right.click();
      assert((await scrollLeft()) > before);
      await arrowsSynced();
    }
    assert.deepEqual(await readAll.boundingBox(), fixed);
    while (await left.isEnabled()) {
      const before = await scrollLeft();
      await left.click();
      assert((await scrollLeft()) < before);
      await arrowsSynced();
    }
    assert.equal(await scrollLeft(), 0);

    const box = await chips.boundingBox();
    await page.mouse.move(box.x + 145, box.y + box.height / 2);
    await page.mouse.wheel(0, 105);
    await rail.and(page.locator("[data-overflow-left]")).waitFor();
    assert((await scrollLeft()) > 0);
    await chips.evaluate((node) => { node.scrollLeft = 0; });
    await page.mouse.down();
    await page.mouse.move(box.x + 30, box.y + box.height / 2, { steps: 8 });
    await page.mouse.up();
    assert((await scrollLeft()) > 80);
    assert.equal(await chips.locator("[aria-current]").getAttribute("data-inbox-sub"), "");

    await chips.locator("button").first().focus();
    await page.keyboard.press("End");
    const doc = chips.locator('[data-inbox-sub="doc"]');
    assert(await doc.evaluate((node) => node === document.activeElement));
    const before = await scrollLeft();
    await page.keyboard.press("Enter");
    await doc.and(page.locator('[aria-current="true"]')).waitFor();
    assert.equal(await scrollLeft(), before);
    assert(await doc.evaluate((node) => node === document.activeElement));

    const search = page.getByRole("searchbox", { name: "搜索会话" });
    await search.fill("值班");
    await page.evaluate(() => { window.pinInboxFixture = true; });
    await chips.locator('[data-inbox-sub="pinned"] .inbox-nav-n').getByText("1", { exact: true }).waitFor({ state: "attached" });
    assert.equal(await scrollLeft(), before);
    assert(await search.evaluate((node) => node === document.activeElement));
    assert.equal(await search.inputValue(), "值班");

    await page.getByRole("button", { name: /^微信/ }).click();
    await page.locator("[data-inbox-filters=wechat]").waitFor();
    assert.equal(await chips.locator("button").count(), 3);
    assert(await right.isHidden());
  });

  await t.test("mobile touch gesture reaches the last filter", async (subtest) => {
    const context = await browser.newContext({ ...opts, viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
    subtest.after(() => context.close());
    const page = await openInbox(context);
    const { chips, readAll } = await checkLayout(page);
    await assertTappable(readAll, "mark all read");
    assert(await page.getByRole("button", { name: "向右滚动筛选", includeHidden: true }).isHidden());
    const box = await chips.boundingBox(), x = box.x + box.width - 44, y = box.y + box.height / 2;
    const cdp = await context.newCDPSession(page);
    // One swipe is shorter than the row, and how far the row glides on after it depends on
    // how fast the events arrive. Two swipes cover the row without that.
    for (let swipe = 0; swipe < 2; swipe++) {
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
      for (let i = 1; i <= 10; i++) {
        await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x: x - 26 * i, y }] });
      }
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
    await page.locator("[data-inbox-filters][data-overflow-left]:not([data-overflow-right])").waitFor();
    const doc = chips.locator('[data-inbox-sub="doc"]');
    await doc.tap();
    await doc.and(page.locator('[aria-current="true"]')).waitFor();
    assert(await page.locator("[data-inbox-filters][data-overflow-left]").isVisible());
  });
});
