// Real Headless Chromium E2E tests for Duomu Workbench fused-v3 + iOS/Android bottom tabs:
// - Existing user modules + fused-v3 Bento Collage cards coexist without dropping any module
// - Quick Peek, Group/Agent filters, Hero Pin, one-click confirmed action, Today accents
// - Strict Duomu theme & 4-skin surface background token parity (light & dark)
// - Exclusive iOS frosted-glass floating capsule vs Android Material Design 3 bottom tab bar
// - Desktop 32-34px vs Mobile >=44px controls, zero overflow, bilingual ZH/EN & document.title sync
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

const IOS_UA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1";
const ANDROID_UA = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openWb(t, {
  width = 1440,
  height = 900,
  mobile = false,
  lang = "zh",
  theme = "light",
  skin = "default",
  userAgent,
  query = "",
  hash = "#/wb/_/modules",
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    userAgent,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, sk, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    if (sk && sk !== "default") localStorage.setItem("duomu.skin", JSON.stringify(sk));
    else localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.removeItem("duomu.wbHeroId");
    localStorage.removeItem("duomu.mobilePlatform");
  }, { th: theme, sk: skin, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + query + hash, { waitUntil: "networkidle" });
  await page.waitForSelector("#v-wb:not([hidden])");
  t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
  return page;
}

test("desktop fused-v3 preserves all existing + new modules, quick peek, filters, hero pin, and confirmed action", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900 });
  await page.waitForSelector(".wb-bento .wb-tile.is-hero");

  // All 6 primary modules (3 extension + 3 existing web modules) & 3 shortcuts rendered.
  const counts = await page.evaluate(() => ({
    tiles: document.querySelectorAll(".wb-bento .wb-tile").length,
    shortcuts: document.querySelectorAll(".wb-shortcuts-row .wb-shortcut-card").length,
    swatches: document.querySelectorAll("#wb-nav .wb-nav-swatch").length,
    overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
    mainOverflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
    hasBooks: !!document.querySelector('[data-wb-tile="books"]'),
    hasLedger: !!document.querySelector('[data-wb-tile="ledger"]'),
    hasRouter: !!document.querySelector('[data-wb-tile="router"]'),
    hasTimers: !!document.querySelector('[data-wb-shortcut="timers"]'),
    hasMemory: !!document.querySelector('[data-wb-shortcut="memory"]'),
    hasMachines: !!document.querySelector('[data-wb-shortcut="machines"]'),
    desktopChipH: document.querySelector(".wb-chip").getBoundingClientRect().height,
    desktopQuickBtnH: document.querySelector(".wb-quick-btn").getBoundingClientRect().height,
    platformAttr: document.documentElement.dataset.mobilePlatform ?? null,
    tabsHidden: getComputedStyle(document.querySelector("#wb-tabs")).display === "none",
  }));

  assert.equal(counts.tiles, 6, "all 6 primary modules render as Bento tiles");
  assert.equal(counts.shortcuts, 3, "all 3 Duomu page shortcuts render");
  assert.equal(counts.swatches, 6, "sidebar renders pastel swatches for all non-link modules");
  assert.equal(counts.hasBooks && counts.hasLedger && counts.hasRouter, true);
  assert.equal(counts.hasTimers && counts.hasMemory && counts.hasMachines, true);
  assert.equal(counts.overflow, false, "no document horizontal overflow on 1440px");
  assert.equal(counts.mainOverflow, false, "no #wb-main horizontal overflow on 1440px");
  assert.ok(counts.desktopChipH >= 30 && counts.desktopChipH <= 36, `desktop chip height 32px, got ${counts.desktopChipH}`);
  assert.ok(counts.desktopQuickBtnH >= 30 && counts.desktopQuickBtnH <= 36, `desktop quick button height 34px, got ${counts.desktopQuickBtnH}`);
  assert.equal(counts.platformAttr, null, "desktop UA leaves data-mobile-platform unset");
  assert.equal(counts.tabsHidden, true, "mobile tabs stay hidden on desktop");

  // Quick peek opens inline and shows live extension rows.
  await page.click('.wb-tile.is-hero [data-wb-peek]');
  await page.waitForSelector('.wb-peek-panel');
  const peekText = await page.textContent('.wb-peek-panel');
  assert.match(peekText, /岛屿的形状/);

  // One-click hero action opens real confirmation modal and updates readout on confirm.
  await page.click('.wb-tile.is-hero [data-wb-collage-action="mark-read"]');
  await page.waitForSelector('#wb-confirm[open]');
  await page.click('#wb-confirm button[value="ok"]');
  await page.waitForFunction(() => document.querySelector('.wb-tile.is-hero')?.textContent.includes("4 / 5"));

  // Filter chips filter modules accurately.
  await page.click('[data-wb-filter-group="agent"]');
  const agentTileCount = await page.locator(".wb-bento .wb-tile").count();
  assert.equal(agentTileCount, 5, "Agent-readable filter shows 5 readable modules (excluding router share=off)");
  await page.click('[data-wb-filter-group="all"]');
  assert.equal(await page.locator(".wb-bento .wb-tile").count(), 6);

  // Cycle hero changes the leading hero module.
  const firstHeroBefore = await page.getAttribute('.wb-tile.is-hero', 'data-wb-tile');
  await page.click('[data-wb-cycle-hero]');
  const firstHeroAfter = await page.getAttribute('.wb-tile.is-hero', 'data-wb-tile');
  assert.notEqual(firstHeroAfter, firstHeroBefore, "cycle hero switches pinned hero module");

  // Half-screen 960x900 check (no overflow).
  await page.setViewportSize({ width: 960, height: 900 });
  const halfOverflow = await page.evaluate(() =>
    document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth);
  assert.equal(halfOverflow, false, "no horizontal overflow on 960x900 half-screen");
});

