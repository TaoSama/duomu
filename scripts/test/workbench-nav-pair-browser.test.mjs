// An extension's data and its web page share one row in the workbench
// navigation: the name opens the data, the link beside it the page.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const demo = "http://collie-test.local/";
const site = "https://home.example.com/";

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

// The reading list plays the extension; web and ext override the two modules.
async function openPair(t, { width = 1440, height = 900, touch = false, lang = "zh", web = {}, ext = {}, extra = [] } = {}) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await context.route(site + "**", (route) => route.fulfill({ contentType: "text/html", body: "<title>site</title>" }));
  await installDemoRoute(context);
  await context.addInitScript((value) => localStorage.setItem("duomu.lang", JSON.stringify(value)), lang);
  const page = await context.newPage(), errors = [];
  page.setDefaultTimeout(6000);
  page.on("pageerror", (error) => errors.push(error.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(demo + "#/wb/_/settings");
  await page.locator("#wb-nav .wb-item").first().waitFor({ state: "attached" });
  const id = await page.evaluate(async ({ url, web, ext, extra }) => {
    const cfg = await (await fetch("/api/wb")).json();
    const data = cfg.modules.find((m) => m.kind === "extension");
    Object.assign(data, { title: "Home Assistant" }, ext);
    cfg.modules.push({ id: "home-web", title: "Home Assistant", kind: "web", group: "life", url, embed: "tab", share: "off", ...web }, ...extra);
    await fetch("/api/wb", { method: "POST", body: JSON.stringify(cfg) });
    location.hash = "#/wb/_/modules";
    return data.id;
  }, { url: site, web, ext, extra });
  await page.locator('#wb-main [href="#/wb/home-web"]').first().waitFor({ state: "attached" });
  return { page, id };
}
const pair = (page) => page.locator("#wb-nav .wb-nav-pair");
const rows = (page) => page.locator("#wb-nav .wb-item").filter({ hasText: /home assistant/i });

for (const [name, setup] of [
  ["the hub matched them", { ext: { open_web_id: "home-web" }, web: { title: "Living room" } }],
  ["only the title matches", {}],
]) {
  test(`one row when ${name}; both modules stay in settings and by address`, async (t) => {
    const { page, id } = await openPair(t, setup);
    assert.equal(await pair(page).count(), 1);
    assert.equal(await rows(page).count(), 1);
    assert.equal(await page.locator("#wb-nav a a, #wb-nav a button").count(), 0, "no link inside a link");
    assert.equal(await rows(page).locator(".wb-module-meta").count(), 0, "the shared row names no kind");

    await rows(page).click();
    assert.equal(await page.evaluate(() => location.hash), `#/wb/${id}`);
    const button = page.locator("#wb-acts .wb-open-web");
    assert.equal((await button.innerText()).trim(), "打开网页");
    for (const open of [button, pair(page).locator(".wb-pair-open")]) {
      const [tab] = await Promise.all([page.waitForEvent("popup"), open.click()]);
      await tab.waitForURL(site, { waitUntil: "commit" });
      await tab.close();
    }
    assert.equal(await page.evaluate(() => location.hash), `#/wb/${id}`);

    await page.evaluate(() => { location.hash = "#/wb/home-web"; });
    await page.locator("#wb-main [data-wb-open]").waitFor();
    assert.equal(await rows(page).evaluate((row) => row.classList.contains("on")), true);
    assert.equal(await page.locator("#wb-nav [aria-current]").getAttribute("class"), "wb-pair-open");
    await page.evaluate(() => { location.hash = "#/wb/_/settings"; });
    await page.locator('[data-wb-edit="home-web"]').waitFor();
    assert.equal(await page.locator(`[data-wb-edit="${id}"]`).count(), 1);
  });
}

test("only the very same title pairs", async (t) => {
  for (const title of ["home assistant", "Home Assistant ", "HomeAssistant", "Home  Assistant"]) {
    const { page } = await openPair(t, { web: { title } });
    assert.equal(await pair(page).count(), 0, JSON.stringify(title));
  }
});

test("search finds both modules of a pair, and the inbox shortcut only as Messages", async (t) => {
  for (const setup of [{ ext: { open_web_id: "home-web" } }, {}]) {
    const { page, id } = await openPair(t, setup);
    await page.locator("#wb-nav [data-wb-switch]").click();
    const found = await page.locator("#wb-switcher a[href]").evaluateAll((all) => all.map((a) => a.getAttribute("href")));
    for (const href of [`#/wb/${id}`, "#/wb/home-web", "#/wb/_/messages"]) {
      assert.equal(found.filter((x) => x === href).length, 1, `${href} with ${JSON.stringify(setup)}`);
    }
  }
});

test("an address that is not a website opens nothing and says so", async (t) => {
  for (const url of ["javascript:document.title='ran'", "https://", "ftp://home.example.com/"]) {
    const { page, id } = await openPair(t, { web: { url } });
    await page.evaluate((target) => { location.hash = "#/wb/" + target; window.open = (to) => { window.asked = String(to); }; }, id);
    await page.locator("#wb-acts .wb-open-web").click();
    await page.locator("#toasts").getByText("这个网址打不开").waitFor();
    assert.equal(await page.evaluate(() => window.asked), undefined, url);
    assert.equal(await pair(page).locator(".wb-pair-open").getAttribute("href"), "#/wb/home-web");
  }
});

test("a long name stops before the page link, with or without a dot", async (t) => {
  const title = "Home Assistant in the lake house and the garage next door";
  for (const share of ["off", "read"]) {
    const { page } = await openPair(t, { width: 712, height: 790, touch: true, web: { title }, ext: { title, share } });
    const gap = await pair(page).evaluate((el) => {
      const label = el.querySelector(".wb-item").children[1].getBoundingClientRect(), dot = el.querySelector(".wb-dot")?.getBoundingClientRect();
      const link = el.querySelector(".wb-pair-open").getBoundingClientRect();
      return Math.min(link.left - (dot || label).right, dot ? dot.left - label.right : Infinity);
    });
    assert.ok(gap >= -.5, `${share}: ${gap}`);
  }
});

test("an embedded page opens inside the workbench", async (t) => {
  const { page } = await openPair(t, { web: { embed: "iframe" } });
  await pair(page).locator(".wb-pair-open").click();
  assert.equal(await page.evaluate(() => location.hash), "#/wb/home-web");
  assert.equal(page.context().pages().length, 1);
});

test("two pages or two extensions with the title keep their own rows", async (t) => {
  const second = await openPair(t, { extra: [{ id: "home-two", title: "Home Assistant", kind: "web", group: "life", url: site + "two", embed: "tab", share: "off" }] });
  assert.equal(await pair(second.page).count(), 0);
  assert.equal(await rows(second.page).count(), 3);
  const other = await openPair(t, { extra: [{ id: "home-ext", title: "Home Assistant", kind: "extension", extension: "fixture:panel", group: "life", share: "off" }] });
  assert.equal(await pair(other.page).count(), 0);
});

test("a failure of either module shows on the shared row", async (t) => {
  for (const [setup, dot] of [
    [{ web: { share: "read", snap_err: "HTTP 500" } }, "wb-dot err"],
    [{ ext: { snap_err: "HTTP 500" }, web: { share: "read" } }, "wb-dot err"],
    [{ web: { share: "read" }, ext: { share: "off" } }, "wb-dot"],
  ]) {
    const { page } = await openPair(t, setup);
    assert.deepEqual(await pair(page).locator(".wb-dot").evaluateAll((all) => all.map((el) => el.className)), [dot]);
  }
});

test("the keyboard reaches the name and the page link apart, in both languages", async (t) => {
  const { page, id } = await openPair(t, { lang: "en" });
  const link = pair(page).locator(".wb-pair-open");
  assert.match(await link.getAttribute("aria-label"), /^Open website · Home Assistant$/);
  await rows(page).focus();
  await page.keyboard.press("Tab");
  assert.equal(await link.evaluate((el) => el === document.activeElement), true);
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Enter");
  assert.equal(await page.evaluate(() => location.hash), `#/wb/${id}`);
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => /^打开网页/.test(document.querySelector("#wb-nav .wb-pair-open")?.getAttribute("aria-label")));
});

