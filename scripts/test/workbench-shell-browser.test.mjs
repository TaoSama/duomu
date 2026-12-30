// The workbench frame: the paw survives a language switch, the phone tab
// matches the page, and search reaches every fixed page.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function open(t, width, height) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: width < 760, isMobile: width < 600, serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(() => localStorage.setItem("duomu.lang", JSON.stringify("zh")));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto("http://collie-test.local/#/wb", { waitUntil: "networkidle" });
  await page.waitForSelector("#wb-today-attention");
  t.after(() => assert.deepEqual(errors, []));
  return page;
}
const go = (page, hash) => page.evaluate((h) => { location.hash = h; }, hash);

test("brand mark stays a paw and search reaches Overview and Settings", async (t) => {
  const page = await open(t, 1440, 900);
  for (const lang of ["en", "zh"]) {
    await page.evaluate((next) => window.DuomuI18n.setLang(next), lang);
    await page.waitForFunction((text) => document.querySelector(".wb-brand > :nth-child(2)")?.textContent === text, lang === "en" ? "Workbench" : "工作台");
    assert.equal(await page.locator(".wb-mark svg").count(), 1, `${lang}: paw`);
    assert.equal(await page.locator(".wb-mark").innerText(), "", `${lang}: no letter`);
  }
  for (const [name, hash] of [["概览", "#/wb/_/modules"], ["设置", "#/wb/_/settings"], ["消息", "#/wb/_/messages"]]) {
    await page.click("#wb-nav [data-wb-switch]");
    await page.locator(`a.wb-command-row[href="${hash}"]:visible`, { hasText: name }).click();
    await page.waitForFunction((h) => location.hash === h, hash);
  }
});

test("phone tab follows the workbench page and finished tasks land below the day bar", async (t) => {
  const page = await open(t, 390, 844);
  const web = await page.evaluate(async () => (await (await fetch("/api/wb")).json()).modules.find((m) => m.kind !== "link").id);
  for (const [hash, tab] of [["#/wb/_/modules", "more"], [`#/wb/${web}`, "more"], ["#/wb/_/settings", "more"], ["#/wb/_/messages", "inbox"], ["#/wb", "today"], ["#/wb/_/completed/all", "today"]]) {
    await go(page, hash);
    await page.waitForFunction(([h, id]) => location.hash === h && document.querySelector('[data-mob-tab][aria-current="page"]')?.dataset.mobTab === id, [hash, tab])
      .catch(() => assert.fail(`${hash} should highlight ${tab}`));
  }
  await page.waitForFunction(() => document.activeElement?.id === "wb-agenda-task-heading");
  const place = await page.evaluate(() => ({
    bar: document.querySelector(".wb-agenda-mobile-days").getBoundingClientRect().bottom,
    back: document.querySelector(".wb-completed-back").getBoundingClientRect().top,
    ring: getComputedStyle(document.activeElement).outlineStyle,
  }));
  assert.ok(place.back >= place.bar, JSON.stringify(place));
  assert.equal(place.ring, "none");
});
