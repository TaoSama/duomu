// Real Headless Chromium E2E tests for Duomu Workbench fused-v3 + iOS/Android bottom tabs:
// - Existing user modules + fused-v3 Bento Collage cards coexist without dropping any module
// - Quick Peek, Group/Agent filters, Hero Pin, one-click confirmed action, Today accents
// - Strict Duomu theme & 4-skin surface background token parity (light & dark)
// - Exclusive iOS frosted-glass floating capsule vs Android Material Design 3 bottom tab bar
// - Desktop 32-34px vs Mobile >=44px controls, zero overflow, bilingual ZH/EN & document.title sync
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function withWb({
  width = 1440,
  height = 900,
  mobile = false,
  lang = "zh",
  theme = "light",
  skin = "default",
  userAgent,
  query = "",
  hash = "#/wb/_/modules",
} = {}, run) {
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
  const errors = [];
  let failed = false;
  try {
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
    await page.goto(demo + query + hash, { waitUntil: "load" });
    await appStarted(page);
    if (hash.startsWith("#/wb")) await page.waitForSelector("#v-wb:not([hidden])");
    else await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
    return await run(page);
  } catch (err) {
    failed = true;
    throw err;
  } finally {
    await context.close();
    if (!failed) assert.deepEqual(errors, [], "unexpected page errors");
  }
}

async function openWb(t, opts = {}) {
  const {
    width = 1440,
    height = 900,
    mobile = false,
    lang = "zh",
    theme = "light",
    skin = "default",
    userAgent,
    query = "",
    hash = "#/wb/_/modules",
  } = opts;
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
  await page.goto(demo + query + hash, { waitUntil: "load" });
  await appStarted(page);
  if (hash.startsWith("#/wb")) await page.waitForSelector("#v-wb:not([hidden])");
  else await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
  t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
  return page;
}

test("desktop fused-v3 preserves all existing + new modules, quick peek, filters, hero pin, and confirmed action", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900 });
  await page.waitForSelector(".wb-bento .wb-tile.is-hero .wb-fig");

  // All 6 primary modules (3 extension + 3 existing web modules) & all 4 shortcuts (incl. inbox) rendered.
  const counts = await page.evaluate(() => ({
    tiles: document.querySelectorAll(".wb-bento .wb-tile").length,
    shortcuts: document.querySelectorAll(".wb-shortcuts-row .wb-shortcut-card").length,
    swatches: document.querySelectorAll("#wb-nav .wb-nav-swatch").length,
    overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
    mainOverflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
    hasBooks: !!document.querySelector('[data-wb-tile="books"]'),
    hasLedger: !!document.querySelector('[data-wb-tile="ledger"]'),
    hasRouter: !!document.querySelector('[data-wb-tile="router"]'),
    hasInbox: !!document.querySelector('[data-wb-shortcut="inbox"]'),
    hasTimers: !!document.querySelector('[data-wb-shortcut="timers"]'),
    hasMemory: !!document.querySelector('[data-wb-shortcut="memory"]'),
    hasMachines: !!document.querySelector('[data-wb-shortcut="machines"]'),
    desktopChipH: document.querySelector(".wb-chip").getBoundingClientRect().height,
    desktopQuickBtnH: document.querySelector(".wb-quick-btn").getBoundingClientRect().height,
    platformAttr: document.documentElement.dataset.mobilePlatform ?? null,
    tabsHidden: getComputedStyle(document.querySelector("#wb-tabs")).display === "none",
  }));

  assert.equal(counts.tiles, 6, "all 6 primary modules render as Bento tiles");
  assert.equal(counts.shortcuts, 4, "all 4 Duomu page shortcuts (incl. auto:inbox) render");
  assert.equal(counts.swatches, 6, "sidebar renders pastel swatches for all non-link modules");
  assert.equal(counts.hasBooks && counts.hasLedger && counts.hasRouter, true);
  assert.equal(counts.hasInbox && counts.hasTimers && counts.hasMemory && counts.hasMachines, true);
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
    await withWb({ width: 1280, height: 840, theme: combo.theme, skin: combo.skin }, async (page) => {
      await page.waitForSelector(".wb-bento .wb-tile.is-hero .wb-fig");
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
    });
  }
});

