import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://collie-foldable-test.example";
const assets = new URL("../../docs/demo/", import.meta.url);
const types = {
  html: "text/html; charset=utf-8", js: "text/javascript", css: "text/css",
  svg: "image/svg+xml", png: "image/png", woff2: "font/woff2",
};
const quota = { id: "quota", label: "Claude 额度", icon_url: "icon.svg", state: "ready", status: {
  title: "Claude 额度", compact: "Claude 2/3 · 5H 94% · 7D 90% · 今日 2.64B · 缓存 98.1%",
  items: [
    { label: "Claude", value: "2/3" }, { label: "5H", value: "94%", percent: 94 },
    { label: "7D", value: "90%", percent: 90 }, { label: "今日", value: "2.64B" }, { label: "缓存", value: "98.1%" },
  ],
} };

async function openDemo(context, { width, right = 0, savedSide, withRun = false }) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  const fixture = demo
    .replace("return json({ slots: [demoHeaderStatusSlot()] });", `return json({ slots: ${JSON.stringify([quota])} });`)
    .replace("queued_router: 0", "queued_router: 2")
    .replace("  const pinnedIds", `
      for (const name of ["复核多机设备切换和桌面会话同步", "检查消息历史记录加载和恢复位置"]) {
        workers.push({ ...workers[0], name, pane_id: "", status: "working" });
      }
      ${withRun ? `entries.push(
        entry("user", "请继续核对。", { re: { entry: entries[1].id } }),
        entry("collie", "核对完成。", { re: { entry: entries[1].id } }),
      );` : ""}
      const pinnedIds`);
  assert.notEqual(fixture, demo);
  if (savedSide) await context.addInitScript(({ side, origin }) => {
    if (window === window.top && location.origin === origin && localStorage.getItem("duomu.sideW") === null) {
      localStorage.setItem("duomu.sideW", side);
    }
  }, { side: String(savedSide), origin });
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const path = url.pathname.slice(1) || "index.html";
    if (path === "demo.js") return route.fulfill({ contentType: types.js, body: fixture });
    const contentType = types[path.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(path) || path.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(new URL(path, assets)) });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
  const page = await context.newPage();
  if (right) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: { right, rightMax: right } });
  }
  await page.goto(origin + "/#/duomu");
  await page.locator("#v-duomu .hs-trigger").waitFor();
  await page.waitForFunction((w) => {
    const crew = document.querySelector("#crew");
    return innerWidth === w && crew.childElementCount >= 4
      && crew.textContent.includes("复核多机设备切换和桌面会话同步")
      && crew.textContent.includes("检查消息历史记录加载和恢复位置");
  }, width);
  await page.evaluate(() => document.fonts.ready);
  return page;
}

async function saveScreenshot(page, name) {
  if (!screenshots) return;
  await page.screenshot({
    path: join(screenshots, name + ".png"), scale: "css", animations: "disabled",
    style: ".demo-badge { visibility: hidden; }",
  });
}

async function checkSettingsWidth(page, right) {
  const cards = page.locator("#settings-form .set-sec");
  await cards.first().waitFor();
  const overflow = await cards.evaluateAll((nodes, right) => nodes.map((card) => {
    const edge = card.getBoundingClientRect().right;
    return { edge, internal: card.scrollWidth - card.clientWidth, safeEdge: innerWidth - right };
  }).filter(({ edge, internal, safeEdge }) => edge > safeEdge || internal > 1), right);
  assert.deepEqual(overflow, [], "settings cards and their contents fit inside the safe area");
  assert.ok(await page.locator("#duomu-settings-body").evaluate((body) => body.scrollWidth <= body.clientWidth));
}

const cases = [
  { name: "390-phone", width: 390, height: 844, touch: true, side: 0 },
  { name: "640-portrait", width: 640, height: 800, touch: true, side: 0, exp: 260 },
  { name: "709-portrait", width: 709, height: 735, touch: true, side: 0, exp: 268 },
  { name: "768-landscape", width: 768, height: 670, touch: true, side: 0, exp: 268, right: 36, savedSide: 313 },
  { name: "820-touch-tablet", width: 820, height: 1180, touch: true, side: 0, exp: 268 },
  { name: "900-desktop", width: 900, height: 700, touch: false, side: 313, savedSide: 313 },
  { name: "1024-tablet", width: 1024, height: 768, touch: true, side: 268 },
  { name: "1440-desktop", width: 1440, height: 900, touch: false, side: 300 },
];

