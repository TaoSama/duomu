// Layout of 定时, 记忆, 电脑 and the pages of 接入: contents come first, rows
// that fit keep one line, and small links take a whole finger.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const HIT_MIN = 44;

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openAt(t, hash, { width = 360, height = 800, lang = "zh" } = {}) {
  const touch = width <= 1000;
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((value) => localStorage.setItem("duomu.lang", JSON.stringify(value)), lang);
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.goto("http://collie-test.local/" + hash, { waitUntil: "load" });
  return page;
}

// The selectors in page order, top to bottom.
const inOrder = (page, selectors) => page.evaluate((list) => {
  const tops = list.map((selector) => document.querySelector(selector).getBoundingClientRect().top);
  return tops.every((top, i) => !i || top > tops[i - 1]);
}, selectors);
const middles = (locator) => locator.evaluateAll((nodes) => nodes.map((node) => {
  const box = node.getBoundingClientRect();
  return box.top + box.height / 2;
}));
const oneLine = (values) => Math.max(...values) - Math.min(...values) <= 2;
const hitHeight = (locator) => locator.evaluate((node) => {
  const after = getComputedStyle(node, "::after");
  return node.getBoundingClientRect().height - parseFloat(after.top) - parseFloat(after.bottom);
});

test("timers lead with the list, and Edit brings the form into view", async (t) => {
  for (const width of [360, 1440]) {
    const page = await openAt(t, "#/wb/_/timers", { width });
    await page.locator("[data-edit-timer]").first().waitFor();
    assert.ok(await inOrder(page, ["#auto-body > .panel-intro", ".tm-filter-bar", "[data-edit-timer]", "#timer-form"]));
    await page.locator("[data-edit-timer]").first().click();
    await page.waitForFunction(() => {
      const box = document.querySelector("#timer-form textarea").getBoundingClientRect();
      return box.top > 0 && box.bottom < innerHeight;
    });
    assert.ok(await page.locator("#timer-form").getAttribute("data-edit-id"));
  }
});

test("memory leads with the search and its contents, and keeps the explanation", async (t) => {
  const page = await openAt(t, "#/wb/_/memory");
  await page.locator('[data-path="instructions.md"]').waitFor();
  assert.ok(await inOrder(page, [".mem-search-bar", '[data-path^="tasks/"]', '[data-path="instructions.md"]',
    '[data-act="dream-now"]', ".mem-meter", '[data-path="tasks/done/"]', ".mem-view-body > .panel-intro"]));
  assert.ok(await hitHeight(page.locator("summary.mem-h").first()) >= HIT_MIN);
});

test("the title of a page in the workbench starts where its contents do", async (t) => {
  for (const [hash, view, body] of [["#/wb/_/timers", "#v-auto", ".tm-filter-bar"], ["#/wb/_/memory", "#v-auto", ".mem-search-bar"], ["#/wb/_/machines", "#v-devices", ".mc-ver-bar"]]) {
    for (const width of [712, 1440]) {
      const page = await openAt(t, hash, { width });
      await page.locator(body).waitFor();
      const [title, contents] = await Promise.all([page.locator(`${view} > .d-head .d-name`).boundingBox(), page.locator(body).boundingBox()]);
      assert.ok(Math.abs(title.x - contents.x) <= 1, `${hash}@${width}: ${title.x} ${contents.x}`);
      await page.context().close();
    }
  }
});

test("computer cards keep their buttons on one line", async (t) => {
  for (const [width, lang] of [[360, "zh"], [360, "en"], [712, "zh"], [712, "en"]]) {
    const page = await openAt(t, "#/wb/_/machines", { width, lang });
    const foot = page.locator(".mc-f").first();
    await foot.waitFor();
    assert.ok(oneLine(await middles(foot.locator("> button"))), `${width}/${lang}`);
    if (width === 360) assert.ok(oneLine(await middles(page.locator(".mc-tok-lbl, .mc-tok-go"))), "the usage link sits beside the number");
    await page.context().close();
  }
});

test("extension pages: heads keep one line and the way back takes a finger", async (t) => {
  for (const lang of ["zh", "en"]) {
    for (const [id, head] of [["small-model", "[data-sm-root] > .card-h > *"], ["prompt-buttons", "[data-pb-defaults-card] .pb-h-acts > *"]]) {
      const page = await openAt(t, `#/auto/hooks/ext/${id}`, { lang });
      await page.locator(head).first().waitFor();
      assert.ok(oneLine(await middles(page.locator(head))), `${id}/${lang}`);
      assert.ok(await hitHeight(page.locator(".sub-back")) >= HIT_MIN);
      await page.context().close();
    }
  }
});