test("iOS vs Android 390x844 bottom Tab renders distinct native-feel styles and >=44px touch targets", async (t) => {
  const inspectVisibleTabbar = () => {
    const mob = document.querySelector("#mob-tabbar");
    const wb = document.querySelector("#wb-tabs");
    const mobVis = !!mob && getComputedStyle(mob).display !== "none";
    const wbVis = !!wb && getComputedStyle(wb).display !== "none";
    const bar = mobVis ? mob : wb;
    const itemSel = mobVis ? ".mob-tab" : ".wb-item";
    const icoSel = mobVis ? ".mob-tab-ico" : ".wb-ico";
    const active = bar.querySelector(`${itemSel}[aria-current="page"]`);
    const activeIco = active.querySelector(icoSel);
    const cs = getComputedStyle(bar);
    const activeCs = getComputedStyle(active);
    const icoCs = getComputedStyle(activeIco);
    const r = bar.getBoundingClientRect();
    const icoR = activeIco.getBoundingClientRect();
    const minItemH = Math.min(...[...bar.querySelectorAll(itemSel)].map((el) => el.getBoundingClientRect().height));
    const chips = [...document.querySelectorAll(".wb-chip, .wb-sticker-btn, .wb-quick-btn")].filter((el) => el.offsetParent);
    const minChipH = Math.min(...chips.map((el) => el.getBoundingClientRect().height));
    const minChipHitH = Math.min(...chips.map((el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return Math.max(r.height, ah);
    }));
    return {
      platform: document.documentElement.dataset.mobilePlatform,
      bothVisible: mobVis && wbVis,
      radius: parseFloat(cs.borderTopLeftRadius),
      backdrop: cs.backdropFilter || cs.webkitBackdropFilter || "",
      leftInset: r.left,
      width: r.width,
      activeBg: activeCs.backgroundColor,
      activeIcoBg: icoCs.backgroundColor,
      activeIcoRadius: parseFloat(icoCs.borderTopLeftRadius),
      activeIcoW: icoR.width,
      minItemH,
      minChipH,
      minChipHitH,
      overflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
    };
  };

  const ios = await withWb({ width: 390, height: 844, mobile: true, userAgent: IOS_UA }, async (iosPage) => {
    await iosPage.waitForFunction(() => {
      const m = document.querySelector("#mob-tabbar");
      const w = document.querySelector("#wb-tabs");
      const barReady = (m && getComputedStyle(m).display !== "none") || (w && getComputedStyle(w).display !== "none");
      const chipsReady = [...document.querySelectorAll(".wb-chip, .wb-sticker-btn, .wb-quick-btn")].some((el) => el.offsetParent);
      return barReady && chipsReady;
    });
    return iosPage.evaluate(inspectVisibleTabbar);
  });

  const android = await withWb({ width: 390, height: 844, mobile: true, userAgent: ANDROID_UA }, async (androidPage) => {
    await androidPage.waitForFunction(() => {
      const m = document.querySelector("#mob-tabbar");
      const w = document.querySelector("#wb-tabs");
      const barReady = (m && getComputedStyle(m).display !== "none") || (w && getComputedStyle(w).display !== "none");
      const chipsReady = [...document.querySelectorAll(".wb-chip, .wb-sticker-btn, .wb-quick-btn")].some((el) => el.offsetParent);
      return barReady && chipsReady;
    });
    return androidPage.evaluate(inspectVisibleTabbar);
  });

  // iOS: floating frosted-glass capsule
  assert.equal(ios.bothVisible, false, "only one mobile tab bar may be visible");
  assert.equal(ios.platform, "ios");
  assert.ok(ios.radius >= 24, `iOS capsule border-radius >= 24px, got ${ios.radius}`);
  assert.match(ios.backdrop, /blur\(/i, `iOS tab bar uses frosted backdrop-filter blur, got ${ios.backdrop}`);
  assert.ok(ios.leftInset >= 8, `iOS tab bar floats with horizontal margin, got left=${ios.leftInset}`);
  assert.ok(ios.width < 380, `iOS floating capsule narrower than 390px viewport, got ${ios.width}`);
  assert.equal(ios.activeIcoBg, "rgba(0, 0, 0, 0)", "iOS does not draw a Material icon-only pill");
  assert.notEqual(ios.activeBg, "rgba(0, 0, 0, 0)", "iOS draws a subtle full-item glass highlight");
  assert.ok(ios.minItemH >= 44 && ios.minChipH <= 36 && ios.minChipHitH >= 44,
    `iOS mobile controls compact + >=44px hit (item=${ios.minItemH}, chip=${ios.minChipH}/${ios.minChipHitH})`);
  assert.equal(ios.overflow, false, "iOS 390px zero horizontal overflow");

  // Android: full-width edge-to-edge solid Material Design 3 bar + pill around icon
  assert.equal(android.bothVisible, false, "only one mobile tab bar may be visible");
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
  await page.waitForSelector(".wb-bento .wb-tile.is-hero .wb-fig");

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

test("R2 P1-1: Overview puts a companion web module on its extension's card and renders custom auto:inbox links while sidebar keeps dedup", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900 });
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const res = await origFetch(input, init);
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.endsWith("/api/wb") && (!init || !init.method || init.method === "GET")) {
        const data = await res.json();
        const ext = data.modules.find((m) => m.kind === "extension");
        if (ext) ext.open_web_id = "companion-web";
        data.modules.push(
          { id: "companion-web", group: "fav", kind: "web", title: "伴随网页", url: "https://companion.example.com", embed: "tab", share: "read" },
          { id: "custom-inbox", group: "collie", kind: "link", title: "自定义收件箱", url: "auto:inbox", share: "off" },
        );
        return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
  });
  // Reload route so workbench fetches the augmented /api/wb config.
  await page.evaluate(() => { location.hash = "#/wb"; });
  await page.waitForSelector("#wb-today-attention");
  await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
  await page.waitForSelector('.wb-tile [data-wb-companion="companion-web"]');

  const res = await page.evaluate(() => ({
    tileHref: document.querySelector('[data-wb-companion="companion-web"]')?.getAttribute("href"),
    ownTile: !!document.querySelector('[data-wb-tile="companion-web"]'),
    inboxHref: document.querySelector('[data-wb-shortcut="inbox"]')?.getAttribute("href"),
    customInboxHref: document.querySelector('[data-wb-shortcut="custom-inbox"]')?.getAttribute("href"),
    navHasCompanion: !!document.querySelector('#wb-nav a[href="#/wb/companion-web"]'),
  }));
  assert.equal(res.tileHref, "#/wb/companion-web", "the web page opens from its extension's card");
  assert.equal(res.ownTile, false, "and has no second card");
  assert.equal(res.inboxHref, "#/wb/_/messages", "default auto:inbox shortcut renders and links to workbench messages");
  assert.equal(res.customInboxHref, "#/wb/_/messages", "custom auto:inbox shortcut renders and links to workbench messages");
  assert.equal(res.navHasCompanion, false, "sidebar navigation preserves baseline companion dedup");
});