for (const lang of ["zh", "en"]) test(`on a foldable the whole name shows and both targets are 44px tall and apart (${lang})`, async (t) => {
  const fold = { width: 712, height: 790, touch: true, lang };
  // The width of the letters that show, over all lines. The current page's name is the widest.
  const shown = async (page, id) => {
    await page.evaluate((target) => { location.hash = "#/wb/" + target; }, id);
    await page.locator("#wb-nav .wb-item.on").filter({ hasText: "Home Assistant" }).waitFor();
    return rows(page).first().evaluate((row) => {
      const label = row.children[1], box = label.getBoundingClientRect(), text = label.firstChild, letter = document.createRange();
      const boxes = [...text.data].flatMap((char, i) => {
        letter.setStart(text, i);
        letter.setEnd(text, i + 1);
        return char.trim() ? [letter.getBoundingClientRect()] : [];
      });
      const visible = boxes.filter((r) => r.right <= box.right + 1 && r.bottom <= box.bottom + 2);
      return { width: visible.reduce((sum, r) => sum + r.width, 0), cut: visible.length < boxes.length };
    });
  };
  // A second page with the title keeps the rows apart, as they were before.
  const apart = await openPair(t, { ...fold, ext: { share: "read" }, extra: [{ id: "home-two", title: "Home Assistant", kind: "web", group: "life", url: site + "two", embed: "tab", share: "off" }] });
  const alone = await shown(apart.page, apart.id);
  const { page, id } = await openPair(t, { ...fold, ext: { share: "read" } });
  const together = await shown(page, id);
  assert.equal(together.cut, false);
  assert.ok(together.width >= alone.width, JSON.stringify({ alone, together }));

  const hits = await pair(page).evaluate((el) => {
    const arrow = el.querySelector(".wb-pair-open"), name = el.querySelector(".wb-item"), row = el.getBoundingClientRect();
    const owner = (x, y) => document.elementFromPoint(x, y)?.closest("a");
    const tall = (link, x) => { let n = 0; for (let y = row.top - 12; y < row.bottom + 12; y++) if (owner(x, y + .5) === link) n++; return n; };
    const icon = arrow.querySelector("svg").getBoundingClientRect(), dot = el.querySelector(".wb-dot").getBoundingClientRect();
    const others = [...document.querySelectorAll("#wb-nav .wb-item")].filter((item) => item !== name && item.getBoundingClientRect().bottom < innerHeight);
    return {
      arrow: tall(arrow, icon.left + 8), name: tall(name, row.left + 40),
      apart: owner(dot.left, dot.top) === name && owner(icon.left, icon.top) === arrow && owner(row.right - 1, icon.top) === arrow,
      stolen: others.filter((item) => { const r = item.getBoundingClientRect(); return owner(r.right - 12, r.top + 1) !== item && item.tagName === "A"; }).length,
    };
  });
  assert.ok(hits.arrow >= 43 && hits.name >= 43, JSON.stringify(hits));
  assert.equal(hits.apart, true);
  assert.equal(hits.stolen, 0);
});
