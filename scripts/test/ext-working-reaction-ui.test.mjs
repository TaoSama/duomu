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
const PIXEL = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64");

async function serveDemo() {
  const server = http.createServer(async (req, res) => {
    const pathname = new URL(req.url, "http://127.0.0.1").pathname;
    const rel = pathname === "/" ? "index.html" : pathname.replace(/^\/+/, "");
    if (!/^[\w./-]+$/.test(rel) || rel.includes("..")) {
      res.writeHead(400).end("bad path");
      return;
    }
    try {
      const body = await readFile(new URL(rel, demoRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" });
      res.end(body);
    } catch (err) {
      res.writeHead(404).end(`not found: ${err.code}`);
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    origin: `http://127.0.0.1:${server.address().port}`,
    async close() {
      server.closeAllConnections?.();
      await new Promise((resolve, reject) => server.close((err) => err ? reject(err) : resolve()));
    },
  };
}

test("Feishu working reaction picks, saves, and adapts to desktop/mobile", { skip: !playwrightPath, timeout: 120000 }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath);
  const demo = await serveDemo();
  let browser;
  try {
    browser = await chromium.launch({ headless: true, ...(executablePath ? { executablePath } : {}) });
    const evidence = [];
    for (const [name, width, height, theme, mobile] of [
      ["desktop-light", 1360, 900, "light", false],
      ["desktop-dark", 1360, 900, "dark", false],
      ["mobile-light", 390, 844, "light", true],
    ]) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN" });
      const errors = [];
      try {
        const page = await context.newPage();
        page.on("pageerror", (err) => errors.push(err.message));
        await page.route("https://sf3-cn.feishucdn.com/**", (route) => route.fulfill({ status: 200, contentType: "image/png", body: PIXEL }));
        await page.addInitScript((value) => localStorage.setItem("collie.theme", JSON.stringify(value)), theme);
        await page.goto(`${demo.origin}/?clean#/auto/hooks/reply`);
        const form = page.locator("#ext-settings-form");
        await form.waitFor();
        const picker = page.locator("[data-emoji-picker]");
        await picker.waitFor();
        const summary = picker.locator("summary");
        const input = form.locator('input[name="working_reaction"]');
        let expected = "OnIt";
        assert.equal(await input.inputValue(), expected);
        assert.equal(await page.locator("[data-emoji-key]").count(), 182);

        if (name === "desktop-light") {
          const fallback = await page.evaluate(() => {
            const host = document.createElement("div");
            host.innerHTML = window.duomuFeishuEmoji.field({ value: "not-a-key", esc: (v) => String(v), chevron: "", label: "测试", hint: "", gridLabel: "" });
            return [host.querySelector('input[name="working_reaction"]').value, host.querySelector('[aria-pressed="true"]').dataset.emojiKey];
          });
          assert.deepEqual(fallback, ["OnIt", "OnIt"]);
        }

        await summary.click();
        const grid = page.locator("[data-emoji-grid]");
        await grid.waitFor({ state: "visible" });
        assert.equal(await page.locator('[data-emoji-key][aria-pressed="true"]').getAttribute("data-emoji-key"), expected);

        if (name === "desktop-light") {
          await page.locator('[data-emoji-key="OnIt"]').focus();
          await page.keyboard.press("ArrowRight");
          assert.equal(await page.evaluate(() => document.activeElement?.dataset.emojiKey), "OK");
          await page.keyboard.press("Escape");
          assert.equal(await picker.getAttribute("open"), null);
          assert.equal(await page.evaluate(() => document.activeElement?.matches("[data-emoji-picker] summary")), true);

          await summary.click();
          await page.locator('[data-emoji-key="DONE"]').click();
          assert.equal(await input.inputValue(), "DONE");
          assert.equal(await page.locator("[data-emoji-current-key]").textContent(), "DONE");
          assert.equal(await page.locator('[data-emoji-key="DONE"]').getAttribute("aria-pressed"), "true");
          assert.equal(await picker.getAttribute("open"), null);

          const save = form.locator('button[type="submit"], button:not([type])');
          await save.click();
          await page.waitForFunction(() => [...document.querySelectorAll(".toast")].some((el) => el.textContent.includes("已保存")));
          await page.evaluate(() => { location.hash = "#/auto"; });
          const replyLink = page.locator('a[href="#/auto/hooks/reply"]');
          await replyLink.waitFor();
          await replyLink.click();
          await form.waitFor();
          await page.waitForFunction(() => document.querySelector('input[name="working_reaction"]')?.value === "DONE");
          assert.equal(await form.locator('input[name="working_reaction"]').inputValue(), "DONE");
          expected = "DONE";
        }

        const layout = await page.evaluate(() => {
          const grid = document.querySelector("[data-emoji-grid]");
          const picker = document.querySelector("[data-emoji-picker]");
          const selected = document.querySelector('[data-emoji-key][aria-pressed="true"]');
          const summary = picker.querySelector("summary");
          return {
            theme: document.documentElement.dataset.theme,
            viewport: innerWidth,
            pageWidth: document.documentElement.scrollWidth,
            columns: getComputedStyle(grid).gridTemplateColumns.split(" ").length,
            summaryHeight: summary.getBoundingClientRect().height,
            choiceHeight: selected.getBoundingClientRect().height,
          };
        });
        assert.equal(layout.theme, theme);
        assert.ok(layout.pageWidth <= width + 1, JSON.stringify(layout));
        assert.ok(layout.summaryHeight <= 34, JSON.stringify(layout));
        assert.equal(layout.columns, mobile ? 6 : 8);
        if (mobile) assert.ok(layout.choiceHeight >= 44, JSON.stringify(layout));
        else assert.ok(layout.choiceHeight <= 34, JSON.stringify(layout));
        assert.deepEqual(errors, []);
        if (screenshots) {
          await mkdir(screenshots, { recursive: true });
          await page.screenshot({ path: join(screenshots, `${name}.png`), animations: "disabled" });
        }
        evidence.push({ ...layout, pageerrors: errors.length, overflow: layout.pageWidth - width, selected: expected });
      } finally {
        await context.close();
      }
    }
    console.log("BROWSER_EVIDENCE=" + JSON.stringify(evidence));
  } finally {
    if (browser) await browser.close();
    await demo.close();
  }
});
