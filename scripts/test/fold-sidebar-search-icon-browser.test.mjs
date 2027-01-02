// Browser E2E regression for moving #side-search-fulltext into .side-head-actions
// (right of #new-btn) on unfolded foldable screens (600-1000px width, >= 501px
// height, pointer: coarse), matching the narrow phone drawer placement, sizing,
// spacing, touch hit area, and behavior while leaving desktop, narrow phone,
// landscape phone, and >1000px touch tablet unchanged.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const origin = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDemo(t, {
  width,
  height,
  touch = true,
  hash = "#/duomu",
  lang = "zh",
  theme = "light",
  textSize = "",
  compactSideW = null,
  quickview = false,
  expandSidebar = false,
  openDrawer = false,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: touch ? 2 : 1,
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ lg, th, ts, sw }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    if (ts) localStorage.setItem("duomu.text", JSON.stringify(ts));
    else localStorage.removeItem("duomu.text");
    localStorage.removeItem("duomu.sidebarCollapsed");
    if (sw !== null) localStorage.setItem("duomu.compactSideW", JSON.stringify(sw));
    else localStorage.removeItem("duomu.compactSideW");
  }, { lg: lang, th: theme, ts: textSize, sw: compactSideW });

  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  const query = quickview ? "?quickview=1" : "";
  await page.goto(origin + query + hash, { waitUntil: "networkidle" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  await page.locator("#side-groups .item[data-row]").first().waitFor({ state: "attached" });
  if (openDrawer) {
    await page.locator("#v-duomu .back").tap();
    await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  }
  if (expandSidebar) {
    const toggle = page.locator("#v-duomu .sidebar-toggle");
    if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") === "false") {
      await toggle.tap();
    }
    await page.locator(".side").waitFor({ state: "visible" });
  }
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

async function readSidebarHeaderGeometry(page) {
  return page.evaluate(() => {
    const box = (el) => {
      const r = el.getBoundingClientRect();
      return {
        left: r.left, right: r.right, top: r.top, bottom: r.bottom,
        width: r.width, height: r.height,
        cx: r.left + r.width / 2, cy: r.top + r.height / 2,
      };
    };
    const hitBox = (el) => {
      const r = el.getBoundingClientRect();
      const a = getComputedStyle(el, "::after");
      if (a.content === "none" || a.content === "") return box(el);
      const top = parseFloat(a.top) || 0;
      const right = parseFloat(a.right) || 0;
      const bottom = parseFloat(a.bottom) || 0;
      const left = parseFloat(a.left) || 0;
      const l = r.left + left, ri = r.right - right, t = r.top + top, b = r.bottom - bottom;
      return { left: l, right: ri, top: t, bottom: b, width: ri - l, height: b - t };
    };
    const side = document.querySelector(".side");
    const head = document.querySelector(".side-head");
    const brand = document.querySelector(".side-head .brand");
    const brandSpan = document.querySelector(".side-head .brand span");
    const actions = document.querySelector(".side-head-actions");
    const newBtn = document.querySelector("#new-btn");
    const ftBtns = [...document.querySelectorAll("#side-search-fulltext")];
    const ft = ftBtns[0];
    const searchRow = document.querySelector(".side-search-row");
    const searchField = document.querySelector(".side-search-field");
    const visibleHeadBtns = [...actions.querySelectorAll(":scope > button")]
      .filter((el) => el.getBoundingClientRect().width > 0)
      .map((el) => el.id);
    const visibleSearchBtns = [...searchRow.querySelectorAll(":scope > .icon-btn")]
      .filter((el) => el.getBoundingClientRect().width > 0)
      .map((el) => el.id);
    const hitAt = (x, y) => document.elementFromPoint(x, y)?.closest("button")?.id || null;
    const newRect = box(newBtn);
    const ftRect = box(ft);
    const newHit = hitBox(newBtn);
    const ftHit = hitBox(ft);
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      ftCount: ftBtns.length,
      ftParentClass: ft.parentElement?.className || "",
      inMainTopbar: Boolean(document.querySelector("#v-duomu > .d-head #side-search-fulltext")),
      visibleHeadBtns,
      visibleSearchBtns,
      actionsGap: parseFloat(getComputedStyle(actions).gap) || 0,
      actionsPosition: getComputedStyle(actions).position,
      searchColsCount: getComputedStyle(searchRow).gridTemplateColumns.trim().split(/\s+/).length,
      sideRect: box(side),
      headRect: box(head),
      brandRect: box(brand),
      brandClipped: brandSpan.scrollWidth > brandSpan.clientWidth + 0.5,
      brandScrollW: brandSpan.scrollWidth,
      brandClientW: brandSpan.clientWidth,
      actionsRect: box(actions),
      newRect,
      ftRect,
      newHit,
      ftHit,
      fieldRect: box(searchField),
      selectRect: box(document.querySelector("#side-select-btn")),
      batchRect: box(document.querySelector("#side-batch-read")),
      // Real hit-testing samples across both buttons' visible and expanded touch areas.
      hits: {
        newCenter: hitAt(newRect.cx, newRect.cy),
        newLeftEdge: hitAt(newRect.left + 1, newRect.cy),
        newRightEdge: hitAt(newRect.right - 1, newRect.cy),
        newTopHit: hitAt(newRect.cx, newHit.top + 1),
        newBottomHit: hitAt(newRect.cx, newHit.bottom - 1),
        ftCenter: hitAt(ftRect.cx, ftRect.cy),
        ftLeftEdge: hitAt(ftRect.left + 1, ftRect.cy),
        ftRightEdge: hitAt(ftRect.right - 1, ftRect.cy),
        ftTopHit: hitAt(ftRect.cx, ftHit.top + 1),
        ftBottomHit: hitAt(ftRect.cx, ftHit.bottom - 1),
      },
    };
  });
}