test("R2 P1-2: 390x844 mobile Quick Peek opens inside viewport and stays synced when cycling hero", async (t) => {
  for (const [label, ua] of [["iOS", IOS_UA], ["Android", ANDROID_UA]]) {
    await withWb({ width: 390, height: 844, mobile: true, userAgent: ua }, async (page) => {
      await page.waitForSelector(".wb-bento-dock [data-wb-peek]");

      const initialHero = await page.getAttribute(".wb-tile.is-hero", "data-wb-tile");
      await page.click(".wb-bento-dock [data-wb-peek]");
      await page.waitForSelector(`[data-wb-peek-panel="${initialHero}"]`);

      const geom = await page.evaluate(() => {
        const main = document.querySelector("#wb-main");
        const panel = document.querySelector("[data-wb-peek-panel]");
        const mainR = main.getBoundingClientRect();
        const panelR = panel.getBoundingClientRect();
        return {
          mainTop: mainR.top,
          mainBottom: mainR.bottom,
          panelTop: panelR.top,
          panelBottom: panelR.bottom,
          activeElIsPanel: document.activeElement === panel,
        };
      });
      assert.ok(
        geom.panelTop >= geom.mainTop && geom.panelTop < geom.mainBottom - 60,
        `${label} 390x844 peek panel top (${geom.panelTop}) must be visible inside #wb-main (${geom.mainTop}..${geom.mainBottom})`,
      );
      assert.equal(geom.activeElIsPanel, true, `${label} peek panel receives focus on open`);

      // Cycling hero updates the open peek panel to the new hero and dock close button closes it cleanly.
      await page.click("[data-wb-cycle-hero]");
      const nextHero = await page.getAttribute(".wb-tile.is-hero", "data-wb-tile");
      assert.notEqual(nextHero, initialHero);
      const syncedPeekId = await page.getAttribute("[data-wb-peek-panel]", "data-wb-peek-panel");
      assert.equal(syncedPeekId, nextHero, `${label} cycling hero syncs open peek panel to new hero`);

      await page.click(".wb-bento-dock [data-wb-peek]");
      assert.equal(await page.locator("[data-wb-peek-panel]").count(), 0, `${label} dock toggle closes synced peek cleanly`);
    });
  }
});

