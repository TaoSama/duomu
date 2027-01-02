// Browser E2E regression for foldable unfolded (600-1000px coarse pointer)
// sidebar default-hidden behavior, zero first-paint flash, reset across
// reload and fold/unfold, v2026.1229.17 localStorage upgrade compatibility,
// route navigation stability, and unchanged phone/desktop behavior.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openApp(t, {
  width,
  height,
  touch = true,
  hash = "#/duomu",
  storage = {},
  probeFlash = false,
  screen,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    screen,
    deviceScaleFactor: touch ? 2 : 1,
    hasTouch: touch,
    isMobile: touch,
    locale: "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context, { separateScripts: true });
  await context.addInitScript(({ entries, enableFlashProbe }) => {
    // Only seed on the first load of a context; subsequent reload() calls keep
    // whatever the app persisted in localStorage.
    if (!sessionStorage.getItem("__fold_test_seeded")) {
      sessionStorage.setItem("__fold_test_seeded", "1");
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
      for (const [k, v] of Object.entries(entries)) {
        if (v === null) localStorage.removeItem(k);
        else localStorage.setItem(k, v);
      }
    }
    if (enableFlashProbe) {
      window.__sideFlashSamples = [];
      const check = (tag) => {
        const app = document.getElementById("app");
        const side = document.querySelector(".side");
        if (!app || app.hidden || !side) return;
        const rect = side.getBoundingClientRect();
        if (rect.width > 0 && getComputedStyle(side).display !== "none") {
          window.__sideFlashSamples.push({ tag, width: rect.width, cls: app.className });
        }
      };
      const obs = new MutationObserver(() => check("mutation"));
      document.addEventListener("DOMContentLoaded", () => {
        check("domcontentloaded");
        obs.observe(document.documentElement, { attributes: true, subtree: true, attributeFilter: ["hidden", "class"] });
      });
      requestAnimationFrame(() => check("raf1"));
    }
  }, { entries: storage, enableFlashProbe: probeFlash });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + hash, { waitUntil: "networkidle" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

async function readSidebarState(page) {
  return page.evaluate(() => {
    const app = document.querySelector("#app");
    const side = document.querySelector(".side");
    const main = document.querySelector(".main");
    const toggle = document.querySelector(".sidebar-toggle");
    const sideStyle = side ? getComputedStyle(side) : null;
    const toggleStyle = toggle ? getComputedStyle(toggle) : null;
    return {
      collapsedClass: !!app?.classList.contains("sidebar-collapsed"),
      sideDisplay: sideStyle?.display || "",
      sideWidth: side ? Math.round(side.getBoundingClientRect().width) : 0,
      mainLeft: main ? Math.round(main.getBoundingClientRect().left) : 0,
      mainWidth: main ? Math.round(main.getBoundingClientRect().width) : 0,
      viewportWidth: window.innerWidth,
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      toggleVisible: !!toggle && toggleStyle?.display !== "none" && toggle.getBoundingClientRect().width > 0,
      ariaExpanded: toggle?.getAttribute("aria-expanded") || "",
      stored: localStorage.getItem("duomu.sidebarCollapsed"),
      compactSideW: localStorage.getItem("duomu.compactSideW"),
      flashSamples: window.__sideFlashSamples || [],
    };
  });
}

test("foldable unfolded 710x780 hides sidebar by default on first open, refresh, and fold/unfold without flash", async (t) => {
  const page = await openApp(t, { width: 710, height: 780, touch: true, probeFlash: true });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });

  // 1. First open: sidebar hidden, chat occupies full 710px, zero flash, no spurious storage write.
  const initial = await readSidebarState(page);
  assert.equal(initial.collapsedClass, true, "first open: #app has .sidebar-collapsed");
  assert.equal(initial.sideDisplay, "none", "first open: .side is display:none");
  assert.equal(initial.sideWidth, 0, "first open: .side width is 0");
  assert.equal(initial.mainLeft, 0, "first open: chat starts at x=0");
  assert.equal(initial.mainWidth, 710, "first open: chat fills full viewport width");
  assert.equal(initial.overflowX, false, "first open: zero horizontal overflow");
  assert.equal(initial.toggleVisible, true, "first open: topbar sidebar toggle is visible");
  assert.equal(initial.ariaExpanded, "false", "first open: aria-expanded is false");
  assert.equal(initial.stored, null, "first open: default does not write duomu.sidebarCollapsed");
  assert.deepEqual(initial.flashSamples, [], "first open: sidebar must never flash visible");

  // 2. Refresh: stays hidden, still no flash.
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  const reloaded = await readSidebarState(page);
  assert.equal(reloaded.sideWidth, 0, "reload: sidebar remains hidden");
  assert.equal(reloaded.mainWidth, 710, "reload: chat still fills full width");
  assert.equal(reloaded.ariaExpanded, "false", "reload: aria-expanded remains false");
  assert.equal(reloaded.stored, null, "reload: storage remains unset");
  assert.deepEqual(reloaded.flashSamples, [], "reload: sidebar must never flash visible");

  // 3. Fold (390x844) -> unfold (710x780): stays hidden without flashing.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => window.innerWidth === 390);
  await page.setViewportSize({ width: 710, height: 780 });
  await page.waitForFunction(() => window.innerWidth === 710);
  const unfolded = await readSidebarState(page);
  assert.equal(unfolded.sideWidth, 0, "fold->unfold: sidebar remains hidden");
  assert.equal(unfolded.mainWidth, 710, "fold->unfold: chat fills full width");
  assert.equal(unfolded.ariaExpanded, "false", "fold->unfold: aria-expanded remains false");
  assert.deepEqual(unfolded.flashSamples, [], "fold->unfold: sidebar must never flash visible");
});