test("workbench page and cards strictly follow Duomu theme & skin background tokens", async (t) => {
  for (const combo of [
    { theme: "light", skin: "default" },
    { theme: "dark", skin: "default" },
    { theme: "light", skin: "codex" },
    { theme: "dark", skin: "linear" },
    { theme: "light", skin: "kami" },
  ]) {
    const page = await openWb(t, { width: 1280, height: 840, theme: combo.theme, skin: combo.skin });
    await page.waitForSelector(".wb-bento .wb-tile.is-hero");
    await page.click('.wb-tile.is-hero [data-wb-peek]');
    await page.waitForSelector('.wb-peek-panel');

    const colors = await page.evaluate(() => {
      const probe = document.createElement("div");
      probe.style.backgroundColor = "var(--bg)";
      document.body.appendChild(probe);
      const tokenBg = getComputedStyle(probe).backgroundColor;
      probe.remove();
      return {
        tokenBg,
        bodyBg: getComputedStyle(document.body).backgroundColor,
        peekBg: getComputedStyle(document.querySelector(".wb-peek-panel")).backgroundColor,
        shortcutBg: getComputedStyle(document.querySelector(".wb-shortcut-card")).backgroundColor,
        statusBg: getComputedStyle(document.querySelector(".wb-duomu-status")).backgroundColor,
      };
    });
    assert.equal(colors.bodyBg, colors.tokenBg, `${combo.skin}/${combo.theme} body matches --bg`);
    assert.equal(colors.peekBg, colors.tokenBg, `${combo.skin}/${combo.theme} peek panel matches --bg`);
    assert.equal(colors.shortcutBg, colors.tokenBg, `${combo.skin}/${combo.theme} shortcut card matches --bg`);
    assert.equal(colors.statusBg, colors.tokenBg, `${combo.skin}/${combo.theme} status strip matches --bg`);
  }
});