test("R2 P1-3: ZH cold-open switched in-place to EN refreshes card copy & peek to English with zero Han leakage while preserving custom titles", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900, lang: "zh" });
  await page.waitForSelector(".wb-tile.is-hero .wb-fig");
  const zhBefore = await page.textContent("#wb-main");
  assert.match(zhBefore, /阅读书单/);
  assert.match(zhBefore, /本月读完/);

  // Switch in-place from ZH -> EN without page reload.
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => {
    const t = document.querySelector("#wb-main")?.innerText || "";
    return t.includes("Reading List") && t.includes("Finished") && t.includes("Mark read") && !/[\u4e00-\u9fff]/.test(t);
  }, { timeout: 4000 });

  // Open Quick Peek after live ZH -> EN switch and verify zero Han chars across #v-wb & title.
  await page.click(".wb-tile.is-hero [data-wb-peek]");
  await page.waitForSelector(".wb-peek-panel");
  const after = await page.evaluate(() => ({
    title: document.title,
    wbText: document.querySelector("#v-wb").innerText,
    peekText: document.querySelector(".wb-peek-panel").innerText,
  }));
  assert.match(after.title, /Overview · Workbench/);
  assert.doesNotMatch(after.title, /[\u4e00-\u9fff]/);
  assert.match(after.peekText, /The Shape of Islands/);
  assert.match(after.peekText, /Mark read/);
  assert.deepEqual(after.wbText.match(/[\u4e00-\u9fff]+/g) || [], [], `ZH->EN in-place switch leaked Han: ${after.wbText}`);
  // Also verify real user custom module titles are preserved verbatim on ZH -> EN switch.
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const res = await origFetch(input, init);
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.endsWith("/api/wb") && (!init || !init.method || init.method === "GET")) {
        const data = await res.json();
        data.modules.push({ id: "user-custom", group: "life", kind: "web", title: "MyCustomPortal", url: "https://portal.example.com", embed: "tab", share: "off" });
        return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
    window.DuomuI18n.setLang("zh");
    window.DuomuI18n.setLang("en");
  });
  await page.waitForSelector('[data-wb-tile="user-custom"]');
  const customTitle = await page.textContent('[data-wb-tile="user-custom"] .wb-tile-name');
  assert.match(customTitle, /MyCustomPortal/, "user custom module title stays preserved across ZH <-> EN switch");
});