test("Restoring the desktop sidebar leaves room for chat and open panels", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  t.after(() => browser.close());
  for (const scenario of [
    { name: "default-file", width: 1100, side: 268, file: 412, run: 0 },
    { name: "dragged-file", width: 1440, savedSide: 520, side: 520, file: 500, run: 0, drag: "file" },
    { name: "dragged-run", width: 1440, side: 300, file: 0, run: 720, drag: "run" },
    { name: "both-panels-fit", width: 1440, savedSide: 520, side: 300, file: 360, run: 360, both: true },
    { name: "only-file-fits", width: 1200, side: 300, file: 360, run: 0, both: true },
  ]) {
    await t.test(scenario.name, async (subtest) => {
      const { width, side, file, run, both, drag } = scenario;
      const context = await browser.newContext({ viewport: { width, height: 900 }, serviceWorkers: "block" });
      subtest.after(() => context.close());
      const page = await openDemo(context, { ...scenario, withRun: Boolean(run || both) });
      const toggle = page.locator(".sidebar-toggle");
      const collapse = await toggle.evaluate((button) => {
        button.click();
        return document.querySelector(".main").getBoundingClientRect().left;
      });
      assert.equal(collapse, 0, "chat fills the sidebar track immediately");

      const dragPanel = async (grip, x) => {
        await page.waitForFunction(() => document.querySelector("#app").getAnimations().length === 0);
        const box = await page.locator(grip).boundingBox();
        assert.ok(box);
        const y = box.y + box.height / 2;
        await page.mouse.move(box.x + box.width - 2, y);
        await page.mouse.down();
        await page.mouse.move(x, y, { steps: 4 });
        await page.mouse.up();
      };
      if (file) {
        await page.locator('a.fpath[data-path$="perf-audit-v1.4.md"]').first().click();
        await page.locator("#fv-body .fv-md").waitFor();
        if (drag === "file" || both) await dragPanel("#fv-grip", width - (both ? 360 : 980));
      }
      if (run || both) {
        await page.locator("#super-thread .run-more").click();
        await page.locator("#run-thread .msg").first().waitFor();
        if (drag === "run") await dragPanel("#run-grip", width - 980);
      }
      const expanded = await toggle.evaluate((button) => {
        button.click();
        const widthOf = (selector) => document.querySelector(selector).offsetWidth;
        return {
          side: widthOf(".side"), chat: widthOf(".main"), file: widthOf("#file-view"),
          run: document.querySelector(".has-run") ? widthOf("#run-view") : 0,
          overflow: document.documentElement.scrollWidth - innerWidth,
        };
      });
      assert.deepEqual(expanded, { side, chat: width - side - file - run, file, run, overflow: 0 });
      assert.ok(expanded.chat >= 420);
      assert.equal(await toggle.getAttribute("aria-expanded"), "true");
      if (scenario.savedSide) assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("duomu.sideW"))), scenario.savedSide);
      if (drag) assert.equal(await page.evaluate((key) => JSON.parse(localStorage.getItem("duomu." + key)), drag + "W"), 980);
      if (both && !run) await page.waitForFunction(() => !history.state.run && history.state.file);
      await saveScreenshot(page, "restored-" + scenario.name);
    });
  }
});

