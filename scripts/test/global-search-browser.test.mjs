import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_SEARCH_EVIDENCE;
const origin = "http://collie-test.local";
const archivedQuery = "边界用例";
const pane = "w4:p1";
const paneHash = "#/p/" + encodeURIComponent(pane);
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});
after(async () => { await browser?.close(); });

async function withSearch({ hash = "#/collie", width = 1440, theme = "light", locale = "zh-CN", worker = false }, run) {
  const mobile = width === 390;
  const context = await browser.newContext({
    viewport: { width, height: mobile ? 844 : 900 },
    deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile, locale,
    reducedMotion: "reduce", serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", route => route.abort());
    await installDemoRoute(context);
    await context.route(origin + "/img/*", async route => {
      const pathname = new URL(route.request().url()).pathname;
      const asset = new URL("../../docs" + pathname, import.meta.url);
      await route.fulfill({ path: fileURLToPath(asset) });
    });
    await context.addInitScript(theme => {
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
    }, theme);
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", message => { if (message.type() === "error") errors.push(message.text()); });
    await page.goto(origin + (worker ? "/?worker-preview&clean" : "/?clean") + hash);
    await page.locator("#app").waitFor();
    await page.waitForFunction(() => document.querySelector("#detail [data-current-search]"));
    assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
    await run(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

const input = page => page.locator("#super-search-input");
const hits = page => page.locator("#super-search-list [role=option]");
const preview = page => page.locator("#tr-body [data-tr-target]");
const expectText = (page, selector, content) => page.locator(selector).getByText(content, { exact: true }).waitFor();
async function photo(page, filename) {
  if (!evidence) return;
  await mkdir(evidence, { recursive: true });
  await page.screenshot({ path: join(evidence, filename), animations: "disabled" });
}

test("cross-session history hit loads the archived transcript preview", () => withSearch({ worker: true }, async page => {
  await page.keyboard.press("Control+Shift+F");
  await input(page).fill(archivedQuery);
  await hits(page).first().waitFor();
  await preview(page).getByText("已补齐订单分页的边界用例，回归通过。").waitFor();
  await photo(page, "1440-light-archived.png");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Control+Shift+F");
  assert.equal(await input(page).inputValue(), archivedQuery);
  await page.keyboard.press("Escape");
  await page.locator("#side-search-fulltext").click();
  assert.equal(await input(page).inputValue(), archivedQuery);
}));

test("current-session empty search browses all roles before and after filtering", () => withSearch({ hash: paneHash }, async page => {
  await page.keyboard.press("Control+f");
  assert.equal(await input(page).inputValue(), "");
  await hits(page).filter({ hasText: "migrations/" }).first().waitFor();
  const all = await hits(page).count();
  await page.locator("[data-search-role=tool]").click();
  await hits(page).filter({ hasText: "工具 · Bash" }).first().waitFor();
  const tools = await hits(page).count();
  assert.ok(tools > 0 && tools < all);
  await page.locator('[data-search-role=""]').click();
  await page.waitForFunction(count => document.querySelectorAll("#super-search-list [role=option]").length === count, all);
  await preview(page).waitFor();
  await photo(page, "1440-light-current-empty.png");
}));

test("an open preview updates text, accessible labels and titles in both languages", () => withSearch({
  hash: paneHash, width: 390, theme: "dark",
}, async page => {
  await page.keyboard.press("Control+f");
  await hits(page).first().waitFor();
  await photo(page, "390-dark-current-empty.png");
  await input(page).fill("migrate");
  await hits(page).first().tap();
  await preview(page).waitFor();
  await expectText(page, "#tr-copy-btn", "复制摘录");
  await page.evaluate(() => DuomuI18n.setLang("en"));
  await expectText(page, "#tr-copy-btn", "Copy excerpt");
  await expectText(page, "#tr-quote-btn", "Quote");
  await expectText(page, "#tr-locate-btn", "Locate in session");
  await expectText(page, "#tr-raw-toggle", "View raw");
  for (const [id, label] of [["tr-back", "Back to results"], ["tr-prev", "Previous match"], ["tr-next", "Next match"]]) {
    assert.equal(await page.locator("#" + id).getAttribute("aria-label"), label);
    assert.equal(await page.locator("#" + id).getAttribute("title"), label);
  }
  await photo(page, "390-dark-preview-en.png");
  await page.evaluate(() => DuomuI18n.setLang("zh"));
  await expectText(page, "#tr-copy-btn", "复制摘录");
  await expectText(page, "#tr-raw-toggle", "查看原文");
  assert.equal(await page.locator("#tr-back").getAttribute("aria-label"), "返回结果");
  await photo(page, "390-dark-preview-zh.png");
}));

test("Enter jumps to the refreshed offset after a context generation conflict", () => withSearch({
  hash: paneHash, width: 960, theme: "dark",
}, async page => {
  await page.evaluate(() => {
    const fetchDemo = window.fetch.bind(window);
    const hit = { role: "tool", tool_name: "Bash", turn: 2, snippet: "migrations", loc: { at: 100, part: 0 } };
    let relocated = false;
    window.fetch = (url, options) => {
      if (new URL(url, location.href).pathname !== "/api/panes/w4%3Ap1/transcript/search") return fetchDemo(url, options);
      const body = JSON.parse(options.body);
      if (!body.around) {
        const current = relocated ? { ...hit, loc: { at: 200, part: 0 } } : hit;
        return Promise.resolve(Response.json({ hits: [current], total: 1, generation: relocated ? "fresh" : "old" }));
      }
      if (body.generation === "old") {
        relocated = true;
        return Promise.resolve(Response.json({ error: "generation changed" }, { status: 409 }));
      }
      return fetchDemo(url, options);
    };
  });
  await page.keyboard.press("Control+f");
  await input(page).fill("migrations");
  await preview(page).getByText("ls migrations | wc -l").waitFor();
  assert.equal(await preview(page).locator(".tr-tool-box").evaluate(el => getComputedStyle(el).borderTopWidth), "0px");
  await photo(page, "960-dark-relocated.png");
  await input(page).press("Enter");
  await page.locator('#thread [data-loc-at="200"].flash').waitFor();
  assert.equal(await page.locator('#thread [data-loc-at="100"].flash').count(), 0);
}));