test("foldable unfolded places #side-search-fulltext right of + matching narrow drawer with isolated hit areas and intact behavior", async (t) => {
  const narrow = await openDemo(t, { width: 390, height: 844, touch: true, openDrawer: true });
  const ref = await readSidebarHeaderGeometry(narrow);
  assert.deepEqual(ref.visibleHeadBtns, ["new-btn", "side-search-fulltext", "mob-drawer-close"]);

  for (const [width, height] of [[600, 800], [680, 780], [710, 780], [768, 670], [820, 900], [1000, 800]]) {
    const tag = `fold-${width}x${height}`;
    const page = await openDemo(t, { width, height, touch: true, expandSidebar: true });
    const g = await readSidebarHeaderGeometry(page);

    assert.equal(g.overflowX, false, `${tag}: no horizontal overflow`);
    assert.equal(g.ftCount, 1, `${tag}: single #side-search-fulltext instance`);
    assert.equal(g.ftParentClass, "side-head-actions", `${tag}: fulltext icon lives in .side-head-actions`);
    assert.equal(g.inMainTopbar, false, `${tag}: right conversation topbar untouched`);
    assert.deepEqual(g.visibleHeadBtns, ["new-btn", "side-search-fulltext"], `${tag}: sits immediately right of +`);
    assert.deepEqual(g.visibleSearchBtns, ["side-select-btn", "side-batch-read"], `${tag}: checklist and double-check stay in search row`);
    assert.equal(g.searchColsCount, 3, `${tag}: search row collapses to 3 grid columns (1fr auto auto)`);

    // Matches narrow phone drawer sizing, spacing, and touch hit area.
    assert.equal(Math.round(g.newRect.width), Math.round(ref.newRect.width), `${tag}: + visible width matches narrow drawer`);
    assert.equal(Math.round(g.ftRect.width), Math.round(ref.ftRect.width), `${tag}: fulltext visible width matches narrow drawer`);
    assert.equal(Math.round(g.ftRect.height), Math.round(ref.ftRect.height), `${tag}: fulltext visible height matches narrow drawer`);
    assert.ok(g.ftRect.width <= 32.5 && g.ftRect.height <= 32.5, `${tag}: visible icon not enlarged (${g.ftRect.width}x${g.ftRect.height})`);
    assert.equal(g.actionsGap, ref.actionsGap, `${tag}: gap between + and fulltext matches narrow drawer (${ref.actionsGap}px)`);
    assert.equal(g.actionsPosition, "relative", `${tag}: .side-head-actions anchors tooltip`);
    assert.ok(Math.abs(g.ftRect.top - g.newRect.top) <= 0.5, `${tag}: aligned horizontally with +`);
    assert.ok(g.ftRect.left >= g.newRect.right + 3.5 && g.ftRect.left <= g.newRect.right + 4.5, `${tag}: 4px gap to right of +`);
    assert.ok(g.ftHit.height >= 43.5 && g.newHit.height >= 43.5, `${tag}: 44px mobile touch target height`);
    assert.ok(g.newHit.right < g.ftHit.left, `${tag}: hit boxes do not overlap (${g.newHit.right} vs ${g.ftHit.left})`);
    assert.ok(g.ftRect.right <= g.sideRect.right + 0.5, `${tag}: fulltext stays inside sidebar`);
    assert.ok(g.brandRect.right <= g.actionsRect.left - 2, `${tag}: title clears actions`);
    assert.equal(g.brandClipped, false, `${tag}: Duomu title not clipped`);

    // Search field takes freed width and stays aligned with remaining 2 icons.
    assert.ok(g.fieldRect.width >= 100, `${tag}: search field reclaimed freed width (${g.fieldRect.width.toFixed(1)}px)`);
    assert.ok(Math.abs(g.selectRect.cy - g.fieldRect.cy) <= 3 && Math.abs(g.batchRect.cy - g.fieldRect.cy) <= 3,
      `${tag}: remaining search row icons stay aligned`);

    // Hit testing: never steals clicks from + and vice versa.
    for (const key of ["newCenter", "newLeftEdge", "newRightEdge", "newTopHit", "newBottomHit"]) {
      assert.equal(g.hits[key], "new-btn", `${tag}: ${key} hits #new-btn`);
    }
    for (const key of ["ftCenter", "ftLeftEdge", "ftRightEdge", "ftTopHit", "ftBottomHit"]) {
      assert.equal(g.hits[key], "side-search-fulltext", `${tag}: ${key} hits #side-search-fulltext`);
    }

    if (width === 710) {
      // Real tap interaction: fulltext opens search; + opens launcher.
      await page.locator("#side-search-fulltext").tap();
      await page.locator("#super-search[open]").waitFor({ state: "visible" });
      assert.equal(await page.locator("#side-search-fulltext").getAttribute("aria-expanded"), "true");
      await page.keyboard.press("Escape");
      await page.locator("#super-search").waitFor({ state: "hidden" });

      await page.locator("#new-btn").tap();
      await page.locator("#launch[open]").waitFor({ state: "visible" });
      assert.equal(await page.locator("#super-search").isVisible(), false, `${tag}: tapping + must not open search`);
      await page.keyboard.press("Escape");
      await page.locator("#launch").waitFor({ state: "hidden" });
    }
  }
});

