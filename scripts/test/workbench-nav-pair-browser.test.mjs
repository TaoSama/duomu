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

const go = (page, hash) => page.evaluate((h) => { location.hash = h; }, hash);
const hash = (page) => page.evaluate(() => location.hash);

for (const lang of ["zh", "en"]) test(`with a web address of its own the name opens the page and the link the data (${lang})`, async (t) => {
  const { page, id } = await openPair(t, { lang, ext: { open_web_id: "home-web", open_web_first: true } });
  assert.equal(await pair(page).count(), 1);
  assert.equal(await rows(page).count(), 1);
  const [tab] = await Promise.all([page.waitForEvent("popup"), rows(page).click()]);
  await tab.waitForURL(site, { waitUntil: "commit" });
  await tab.close();
  const link = pair(page).locator(".wb-pair-open");
  assert.equal(await link.getAttribute("aria-label"), lang === "en" ? "Data · Home Assistant" : "数据 · Home Assistant");
  await link.click();
  assert.equal(await hash(page), `#/wb/${id}`);
  assert.equal(await page.locator("#wb-nav [aria-current]").getAttribute("class"), "wb-pair-open");
  assert.equal((await page.locator("#wb-acts .wb-open-web").innerText()).trim(), lang === "en" ? "Open website" : "打开网页");
  await go(page, "#/wb/home-web");
  await page.locator("#wb-main [data-wb-open]").waitFor();
  assert.match(await page.locator("#wb-nav [aria-current]").getAttribute("class"), /^wb-item on/);

  await go(page, "#/wb/_/modules");
  const card = page.locator(`[data-wb-tile="${id}"]`);
  await card.waitFor();
  assert.equal(await page.locator('[data-wb-tile="home-web"]').count(), 0, "one card");
  assert.equal(await card.locator(".wb-tile-name").getAttribute("href"), "#/wb/home-web");
  assert.equal(await card.locator("[data-wb-companion]").getAttribute("href"), "#/wb/home-web");
  await card.locator("[data-wb-peek]").click();
  assert.equal(await page.locator(".wb-peek-foot a").getAttribute("href"), `#/wb/${id}`, "the preview leads to the data");
});

test("a pair without a web address of its own keeps its names on the data", async (t) => {
  const { page, id } = await openPair(t, { ext: { open_web_id: "home-web" } });
  assert.equal(await page.locator(`[data-wb-tile="${id}"] .wb-tile-name`).getAttribute("href"), `#/wb/${id}`);
  assert.equal(await rows(page).getAttribute("href"), `#/wb/${id}`);
  assert.equal(await pair(page).locator(".wb-pair-open").getAttribute("href"), site);
});

test("with a web address, a page it does not lead to keeps its row and card whatever its title, in the saved order", async (t) => {
  const extra = [{ id: "after", title: "After", kind: "web", group: "life", url: site + "after", embed: "tab", share: "off" }];
  const tiles = async (page) => {
    await page.locator('[data-wb-tile="after"]').waitFor();
    return page.locator("[data-wb-tile]").evaluateAll((all) => all.map((el) => el.dataset.wbTile));
  };
  const together = await openPair(t, { ext: { open_web_id: "home-web", open_web_first: true }, extra });
  const paired = await tiles(together.page);
  assert.ok(!paired.includes("home-web"));

  // What the hub answers when the address matches no page, or the extension is switched off.
  const { page } = await openPair(t, { ext: { open_web_first: true }, extra });
  assert.equal(await pair(page).count(), 0);
  assert.equal(await rows(page).count(), 2);
  const apart = await tiles(page);
  assert.equal(apart[apart.indexOf("home-web") + 1], "after", apart.join());
  assert.deepEqual(apart.filter((id) => id !== "home-web"), paired);
});

