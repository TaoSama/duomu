import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://worker-ui-test.example";
const types = { html: "text/html", css: "text/css", js: "application/javascript",
  png: "image/png", svg: "image/svg+xml", webp: "image/webp", woff2: "font/woff2" };

// A task result carries its kind as a badge and its status beside the time.
const taskOption = (options, status) => options
  .filter({ has: options.page().locator(".pill", { hasText: /^\s*任务\s*$/ }) })
  .filter({ has: options.page().locator(".ss-when", { hasText: new RegExp(`^\\s*${status} · `) }) });

test("worker diagnostic copy uses the shared feedback contract", async () => {
  const [views, styles] = await Promise.all([
    readFile("web/shell-views.js", "utf8"),
    readFile("web/app-layout.css", "utf8"),
  ]);
  assert.match(views, /<span class="fv-copy">\s*<button[^>]+id="worker-error-copy"[^>]*>复制<\/button>\s*<span class="fv-copy-tip" role="status"><\/span>/);
  assert.match(styles, /#worker-error-copy\[data-copied\] \+ \.fv-copy-tip,\s*#worker-error-copy\[data-failed\] \+ \.fv-copy-tip\s*\{\s*opacity:\s*1;\s*\}/);
});

test("worker recovery is visible and chat search opens live and historical tasks", { skip: !endpoint }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  try {
    for (const [name, width] of [["desktop", 1360], ["mobile", 390]]) {
      const mobile = name === "mobile";
      const hashIs = (hash) => (url) => url.hash === hash;
      const context = await browser.newContext({
        viewport: { width, height: mobile ? 844 : 900 }, isMobile: mobile, hasTouch: mobile, reducedMotion: "reduce",
        locale: "zh-CN", permissions: ["clipboard-read", "clipboard-write"],
      });
      let page;
      let errors = [];
      let capture = async () => {};
      try {
        await context.route("**/*", async (route) => {
          const target = new URL(route.request().url());
          const path = target.pathname === "/demo/" ? "demo/index.html" : target.pathname.slice(1);
          const type = types[path.split(".").pop()];
          if (target.origin !== origin || !type || !/^(demo|img)\/[-\w./]+$/.test(path) || path.includes("..")) {
            return route.fulfill({ status: 404 });
          }
          try {
            return await route.fulfill({ contentType: type, body: await readFile(new URL("../../docs/" + path, import.meta.url)) });
          } catch (err) {
            if (err.code !== "ENOENT") throw err;
            return route.fulfill({ status: 404 });
          }
        });
        if (mobile) await context.addInitScript(() => {
          if (window === window.top && location.origin !== "null") localStorage.setItem("duomu.crewStrip.mobile", "true");
        });
        page = await context.newPage();
        errors = [];
        page.on("pageerror", (err) => errors.push(err.message));
        await page.goto(origin + "/demo/?worker-preview&clean#/duomu");
        capture = async (feature) => {
          if (!screenshots) return;
          await mkdir(screenshots, { recursive: true });
          await page.screenshot({ path: join(screenshots, `worker-${feature}-${name}.png`), animations: "disabled" });
        };
        const retry = page.locator("#crew .chip").filter({ hasText: "重试中" });
        await retry.locator(".dot.retrying").waitFor();
        await page.locator("#crew .chip").filter({ hasText: "运行出错" }).locator(".dot.error").waitFor();
        await page.evaluate(() => document.fonts.ready);
        await capture("status");
        if (mobile) await page.locator("#v-duomu .back").click();
        const statusRow = (status, label) => page.locator(".side .item").filter({ hasText: label }).locator(".dot." + status);
        // Dispatched sessions sit in their project's fold, which starts closed.
        const derived = page.locator(".side details.derived-group").filter({ hasText: "修复订单分页" });
        assert.equal(await derived.evaluate((el) => el.open), false);
        await derived.locator(":scope > summary").click();
        await statusRow("working", "修复订单分页").waitFor();
        await statusRow("error", "运行出错").waitFor();
        assert.equal(await page.locator(".side .item").filter({ hasText: "重试中" }).count(), 0);
        if (mobile) await statusRow("working", "修复订单分页").scrollIntoViewIfNeeded();
        await capture("sidebar");
        if (mobile) {
          await page.locator("#nav-duomu").click();
        }
        const input = page.locator("#super-search-input");
        const open = async () => {
          if (!await input.isVisible()) await page.locator("#super-search-btn").click();
        };
        await open();
        const recent = page.locator("#super-search-list").getByRole("option").filter({ hasText: "任务" }).filter({ hasText: "已归档" });
        await recent.waitFor();
        assert.equal(await recent.count(), 1);
        assert.match(await recent.innerText(), /补齐订单分页回归用例/);
        assert.ok(await page.locator("#super-search-list").getByRole("option").filter({ hasText: "会话" }).count() > 0);
        await capture("recent-tasks");
        await recent.focus();
        await recent.press("Enter");
        await page.waitForURL(hashIs("#/h/h1"));
        await page.goBack();
        await page.waitForURL(hashIs("#/duomu"));
        await open();
        await input.focus();
        await recent.waitFor();
        await input.evaluate((el) => {
          el.value = "订单分";
          el.dispatchEvent(new InputEvent("input", { bubbles: true, isComposing: true }));
          el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, isComposing: true }));
        });
        assert.equal(await page.locator("#super-search").isVisible(), true);
        await input.fill("订单分页");
        const options = page.locator("#super-search-list").getByRole("option");
        const live = options.filter({ hasText: "任务" }).filter({ hasText: "重试中" });
        const ended = options.filter({ hasText: "任务" }).filter({ hasText: "已结束" });
        await ended.waitFor();
        assert.equal(await options.count(), 2);
        assert.equal(await live.getAttribute("aria-selected"), "true");
        await capture("search");
        await live.focus();
        await live.press("Enter");
        await page.waitForURL(hashIs("#/p/w5%3Ap1"));
        await page.locator("#thread .msg.user").first().waitFor();
        await page.locator("#thread .retry-note").filter({ hasText: "模型临时中断，已自动续跑" }).waitFor();
        assert.equal(await page.locator("#thread .msg.user").filter({ hasText: "[collie] 继续" }).count(), 0);
        assert.equal(await page.locator("#worker-error").isVisible(), false);
        await capture("retry-note");
        await page.goBack();
        await page.waitForURL(hashIs("#/duomu"));
        await open();
        await input.fill("VERIFY-PAGINATION");
        await ended.locator("mark").filter({ hasText: "verify-pagination" }).waitFor();
        await input.press("Enter");
        await page.waitForURL(hashIs("#/h/h1"));
        await page.locator("#x-thread").getByText("已补齐订单分页的边界用例，回归通过。").waitFor();
        await page.goBack();
        await page.waitForURL(hashIs("#/duomu"));
        await open();
        await input.fill("等我");
        await options.filter({ hasText: "修复 /orders 分页的边界问题" }).waitFor();
        assert.equal(await options.count(), 1);
        await input.fill("进行中");
        await options.filter({ hasText: "修复订单分页" }).waitFor();
        await options.filter({ hasText: "整理 v1.4 发布说明" }).waitFor();
        assert.equal(await options.count(), 2);
        await input.fill("已结束");
        await taskOption(options, "已结束").waitFor();
        assert.equal(await options.count(), 1);
        await input.fill("已归档");
        await taskOption(options, "已归档").waitFor();
        assert.equal(await options.count(), 1);
        await input.fill("已结束 VERIFY-PAGINATION");
        await options.locator("mark").filter({ hasText: "verify-pagination" }).waitFor();
        assert.equal(await options.count(), 1);
        await input.fill("");
        await recent.waitFor();
        assert.equal(await recent.count(), 1);
        await input.fill("分页");
        await page.locator("#super-search-list [data-hit-id]").first().waitFor();
        assert.equal(await options.first().locator(".pill").innerText(), "任务");
        await verifySearchRestarts(page);
        await page.goto(origin + "/demo/?worker-preview&clean#/p/w6%3Ap1%40macbook");
        const diagnostic = page.locator("#worker-error");
        await diagnostic.waitFor();
        await diagnostic.getByText("自动重试 3 次后仍失败").waitFor();
        assert.match(await page.locator("#worker-error-text").innerText(), /API Error: 503 service unavailable/);
        await page.locator("#worker-error-copy").click();
        assert.match(await page.evaluate(() => navigator.clipboard.readText()), /The model endpoint did not complete the response/);
        const copyFeedback = page.locator("#worker-error-copy + .fv-copy-tip");
        await page.waitForFunction(() => {
          const tip = document.querySelector("#worker-error-copy + .fv-copy-tip");
          return tip?.textContent === "已复制" && getComputedStyle(tip).opacity === "1";
        });
        assert.equal(await copyFeedback.getAttribute("role"), "status");
        await capture("diagnostic");
        await diagnostic.locator("#worker-error-dismiss").click();
        await diagnostic.waitFor({ state: "hidden" });
        assert.deepEqual(errors, []);
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      } catch (err) {
        await capture("failure");
        console.error("worker UI failure", name, page?.url(), errors, await page.locator("#crew").innerHTML().catch(() => ""));
        throw err;
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
});

