import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const executablePath = process.env.COLLIE_TEST_CHROMIUM;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const demoRoot = new URL("../../docs/demo/", import.meta.url);
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png", webp: "image/webp", woff2: "font/woff2" };

async function serveDemo() {
  const server = http.createServer(async (req, res) => {
    const pathname = new URL(req.url, "http://127.0.0.1").pathname;
    try {
      const rel = pathname === "/" ? "index.html" : pathname.slice(1);
      const body = await readFile(new URL(rel, demoRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" }).end(body);
    } catch (err) {
      res.writeHead(404).end(`not found: ${err.code}`);
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return server;
}

test("the reply footer color is set with the footer, in both languages, and nowhere else", { skip: !playwrightPath, timeout: 60000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const server = await serveDemo();
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await chromium.launch({ headless: true, ...(executablePath ? { executablePath } : {}) });
  try {
    for (const [name, width, height, mobile] of [["desktop", 1440, 900, false], ["half", 960, 900, false], ["phone", 390, 844, true]]) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, deviceScaleFactor: 2, reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN" });
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (err) => errors.push(err.message));
      await page.goto(`${origin}/?clean#/auto/hooks/reply`);
      const field = page.locator(".reply-footer-fields"), color = field.locator('select[name="footer_color"]'), shown = field.locator(".pick .pt");
      await shown.waitFor();
      const texts = () => field.evaluate((el) => [...el.querySelectorAll("label")].map((l) => l.firstChild.textContent.trim()));
      const layout = () => field.evaluate((el) => {
        const box = (q) => el.querySelector(q).getBoundingClientRect();
        const input = box('input[name="footer"]'), pick = box(".pick");
        return { input: input.height, pick: pick.height, top: Math.abs(input.top - pick.top), overflow: document.documentElement.scrollWidth - innerWidth, gap: pick.left - input.right };
      });
      const check = async (lang) => {
        const at = await layout(), where = `${name} ${lang} ${JSON.stringify(at)}`;
        assert.ok(at.pick >= 32 && at.pick <= 34, where);
        assert.ok(at.input >= 32 && at.input <= 34, where);
        assert.ok(at.top < 1.5 && at.gap > 0, where); // beside the footer, so no row of its own
        assert.ok(at.overflow <= 0, where);
      };
      assert.deepEqual(await texts(), ["回复尾标", "回复尾标颜色"]);
      assert.equal(await shown.textContent(), "默认");
      await check("zh");

      await color.selectOption("rainbow", { force: true });
      const saved = page.waitForFunction(() => [...document.querySelectorAll(".toast")].some((el) => el.textContent.includes("已保存")));
      await page.locator("#ext-settings-form button.primary").click();
      await saved;
      await page.evaluate(() => { location.hash = "#/auto/hooks/ext/larkx"; });
      await page.locator('[data-ext-config="region"]').waitFor({ state: "attached" });
      assert.equal(await page.locator('[data-ext-config="footer_color"]').count(), 0);
      await page.evaluate(() => { location.hash = "#/auto/hooks/reply"; });
      await shown.waitFor();
      assert.equal(await shown.textContent(), "七彩");
      if (screenshots) {
        await mkdir(screenshots, { recursive: true });
        await page.screenshot({ path: join(screenshots, `${name}.png`), animations: "disabled" });
      }

      await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
      await page.waitForFunction(() => document.querySelector(".reply-footer-fields .pick .pt")?.textContent === "Rainbow");
      assert.deepEqual(await texts(), ["Reply footer", "Reply footer color"]);
      await check("en");
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
    server.close();
  }
});
