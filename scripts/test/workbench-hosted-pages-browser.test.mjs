// 定时、记忆 and 电脑 opened from the workbench stay inside it: its navigation
// keeps the page selected, and history, reload, language and polling follow.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const DEMO = "http://collie-test.local/";
const PAGES = [
  { path: "#/wb/_/timers", source: "#/auto/timers", link: "auto:timers", view: "#v-auto", body: "[data-timer-filter]", zh: "定时", en: "Timers" },
  { path: "#/wb/_/memory", source: "#/auto/memory", link: "auto:memory", view: "#v-auto", body: "[data-path]", zh: "记忆", en: "Memory" },
  { path: "#/wb/_/machines", source: "#/devices/machines", link: "devices:machines", view: "#v-devices", body: ".mc-list", zh: "电脑", en: "Computers" },
];
const [TIMERS, MEMORY, MACHINES] = PAGES;

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openAt(t, hash, { width = 1440, height = 900, lang = "zh" } = {}) {
  const touch = width <= 1000;
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((value) => {
    if (localStorage.getItem("duomu.lang") === null) localStorage.setItem("duomu.lang", JSON.stringify(value));
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
  await page.goto(DEMO + hash, { waitUntil: "load" });
  return page;
}

const goTo = (page, hash) => page.evaluate((value) => { location.hash = value; }, hash);
const navLink = (page, item) => page.locator(`#wb-nav a[href="${item.path}"]`);

async function assertInside(page, item, { nav = true, lang = "zh" } = {}) {
  await page.waitForFunction((path) => location.hash === path, item.path);
  await page.locator(`${item.view} ${item.body}`).first().waitFor();
  assert.equal(await page.locator(`${item.view} > .d-head .d-name`).innerText(), item[lang]);
  assert.equal(await page.locator(`${item.view} > .tabs`).isVisible(), false, "the app's own tabs stay outside");
  assert.equal(await page.locator("#session-sidebar").isVisible(), false);
  assert.equal(await page.locator(`${item.view} .sidebar-toggle`).isVisible(), false);
  await page.waitForFunction(() => !document.querySelector("#wb-main").childElementCount);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);
  if (!nav) return;
  await page.locator(`#wb-nav a[aria-current="page"][href="${item.path}"]`).waitFor();
  assert.equal(await page.locator('#wb-nav [aria-current="page"]').count(), 1);
  const [side, view] = await Promise.all([page.locator(".wb-sidebar").boundingBox(), page.locator(item.view).boundingBox()]);
  const { width, height } = page.viewportSize();
  assert.ok(Math.abs(side.x + side.width - view.x) <= 1 && Math.abs(view.x + view.width - width) <= 1, "the page fills the rest of the row");
  assert.ok(Math.abs(side.height - height) <= 1 && Math.abs(view.height - height) <= 1);
}

async function assertOutside(page, item) {
  await page.waitForFunction((path) => location.hash === path, item.source);
  await page.locator(`${item.view} ${item.body}`).first().waitFor();
  assert.equal(await page.locator("#v-wb").isVisible(), false);
  assert.equal(await page.locator(`${item.view} > .tabs`).isVisible(), true);
  assert.equal(await page.locator(`${item.view} > .d-head .d-name`).innerText(), item.view === "#v-auto" ? "自动化" : "设备");
}

for (const [label, size] of [["desktop", { width: 1440, height: 900 }], ["unfolded phone", { width: 712, height: 790 }]]) {
  test(`${label}: the navigation opens the pages in place, through history and reload`, async (t) => {
    const page = await openAt(t, "#/wb", size);
    for (const item of PAGES) {
      await navLink(page, item).click();
      await assertInside(page, item);
    }
    await page.goBack();
    await assertInside(page, MEMORY);
    await page.goBack();
    await assertInside(page, TIMERS);
    await page.goForward();
    await assertInside(page, MEMORY);
    await page.reload();
    await assertInside(page, MEMORY);
    await page.locator('#wb-nav a[href="#/wb"]').click();
    await page.locator(".wb-agenda").first().waitFor();
    assert.equal(await page.locator("#v-auto").isVisible(), false);
  });
}

for (const width of [390]) {
  test(`phone ${width}: the module list opens the pages and Back returns to it`, async (t) => {
    const page = await openAt(t, "#/wb/_/modules", { width, height: 800 });
    for (const item of PAGES) {
      await page.locator(`#wb-main a[href="${item.path}"]`).first().click();
      await assertInside(page, item, { nav: false });
      await page.locator(`${item.view} > .d-head .back`).click();
      await page.waitForFunction(() => location.hash === "#/wb/_/modules");
    }
  });
}

test("a page opened by its address goes Back to the workbench", async (t) => {
  const page = await openAt(t, MACHINES.path, { width: 390, height: 844 });
  await assertInside(page, MACHINES, { nav: false });
  await page.locator("#v-devices > .d-head .back").click();
  await page.waitForFunction(() => location.hash === "#/wb/_/modules");
});

test("the same pages outside the workbench keep their own entry and tabs", async (t) => {
  const page = await openAt(t, TIMERS.source);
  for (const item of PAGES) {
    await goTo(page, item.source);
    await assertOutside(page, item);
    await goTo(page, item.path);
    await assertInside(page, item);
    await goTo(page, item.source);
    await assertOutside(page, item);
  }
  await page.locator('#dev-tabs [data-tab="connect"]').click();
  assert.equal(await page.locator('#dev-tabs [data-tab="connect"]').evaluate((tab) => tab.classList.contains("on")), true);
});

test("a reload names the page right from the first paint, before the hub answers", async (t) => {
  for (const [index, item] of PAGES.entries()) {
    const lang = index % 2 ? "en" : "zh";
    const page = await openAt(t, item.path, { lang });
    await assertInside(page, item, { lang });
    await page.waitForFunction(() => Object.keys(localStorage).some((key) => /snap/i.test(key)));
    await page.context().addInitScript((view) => {
      window.titles = [];
      const look = () => {
        const title = document.querySelector(`${view} > .d-head .d-name`);
        if (title?.getClientRects().length && window.titles.at(-1) !== title.innerText) window.titles.push(title.innerText);
        requestAnimationFrame(look);
      };
      requestAnimationFrame(look);
      // The hub's state is asked for and does not come.
      let answer = window.fetch;
      const ask = (input, init) => new URL(input.url || input, location.href).pathname.endsWith("/api/super") ? new Promise(() => {}) : answer.call(window, input, init);
      Object.defineProperty(window, "fetch", { get: () => ask, set: (fetch) => { answer = fetch; } });
    }, item.view);
    await page.reload();
    await page.waitForFunction(() => document.readyState === "complete" && window.titles.length);
    await page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => requestAnimationFrame(done)); }));
    assert.deepEqual(await page.evaluate(() => window.titles), [item[lang]]);
    await page.context().close();
  }
});