test("foldable sidebar fits narrowest/widest drag widths, zh/en, light/dark, large text, and quickview without clipping title", async (t) => {
  const cases = [
    { name: "narrowest-zh-light-large-qv", width: 710, height: 780, sideW: 222, lang: "zh", theme: "light", textSize: "large", quickview: true },
    { name: "narrowest-en-dark-large-qv", width: 710, height: 780, sideW: 222, lang: "en", theme: "dark", textSize: "large", quickview: true },
    { name: "widest-zh-dark", width: 820, height: 900, sideW: 360, lang: "zh", theme: "dark", textSize: "large", quickview: false },
    { name: "widest-en-light", width: 820, height: 900, sideW: 360, lang: "en", theme: "light", textSize: "", quickview: false },
  ];
  for (const cfg of cases) {
    const page = await openDemo(t, {
      width: cfg.width, height: cfg.height, touch: true,
      lang: cfg.lang, theme: cfg.theme, textSize: cfg.textSize,
      compactSideW: cfg.sideW, quickview: cfg.quickview, expandSidebar: true,
    });
    if (cfg.quickview) {
      await page.evaluate(() => {
        const qv = document.querySelector("#quickview-btn");
        if (qv) qv.hidden = false;
      });
    }
    const g = await readSidebarHeaderGeometry(page);
    assert.equal(g.overflowX, false, `${cfg.name}: no horizontal overflow`);
    assert.equal(g.brandClipped, false, `${cfg.name}: Duomu title not clipped (${g.brandScrollW}/${g.brandClientW})`);
    assert.ok(g.brandRect.right <= g.actionsRect.left, `${cfg.name}: title does not collide with actions`);
    assert.ok(g.ftRect.right <= g.sideRect.right + 0.5, `${cfg.name}: fulltext icon inside sidebar`);
    assert.equal(g.ftParentClass, "side-head-actions", `${cfg.name}: fulltext stays in header`);
    assert.ok(g.newHit.right < g.ftHit.left, `${cfg.name}: hit boxes stay separate`);
    assert.equal(g.hits.newCenter, "new-btn", `${cfg.name}: + hits #new-btn`);
    assert.equal(g.hits.ftCenter, "side-search-fulltext", `${cfg.name}: search hits #side-search-fulltext`);
  }
});