test("iOS vs Android 390x844 bottom Tab renders distinct native-feel styles and >=44px touch targets", async (t) => {
  const iosPage = await openWb(t, { width: 390, height: 844, mobile: true, userAgent: IOS_UA });
  await iosPage.waitForSelector("#wb-tabs .wb-item[aria-current='page']");
  const ios = await iosPage.evaluate(() => {
    const bar = document.querySelector("#wb-tabs");
    const active = bar.querySelector('.wb-item[aria-current="page"]');
    const activeIco = active.querySelector(".wb-ico");
    const cs = getComputedStyle(bar);
    const activeCs = getComputedStyle(active);
    const icoCs = getComputedStyle(activeIco);
    const r = bar.getBoundingClientRect();
    const minItemH = Math.min(...[...bar.querySelectorAll(".wb-item")].map((el) => el.getBoundingClientRect().height));
    const minChipH = Math.min(...[...document.querySelectorAll(".wb-chip, .wb-sticker-btn, .wb-quick-btn")].map((el) => el.getBoundingClientRect().height));
    return {
      platform: document.documentElement.dataset.mobilePlatform,
      radius: parseFloat(cs.borderTopLeftRadius),
      backdrop: cs.backdropFilter || cs.webkitBackdropFilter || "",
      leftInset: r.left,
      width: r.width,
      activeBg: activeCs.backgroundColor,
      activeIcoBg: icoCs.backgroundColor,
      minItemH,
      minChipH,
      overflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
    };
  });

  const androidPage = await openWb(t, { width: 390, height: 844, mobile: true, userAgent: ANDROID_UA });
  await androidPage.waitForSelector("#wb-tabs .wb-item[aria-current='page']");
  const android = await androidPage.evaluate(() => {
    const bar = document.querySelector("#wb-tabs");
    const active = bar.querySelector('.wb-item[aria-current="page"]');
    const activeIco = active.querySelector(".wb-ico");
    const cs = getComputedStyle(bar);
    const icoCs = getComputedStyle(activeIco);
    const r = bar.getBoundingClientRect();
    const icoR = activeIco.getBoundingClientRect();
    const minItemH = Math.min(...[...bar.querySelectorAll(".wb-item")].map((el) => el.getBoundingClientRect().height));
    return {
      platform: document.documentElement.dataset.mobilePlatform,
      radius: parseFloat(cs.borderTopLeftRadius),
      backdrop: cs.backdropFilter || cs.webkitBackdropFilter || "",
      leftInset: r.left,
      width: r.width,
      activeIcoBg: icoCs.backgroundColor,
      activeIcoRadius: parseFloat(icoCs.borderTopLeftRadius),
      activeIcoW: icoR.width,
      minItemH,
      overflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
    };
  });

  // iOS: floating frosted-glass capsule
  assert.equal(ios.platform, "ios");
  assert.ok(ios.radius >= 24, `iOS capsule border-radius >= 24px, got ${ios.radius}`);
  assert.match(ios.backdrop, /blur\(/i, `iOS tab bar uses frosted backdrop-filter blur, got ${ios.backdrop}`);
  assert.ok(ios.leftInset >= 8, `iOS tab bar floats with horizontal margin, got left=${ios.leftInset}`);
  assert.ok(ios.width < 380, `iOS floating capsule narrower than 390px viewport, got ${ios.width}`);
  assert.equal(ios.activeIcoBg, "rgba(0, 0, 0, 0)", "iOS does not draw a Material icon-only pill");
  assert.notEqual(ios.activeBg, "rgba(0, 0, 0, 0)", "iOS draws a subtle full-item glass highlight");
  assert.ok(ios.minItemH >= 44 && ios.minChipH >= 44, "iOS mobile controls >= 44px");
  assert.equal(ios.overflow, false, "iOS 390px zero horizontal overflow");

  // Android: full-width edge-to-edge solid Material Design 3 bar + pill around icon
  assert.equal(android.platform, "android");
  assert.equal(android.radius, 0, `Android MD3 tab bar is flat edge-to-edge (radius 0), got ${android.radius}`);
  assert.equal(android.backdrop, "none", `Android MD3 bar is solid opaque (backdrop none), got ${android.backdrop}`);
  assert.equal(Math.round(android.leftInset), 0, "Android bar sits flush at left=0");
  assert.equal(Math.round(android.width), 390, "Android bar spans full 390px width");
  assert.notEqual(android.activeIcoBg, "rgba(0, 0, 0, 0)", "Android MD3 active icon has pill indicator fill");
  assert.ok(android.activeIcoRadius >= 99, "Android MD3 active icon indicator is a pill");
  assert.ok(android.activeIcoW >= 50, `Android MD3 active pill width >= 50px, got ${android.activeIcoW}`);
  assert.ok(android.minItemH >= 44, "Android mobile tab items >= 44px");
  assert.equal(android.overflow, false, "Android 390px zero horizontal overflow");
});

test("switching ZH <-> EN syncs document.title and workbench UI cleanly with zero Han leakage in EN", async (t) => {
  const page = await openWb(t, { width: 1280, height: 840, lang: "en" });
  await page.waitForSelector(".wb-bento .wb-tile.is-hero");

  const enCheck = await page.evaluate(() => {
    const title = document.title;
    const text = document.querySelector("#v-wb").innerText;
    return { title, hanInTitle: /[\u4e00-\u9fff]/.test(title), hanInWb: (text.match(/[\u4e00-\u9fff]+/g) || []) };
  });
  assert.equal(enCheck.hanInTitle, false, `EN document.title must have no Han chars, got: ${enCheck.title}`);
  assert.match(enCheck.title, /Workbench/i, `EN document.title should include Workbench, got: ${enCheck.title}`);
  assert.deepEqual(enCheck.hanInWb, [], `EN workbench DOM must have zero Han leakage, found: ${enCheck.hanInWb.join(", ")}`);

  // Live toggle to ZH and back to EN updates document.title immediately.
  const titles = await page.evaluate(() => {
    window.DuomuI18n.setLang("zh");
    const zhTitle = document.title;
    window.DuomuI18n.setLang("en");
    const enTitle = document.title;
    return { zhTitle, enTitle };
  });
  assert.match(titles.zhTitle, /工作台/, `ZH document.title should update immediately, got: ${titles.zhTitle}`);
  assert.match(titles.enTitle, /Workbench/i, `EN document.title should update back immediately, got: ${titles.enTitle}`);
  assert.doesNotMatch(titles.enTitle, /[\u4e00-\u9fff]/);
});