test("cold start folded 390x844 then unfolding to 710x780 keeps sidebar hidden without flash", async (t) => {
  const page = await openApp(t, {
    width: 390, height: 844, probeFlash: true,
    storage: { "duomu.sidebarCollapsed": "false" },
  });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => document.querySelector("#app").classList.contains("sidebar-collapsed")), true,
    "coarse pointer sets .sidebar-collapsed before unfolding so unfold has zero flash");
  await page.setViewportSize({ width: 710, height: 780 });
  await page.waitForFunction(() => window.innerWidth === 710);
  const state = await readSidebarState(page);
  assert.equal(state.sideWidth, 0, "cold folded->unfolded: sidebar stays hidden");
  assert.equal(state.mainWidth, 710, "cold folded->unfolded: chat fills full width");
  assert.deepEqual(state.flashSamples, [], "cold folded->unfolded: zero flash");
});

test("a landscape phone fold ends a manual open before the next unfold", async (t) => {
  const page = await openApp(t, { width: 710, height: 780 });
  const toggle = page.locator(".sidebar-toggle");
  await toggle.tap();
  await page.locator(".side").waitFor();
  await page.setViewportSize({ width: 844, height: 390 });
  await toggle.waitFor({ state: "hidden" });
  await page.setViewportSize({ width: 710, height: 780 });
  await toggle.waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 0);
});