test("Duomu chat adapts to phone, fold-out, tablet, and desktop windows", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  t.after(() => browser.close());
  for (const { name, width, height, touch, side, exp, right = 0, savedSide } of cases) {
    await t.test(name, async (subtest) => {
      const context = await browser.newContext({
        viewport: { width, height }, isMobile: touch, hasTouch: touch, deviceScaleFactor: touch ? 2.625 : 1,
        serviceWorkers: "block", reducedMotion: "reduce", locale: "zh-CN", colorScheme: "light",
      });
      subtest.after(() => context.close());
      const pageErrors = [];
      context.on("page", (page) => page.on("pageerror", (error) => pageErrors.push(error.message)));
      subtest.after(() => assert.deepEqual(pageErrors, []));
      if (touch) await context.addInitScript(() => {
        if (window === window.top && location.origin !== "null") localStorage.setItem("duomu.crewStrip.mobile", "true");
      });
      const page = await openDemo(context, { width, right, savedSide });
      const layout = await page.evaluate(() => {
        const box = (selector) => document.querySelector(selector).getBoundingClientRect();
        const meta = document.querySelector("#v-duomu .d-meta");
        const quota = document.querySelector("#v-duomu .hs-mobile-t");
        return {
          side: box(".side").width, chat: box("#super-thread").width,
          titleBottom: box("#v-duomu .d-title").bottom, slotTop: box("#duomu-hdr-slots").top,
          metaFits: meta.scrollWidth <= meta.clientWidth,
          quotaFits: quota.clientWidth > 0 && quota.scrollWidth <= quota.clientWidth + 1
            && quota.getBoundingClientRect().height <= (parseFloat(getComputedStyle(quota).lineHeight) || 18) * 1.45
            && quota.textContent.includes("5H") && quota.textContent.includes("7D"),
          shellFits: document.documentElement.scrollWidth === innerWidth,
          rightEdges: ["#v-duomu .d-head", "#v-duomu .crew-strip", "#v-duomu .viewer", "#super-composer"].map((s) => box(s).right),
          composerContentRight: box("#super-composer .cbox").right,
        };
      });
      assert.ok(Math.abs(layout.side - side) < 1, `sidebar: ${layout.side}`);
      assert.ok(layout.shellFits);
      assert.ok(layout.rightEdges.every((edge) => Math.abs(edge - width) < 1));
      const toggle = page.locator(".sidebar-toggle");
      const compact = touch && width >= 600 && width <= 1000;
      assert.equal(await toggle.isVisible(), compact || !touch);
      if (width < 600 || compact) {
        assert.ok(layout.slotTop >= layout.titleBottom, "quota uses its own row");
        assert.ok(layout.quotaFits, "the quota summary stays single-line with 5H and 7D visible");
        assert.ok(layout.metaFits, "metadata fits its own line boxes");
      } else {
        assert.ok(layout.slotTop < layout.titleBottom, "tablet and desktop keep the inline quota");
      }
      await saveScreenshot(page, "after-" + name);
      if (width === 390) {
        await page.locator("#v-duomu .back").tap(); await page.locator(".side").waitFor();
        await page.locator("#nav-duomu").tap(); await page.locator("#v-duomu").waitFor();
        assert.equal(await toggle.isVisible(), false);
      }
      if (compact) {
        assert.equal(await toggle.getAttribute("aria-expanded"), "false");
        await toggle.tap();
        await page.locator(".side").waitFor();
        assert.equal(Math.round((await page.locator(".side").boundingBox()).width), exp);
      }
      if (width === 709) {
        const sidebar = page.locator(".side"), grip = page.locator("#side-grip");
        await page.locator("#nav-pending").evaluate(el => { el.textContent = "19"; });
        assert.ok(await page.locator("#nav-duomu .name").evaluate(el => el.scrollWidth <= el.clientWidth));
        const project = page.locator(".proj:not(.lark-task-fold) summary h2").first();
        assert.ok(await project.evaluate(el => {
          const name = el.querySelector(".gname");
          name.textContent = "client-dashboard";
          return el.getBoundingClientRect().height <= 28 && name.getBoundingClientRect().width >= 48;
        }));
        const cdp = await context.newCDPSession(page);
        const drag = async (x, expected) => {
          const y = 320, start = (await sidebar.boundingBox()).width;
          await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: start, y }] });
          await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x, y }] });
          await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
          await page.waitForFunction(w => Number(localStorage.getItem("duomu.compactSideW")) === w, expected);
          assert.equal((await sidebar.boundingBox()).width, expected);
        };
        await drag(100, 222);
        await drag(600, width - 380);
        await grip.dragTo(page.locator("#app"), { targetPosition: { x: 300, y: 320 } });
        await page.waitForFunction(() => localStorage.getItem("duomu.compactSideW") === "300");
        const reopen = async () => {
          await toggle.waitFor();
          assert.equal(await toggle.getAttribute("aria-expanded"), "false");
          await toggle.tap();
          await sidebar.waitFor();
        };
        await page.reload();
        await reopen();
        assert.equal((await sidebar.boundingBox()).width, 300);
        await page.setViewportSize({ width: 390, height });
        await sidebar.waitFor({ state: "hidden" });
        await page.setViewportSize({ width, height });
        await reopen();
        assert.equal((await sidebar.boundingBox()).width, 300);
      }
      if (width === 900) {
        const grip = await page.locator(".side-grip").boundingBox();
        assert.ok(grip);
        await page.mouse.move(grip.x + grip.width / 2, grip.y + 320);
        await page.mouse.down();
        await page.mouse.move(grip.x + 32, grip.y + 320, { steps: 4 });
        await page.mouse.up();
        assert.ok(await page.evaluate(() => JSON.parse(localStorage.getItem("duomu.sideW")) > 313));
      }
      if (!touch) {
        const aside = page.locator(".side");
        const composer = page.locator("#super-input");
        const savedWidth = await aside.evaluate((el) => el.offsetWidth);
        await composer.fill("收起侧栏时保留这条草稿");
        await page.getByRole("button", { name: "收起会话列表" }).click();
        await aside.waitFor({ state: "hidden" });
        assert.equal(await toggle.getAttribute("aria-expanded"), "false");
        assert.equal(await composer.inputValue(), "收起侧栏时保留这条草稿");
        await page.waitForFunction((w) => document.querySelector(".main").clientWidth === w, width);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
        await saveScreenshot(page, "after-" + name + "-collapsed");
        await page.reload();
        await toggle.waitFor();
        assert.equal(await toggle.getAttribute("aria-expanded"), "false");
        assert.equal(await aside.isVisible(), false);
        await toggle.press("Enter");
        await aside.waitFor();
        await page.waitForFunction((w) => document.querySelector(".side").offsetWidth === w, savedWidth);
        assert.equal(await toggle.getAttribute("aria-expanded"), "true");
        await saveScreenshot(page, "after-" + name + "-restored");
        if (width === 1440) {
          await page.goto(origin + "/#/file?path=perf-audit-v1.4.md");
          await page.locator("#v-file").waitFor();
          assert.equal(await aside.isVisible(), false);
          assert.equal(await toggle.isVisible(), false);
        }
      }
      if (width !== 768) return;

      assert.ok(layout.chat >= 420, `safe chat width: ${layout.chat}`);
      assert.ok(layout.composerContentRight <= width - right);
      const owned = page.locator('.side .item[href="#/p/w6%3Ap1%40macbook"]');
      await owned.waitFor();
      const row = await owned.evaluate((el) => {
        const title = el.querySelector(".nm"), badge = el.querySelector(".by-duomu");
        return {
          titleWidth: title.clientWidth, fontSize: parseFloat(getComputedStyle(title).fontSize),
          titleFits: title.scrollHeight <= title.clientHeight,
          badgeBelow: badge.getBoundingClientRect().top >= title.getBoundingClientRect().bottom,
        };
      });
      assert.ok(row.titleWidth >= 8 * row.fontSize);
      assert.ok(row.titleFits && row.badgeBelow, "ownership badge does not clip the title");
      const crew = page.locator("#crew");
      await page.locator("#crew[data-more]").waitFor();
      const cdp = await context.newCDPSession(page);
      const strip = await crew.boundingBox();
      const y = Math.round(strip.y + strip.height / 2);
      const x = Math.round(strip.x + strip.width - 18);
      const distance = strip.width - 36;
      for (let swipe = 0; swipe < 2; swipe++) {
        await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
        for (let step = 1; step <= 8; step++) {
          await cdp.send("Input.dispatchTouchEvent", {
            type: "touchMove", touchPoints: [{ x: x - step * distance / 8, y }],
          });
        }
        await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      }
      await page.locator("#crew:not([data-more])").waitFor();
      assert.ok(await crew.evaluate((el) => el.scrollLeft > 0));
      await saveScreenshot(page, "after-768-workers-end");
      await crew.evaluate((el) => { el.scrollLeft = 0; });
      await page.locator("#crew[data-more]").waitFor();

      await page.locator("#v-duomu .hs-trigger").tap();
      const panel = page.locator("#v-duomu .hs-panel");
      await panel.waitFor();
      const panelBox = await panel.boundingBox();
      assert.ok(panelBox.x >= 0 && panelBox.x + panelBox.width <= width - right);
      await page.keyboard.press("Escape");
      await panel.waitFor({ state: "hidden" });

      const composer = page.locator("#super-input");
      await composer.fill("旋转时保留这条草稿");
      await toggle.tap();
      await page.locator(".side").waitFor({ state: "hidden" });
      assert.equal(await toggle.getAttribute("aria-expanded"), "false");
      assert.equal(await composer.inputValue(), "旋转时保留这条草稿");
      await saveScreenshot(page, "after-768-sidebar-collapsed");
      await page.reload();
      await composer.waitFor();
      assert.equal(await toggle.getAttribute("aria-expanded"), "false");
      assert.equal(await page.locator(".side").isVisible(), false);
      await page.setViewportSize({ width: 599, height: 735 }); await toggle.waitFor({ state: "hidden" });
      await page.setViewportSize({ width: 1024, height: 768 }); await page.locator(".side").waitFor();
      assert.equal(await toggle.isVisible(), false);
      await page.setViewportSize({ width, height }); await toggle.waitFor();
      assert.equal(await page.locator(".side").isVisible(), false);
      await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: { left: 24, leftMax: 24, right, rightMax: right } });

      const routes = [
        ["auto", "#/auto", "#v-auto .d-head", ".auto-body"],
        ["settings", "#/settings/duomu", "#v-settings .d-head", "#duomu-settings-body"],
        ["devices", "#/devices", "#v-devices .d-head", ".auto-body"],
        ["pane", "#/p/w6%3Ap1%40macbook", "#detail .d-head", ".viewer"],
        ["reader", "#/file?path=perf-audit-v1.4.md", "#v-file .rv-head-inner", ".rv-scroller"],
      ];
      for (const [name, hash, selector, surface] of routes) {
        await page.goto(origin + "/" + hash);
        const head = page.locator(selector);
        const routeToggle = head.locator(".sidebar-toggle");
        await routeToggle.waitFor();
        await routeToggle.press("Enter");
        await page.locator(".side").waitFor();
        assert.equal(await routeToggle.getAttribute("aria-expanded"), "true");
        assert.ok(await routeToggle.evaluate((el) => document.activeElement === el));
        if (name === "pane") {
          const title = owned.locator(".nm");
          assert.ok(await title.evaluate((el) => el.scrollHeight <= el.clientHeight), "selected row still shows its title");
        }
        await saveScreenshot(page, "after-768-" + name + "-expanded");
        if (name === "settings") {
          await checkSettingsWidth(page, right);
          await saveScreenshot(page, "after-768-settings-expanded");
        }
        await routeToggle.press("Enter");
        await page.locator(".side").waitFor({ state: "hidden" });
        assert.ok(await routeToggle.evaluate((el) => document.activeElement === el));
        const bounds = await head.evaluate((el, surface) => {
          const view = el.closest(".view");
          const body = view.querySelector(surface);
          return {
            headRight: el.getBoundingClientRect().right,
            headPadding: parseFloat(getComputedStyle(el).paddingRight),
            headLeftPadding: parseFloat(getComputedStyle(el).paddingLeft),
            bodyRight: body.getBoundingClientRect().right,
            bodyPadding: parseFloat(getComputedStyle(body).paddingRight),
          };
        }, surface);
        assert.equal(bounds.headRight, width);
        assert.equal(bounds.bodyRight, width);
        assert.ok(bounds.headPadding >= right && bounds.bodyPadding >= right && bounds.headLeftPadding >= 24,
          name + " safe areas: " + JSON.stringify(bounds));
        if (name === "settings") {
          await checkSettingsWidth(page, right);
          await saveScreenshot(page, "after-768-settings-collapsed");
        } else {
          await saveScreenshot(page, "after-768-" + name + "-collapsed");
        }
      }
      await toggle.press("Enter");
      await page.locator("#nav-duomu").tap();
      await page.locator("#v-duomu .sidebar-toggle").waitFor();
      assert.equal(await toggle.getAttribute("aria-expanded"), "true");
    });
  }
});