test("saving the layout sends back neither half of the match", async (t) => {
  const { page, id } = await openPair(t, { ext: { open_web_id: "home-web", open_web_first: true } });
  await page.evaluate(() => {
    const real = window.fetch;
    window.fetch = (url, init) => { if (String(url).endsWith("/api/wb") && init?.method === "POST") window.saved = JSON.parse(init.body); return real(url, init); };
  });
  await go(page, "#/wb/_/settings");
  await page.locator('[data-wb-edit="home-web"]').click();
  await page.locator('dialog[open] button[type="submit"], dialog[open] [data-wb-save]').first().click();
  await page.waitForFunction(() => window.saved);
  const sent = await page.evaluate((x) => window.saved.modules.find((m) => m.id === x), id);
  assert.ok(sent && !("open_web_id" in sent) && !("open_web_first" in sent), JSON.stringify(sent));
});

for (const lang of ["zh", "en"]) test(`the web address is a plain setting: saved alone, and a refused one says why and stays (${lang})`, async (t) => {
  const { page } = await openPair(t, { lang });
  await page.evaluate(() => {
    const real = window.fetch;
    const text = (title, value, more) => ({ type: "string", title, default: value, ...more });
    const home = { manifest: { id: "homeassistant", name: "Home Assistant", label: "Home Assistant", version: "0.1.8", description: "",
      contributes: { connector: { id: "homeassistant", login: "secret", capabilities: ["status", "login"] } },
      configuration: { type: "object", properties: { base_url: text("Home Assistant 地址", "http://127.0.0.1:8123"),
        web_url: text("网页地址", "", { description: "只用于打开和合并卡片，读数仍走上面的地址。", "x-placeholder": "https://home.example.com" }) } } },
      setting: { id: "homeassistant", enabled: true, config: {} }, state: "running", status: { state: "ok" } };
    window.sent = [];
    window.fetch = async (url, init) => {
      const path = new URL(url, location.href).pathname;
      if (path === "/api/ext/homeassistant" && init?.method === "POST") {
        const body = JSON.parse(init.body);
        window.sent.push(body);
        if (!body.config.web_url.startsWith("https:")) return new Response(JSON.stringify({ error: "网页地址要填 https 地址或本机地址，可以带路径，不带 ? 和 # 后面的内容，例如 https://home.example.com", code: "bad_web_url" }), { status: 400, headers: { "Content-Type": "application/json" } });
        Object.assign(home.setting.config, body.config);
        return new Response(JSON.stringify({ setting: home.setting, view: home }), { headers: { "Content-Type": "application/json" } });
      }
      const res = await real(url, init);
      if (path !== "/api/ext") return res;
      const data = await res.json();
      data.extensions.push(home);
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
    };
  });
  await go(page, "#/auto/hooks/ext/homeassistant");
  const field = page.locator('#auto-body [data-ext-config="web_url"]'), saveButton = page.locator("#auto-body [data-ext-save]");
  await field.waitFor();
  const label = await field.locator("xpath=..").innerText();
  assert.match(label, lang === "en" ? /Web page address[^]*Only used to open the page/ : /网页地址[^]*只用于打开和合并卡片/);
  if (lang === "en") assert.doesNotMatch(label, /[\u4e00-\u9fff]/);
  assert.equal(await field.inputValue(), "");
  await field.fill("http://home.example.com");
  await saveButton.click();
  await page.locator("#toasts").getByText(lang === "en" ? /Enter an https address/ : /网页地址要填 https 地址/).waitFor();
  assert.equal(await field.inputValue(), "http://home.example.com");
  await field.fill("https://home.example.com");
  await saveButton.click();
  await page.waitForFunction(() => window.sent.length === 2);
  assert.deepEqual(await page.evaluate(() => window.sent[1]), { config: { web_url: "https://home.example.com" }, merge_config: true });
});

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
  // Letters land on fractions of a pixel that differ with where the row is.
  assert.ok(together.width >= alone.width - 1, JSON.stringify({ alone, together }));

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