test("R2/R3 P1-4: 720/760 unfolded foldables use navigation rail (left 5-tab rail on short landscape) while portrait/narrow <600px applies iOS/Android styles", async (t) => {
  for (const [width, height] of [[720, 900], [760, 900], [720, 480], [760, 480], [599, 480]]) {
    const snap = {};
    for (const [label, ua] of [["ios", IOS_UA], ["android", ANDROID_UA]]) {
      await withWb({ width, height, mobile: true, userAgent: ua }, async (page) => {
        if (height > 500) {
          await page.locator(".wb-sidebar").waitFor();
          assert.equal(await page.locator("#wb-tabs").isVisible(), false);
          return;
        }
        await page.waitForSelector("#mob-tabbar .mob-tab[aria-current='page']");
        assert.equal(await page.locator("#wb-tabs").isVisible(), false, `${label} ${width}x${height} hides #wb-tabs under landscape 5-tab rail`);
        snap[label] = await page.evaluate(() => {
          const bar = document.querySelector("#mob-tabbar");
          const active = bar.querySelector('.mob-tab[aria-current="page"]');
          const cs = getComputedStyle(bar);
          return {
            barW: Math.round(bar.getBoundingClientRect().width),
            radius: parseFloat(cs.borderTopLeftRadius),
            backdrop: cs.backdropFilter || cs.webkitBackdropFilter || "",
            itemH: Math.round(active.getBoundingClientRect().height),
          };
        });
        assert.equal(snap[label].barW, 52, `${label} ${width}x${height} landscape uses 52px left rail (got ${snap[label].barW})`);
        assert.equal(snap[label].radius, 0, `${label} ${width}x${height} landscape rail must not get iOS 28px capsule`);
        assert.equal(snap[label].backdrop, "none", `${label} ${width}x${height} landscape rail must not get frosted backdrop`);
        assert.equal(snap[label].itemH, 44, `${label} ${width}x${height} landscape rail item is 44px`);
      });
    }
    if (height <= 500) {
      assert.deepEqual(snap.ios, snap.android, `${width}x${height} short landscape must keep identical neutral left rail across platforms`);
    }
  }

  // 599 x 900 & 559 x 480 (non-landscape-rail <600px mobile) apply distinct iOS frosted capsule & Android MD3 bar.
  for (const [width, height] of [[599, 900], [559, 480]]) {
    const iosBar = await withWb({ width, height, mobile: true, userAgent: IOS_UA }, async (iosBarPage) => {
      await iosBarPage.waitForFunction(() => {
        const m = document.querySelector("#mob-tabbar");
        const w = document.querySelector("#wb-tabs");
        return (m && getComputedStyle(m).display !== "none") || (w && getComputedStyle(w).display !== "none");
      });
      return iosBarPage.evaluate(() => {
        const m = document.querySelector("#mob-tabbar");
        const w = document.querySelector("#wb-tabs");
        const bar = (m && getComputedStyle(m).display !== "none") ? m : w;
        const cs = getComputedStyle(bar);
        return { radius: parseFloat(cs.borderTopLeftRadius), backdrop: cs.backdropFilter || cs.webkitBackdropFilter || "" };
      });
    });
    assert.ok(iosBar.radius >= 24, `iOS ${width}x${height} applies frosted capsule (radius=${iosBar.radius})`);
    assert.match(iosBar.backdrop, /blur\(/i, `iOS ${width}x${height} applies frosted blur`);

    const andBar = await withWb({ width, height, mobile: true, userAgent: ANDROID_UA }, async (andBarPage) => {
      await andBarPage.waitForFunction(() => {
        const m = document.querySelector("#mob-tabbar");
        const w = document.querySelector("#wb-tabs");
        return (m && getComputedStyle(m).display !== "none") || (w && getComputedStyle(w).display !== "none");
      });
      return andBarPage.evaluate(() => {
        const m = document.querySelector("#mob-tabbar");
        const w = document.querySelector("#wb-tabs");
        const mobVis = !!m && getComputedStyle(m).display !== "none";
        const bar = mobVis ? m : w;
        const ico = bar.querySelector(mobVis ? '.mob-tab[aria-current="page"] .mob-tab-ico' : '.wb-item[aria-current="page"] .wb-ico');
        return { radius: parseFloat(getComputedStyle(bar).borderTopLeftRadius), icoW: Math.round(ico.getBoundingClientRect().width) };
      });
    });
    assert.equal(andBar.radius, 0, `Android ${width}x${height} stays flat MD3 bar`);
    assert.ok(andBar.icoW >= 50, `Android ${width}x${height} applies MD3 icon pill (icoW=${andBar.icoW})`);
  }
});

test("R3 P1-2: same-page background card refresh does NOT abort in-flight /prepare and still opens #wb-confirm", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900, hash: "#/duomu" });

  await page.evaluate(() => {
    window.__releaseCards = null;
    window.__releasePrepare = null;
    window.__prepareAborted = false;
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.endsWith("/api/wb/cards") && !window.__cardsReleased) {
        await new Promise((resolve) => { window.__releaseCards = resolve; });
        window.__cardsReleased = true;
        const data = await (await origFetch(input, init)).json();
        data.cards.books.metrics[0].label = "Updated";
        return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
      }
      if (url.pathname.endsWith("/prepare")) {
        if (init?.signal) {
          init.signal.addEventListener("abort", () => { window.__prepareAborted = true; });
        }
        await new Promise((resolve) => { window.__releasePrepare = resolve; });
        return origFetch(input, init);
      }
      return origFetch(input, init);
    };
  });

  // Enter Overview while the cards are held back.
  await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
  await page.waitForSelector('.wb-tile.is-hero [data-wb-collage-action="mark-read"]');
  await page.waitForFunction(() => typeof window.__releaseCards === "function");

  // Click Hero action -> /prepare starts and waits.
  await page.click('.wb-tile.is-hero [data-wb-collage-action="mark-read"]');
  await page.waitForFunction(() => typeof window.__releasePrepare === "function");

  // Release the background card update first -> triggers same-page Overview re-render.
  await page.evaluate(() => window.__releaseCards());
  await page.waitForFunction(() => document.querySelector('[data-wb-tile="books"]')?.textContent.includes("Updated"));

  // 200ms later release /prepare -> confirm modal MUST still open and allow execution.
  await page.waitForTimeout(200);
  await page.evaluate(() => window.__releasePrepare());
  await page.waitForSelector("#wb-confirm[open]");

  const beforeConfirm = await page.evaluate(() => ({
    aborted: window.__prepareAborted,
    confirmOpen: !!document.querySelector("#wb-confirm")?.open,
  }));
  assert.equal(beforeConfirm.aborted, false, "same-page card refresh must NOT abort in-flight /prepare");
  assert.equal(beforeConfirm.confirmOpen, true, "#wb-confirm must open after same-page card refresh");

  // Confirming executes cleanly and updates reading progress.
  await page.click('#wb-confirm button[value="ok"]');
  await page.waitForFunction(() => document.querySelector('.wb-tile.is-hero')?.textContent.includes("4 / 5"));
});