test("boundary transitions, desktop, narrow phone, landscape phone, and >1000px tablet stay accurate", async (t) => {
  // Desktop (pointer: fine) stays in .side-search-row at all widths including 680/700/1440.
  for (const [width, height] of [[680, 800], [700, 900], [1024, 768], [1440, 900]]) {
    const page = await openDemo(t, { width, height, touch: false });
    const g = await readSidebarHeaderGeometry(page);
    assert.equal(g.ftCount, 1, `desktop-${width}: single icon`);
    assert.equal(g.ftParentClass, "side-search-row", `desktop-${width}: stays in search row`);
    assert.deepEqual(g.visibleHeadBtns, ["new-btn"], `desktop-${width}: header keeps only +`);
    assert.deepEqual(g.visibleSearchBtns, ["side-search-fulltext", "side-select-btn", "side-batch-read"],
      `desktop-${width}: search row keeps all 3 icons`);
  }

  // Dynamic touch resize across phone (<600) <-> foldable (600-1000) <-> tablet (>1000) <-> landscape (height<=500).
  const page = await openDemo(t, { width: 599, height: 844, touch: true, openDrawer: true });
  assert.equal((await readSidebarHeaderGeometry(page)).ftParentClass, "side-head-actions", "599px phone: header");

  await page.setViewportSize({ width: 600, height: 800 });
  const toggle = page.locator("#v-duomu .sidebar-toggle");
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") === "false") await toggle.tap();
  await page.locator(".side-head-actions #side-search-fulltext").waitFor({ state: "visible" });
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleHeadBtns, ["new-btn", "side-search-fulltext"], "600px fold min: header");

  await page.setViewportSize({ width: 1000, height: 800 });
  await page.locator(".side-head-actions #side-search-fulltext").waitFor({ state: "visible" });
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleHeadBtns, ["new-btn", "side-search-fulltext"], "1000px fold max: header");

  await page.setViewportSize({ width: 1001, height: 800 });
  await page.locator(".side-search-row #side-search-fulltext").waitFor({ state: "visible" });
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleHeadBtns, ["new-btn"], "1001px tablet: back to search row");
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleSearchBtns,
    ["side-search-fulltext", "side-select-btn", "side-batch-read"], "1001px tablet: 3 search icons");

  await page.setViewportSize({ width: 710, height: 780 });
  await toggle.waitFor();
  assert.equal(await toggle.getAttribute("aria-expanded"), "false");
  await toggle.tap();
  await page.locator(".side-head-actions #side-search-fulltext").waitFor({ state: "visible" });
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleHeadBtns, ["new-btn", "side-search-fulltext"], "710px fold return: header");

  await page.setViewportSize({ width: 844, height: 390 });
  await page.locator("#v-duomu .back").tap();
  await page.locator("body.mob-drawer-open .side-head-actions #side-search-fulltext").waitFor({ state: "visible" });
  assert.deepEqual((await readSidebarHeaderGeometry(page)).visibleHeadBtns,
    ["new-btn", "side-search-fulltext", "mob-drawer-close"], "844x390 landscape phone: unchanged drawer header");
});