test("unfolded rotation ignores desktop visibility and keeps only the current tap", async (t) => {
  const page = await openApp(t, {
    width: 820, height: 780, storage: { "duomu.sidebarCollapsed": "false" },
  });
  const toggle = page.locator(".sidebar-toggle");
  const rotate = async (width, height, expanded) => {
    await page.setViewportSize({ width, height });
    await page.waitForFunction(([w, h]) => innerWidth === w && innerHeight === h, [width, height]);
    const state = await readSidebarState(page);
    assert.equal(state.ariaExpanded, String(expanded), `${width}×${height} keeps the current choice`);
    assert.equal(state.stored, "false", "desktop preference is untouched");
  };
  assert.equal((await readSidebarState(page)).sideWidth, 0, "820px ignores saved open");
  await rotate(710, 780, false);
  await toggle.tap();
  await rotate(780, 710, true);
  await toggle.tap();
  await rotate(710, 780, false);
  await rotate(780, 710, false);
  await toggle.tap();
  await page.reload({ waitUntil: "networkidle" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "rotated reload resets manual open");
});

test("foldable manual open lasts until fold or reload and preserves resized width", async (t) => {
  const page = await openApp(t, { width: 710, height: 780, touch: true });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  const toggle = page.locator("#v-duomu .sidebar-toggle");

  // Open via topbar toggle.
  await toggle.tap();
  await page.locator(".side").waitFor({ state: "visible" });
  const opened = await readSidebarState(page);
  assert.equal(opened.sideWidth, 268, "manual open: sidebar opens at default 268px");
  assert.equal(opened.ariaExpanded, "true", "manual open: aria-expanded is true");
  assert.equal(opened.stored, null, "manual open leaves desktop preference unset");

  assert.equal(await page.evaluate(() => window.demoExternalComplete()), true);
  assert.equal((await readSidebarState(page)).sideWidth, 268, "incoming state keeps sidebar open");

  // Crossing the phone landscape height threshold must not end this stretch.
  for (const height of [720, 460, 780]) {
    await page.setViewportSize({ width: 710, height });
    await page.waitForFunction(h => innerHeight === h, height);
    assert.equal((await readSidebarState(page)).ariaExpanded, "true");
  }
  for (const width of [820, 710]) {
    await page.setViewportSize({ width, height: 780 });
    await page.waitForFunction(w => innerWidth === w, width);
    assert.equal((await readSidebarState(page)).ariaExpanded, "true");
  }
  await page.goto(demo + "#/auto/inbox");
  await page.locator("#v-auto > .d-head").waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 268);
  await page.goto(demo + "#/duomu");
  await toggle.waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 268);

  await page.setViewportSize({ width: 390, height: 844 });
  await toggle.waitFor({ state: "hidden" });
  await page.setViewportSize({ width: 710, height: 780 });
  await toggle.waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 0, "unfold resets manual open");
  await toggle.tap();
  await page.locator(".side").waitFor();
  // Drag grip to resize while open.
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: 268, y: 360 }] });
  await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x: 304, y: 360 }] });
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  await page.waitForFunction(() => localStorage.getItem("duomu.compactSideW") === "304");

  await page.reload({ waitUntil: "networkidle" });
  await toggle.waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 0, "reload resets manual open");
  await toggle.tap();
  await page.locator(".side").waitFor();
  assert.equal((await readSidebarState(page)).sideWidth, 304, "reload preserves width");
  await toggle.tap();
  await page.locator(".side").waitFor({ state: "hidden" });
  assert.equal((await readSidebarState(page)).stored, null, "manual close leaves desktop preference unset");
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  const afterCloseReload = await readSidebarState(page);
  assert.equal(afterCloseReload.sideWidth, 0, "reload after manual close: stays hidden");
  assert.equal(afterCloseReload.mainWidth, 710, "reload after manual close: chat fills full width");
});

test("v2026.1229.17 localStorage upgrade ignores old visibility preferences and preserves width", async (t) => {
  // .17 user who never clicked toggle (may have dragged compactSideW while sidebar was shown by default).
  const pageDefault17 = await openApp(t, {
    width: 710,
    height: 780,
    touch: true,
    storage: { "duomu.sidebarCollapsed": null, "duomu.compactSideW": "300" },
  });
  await pageDefault17.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  const default17 = await readSidebarState(pageDefault17);
  assert.equal(default17.sideWidth, 0, ".17 default user upgrades to hidden sidebar");
  assert.equal(default17.mainWidth, 710, ".17 default user chat fills full width");
  // Opening later still honors their saved width.
  await pageDefault17.locator("#v-duomu .sidebar-toggle").tap();
  await pageDefault17.locator(".side").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(pageDefault17)).sideWidth, 300, ".17 saved compactSideW is preserved on manual open");

  // .17 user who had explicitly collapsed the sidebar.
  const pageCollapsed17 = await openApp(t, {
    width: 710,
    height: 780,
    touch: true,
    storage: { "duomu.sidebarCollapsed": "true" },
  });
  await pageCollapsed17.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(pageCollapsed17)).sideWidth, 0, ".17 collapsed user stays hidden");

  // .17 user who explicitly hand-clicked toggle to reopen (.17 only writes false inside click handler).
  const pageHandOpened17 = await openApp(t, {
    width: 710,
    height: 780,
    touch: true,
    storage: { "duomu.sidebarCollapsed": "false" },
  });
  const savedOpen = await readSidebarState(pageHandOpened17);
  assert.equal(savedOpen.sideWidth, 0, "old open preference cannot expand the sidebar");
  assert.equal(savedOpen.stored, "false", "desktop preference is preserved");

  // Corrupted/ambiguous value falls back to hidden on foldable.
  const pageAmbiguous = await openApp(t, {
    width: 710,
    height: 780,
    touch: true,
    storage: { "duomu.sidebarCollapsed": JSON.stringify("auto") },
  });
  await pageAmbiguous.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(pageAmbiguous)).sideWidth, 0, "ambiguous storage value falls back to hidden");
});

