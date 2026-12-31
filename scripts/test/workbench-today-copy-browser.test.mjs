// The Today page says each thing once, in both languages.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute, startAtNoon } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, width, height, lang, failFeed = false) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: width < 760, isMobile: width < 600, serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await startAtNoon(context);
  await installDemoRoute(context);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  if (failFeed) await context.addInitScript(() => {
    let current = window.fetch;
    Object.defineProperty(window, "fetch", { get: () => current, set: (next) => {
      current = (input, init) => String(input?.url || input).includes("/api/wb/home-summaries?source=feed")
        ? Promise.resolve(new Response("{}", { status: 500 })) : next(input, init);
    } });
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto("http://collie-test.local/#/wb", { waitUntil: "networkidle" });
  await page.waitForSelector("#wb-today-attention");
  t.after(() => assert.deepEqual(errors, []));
  return page;
}

for (const [width, height, lang] of [[1440, 900, "zh"], [390, 844, "en"]]) {
  test(`Today has no filler lines or repeated failures (${width}px ${lang})`, async (t) => {
    const page = await open(t, width, height, lang);
    const glance = width < 760 ? ".wb-agenda-mobile-glance" : ".wb-agenda-glance";
    await page.waitForFunction((sel) => {
      const node = document.querySelector(sel);
      return node?.querySelector(".is-module-summary") && !node.querySelector(".wb-agenda-wait");
    }, glance);
    assert.doesNotMatch(await page.locator(glance).innerText(), /暂时无法读取|Unable to load/);
    assert.match(await page.locator(".wb-agenda-sub").innerText(), lang === "zh" ? /^\d+ 件事等你确认$/ : /^\d+ waiting for you$/);
    assert.deepEqual([...new Set(await page.locator(".wb-agenda-suggestion").allInnerTexts())].sort(), lang === "zh" ? ["去选择", "查看"].sort() : ["Choose", "View"]);
    for (const day of [-1, 1]) {
      await page.locator(`[data-wb-agenda-day="${day}"]:visible`).first().click();
      await page.waitForFunction((d) => document.querySelector(`[data-wb-agenda-day="${d}"]`)?.getAttribute("aria-pressed") === "true", String(day));
      assert.equal(await page.locator(".wb-agenda-sub").count(), 0, `day ${day} has no filler subtitle`);
      const gap = await page.evaluate(() => document.querySelector(".wb-agenda-brief").getBoundingClientRect().top - document.querySelector(".wb-agenda-head").getBoundingClientRect().bottom);
      assert.ok(gap >= 8, `heading gap ${gap}`);
    }
  });
}

test("a module that failed says so even when others in its group were read", async (t) => {
  const page = await open(t, 1440, 900, "zh", true);
  await page.waitForFunction(() => {
    const node = document.querySelector(".wb-agenda-glance");
    return node?.querySelector(".is-module-summary") && !node.querySelector(".wb-agenda-wait");
  });
  const rows = await page.locator(".wb-agenda-glance .is-module-summary").allInnerTexts();
  assert.deepEqual(rows.map((row) => row.split(/\s+/)).sort(), [["灵感速记", "暂时无法读取"], ["账本", "暂时无法读取"]].sort());
  assert.ok(await page.locator(".wb-agenda-glance .wb-agenda-reading:not(.is-module-summary)").count() > 0, "the group's other readings are there");
});