async function verifySearchRestarts(page) {
  // Local matches show before the hub is asked. Let that request finish, or it is counted below.
  await page.locator("#super-search").getByText("正在搜索…").waitFor({ state: "hidden" });
  await page.evaluate(() => {
    const fetchDemo = window.fetch;
    window.searchAttempts = {};
    window.fetch = (input, opts) => {
      const query = new URL(input, location.href);
      if (query.pathname !== "/api/super/search") return fetchDemo(input, opts);
      const q = query.searchParams.get("q");
      const attempt = window.searchAttempts[q] = (window.searchAttempts[q] || 0) + 1;
      if (attempt !== 1) return fetchDemo(input, opts);
      if (q === "TestOrdersPagination" || q === "修复订单分页") return Promise.resolve(new Response(null, { status: 500 }));
      return new Promise((resolve, reject) => {
        opts.signal.addEventListener("abort", () => reject(opts.signal.reason), { once: true });
      });
    };
  });
  const input = page.locator("#super-search-input");
  const panel = page.locator("#super-search");
  const reopen = () => page.locator("#super-search-btn").click();
  const ended = taskOption(panel.getByRole("option"), "已结束");
  // The page says it is searching before it asks the hub.
  const asked = (q) => page.waitForFunction((q) => window.searchAttempts[q] === 1, q);
  const calls = (q) => page.evaluate((q) => window.searchAttempts[q], q);

  await input.fill("verify-pagination");
  await panel.getByText("正在搜索…").waitFor();
  await asked("verify-pagination");
  await page.keyboard.press("Escape");
  await panel.waitFor({ state: "hidden" });
  await reopen();
  await ended.waitFor();
  assert.equal(await calls("verify-pagination"), 2);

  await input.fill("分页");
  await page.waitForFunction(() => window.searchAttempts["分页"] === 1);
  await page.locator("#super-search-close").click();
  await input.waitFor({ state: "hidden" });
  await reopen();
  await ended.waitFor();
  assert.equal(await calls("分页"), 2);

  // What the page already knows opens while the hub is still being asked.
  await input.fill("订单分页");
  await asked("订单分页");
  await taskOption(panel.getByRole("option"), "重试中").press("Enter");
  await page.waitForURL((url) => url.hash === "#/p/w5%3Ap1");
  await page.goBack();
  await page.waitForURL((url) => url.hash === "#/duomu");
  await reopen();
  await ended.waitFor();
  assert.equal(await calls("订单分页"), 2, "stopped by leaving, and asked again on return");

  await input.fill("TestOrdersPagination");
  await panel.getByText("搜索失败，请重试").waitFor();
  await input.press("Enter");
  await taskOption(panel.getByRole("option"), "重试中").waitFor();
  assert.equal(await calls("TestOrdersPagination"), 2);

  await input.fill("修复订单分页");
  await panel.getByText("搜索失败，请重试").waitFor();
  await panel.locator(".search-empty [data-search-refresh]").click();
  await taskOption(panel.getByRole("option"), "重试中").waitFor();
  assert.equal(await calls("修复订单分页"), 2);
  assert.equal(new URL(page.url()).hash, "#/duomu");
}
