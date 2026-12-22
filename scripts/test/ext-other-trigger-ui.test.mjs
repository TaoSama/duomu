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

test("directed trigger settings work in desktop light/dark and mobile Chromium", { skip: !playwrightPath, timeout: 120000 }, async () => {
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
        await page.addInitScript((value) => localStorage.setItem("collie.theme", JSON.stringify(value)), theme);
        await page.goto(`${demo.origin}/?clean#/auto/hooks/reply`);
        const form = page.locator("#ext-settings-form");
        await form.waitFor();
        const enabled = form.locator('[name="other_trigger_enabled"]');
        const other = form.locator('[name="other_trigger"]');
        const depts = form.locator('[name="other_approve_depts"]');
        const save = async () => {
          await form.locator('button[type="submit"], button:not([type])').click();
          await page.waitForFunction(() => [...document.querySelectorAll(".toast")].some((el) => el.textContent.includes("已保存")));
        };
        assert.equal(await enabled.isChecked(), false);
        assert.equal(await other.getAttribute("placeholder"), "/aiq");
        await other.fill("/wt");
        await enabled.check();
        await depts.fill("od-dept-root, 示例大部门");
        await save();
        await page.evaluate(() => { location.hash = "#/auto"; });
        const replyLink = page.locator('a[href="#/auto/hooks/reply"]');
        await replyLink.waitFor();
        await replyLink.click();
        await form.waitFor();
        assert.equal(await enabled.isChecked(), true);
        assert.equal(await other.inputValue(), "/wt");
        assert.equal(await depts.inputValue(), "od-dept-root, 示例大部门");
        const layout = await page.evaluate(() => {
          const form = document.querySelector("#ext-settings-form");
          const controls = [...form.querySelectorAll("input, button:not(.emoji-choice)")].map((el) => {
            const r = el.getBoundingClientRect();
            return { name: el.name || el.textContent.trim(), height: r.height, left: r.left, right: r.right };
          });
          return { theme: document.documentElement.dataset.theme, viewport: innerWidth, pageWidth: document.documentElement.scrollWidth, controls };
        });
        assert.equal(layout.theme, theme);
        assert.ok(layout.pageWidth <= width + 1, JSON.stringify(layout));
        for (const control of layout.controls) {
          assert.ok(control.height <= 34, JSON.stringify(control));
          assert.ok(control.left >= 0 && control.right <= width + 1, JSON.stringify(control));
        }
        assert.deepEqual(errors, []);
        if (screenshots) {
          await mkdir(screenshots, { recursive: true });
          await page.screenshot({ path: join(screenshots, `${name}.png`), fullPage: true, animations: "disabled" });
        }
        evidence.push({ viewport: `${width}x${height}`, theme, reopened: true, controls: layout.controls, pageerrors: errors.length, overflow: layout.pageWidth - width });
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