test("switching the language redraws the navigation and the page in place", async (t) => {
  const page = await openAt(t, TIMERS.path);
  for (const item of PAGES) {
    await goTo(page, item.path);
    await page.evaluate(() => DuomuI18n.setLang("en"));
    await assertInside(page, item, { lang: "en" });
    await page.locator("#wb-nav").getByText("Today", { exact: true }).waitFor();
    await page.evaluate(() => DuomuI18n.setLang("zh"));
    await assertInside(page, item);
  }
});

test("a page polls once however often it opens, and stops when it is left", async (t) => {
  const page = await openAt(t, "#/wb");
  await navLink(page, MEMORY).waitFor();
  await page.evaluate(() => {
    const demo = window.fetch, add = window.setInterval, clear = window.clearInterval;
    const live = window.__polls = new Map();
    window.setInterval = (fn, ms, ...args) => { const id = add(fn, ms, ...args); live.set(id, ms); return id; };
    window.clearInterval = (id) => { live.delete(id); clear(id); };
    window.__reads = 0;
    window.fetch = (input, init) => {
      if (String(input?.url || input).includes("/api/devices")) window.__reads++;
      return demo(input, init);
    };
  });
  // Timers are pushed; memory and computers are read again every five seconds.
  const pagePolls = () => page.evaluate(() => [...window.__polls.values()].filter((ms) => ms === 5000).length);
  for (let round = 0; round < 3; round++) {
    for (const [item, polls] of [[TIMERS, 0], [MEMORY, 1], [MACHINES, 1]]) {
      await goTo(page, item.path);
      await assertInside(page, item);
      assert.equal(await pagePolls(), polls, item.path);
    }
  }
  await goTo(page, "#/wb");
  await page.locator(".wb-agenda").first().waitFor();
  assert.equal(await pagePolls(), 0);
  const reads = await page.evaluate(() => window.__reads);
  await page.waitForTimeout(5500);
  assert.equal(await page.evaluate(() => window.__reads), reads, "computers are no longer read");
});

test("asking Duomu from the search opens the assistant beside the page", async (t) => {
  const page = await openAt(t, TIMERS.path);
  await assertInside(page, TIMERS);
  await page.locator("#wb-nav [data-wb-switch]").click();
  await page.locator('#wb-switcher [data-wb-command="ask"]').click();
  await page.locator("#wb-assistant[open]").waitFor();
  const [view, assistant] = await Promise.all([page.locator("#v-auto").boundingBox(), page.locator("#wb-assistant").boundingBox()]);
  assert.ok(assistant.width >= 300 && Math.abs(view.x + view.width - assistant.x) <= 1);
  await navLink(page, MEMORY).click();
  await assertInside(page, MEMORY);
  assert.equal(await page.locator("#wb-assistant").isVisible(), false);
});