test("Phone search stays capsule, aligned and fluid through fold transitions", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  t.after(() => browser.close());
  const context = await browser.newContext({
    viewport: { width: 360, height: 800 }, isMobile: true, hasTouch: true,
    deviceScaleFactor: 2.5, serviceWorkers: "block", reducedMotion: "reduce", locale: "zh-CN",
  });
  t.after(() => context.close());
  const page = await openDemo(context, { width: 360 });
  const pageErrors = [];
  page.on("pageerror", error => pageErrors.push(error.message));
  t.after(() => assert.deepEqual(pageErrors, []));
  const search = page.locator(".side-search-field");
  const showSidebar = async () => {
    if (!await search.isVisible()) {
      await page.evaluate(() => document.activeElement?.blur());
      const back = page.locator(".back:visible").first();
      if (await back.count()) await back.tap();
    }
    await search.waitFor({ state: "visible" });
  };
  await showSidebar();
  await page.evaluate(() => {
    // A zero-height shrinkable child makes the intrinsic grid minimum deterministic.
    const probe = document.createElement("div");
    probe.setAttribute("aria-hidden", "true");
    probe.style.cssText = "height:0;min-width:0;overflow:hidden;white-space:nowrap";
    probe.textContent = "intrinsic-width-".repeat(12);
    document.querySelector(".side").append(probe);
  });
  const alignmentTolerancePx = 0.75;
  const samples = [];
  const check = async (label, width, height) => {
    await page.waitForFunction(({ width, height }) => innerWidth === width && innerHeight === height, { width, height });
    await showSidebar();
    const sample = await page.evaluate(() => {
      const box = selector => document.querySelector(selector).getBoundingClientRect();
      const app = document.querySelector("#app");
      const side = box(".side"), search = box(".side-search-field"), batch = box("#side-batch-read");
      const nav = box("#nav-duomu .nav-right"), navIcon = box("#nav-duomu .nav-ico");
      return {
        drawer: document.body.classList.contains("mob-drawer-open"),
        width: innerWidth, height: innerHeight, sideWidth: side.width, appScrollWidth: app.scrollWidth,
        searchRight: search.right, batchRight: batch.right, searchHeight: search.height,
        radius: parseFloat(getComputedStyle(document.querySelector(".side-search-field")).borderTopLeftRadius),
        fieldIconLeftDelta: search.x - navIcon.x, outerRightDelta: batch.right - nav.right,
        batchCenterDelta: batch.y + batch.height / 2 - search.y - search.height / 2,
      };
    });
    const issues = [];
    const expectedWidth = sample.drawer ? Math.min(width * .86, 312) : width;
    if (Math.abs(sample.sideWidth - expectedWidth) > 1) issues.push("sidebar-track-not-fluid");
    if (sample.appScrollWidth > width + 1) issues.push("app-content-clipped");
    if (sample.searchRight > width + 1 || sample.batchRight > width + 1) issues.push("search-row-outside-viewport");
    if (sample.radius + 1 < sample.searchHeight / 2) issues.push("search-not-capsule");
    for (const key of ["fieldIconLeftDelta", "outerRightDelta", "batchCenterDelta"]) {
      if (Math.abs(sample[key]) > alignmentTolerancePx) issues.push(key + "-misaligned");
    }
    samples.push({ label, ...sample, issues });
    await saveScreenshot(page, "search-fold-" + label);
  };
  for (const width of [344, 360, 384, 412, 599]) {
    await page.setViewportSize({ width, height: 800 });
    await check(String(width), width, 800);
  }
  for (const [width, height] of [[768, 900], [1024, 800]]) {
    await page.setViewportSize({ width, height });
    await page.waitForFunction(width => innerWidth === width, width);
  }
  await page.setViewportSize({ width: 844, height: 390 });
  await check("844-landscape", 844, 390);
  for (const width of [412, 360, 384, 344]) {
    await page.setViewportSize({ width, height: 800 });
    await check(width + "-return", width, 800);
  }
  for (const stateClass of ["has-file", "has-run"]) {
    await page.evaluate(name => document.querySelector("#app").classList.add(name), stateClass);
    await check("344-" + stateClass, 344, 800);
    await page.evaluate(name => document.querySelector("#app").classList.remove(name), stateClass);
  }
  assert.deepEqual(samples.flatMap(sample => sample.issues.map(issue => `${sample.label}:${issue}`)), []);
});