test("R2 P1-5: leaving Workbench while delayed /prepare is in-flight cancels confirmation modal and blocks /execute", async (t) => {
  const page = await openWb(t, { width: 1440, height: 900 });
  await page.waitForSelector('.wb-tile.is-hero [data-wb-collage-action="mark-read"]');

  await page.evaluate(() => {
    window.__execCalls = 0;
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.endsWith("/prepare")) {
        await new Promise((resolve) => setTimeout(resolve, 350));
        return origFetch(input, init);
      }
      if (url.pathname.endsWith("/execute")) window.__execCalls++;
      return origFetch(input, init);
    };
  });

  await page.click('.wb-tile.is-hero [data-wb-collage-action="mark-read"]');
  // Immediately navigate away from Workbench to Duomu main view before /prepare resolves.
  await page.evaluate(() => { location.hash = "#/duomu"; });
  await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
  await page.waitForTimeout(550);

  const state = await page.evaluate(() => ({
    confirmOpen: !!document.querySelector("#wb-confirm")?.open,
    wbHidden: !!document.querySelector("#v-wb")?.hidden,
    execCalls: window.__execCalls,
  }));
  assert.equal(state.wbHidden, true, "user navigated away from Workbench");
  assert.equal(state.confirmOpen, false, "stale #wb-confirm must NOT open after leaving Workbench");
  assert.equal(state.execCalls, 0, "stale /execute must never fire after leaving Workbench");
});

