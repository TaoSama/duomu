import { test } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { mkdir, readFile } from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { pageWithScripts } from "./inline-scripts.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshotDir = process.env.COLLIE_TEST_SCREENSHOTS || "";
const testDelay = Number(process.env.COLLIE_TEST_DELAY || 900);
const root = process.env.DUOMU_TEST_DEMO_DIR
  ? path.resolve(process.env.DUOMU_TEST_DEMO_DIR)
  : path.resolve(fileURLToPath(new URL("../../docs/demo/", import.meta.url)));
const siteRoot = path.resolve(fileURLToPath(new URL("../../docs", import.meta.url)));
const mime = { ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2" };

test("mobile quickview P1 return and presentation regressions", { skip: !playwrightPath, timeout: 300000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  const server = http.createServer(async (req, res) => {
    try {
      const url = new URL(req.url, "http://127.0.0.1");
      const pathname = decodeURIComponent(url.pathname);
      const base = pathname.startsWith("/img/") ? siteRoot : root;
      const file = path.resolve(base, "." + (pathname === "/" ? "/index.html" : pathname));
      if (file !== base && !file.startsWith(base + path.sep)) { res.writeHead(403).end(); return; }
      let body = pathname === "/" ? pageWithScripts(root) : await readFile(file);
      if (pathname === "/demo.js") {
        let source = body.toString("utf8");
        source = source.replace("  const aliases = ", `
  Object.assign(settings.settings, JSON.parse(localStorage.getItem("review.settings") || "{}"));
  const aliases = `);
        source = source.replace("  window.demoExternalComplete", `
  window.rvPush = () => pushAll();
  window.rvNewMessage = () => {
    entries.push(entry("collie", "隔离异步样本 · 新到消息", { at: new Date().toISOString() }));
    pushAll();
  };
  window.demoExternalComplete`);
        source = source.replace("    if (!chatOn && !docOn) return [];", `
    if (window.rvMixed) return [{ id: "oc_1", ext: "larkx", source: "飞书", kind: "dm", name: "隔离样本 · 待回复", at: ago(1), unread: 1 }];
    if (!chatOn && !docOn) return [];`);
        source += `
;(() => {
  const originalFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const url = new URL(String(input?.url || input), location.href);
    const pathname = url.pathname;
    if (!pathname.startsWith("/api/")) return originalFetch(input, init);
    if (window.rvSlow && (url.searchParams.has("queries") || url.searchParams.has("before") || /history/.test(pathname))) {
      await new Promise((resolve) => setTimeout(resolve, ${testDelay}));
    }
    if (window.rvCold && /(\\/chat|\\/stream)$/.test(pathname) && !url.searchParams.toString()) {
      await new Promise((resolve) => setTimeout(resolve, ${testDelay}));
    }
    const response = await originalFetch(input, init);
    if (pathname === "/api/super/settings" && (!init.method || init.method === "GET") && localStorage.getItem("review.settings")) {
      const data = await response.json();
      data.settings = JSON.parse(localStorage.getItem("review.settings"));
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
    }
    return response;
  };
})();`;
        body = Buffer.from(source);
      }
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

  async function openPage(width, hash) {
    const context = await browser.newContext({
      viewport: { width, height: width === 390 ? 844 : 1112 },
      isMobile: width < 1000, hasTouch: width < 1000, reducedMotion: "reduce", serviceWorkers: "block",
    });
    await context.addInitScript(() => {
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      if (localStorage.getItem("review.settings") === null) {
        localStorage.setItem("review.settings", JSON.stringify({ mobile_quickview: true }));
      }
    });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await context.route("**/*", (route) => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    await page.goto(`${origin}/?clean${hash}`);
    await page.locator("#app").waitFor({ state: "visible", timeout: 15000 });
    await page.locator("#side-groups [data-row]").first().waitFor({ state: "attached" });
    if (width >= 600 && width <= 1000 && await page.locator("#app.sidebar-collapsed").count()) {
      await page.locator(".sidebar-toggle").tap();
      await page.locator(".side").waitFor({ state: "visible" });
    }
    return { context, page, errors };
  }
  const openDrawer = async (page) => {
    await page.locator("#quickview-btn").click();
    await page.locator("#quickview-dialog[open]").waitFor();
  };
  const back = (page) => page.evaluate(() => history.back());
  const firstVisibleMessage = (page) => page.evaluate(() => {
    const thread = document.querySelector("#super-thread");
    const scroller = thread.parentElement;
    const top = scroller.getBoundingClientRect().top;
    const message = [...thread.querySelectorAll(".msg[data-id]")]
      .find((element) => element.getBoundingClientRect().bottom > top + 2);
    return {
      id: message?.dataset.id || "",
      offset: message ? Math.round(message.getBoundingClientRect().top - top) : null,
      scrollTop: Math.round(scroller.scrollTop),
    };
  });
  const queryState = (page, kind) => page.evaluate((kind) => {
    const thread = document.querySelector(kind === "pane" ? "#thread" : "#x-thread");
    const panel = document.querySelector(`#${kind}-query-jump-panel`);
    const scroller = [thread, thread.parentElement, thread.parentElement.parentElement]
      .find((element) => element.scrollHeight > element.clientHeight && ["auto", "scroll"].includes(getComputedStyle(element).overflowY)) || thread;
    const prompt = [...thread.querySelectorAll(".msg.user")].find((element) => element.textContent.includes("历史提问 1："));
    return {
      messages: thread.querySelectorAll(".msg.user").length,
      chatTop: Math.round(scroller.scrollTop),
      anchor: prompt ? Math.round(prompt.getBoundingClientRect().top - scroller.getBoundingClientRect().top) : null,
      panelOpen: !panel.hidden,
      panelTop: Math.round(panel.scrollTop),
      items: panel.querySelectorAll(".qj-item").length,
      selected: document.querySelector(`#${kind}-rail .is-selected`)?.getAttribute("aria-label") || "",
    };
  }, kind);

  await t.test("new Duomu messages do not replace the quickview reading anchor", async () => {
    const { context, page, errors } = await openPage(834, "#/duomu");
    try {
      await page.locator('#super-thread [data-id="e101"]').waitFor({ state: "attached" });
      await page.evaluate(() => {
        const thread = document.querySelector("#super-thread");
        const scroller = thread.parentElement;
        const target = thread.querySelector('[data-id="e101"]');
        scroller.scrollTop += target.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 160;
      });
      await page.waitForTimeout(250);
      const before = await firstVisibleMessage(page);
      assert.ok(before.id, "a source message is visible");
      await page.locator("#super-input").fill("速览返回草稿");
      await openDrawer(page);
      await page.locator(".qv-ext").first().click();
      await page.waitForFunction(() => location.hash.startsWith("#/auto/hooks/ext/"));
      await page.evaluate(() => window.rvNewMessage());
      await back(page);
      await page.waitForFunction(() => location.hash === "#/duomu");
      await page.waitForFunction((before) => {
        const thread = document.querySelector("#super-thread");
        const scroller = thread.parentElement;
        const top = scroller.getBoundingClientRect().top;
        const message = [...thread.querySelectorAll(".msg[data-id]")]
          .find((element) => element.getBoundingClientRect().bottom > top + 2);
        return message?.dataset.id === before.id &&
          Math.round(message.getBoundingClientRect().top - top) === before.offset;
      }, before, { timeout: 15000 });
      const after = await firstVisibleMessage(page);
      assert.equal(after.id, before.id);
      assert.equal(after.offset, before.offset);
      assert.equal(await page.locator("#super-input").inputValue(), "速览返回草稿");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  for (const kind of ["pane", "ext"]) {
    await t.test(`${kind} restores all 39 questions, the historical anchor and panel scroll`, async () => {
      const id = kind === "pane" ? "w3%3Ap1" : "x1";
      const route = kind === "pane" ? "p" : "x";
      const { context, page, errors } = await openPage(834, `#/${route}/${id}`);
      try {
        await page.addStyleTag({ content: ".query-jump-btn:not([hidden]) { display: inline-grid }" });
        await page.locator(`#${kind}-query-jump-btn`).click();
        await page.waitForFunction((kind) => document.querySelectorAll(`#${kind}-query-jump-panel .qj-item`).length === 30, kind);
        await page.locator(`#${kind}-query-jump-panel [data-query-more]`).click();
        await page.locator(`#${kind}-query-jump-panel .qj-item`).last().click();
        await page.locator(`${kind === "pane" ? "#thread" : "#x-thread"} .msg.user.flash`)
          .filter({ hasText: "历史提问 1：" }).waitFor();
        const input = page.locator(kind === "pane" ? "#input" : "#x-input");
        if (await input.isVisible()) await input.fill("隔离提问草稿");
        await page.locator(`#${kind}-query-jump-btn`).click();
        await page.locator(`#${kind}-query-jump-panel`).evaluate((element) => { element.scrollTop = 420; });
        await page.waitForTimeout(150);
        const before = await queryState(page, kind);
        await openDrawer(page);
        await page.locator(".qv-ext").first().click();
        await page.waitForFunction(() => location.hash.startsWith("#/auto/hooks/ext/"));
        await page.evaluate(() => { window.rvSlow = true; window.rvCold = true; });
        await back(page);
        await page.waitForFunction(({ kind, top }) => {
          const panel = document.querySelector(`#${kind}-query-jump-panel`);
          const prompt = [...document.querySelectorAll(kind === "pane" ? "#thread .msg.user" : "#x-thread .msg.user")]
            .find((element) => element.textContent.includes("历史提问 1："));
          return !panel.hidden && panel.textContent.includes("历史已索引") &&
            panel.querySelectorAll(".qj-item").length === 39 &&
            document.querySelectorAll(kind === "pane" ? "#thread .msg.user" : "#x-thread .msg.user").length === 39 &&
            Math.abs(panel.scrollTop - top) <= 2 && !!prompt;
        }, { kind, top: before.panelTop }, { timeout: 25000 });
        const after = await queryState(page, kind);
        assert.equal(after.messages, 39);
        assert.equal(after.items, 39);
        assert.equal(after.panelOpen, true);
        assert.ok(Math.abs(after.panelTop - before.panelTop) <= 2);
        assert.ok(Math.abs(after.chatTop - before.chatTop) <= 2);
        assert.ok(Math.abs(after.anchor - before.anchor) <= 2);
        assert.match(after.selected, /历史提问 1：/);
        if (await input.isVisible()) assert.equal(await input.inputValue(), "隔离提问草稿");
        assert.deepEqual(errors, []);
      } finally { await context.close(); }
    });
  }

  await t.test("same-route search Back restores the closed source search", async () => {
    const { context, page, errors } = await openPage(834, "#/duomu");
    try {
      assert.equal(await page.locator("#super-search").isHidden(), true);
      await openDrawer(page);
      await page.locator("#qv-search").click();
      await page.locator("#super-search-input").fill("验收");
      await page.waitForTimeout(400);
      await back(page);
      await page.waitForFunction(() => history.state.duomuIdx === 0 && location.hash === "#/duomu");
      await page.locator("#super-search").waitFor({ state: "hidden" });
      assert.equal(await page.locator("#super-search-input").inputValue(), "");
      assert.equal(await page.locator(".search-results").isHidden(), true);
      assert.equal(await page.evaluate(() => history.state.quickSource), undefined);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("Forward-reopened drawer restores same-route search on Back", async () => {
    const { context, page, errors } = await openPage(834, "#/duomu");
    try {
      await openDrawer(page);
      await back(page);
      await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
      await page.evaluate(() => history.forward());
      await page.locator("#quickview-dialog[open]").waitFor();
      await page.locator("#qv-search").click();
      await page.locator("#super-search").waitFor({ state: "visible" });
      await page.locator("#super-search-input").fill("回归样本");
      await back(page);
      await page.waitForFunction(() => history.state?.duomuIdx === 0 && location.hash === "#/duomu");
      await page.locator("#super-search").waitFor({ state: "hidden" });
      assert.equal(await page.locator("#super-search-input").inputValue(), "");
      assert.equal(await page.locator(".search-results").isHidden(), true);
      assert.equal(await page.evaluate(() => history.state.quickSource), undefined);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("closing search opened from the drawer leaves no dead step", async () => {
    const { context, page, errors } = await openPage(834, "#/duomu");
    const at = (idx) => page.waitForFunction((want) => history.state?.duomuIdx === want, idx);
    const search = page.locator("#super-search");
    try {
      await openDrawer(page);
      await page.locator("#qv-search").click();
      await search.waitFor({ state: "visible" });
      await at(1);
      await page.locator("#super-search-close").click();
      await search.waitFor({ state: "hidden" });
      await at(0);
      await page.locator("#super-search-btn").click();
      await search.waitFor({ state: "visible" });
      await at(1);
      await back(page);
      await search.waitFor({ state: "hidden" });
      await at(0);

      // The drawer moved to another page: closing search stays there, Back goes home.
      await page.evaluate(() => { location.hash = "#/changelog"; });
      await at(1);
      await openDrawer(page);
      await page.locator("#qv-search").click();
      await search.waitFor({ state: "visible" });
      await page.locator("#super-search-close").click();
      await search.waitFor({ state: "hidden" });
      await page.waitForTimeout(200);
      assert.equal(await page.evaluate(() => location.hash), "#/duomu");
      await page.locator("#super-search-btn").click();
      await search.waitFor({ state: "visible" });
      await at(3);
      await back(page);
      await search.waitFor({ state: "hidden" });
      await at(2);
      await back(page);
      await page.waitForFunction(() => location.hash === "#/changelog");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("Forward-reopened drawer captures source changes made after the first Back", async () => {
    const { context, page, errors } = await openPage(834, "#/duomu");
    try {
      await page.locator("#side-search-input").fill("shop-web");
      await openDrawer(page);
      await back(page);
      await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
      await page.locator("#side-search-clear").click();
      await page.locator("#side-search-input").fill("shop-api");

      // Search takes a step of its own, so opening it here would drop the drawer from Forward.
      await page.evaluate(() => history.forward());
      await page.locator("#quickview-dialog[open]").waitFor();
      await page.locator(".qv-ext").first().click();
      await page.waitForFunction(() => location.hash.startsWith("#/auto/hooks/ext/"));
      await back(page);
      await page.waitForFunction(() => location.hash === "#/duomu" && history.state?.duomuIdx === 0);
      await page.waitForTimeout(500);

      assert.equal(await page.locator("#side-search-input").inputValue(), "shop-api");
      assert.equal(await page.locator("#super-search").isVisible(), false);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  for (const closeVia of ["Escape", "outside"]) {
    await t.test(`manual ${closeVia} close stays closed through delayed history restore`, async () => {
      const { context, page, errors } = await openPage(834, "#/p/w3%3Ap1");
      try {
        await page.addStyleTag({ content: ".query-jump-btn:not([hidden]) { display: inline-grid }" });
        const btn = page.locator("#pane-query-jump-btn");
        const panel = page.locator("#pane-query-jump-panel");
        await btn.click();
        await page.waitForFunction(() => document.querySelectorAll("#pane-query-jump-panel .qj-item").length === 30);
        await panel.locator("[data-query-more]").click();
        await panel.locator(".qj-item").last().click();
        await page.locator("#thread .msg.user.flash").filter({ hasText: "历史提问 1：" }).waitFor();
        await page.waitForTimeout(250);
        const before = await queryState(page, "pane");
        await btn.click();
        await openDrawer(page);
        await page.locator(".qv-ext").first().click();
        await page.waitForFunction(() => location.hash.startsWith("#/auto/hooks/ext/"));
        await page.evaluate(() => { window.rvSlow = true; window.rvCold = true; });
        await back(page);
        await page.waitForFunction(() => {
          const panel = document.querySelector("#pane-query-jump-panel");
          const count = panel.querySelectorAll(".qj-item").length;
          return !panel.hidden && count > 0 && count < 39;
        });
        if (closeVia === "Escape") await page.keyboard.press("Escape");
        else await page.locator("#input").click();
        assert.equal(await panel.isHidden(), true);
        await page.waitForFunction(() => document.querySelectorAll("#thread .msg.user").length === 39, undefined, { timeout: 25000 });
        await page.waitForFunction(() => document.querySelector("#pane-rail .is-selected")?.getAttribute("aria-label")?.includes("历史提问 1："), undefined, { timeout: 25000 });
        assert.equal(await panel.isHidden(), true, "finished restore also honors the manual dismissal");
        assert.equal(await panel.locator(".qj-item").count(), 39, "hidden panel data is still ready for a later reopen");
        const after = await queryState(page, "pane");
        assert.equal(after.messages, 39);
        assert.match(after.selected, /历史提问 1：/);
        assert.ok(Math.abs(after.chatTop - before.chatTop) <= 2);
        assert.ok(Math.abs(after.anchor - before.anchor) <= 2);
        assert.deepEqual(errors, []);
      } finally { await context.close(); }
    });
  }

  await t.test("mixed pending order, compact hierarchy and invalid history steps", async () => {
    const { context, page, errors } = await openPage(390, "#/");
    try {
      await page.evaluate(() => { window.rvMixed = true; window.rvPush(); });
      await openDrawer(page);
      await page.locator("#qv-pending .qv-item").nth(1).waitFor();
      const pending = await page.locator("#qv-pending .qv-item").allTextContents();
      assert.match(pending[0], /待你确认/);
      assert.match(pending[1], /待你回复/);
      assert.equal(await page.locator("#qv-pending .qv-pending-primary").count(), 1);
      await page.waitForFunction(() => document.querySelectorAll(".qv-task-item").length === 3);
      const primaryBackground = await page.locator("#qv-pending .qv-pending-primary")
        .evaluate((element) => getComputedStyle(element).backgroundColor);
      assert.notEqual(primaryBackground, "rgba(0, 0, 0, 0)");
      assert.equal(await page.locator(".qv-task-item").count(), 3);
      assert.equal(await page.getByText("最近完成", { exact: true }).count(), 0);
      const extensionRows = await page.locator(".qv-ext").evaluateAll((elements) => elements.map((element) => ({
        name: element.querySelector(".qv-ext-name")?.textContent || "",
        top: Math.round(element.getBoundingClientRect().top),
      })));
      const feishu = extensionRows.find((row) => row.name.startsWith("飞书"));
      const wechat = extensionRows.find((row) => row.name === "微信");
      const sameRowCount = (target) => extensionRows.filter((row) => Math.abs(row.top - target.top) <= 2).length;
      assert.ok(
        feishu && wechat && sameRowCount(feishu) >= 2 && sameRowCount(wechat) >= 2,
        `extensions share rows: ${JSON.stringify(extensionRows)}`
      );
      if (screenshotDir) await page.screenshot({ path: path.join(screenshotDir, "quickview-final-390.png"), animations: "disabled" });

      await page.setViewportSize({ width: 1440, height: 900 });
      await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
      await page.waitForFunction(() => !history.state?.quickView && history.state?.duomuIdx === 0);
      assert.equal(await page.locator("#quickview-btn").isHidden(), true);
      await page.evaluate(() => history.forward());
      await page.waitForTimeout(1000);
      assert.equal(await page.locator("#quickview-dialog").evaluate((element) => element.open), false);
      assert.equal(await page.evaluate(() => !!history.state?.quickView), false);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });

  await t.test("disabled setting cannot reopen the drawer through Forward", async () => {
    const { context, page, errors } = await openPage(390, "#/");
    try {
      await openDrawer(page);
      await page.evaluate(() => localStorage.setItem("review.settings", JSON.stringify({ mobile_quickview: false })));
      await page.reload();
      await page.locator("#app").waitFor({ state: "visible" });
      await page.waitForFunction(() => !history.state?.quickView && history.state?.duomuIdx === 0);
      assert.equal(await page.locator("#quickview-btn").isHidden(), true);
      await page.evaluate(() => history.forward());
      await page.waitForTimeout(1000);
      assert.equal(await page.locator("#quickview-dialog").evaluate((element) => element.open), false);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  });
});
