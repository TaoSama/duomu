import { test } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { mkdir, readFile } from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshotDir = process.env.COLLIE_TEST_SCREENSHOTS || "";
const root = path.resolve(fileURLToPath(new URL("../../docs/demo/", import.meta.url)));
const siteRoot = path.resolve(root, "..");
const mime = { ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".webmanifest": "application/manifest+json" };

test("conversation rails work on desktop, mobile, dark mode, and both session views", { skip: !playwrightPath, timeout: 180000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  const server = http.createServer(async (req, res) => {
    try {
      const pathname = decodeURIComponent(new URL(req.url, "http://localhost").pathname);
      const base = pathname.startsWith("/img/") ? siteRoot : root;
      const file = path.resolve(base, "." + (pathname === "/" ? "/index.html" : pathname));
      if (file !== base && !file.startsWith(base + path.sep)) { res.writeHead(403).end(); return; }
      let body = await readFile(file);
      if (pathname === "/demo.js") body = Buffer.from(body.toString("utf8") + `\n;window.__railQueryRequests=[];const railFetch=window.fetch.bind(window);window.fetch=(...args)=>{const url=new URL(String(args[0]?.url||args[0]),location.href);if(url.searchParams.get("queries")==="1")window.__railQueryRequests.push(url.href);return railFetch(...args)};\n`);
      res.writeHead(200, { "Content-Type": mime[path.extname(file)] || "application/octet-stream" }).end(body);
    } catch { res.writeHead(404).end(); }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  t.after(async () => {
    await browser.close();
    await new Promise((resolve, reject) => server.close((err) => err ? reject(err) : resolve()));
  });
  if (screenshotDir) await mkdir(screenshotDir, { recursive: true });
  const shot = async (page, name) => { if (screenshotDir) await page.screenshot({ path: path.join(screenshotDir, name), fullPage: true }); };
  async function openPage({ mobile = false, theme = "light", hash = "#/collie" } = {}) {
    const context = await browser.newContext({ viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 }, deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile });
    const errors = [];
    context.addInitScript((value) => {
      localStorage.setItem("duomu.theme", JSON.stringify(value));
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    }, theme);
    const page = await context.newPage();
    page.on("pageerror", (err) => errors.push(err.message));
    await context.route("**/*", (route) => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    await page.goto(`${origin}/?clean${hash}`);
    try {
      await page.locator("#app").waitFor({ state: "visible", timeout: 10000 });
    } catch (err) {
      const body = await page.locator("body").innerText().catch(() => "");
      throw new Error(`app boot failed; pageerrors=${errors.join(" | ")}; body=${body.slice(0, 500)}`, { cause: err });
    }
    return { context, page, errors };
  }
  async function finish(session) {
    assert.deepEqual(session.errors, [], "no browser page errors");
    assert.ok(await session.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "no document-level horizontal overflow");
    await session.context.close();
  }
  const visible = (page, selector) => page.locator(selector).waitFor({ state: "visible" });
  const hidden = (page, selector) => page.locator(selector).waitFor({ state: "hidden" });
  const queryCount = (page) => page.evaluate(() => window.__railQueryRequests?.length || 0);
  const waitForHistory = (page, selector) => page.waitForFunction((sel) => {
    const scroller = document.querySelector(sel), target = [...scroller.querySelectorAll(".msg.user.flash")].find((el) => el.textContent.includes("历史提问 1："));
    if (!target) return false;
    const sr = scroller.getBoundingClientRect(), tr = target.getBoundingClientRect();
    return tr.top >= sr.top - 2 && tr.top < sr.bottom && tr.bottom > sr.top;
  }, selector);

  await t.test("desktop main rail coexists with the complete topic bar and dock", async () => {
    const s = await openPage(), { page } = s;
    await visible(page, "#collie-rail");
    await visible(page, "#ptx-bar .ptx-bar-row");
    assert.equal(await page.locator("#collie-rail .tr-tool").count(), 2);
    assert.ok(await page.locator("#collie-rail .tr-dot").count() >= 2);
    await shot(page, "desktop-1440.png");
    const firstDot = page.locator("#collie-rail .tr-dot").first();
    await firstDot.hover(); await visible(page, "#collie-rail-tip");
    assert.ok(await page.locator("#collie-rail-tip .tr-tip-item").count() >= 1);
    await shot(page, "desktop-hover-1440.png");
    await page.locator("[data-rail-search]").click();
    await page.locator(".tr-search-in").fill("优惠券");
    assert.match(await page.locator(".tr-search-list").innerText(), /优惠券校验/);
    await shot(page, "desktop-search-1440.png");
    await page.keyboard.press("Escape"); await hidden(page, "#collie-rail-tip");
    await page.locator("#task-btn").click(); await page.locator("[data-task-control=\"pin\"]").click();
    await visible(page, "#v-duomu[data-task-docked] #task-panel");
    const gap = await page.evaluate(() => {
      const rail = document.querySelector("#collie-rail").getBoundingClientRect(), panel = document.querySelector("#task-panel").getBoundingClientRect();
      return panel.left - rail.right;
    });
    assert.ok(Math.abs(gap - 22) <= 2, `dock gap = ${gap}`);
    await shot(page, "desktop-docked-1440.png");
    await page.locator("[data-task-control=\"pin\"]").click();
    const chip = page.locator('#ptx-bar [data-ptx-filter="首页性能优化"]').first();
    await chip.click(); await visible(page, "#ptx-bar.has-filter .ptx-bar-note");
    await visible(page, "#ptx-bar .ptx-bar-row");
    await shot(page, "topic-bar-filter-1440.png");
    await chip.click(); await hidden(page, "#ptx-bar .ptx-bar-note");
    await page.locator("[data-ptx-bar-toggle]").click(); await visible(page, "#ptx-bar .ptx-bar-panel");
    await shot(page, "topic-bar-open-1440.png");
    await page.locator("[data-ptx-bar-toggle]").click();
    await page.locator("#collie-rail .tr-tool[data-rail-eye]").click();
    assert.equal(await page.locator("#collie-rail .tr-dot.is-topic").count(), 0);
    await page.locator("#collie-rail .tr-dot").first().hover();
    await visible(page, "#collie-rail-tip .tr-tip-body");
    await shot(page, "desktop-nowash-1440.png");
    await finish(s);
  });

  await t.test("dark desktop keeps rail and topic controls legible", async () => {
    const s = await openPage({ theme: "dark" }), { page } = s;
    await visible(page, "#collie-rail"); await visible(page, "#ptx-bar");
    assert.equal(await page.locator("html").getAttribute("data-theme"), "dark");
    await page.locator("#collie-rail .tr-dot").first().hover(); await visible(page, "#collie-rail-tip");
    await shot(page, "desktop-dark-1440.png");
    await finish(s);
  });

  await t.test("mobile drops the duplicate topic pill but keeps the scrubber and the original topic bar", async () => {
    const s = await openPage({ mobile: true }), { page } = s;
    await visible(page, "#mobile-topic-scrub");
    await hidden(page, "#collie-rail");
    // The floating topic pill and its dropdown were removed as a duplicate entry.
    assert.equal(await page.locator("#mobile-topic-pill").count(), 0);
    assert.equal(await page.locator("#mobile-topic-panel").count(), 0);
    assert.equal(await page.locator(".mobile-topic-sticky").count(), 0);
    // The remaining topic entry points stay reachable on mobile.
    await visible(page, "#ptx-bar .ptx-bar-row");
    // The right-edge scrubber still indexes every conversation segment and jumps on drag.
    const segs = page.locator("#mts-bar .mts-seg");
    assert.ok(await segs.count() >= 2);
    const box = await page.locator("#mobile-topic-scrub").boundingBox();
    assert.ok(box && box.width >= 44);
    await page.mouse.move(box.x + box.width / 2, box.y + box.height * 0.2);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height * 0.8);
    await visible(page, "#mts-preview");
    await page.mouse.up();
    await page.locator("#mts-preview").waitFor({ state: "hidden" });
    await shot(page, "mobile-390.png");
    // The bottom topic bar still filters the conversation.
    await page.locator('#ptx-bar [data-ptx-filter="首页性能优化"]').first().click();
    await visible(page, "#ptx-bar.has-filter .ptx-bar-note");
    await shot(page, "topic-bar-mobile-390.png");
    await finish(s);
  });

  await t.test("desktop pane lazily indexes once, jumps to unloaded history, and returns to bottom", async () => {
    const s = await openPage({ hash: "#/p/w3%3Ap1" }), { page } = s;
    await visible(page, "#pane-rail");
    assert.equal(await page.locator("#pane-rail .tr-dot").count(), 5);
    await page.waitForTimeout(250); assert.equal(await queryCount(page), 0, "no first-paint index request");
    await page.locator("#pane-rail .tr-dot").first().hover();
    await page.waitForFunction(() => document.querySelectorAll("#pane-rail .tr-dot").length === 39);
    assert.equal(await queryCount(page), 1);
    await page.locator("#pane-rail .tr-dot").nth(10).hover(); await page.mouse.move(20, 20);
    await page.locator("#pane-rail .tr-dot").first().hover();
    await page.waitForTimeout(150); assert.equal(await queryCount(page), 1, "hover guard prevents duplicate requests");
    await shot(page, "desktop-pane-queries-1440.png");
    await page.evaluate(() => {
      window.__railStableDots = [...document.querySelectorAll("#pane-rail .tr-dot")];
      const users = [...document.querySelectorAll("#thread .msg.user")], user = users.at(-1);
      let sib = (user?.closest(".ext-msg-wrap") || user)?.nextElementSibling, assistant = null;
      while (sib) {
        if ((sib.classList.contains("msg") && sib.classList.contains("user")) || sib.querySelector(".msg.user")) break;
        assistant = (sib.classList.contains("assistant") ? sib : sib.querySelector(".msg.assistant")) || assistant;
        sib = sib.nextElementSibling;
      }
      if (!assistant) throw new Error("missing assistant reply for streaming redraw check");
      assistant.textContent += " 流式补充。";
    });
    await page.waitForTimeout(100);
    assert.ok(await page.evaluate(() => window.__railStableDots.every((el, i) => el === document.querySelectorAll("#pane-rail .tr-dot")[i])), "reply-only updates keep dot DOM identity");
    await page.locator("#pane-rail .tr-dot").last().hover();
    await visible(page, "#pane-rail .tr-tip");
    assert.match(await page.locator("#pane-rail .tr-tip").innerText(), /流式补充/);
    await page.locator("#pane-rail .tr-dot").first().click();
    await waitForHistory(page, "#thread");
    await visible(page, "#pane-jump");
    await shot(page, "desktop-pane-jump-1440.png");
    await page.locator("#pane-jump").click(); await hidden(page, "#pane-jump");
    await page.waitForFunction(() => {
      const s = document.querySelector("#thread");
      return s.scrollHeight - s.scrollTop - s.clientHeight <= 2;
    });
    await finish(s);
  });

  await t.test("external desktop has the same query rail without main-only tools", async () => {
    const s = await openPage({ hash: "#/x/x1" }), { page } = s;
    await visible(page, "#ext-rail");
    assert.equal(await page.locator("#ext-rail .tr-tools").count(), 0);
    await page.locator("#ext-rail .tr-dot").first().hover();
    await page.waitForFunction(() => document.querySelectorAll("#ext-rail .tr-dot").length === 39);
    assert.equal(await queryCount(page), 1);
    await shot(page, "desktop-external-queries-1440.png");
    await finish(s);
  });

  await t.test("mobile pane and external query panels cap the latest page and load history on demand", async () => {
    const s = await openPage({ mobile: true, hash: "#/p/w3%3Ap1" }), { page } = s;
    await visible(page, "#pane-query-jump-btn"); await hidden(page, "#pane-rail");
    await page.locator("#pane-query-jump-btn").click(); await visible(page, "#pane-query-jump-panel");
    await page.waitForFunction(() => document.querySelectorAll("#pane-query-jump-panel .qj-item").length === 30);
    assert.equal(await page.locator("#pane-query-jump-panel .qj-item").count(), 30);
    assert.match(await page.locator("#pane-query-jump-panel [data-query-more]").innerText(), /9/);
    await shot(page, "mobile-pane-queries-390.png");
    await page.locator("#pane-query-jump-panel [data-query-more]").click();
    assert.equal(await page.locator("#pane-query-jump-panel .qj-item").count(), 39);
    await page.locator("#pane-query-jump-panel .qj-item").last().click();
    await waitForHistory(page, "#thread");
    await shot(page, "mobile-pane-jump-390.png");
    await page.goto(`${origin}/?clean#/x/x1`);
    await visible(page, "#ext-query-jump-btn"); await page.locator("#ext-query-jump-btn").click();
    await visible(page, "#ext-query-jump-panel");
    await page.waitForFunction(() => document.querySelectorAll("#ext-query-jump-panel .qj-item").length === 30);
    assert.equal(await page.locator("#ext-query-jump-panel .qj-item").count(), 30);
    await shot(page, "mobile-external-queries-390.png");
    await finish(s);
  });
});
