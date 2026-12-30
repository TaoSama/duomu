// The workbench navigation opens a website that cannot be shown inside the
// workbench straight in a new tab, by every way of following a link.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const demo = "http://collie-test.local/";
const site = "https://example.com/notes";
const ticket = "https://ticket.example.com/enter";

let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openWorkbench(t, { width = 1440, height = 900, touch = false, lang = "zh", hash = "#/wb/_/modules" } = {}) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await context.route(/^https:\/\/(ticket\.)?example\.com\//, (route) => route.fulfill({ contentType: "text/html", body: "<title>site</title>" }));
  await installDemoRoute(context);
  await context.addInitScript((value) => localStorage.setItem("duomu.lang", JSON.stringify(value)), lang);
  const page = await context.newPage(), errors = [];
  page.setDefaultTimeout(6000);
  page.on("pageerror", (error) => errors.push(error.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(demo + hash);
  await page.locator("#wb-nav .wb-item").first().waitFor({ state: "attached" });
  return page;
}

const titled = (page, title) => page.locator(`#wb-nav a[title="${title}"]`);
const place = (page) => page.evaluate(() => ({
  hash: location.hash, current: document.querySelector("#wb-nav [aria-current]")?.textContent.trim(),
}));

async function opens(page, act) {
  const [tab] = await Promise.all([page.waitForEvent("popup").catch(() => null), act()]);
  assert.ok(tab, "a new tab opens");
  await tab.waitForURL(/^https?:/, { waitUntil: "commit" });
  const result = { url: tab.url(), opener: await tab.evaluate(() => window.opener) };
  await tab.close();
  return result;
}
// A background tab is judged by the address it asks for: older Playwright
// releases never report where a middle-clicked tab ends up.
async function opensBehind(page, act) {
  const context = page.context(), asked = [];
  const note = (request) => { if (request.isNavigationRequest()) asked.push(request.url()); };
  context.on("request", note);
  const [tab] = await Promise.all([context.waitForEvent("page"), act()]);
  await page.waitForTimeout(300);
  context.off("request", note);
  await tab.close();
  assert.equal(asked.length, 1, "one tab, one address");
  return asked[0];
}

for (const shape of [{ width: 1440, height: 900 }, { width: 712, height: 790, touch: true }]) {
  test(`${shape.width}px: a row opens the site and the page stays where it is`, async (t) => {
    const page = await openWorkbench(t, shape);
    const link = titled(page, "灵感速记"), before = await place(page);
    const gesture = shape.touch ? "tap" : "click";
    assert.deepEqual(await opens(page, () => link[gesture]()), { url: site, opener: null });
    assert.deepEqual(await opens(page, () => link.locator(".wb-out")[gesture]()), { url: site, opener: null });
    assert.deepEqual(await place(page), before);
    assert.equal(await link.locator("a, button").count(), 0, "the icon is not a link of its own");
  });
}

test("a blocked tab takes no ticket and leads to the module page, whose button opens the site in place", async (t) => {
  const page = await openWorkbench(t);
  await page.evaluate(async (url) => {
    const fetchDemo = window.fetch;
    window.__tickets = 0;
    window.open = () => null;
    window.fetch = (input, init) => {
      if (!String(input?.url || input).endsWith("/api/wb/enter")) return fetchDemo(input, init);
      window.__tickets++;
      return Promise.resolve(new Response(JSON.stringify({ url }), { headers: { "content-type": "application/json" } }));
    };
    const cfg = await (await fetch("/api/wb")).json();
    cfg.modules.find((m) => m.id === "books").hub_login = true;
    await fetch("/api/wb", { method: "POST", body: JSON.stringify(cfg) });
    location.hash = "#/wb/_/settings";
  }, ticket);
  await page.waitForFunction(() => document.querySelector('#wb-nav a[title="灵感速记"]')?.dataset.wbOpenMod);
  await titled(page, "灵感速记").click();
  const button = page.locator("#wb-main [data-wb-open]");
  await button.waitFor();
  assert.equal(await page.evaluate(() => window.__tickets), 0);
  await button.click();
  await page.waitForURL(ticket);
});

test("an address without a host is not offered as a link to a site", async (t) => {
  const page = await openWorkbench(t);
  await page.evaluate(async () => {
    const cfg = await (await fetch("/api/wb")).json();
    cfg.modules.find((m) => m.id === "books").url = "https://";
    await fetch("/api/wb", { method: "POST", body: JSON.stringify(cfg) });
    location.hash = "#/wb/_/settings";
  });
  await page.waitForFunction(() => document.querySelector('#wb-nav a[title="灵感速记"]')?.getAttribute("href") === "#/wb/books");
});

test("Enter, middle click and Ctrl or Command click open the site once each", async (t) => {
  const page = await openWorkbench(t), link = titled(page, "灵感速记"), before = await place(page);
  await link.focus();
  assert.equal((await opens(page, () => page.keyboard.press("Enter"))).url, site);
  assert.equal(await opensBehind(page, () => link.click({ button: "middle" })), site);
  assert.equal(await opensBehind(page, () => link.click({ modifiers: ["ControlOrMeta"] })), site);
  assert.deepEqual(await place(page), before);
  assert.equal(page.context().pages().length, 1);
});

test("a shared sign-in site opens through its ticket, and other modules stay in the workbench", async (t) => {
  const page = await openWorkbench(t);
  await page.evaluate(async (url) => {
    const fetchDemo = window.fetch;
    window.fetch = (input, init) => String(input?.url || input).endsWith("/api/wb/enter")
      ? Promise.resolve(new Response(JSON.stringify({ url }), { headers: { "content-type": "application/json" } })) : fetchDemo(input, init);
    const cfg = await (await fetch("/api/wb")).json();
    for (const m of cfg.modules) {
      if (m.id === "books") m.hub_login = true;
      if (m.id === "ledger") m.embed = "iframe";
    }
    await fetch("/api/wb", { method: "POST", body: JSON.stringify(cfg) });
    location.hash = "#/wb/_/settings";
  }, ticket);
  const link = titled(page, "灵感速记");
  await page.waitForFunction(() => document.querySelector('#wb-nav a[title="灵感速记"]')?.dataset.wbOpenMod);
  assert.equal((await opens(page, () => link.click())).url, ticket);
  assert.equal(await link.getAttribute("href"), "#/wb/books"); // a request carries no fragment
  assert.equal(await opensBehind(page, () => link.click({ modifiers: ["ControlOrMeta"] })), demo);
  assert.equal((await place(page)).hash, "#/wb/_/settings");
  assert.equal(await titled(page, "账本").getAttribute("target"), null);
  await titled(page, "账本").click();
  assert.equal((await place(page)).hash, "#/wb/ledger");
});

test("English rows keep working after the language changes with the page open", async (t) => {
  const page = await openWorkbench(t, { lang: "en" });
  assert.equal((await opens(page, () => titled(page, "Quick Notes").click())).url, site);
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  assert.equal((await opens(page, () => titled(page, "灵感速记").click())).url, site);
});

test("the module page is still there by address and from a phone's overview", async (t) => {
  const direct = await openWorkbench(t, { hash: "#/wb/books" });
  assert.equal((await opens(direct, () => direct.locator("#wb-main [data-wb-open]").click())).url, site);
  for (const width of [360, 390]) {
    const phone = await openWorkbench(t, { width, height: 844, touch: true });
    assert.equal(await phone.locator("#wb-nav").isVisible(), false);
    await phone.locator('#wb-main a[href="#/wb/books"]').first().tap();
    await phone.locator("#wb-main [data-wb-open]").waitFor();
    assert.equal(phone.context().pages().length, 1);
  }
});