test("drawer keeps project actions under sticky filters and moves the same search trigger on unfold", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, { width: 390, height: 844, quickview: true });
  await page.locator("#v-duomu .back").tap();
  const search = page.locator("#side-search-fulltext");
  const head = page.locator(".side-head-actions button:visible");
  assert.deepEqual(await head.evaluateAll(nodes => nodes.slice(-3).map(b => b.id)),
    ["new-btn", "side-search-fulltext", "mob-drawer-close"]);
  assert.equal(await page.locator("[data-proj-add]:visible").count(), 0);
  const filtersFit = await page.evaluate(() => {
    const counts = document.querySelectorAll("#side-only .k");
    counts[0].textContent = "16";
    counts[1].textContent = "38";
    return [".side-scroll", ".side-head", ".side-tools", ".side-filter-row"].every(selector => {
      const el = document.querySelector(selector);
      return el.clientWidth > 0 && el.scrollWidth <= el.clientWidth;
    });
  });
  assert.ok(filtersFit, "two-digit counts scroll inside the strips without widening the drawer");
  await page.evaluate(() => {
    const scroller = document.querySelector(".side-scroll");
    const more = document.querySelector("[data-proj-more]");
    const batch = document.querySelector("#side-batch-read");
    scroller.scrollTop += more.getBoundingClientRect().top - batch.getBoundingClientRect().top;
  });
  assert.ok(await page.evaluate(() => {
    const tools = document.querySelector(".side-tools");
    const rect = tools.getBoundingClientRect();
    const buttons = [...document.querySelectorAll("[data-proj-more]")];
    return buttons.some(button => {
      const b = button.getBoundingClientRect();
      const x = b.x + b.width / 2, y = b.y + b.height / 2;
      return y > rect.top && y < rect.bottom && tools.contains(document.elementFromPoint(x, y));
    });
  }), "a project scrolled behind the toolbar cannot intercept a tap");
  for (const lang of ["zh", "en"]) {
    await page.evaluate(lang => window.DuomuI18n.setLang(lang), lang);
    const label = await search.getAttribute("aria-label");
    assert.equal(label, lang === "zh" ? "搜全文" : "Full text");
    assert.equal(await page.locator("#side-search-fulltext-tip strong").textContent(), label);
    await search.tap();
    await page.locator("#super-search[open]").waitFor();
    await page.keyboard.press("Escape");
  }
  let openedOnUnfold = false;
  for (const [width, height] of [[600, 800], [680, 800], [712, 790], [800, 680]]) {
    await page.setViewportSize({ width, height });
    if (!openedOnUnfold) {
      await page.locator("#v-duomu .sidebar-toggle").tap();
      openedOnUnfold = true;
    }
    await page.locator(".side-head-actions #side-search-fulltext").waitFor();
    assert.deepEqual(await head.evaluateAll(nodes => nodes.slice(-2).map(b => b.id)),
      ["new-btn", "side-search-fulltext"]);
    assert.equal(await page.locator("[data-proj-add]:visible").count(), 0);
    assert.ok(await page.locator("[data-proj-more]").first().isVisible());
    assert.equal(await page.locator("#mob-tabbar").isVisible(), false);
    assert.ok(await page.evaluate(() => document.querySelector(".side").offsetWidth >= 220
      && document.querySelector(".main").offsetWidth >= 370 && document.documentElement.scrollWidth === innerWidth));
  }
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.locator(".side-search-row #side-search-fulltext").waitFor();
  await page.setViewportSize({ width: 599, height: 844 });
  await page.locator("#v-duomu .back").tap();
  await page.locator(".side-head-actions #side-search-fulltext").waitFor();
});
