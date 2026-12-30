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

async function open(t, width, height, hash = "#/wb") {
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
  await page.goto(`http://collie-test.local/${hash}`, { waitUntil: "networkidle" });
  if (hash.startsWith("#/wb")) await page.waitForSelector("#wb-today-attention");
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

test("phone tab follows the workbench page", async (t) => {
  const page = await open(t, 390, 844);
  const web = await page.evaluate(async () => (await (await fetch("/api/wb")).json()).modules.find((m) => m.kind !== "link").id);
  for (const [hash, tab] of [["#/wb/_/modules", "more"], [`#/wb/${web}`, "more"], ["#/wb/_/settings", "more"], ["#/wb/_/messages", "inbox"], ["#/wb", "today"], ["#/wb/_/completed/all", "today"]]) {
    await go(page, hash);
    await page.waitForFunction(([h, id]) => location.hash === h && document.querySelector('[data-mob-tab][aria-current="page"]')?.dataset.mobTab === id, [hash, tab])
      .catch(() => assert.fail(`${hash} should highlight ${tab}`));
  }
});

test("on a 360px phone a long module title is cut before the buttons, and Overview keeps its title whole", async (t) => {
  const page = await open(t, 360, 780);
  const id = await page.evaluate(async () => {
    const cfg = await (await fetch("/api/wb")).json(), web = cfg.modules.find((m) => m.kind !== "link");
    web.title = "Personal project check-in notes for next week";
    await fetch("/api/wb", { method: "POST", body: JSON.stringify(cfg) });
    return web.id;
  });
  const heading = page.locator("#wb-name .wb-cur.wb-mobile-only");
  // Found and measured in one step: a redraw may replace the title at any time.
  const cut = () => page.evaluate(() => {
    const el = document.querySelector("#wb-name .wb-cur.wb-mobile-only");
    return el.scrollWidth > el.clientWidth;
  });
  for (const lang of ["zh", "en"]) {
    await page.evaluate((next) => window.DuomuI18n.setLang(next), lang);
    await go(page, `#/wb/${id}`);
    await heading.filter({ hasText: "Personal project" }).waitFor();
    const at = await page.evaluate(() => {
      const box = (sel) => document.querySelector(sel).getBoundingClientRect();
      const title = box("#wb-name .wb-cur.wb-mobile-only");
      return { back: box("#v-wb .wb-module-back").right, left: title.left, right: title.right, acts: box("#wb-acts").left };
    });
    assert.ok(at.left >= at.back && at.right <= at.acts, `${lang}: ${JSON.stringify(at)}`);
    assert.equal(await cut(), true, `${lang}: ends in an ellipsis`);
    await go(page, "#/wb/_/modules");
    await page.locator("#wb-name .wb-head-date").waitFor();
    assert.equal(await cut(), false, `${lang}: the date gives way first`);
  }
});

const place = (page) => page.evaluate(() => ({
  bar: document.querySelector(".wb-agenda-mobile-days").getBoundingClientRect().bottom,
  back: document.querySelector(".wb-completed-back").getBoundingClientRect().top,
}));

test("a direct visit keeps Back below the day bar and leaves a scrolled reader alone", async (t) => {
  const page = await open(t, 390, 844, "#/wb/_/completed/all");
  await page.locator(".wb-agenda-task-results .wb-agenda-row").first().waitFor();
  await page.waitForTimeout(600); // brief, readings and timers arrive one after another
  const at = await place(page);
  assert.ok(at.back >= at.bar && at.back < at.bar + 40, JSON.stringify(at));

  // Reading further down: a redraw keeps the same row under the eye.
  const top = () => page.evaluate(() => document.querySelector("#wb-today-activity").getBoundingClientRect().top);
  await page.evaluate(() => { document.querySelector(".wb-agenda-scroll").scrollTop += document.querySelector("#wb-today-activity").getBoundingClientRect().top - 200; });
  const before = await top();
  await page.evaluate(() => document.querySelector("[data-wb-brief-refresh]").click());
  await page.waitForTimeout(600);
  assert.ok(Math.abs(await top() - before) <= 2, `moved ${await top() - before}`);
});

for (const by of ["keyboard", "touch"]) {
  test(`finished tasks opened by ${by} ${by === "touch" ? "draw no ring" : "show where focus is"}`, async (t) => {
    const page = await open(t, 390, 844, "#/tasks");
    await page.locator('[data-task-tab="done"]:visible').tap();
    const link = page.locator(".tp-workbench:visible");
    await link.waitFor();
    if (by === "touch") await link.tap();
    else {
      await page.keyboard.press("Tab");
      await link.focus();
      await page.keyboard.press("Enter");
    }
    await page.waitForFunction(() => document.activeElement?.id === "wb-agenda-task-heading");
    assert.equal(await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle), by === "touch" ? "none" : "solid");
  });
}