test("navigating between session detail, tasks, inbox, and chat never pops sidebar open on foldable", async (t) => {
  const page = await openApp(t, { width: 710, height: 780, touch: true });
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });

  // Open and close task panel.
  await page.locator("#task-btn").tap();
  await page.locator("#task-panel").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "opening tasks keeps sidebar hidden");
  await page.keyboard.press("Escape");
  await page.locator("#task-panel").waitFor({ state: "hidden" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "closing tasks keeps sidebar hidden");

  // Enter session detail and go back.
  await page.goto(demo + "#/p/w6%3Ap1%40macbook");
  await page.locator("#detail > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "session detail keeps sidebar hidden");
  assert.equal((await readSidebarState(page)).toggleVisible, true, "session detail keeps sidebar toggle accessible");
  await page.locator("#detail .back").tap();
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "returning from session detail keeps sidebar hidden");

  // Enter inbox and return to chat.
  await page.goto(demo + "#/auto/inbox");
  await page.locator("#v-auto > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "inbox keeps sidebar hidden");
  assert.equal((await readSidebarState(page)).toggleVisible, true, "inbox keeps sidebar toggle accessible");
  await page.goto(demo + "#/duomu");
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(page)).sideWidth, 0, "returning from inbox keeps sidebar hidden");
});

test("ordinary phone drawer and desktop sidebar default-open behavior remain unchanged", async (t) => {
  // Phone 390x844: drawer opens via back button and closes cleanly, .sidebar-toggle stays hidden.
  const phone = await openApp(t, { width: 390, height: 844, touch: true });
  await phone.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(phone)).toggleVisible, false, "phone hides desktop/foldable sidebar toggle");
  await phone.locator("#v-duomu .back").tap();
  await phone.locator(".side").waitFor({ state: "visible" });
  assert.equal(await phone.evaluate(() => document.body.classList.contains("mob-drawer-open")), true, "phone drawer opens");
  await phone.locator("#mob-drawer-close").tap();
  await phone.locator(".side").waitFor({ state: "hidden" });

  // Desktop 1440x900: sidebar is open by default and toggle collapse/reopen persists.
  const desktop = await openApp(t, { width: 1440, height: 900, touch: false });
  await desktop.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  const deskInit = await readSidebarState(desktop);
  assert.equal(deskInit.collapsedClass, false, "desktop starts expanded");
  assert.equal(deskInit.sideWidth, 300, "desktop sidebar starts at 300px");
  assert.equal(deskInit.ariaExpanded, "true", "desktop aria-expanded starts true");
  await desktop.locator("#v-duomu .sidebar-toggle").click();
  await desktop.locator(".side").waitFor({ state: "hidden" });
  assert.equal((await readSidebarState(desktop)).stored, "true", "desktop collapse persists");
  await desktop.reload({ waitUntil: "networkidle" });
  await desktop.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  assert.equal((await readSidebarState(desktop)).sideWidth, 0, "desktop stays collapsed after reload");
});

for (const [long, short] of [[1180, 820], [1133, 744]]) {
  test(`tablet ${long}×${short} keeps the saved sidebar across both orientations`, async (t) => {
    const page = await openApp(t, {
      width: long, height: short, storage: { "duomu.sidebarCollapsed": "false" },
    });
    const toggle = page.locator(".sidebar-toggle");
    const landscape = async () => {
      await toggle.waitFor({ state: "hidden" });
      assert.equal((await readSidebarState(page)).sideWidth, 300);
    };
    await landscape();
    await page.setViewportSize({ width: short, height: long });
    await toggle.waitFor();
    assert.equal((await readSidebarState(page)).ariaExpanded, "true");
    await toggle.tap();
    assert.equal((await readSidebarState(page)).stored, "true");
    await page.setViewportSize({ width: long, height: short });
    await landscape();
    await page.setViewportSize({ width: short, height: long });
    await toggle.waitFor();
    assert.equal((await readSidebarState(page)).sideWidth, 0);
    await toggle.tap();
    assert.equal((await readSidebarState(page)).stored, "false");
    await page.reload({ waitUntil: "networkidle" });
    assert.equal((await readSidebarState(page)).ariaExpanded, "true");
  });
}

test("a small window on a large touch screen keeps the saved sidebar", async (t) => {
  const page = await openApp(t, {
    width: 710, height: 780, screen: { width: 1440, height: 900 },
    storage: { "duomu.sidebarCollapsed": "false" },
  });
  assert.equal((await readSidebarState(page)).ariaExpanded, "true");
  await page.locator(".sidebar-toggle").tap();
  assert.equal((await readSidebarState(page)).stored, "true");
});