test("Today cards omit header jump buttons across mobile/tablet/desktop, tighten header heights uniformly, preserve links, and stay stable across tabs/states/locales/themes", async (t) => {
  const viewports = [
    { label: "mobile-390x844", width: 390, height: 844, mobile: true, userAgent: IOS_UA, lang: "zh", theme: "light" },
    { label: "tablet-820x1180", width: 820, height: 1180, mobile: false, lang: "zh", theme: "dark" },
    { label: "desktop-1440x900-zh", width: 1440, height: 900, mobile: false, lang: "zh", theme: "light" },
    { label: "desktop-1440x900-en-dark", width: 1440, height: 900, mobile: false, lang: "en", theme: "dark" },
  ];

  for (const vp of viewports) {
    await withWb({
      width: vp.width,
      height: vp.height,
      mobile: vp.mobile,
      userAgent: vp.userAgent,
      lang: vp.lang,
      theme: vp.theme,
      hash: "#/wb",
    }, async (page) => {
      await page.waitForSelector("#wb-today-attention > .card-h");
      await page.waitForSelector("#wb-today-activity > .card-h");
      await page.waitForSelector("#wb-today-outcomes > .card-h");

      const snap = await page.evaluate(() => {
        const readHead = (sel) => {
          const head = document.querySelector(`${sel} > .card-h`);
          const h2 = head?.querySelector("h2");
          const cs = head ? getComputedStyle(head) : null;
          const h2cs = h2 ? getComputedStyle(h2) : null;
          return {
            height: head ? Math.round(head.getBoundingClientRect().height * 10) / 10 : 0,
            bg: cs?.backgroundColor || "",
            color: h2cs?.color || "",
            fontSize: h2cs?.fontSize || "",
            text: h2?.textContent?.trim() || "",
            controls: head ? head.querySelectorAll("a, button").length : -1,
          };
        };
        const unreadLink = document.querySelector('#wb-today-attention .wb-today-inbox-link a[href="#/wb/_/messages"]');
        const clickableRows = document.querySelectorAll(".wb-today-grid .wb-today-item > a.row").length;
        const hasLegacySessionsDict = Object.hasOwn(window.DuomuI18n?.DICT || {}, "wb.sessionsLink");
        const todayText = document.querySelector(".wb-today-grid")?.innerText || "";
        return {
          attention: readHead("#wb-today-attention"),
          activity: readHead("#wb-today-activity"),
          outcomes: readHead("#wb-today-outcomes"),
          unreadLinkHref: unreadLink?.getAttribute("href") || "",
          clickableRows,
          hasLegacySessionsDict,
          overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
          mainOverflow: document.querySelector("#wb-main").scrollWidth > document.querySelector("#wb-main").clientWidth,
          hanInGrid: todayText.match(/[\u4e00-\u9fff]+/g) || [],
        };
      });

      assert.equal(snap.attention.controls, 0, `${vp.label}: attention header must have no jump button`);
      assert.equal(snap.activity.controls, 0, `${vp.label}: activity header must have no jump button`);
      assert.equal(snap.outcomes.controls, 0, `${vp.label}: outcomes header must have no jump button`);
      assert.ok(snap.outcomes.height >= 34 && snap.outcomes.height <= 52, `${vp.label}: outcomes header stays compact (${snap.outcomes.height}px)`);
      assert.ok(Math.abs(snap.attention.height - snap.outcomes.height) <= 1,
        `${vp.label}: attention header height (${snap.attention.height}px) must match buttonless outcomes (${snap.outcomes.height}px)`);
      assert.ok(Math.abs(snap.activity.height - snap.outcomes.height) <= 1,
        `${vp.label}: activity header height (${snap.activity.height}px) must match buttonless outcomes (${snap.outcomes.height}px)`);
      assert.notEqual(snap.attention.bg, snap.activity.bg, `${vp.label}: card wash backgrounds remain distinct`);
      assert.notEqual(snap.activity.bg, snap.outcomes.bg, `${vp.label}: activity/outcomes wash backgrounds remain distinct`);
      assert.equal(snap.attention.fontSize, snap.outcomes.fontSize, `${vp.label}: title font size preserved`);
      assert.equal(snap.activity.fontSize, snap.outcomes.fontSize, `${vp.label}: title font size preserved`);
      assert.equal(snap.unreadLinkHref, "#/wb/_/messages", `${vp.label}: unread inbox link inside attention card preserved`);
      assert.ok(snap.clickableRows >= 1, `${vp.label}: Today card item rows remain clickable`);
      assert.equal(snap.hasLegacySessionsDict, false, `${vp.label}: unused wb.sessionsLink i18n key removed`);
      assert.equal(snap.overflow, false, `${vp.label}: zero document horizontal overflow`);
      assert.equal(snap.mainOverflow, false, `${vp.label}: zero #wb-main horizontal overflow`);
      if (vp.lang === "en") {
        assert.equal(snap.attention.text, "Needs attention");
        assert.equal(snap.activity.text, "In progress");
        assert.equal(snap.outcomes.text, "Done today");
      }
    });
  }

  // Verify Yesterday / Tomorrow tabs + loading/empty/error states keep headers stable without collapsing or jumping.
  const page = await openWb(t, { width: 1440, height: 900, lang: "zh", theme: "light", hash: "#/wb" });
  await page.waitForSelector("#wb-today-attention > .card-h");
  const baselineHeight = await page.evaluate(() => document.querySelector("#wb-today-attention > .card-h").getBoundingClientRect().height);

  // Clicking an attention item still opens triage; clicking unread link still opens messages.
  await page.click('#wb-today-attention .wb-today-inbox-link a[href="#/wb/_/messages"]');
  await page.waitForFunction(() => location.hash === "#/wb/_/messages");
  await page.evaluate(() => { location.hash = "#/wb"; });
  await page.waitForSelector("#wb-today-attention > .card-h");

  // Switch to Yesterday (-1) and Tomorrow (1) under loading, empty, and error responses.
  await page.evaluate(() => {
    window.__agendaMode = "empty";
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.endsWith("/api/wb/agenda")) {
        if (window.__agendaMode === "error") return new Response(JSON.stringify({ error: "boom" }), { status: 500 });
        return new Response(JSON.stringify({ rows: [] }), { headers: { "Content-Type": "application/json" } });
      }
      return origFetch(input, init);
    };
  });

  for (const day of ["-1", "1"]) {
    await page.click(`.wb-agenda-days [data-wb-agenda-day="${day}"]`);
    await page.waitForFunction((d) => document.querySelector(`.wb-agenda-days [data-wb-agenda-day="${d}"]`)?.getAttribute("aria-pressed") === "true", day);
    const tabState = await page.evaluate(() => ({
      h1Height: document.querySelector(".wb-agenda-head h1")?.getBoundingClientRect().height || 0,
      hasTodayGrid: !!document.querySelector(".wb-today-grid"),
      overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
    }));
    assert.ok(tabState.h1Height >= 24, `day=${day}: agenda header stays non-collapsed`);
    assert.equal(tabState.hasTodayGrid, false, `day=${day}: Today-only status grid does not bleed into non-today tab`);
    assert.equal(tabState.overflow, false, `day=${day}: zero horizontal overflow`);
  }

  // Trigger error state on Yesterday and return to Today with empty/error card states -> headers stay identical height.
  await page.evaluate(() => { window.__agendaMode = "error"; });
  await page.click('.wb-agenda-days [data-wb-agenda-day="-1"]');
  await page.waitForFunction(() => document.querySelector('.wb-agenda-days [data-wb-agenda-day="-1"]')?.getAttribute("aria-pressed") === "true");
  await page.click('.wb-agenda-days [data-wb-agenda-day="0"]');
  await page.waitForSelector("#wb-today-attention > .card-h");
  const returnedHeights = await page.evaluate(() => ({
    att: Math.round(document.querySelector("#wb-today-attention > .card-h").getBoundingClientRect().height * 10) / 10,
    act: Math.round(document.querySelector("#wb-today-activity > .card-h").getBoundingClientRect().height * 10) / 10,
    out: Math.round(document.querySelector("#wb-today-outcomes > .card-h").getBoundingClientRect().height * 10) / 10,
  }));
  assert.ok(Math.abs(returnedHeights.att - baselineHeight) <= 1, "returning from Yesterday/Tomorrow preserves header height without jumping");
  assert.equal(returnedHeights.att, returnedHeights.act);
  assert.equal(returnedHeights.att, returnedHeights.out);

  // Verify empty, loading, and error states on Today cards keep identical non-collapsed header heights without buttons.
  const stateHeights = await page.evaluate(() => {
    const host = document.createElement("div");
    host.className = "wb-agenda-scroll";
    host.style.width = "684px";
    document.querySelector("#wb-main").appendChild(host);
    const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
    const ico = (name) => window.duomuIcons?.svg?.(name) || "";
    const out = {};
    for (const [label, inboxState, filesState] of [
      ["empty", "ready", "ready"],
      ["loading", "loading", "loading"],
      ["error", "error", "error"],
    ]) {
      host.innerHTML = window.duomuWorkbenchTodayStatus.render({
        esc,
        ico,
        rows: [],
        pending: new Map(),
        state: { inboxState, activity: [], alerts: [], inboxAttention: [], sessionReplies: [] },
        now: new Date(),
        outcomes: [],
        filesState,
        detail: "",
        openPanels: new Set(),
      });
      out[label] = {
        att: Math.round(host.querySelector("#wb-today-attention > .card-h").getBoundingClientRect().height * 10) / 10,
        act: Math.round(host.querySelector("#wb-today-activity > .card-h").getBoundingClientRect().height * 10) / 10,
        out: Math.round(host.querySelector("#wb-today-outcomes > .card-h").getBoundingClientRect().height * 10) / 10,
        btns: host.querySelectorAll(".card-h a, .card-h button").length,
      };
    }
    host.remove();
    return out;
  });
  for (const label of ["empty", "loading", "error"]) {
    assert.equal(stateHeights[label].btns, 0, `${label}: zero header buttons`);
    assert.ok(Math.abs(stateHeights[label].att - baselineHeight) <= 1, `${label}: attention header height stable (${stateHeights[label].att} vs ${baselineHeight})`);
    assert.equal(stateHeights[label].att, stateHeights[label].act, `${label}: activity header height matches attention`);
    assert.equal(stateHeights[label].att, stateHeights[label].out, `${label}: outcomes header height matches attention`);
  }
});
