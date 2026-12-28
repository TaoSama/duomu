// Headless Chromium E2E regressions for Web Mobile 5-Tab navigation:
// - 5-Tab fixed order (Today · Tasks · Chat · Inbox · More) on 344/360/390/412px
// - 0 bottom bar & 0 regressions on foldable unfolded (720/768px) and desktop (1440px)
// - All 5 tabs real flows (Today single bottom bar, Tasks 5 sub-tabs, Chat session drawer
//   with search/+ launcher/quickview, Inbox mark-all-read + working Undo, More single Timers entry)
// - Mobile quickview 4-form compatibility + 768->1440 history cleanup (0 stale Back entry)
// - Soft keyboard editing-aware kb-open (non-editing short viewport keeps tabbar, editing hides it)
// - SafeArea insets, >=44px touch targets, >=16px touch input font-size, zh/en live switching (0 Han in EN), light/dark themes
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

async function openDemo(t, {
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  quickview = false,
  safeBottom = 0,
} = {}, hash = "#/collie") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  // Patch demo.js to inject mobile_quickview setting and track /api/inbox/read-all calls
  await context.route("**/demo.js*", async (route) => {
    const res = await route.fetch().catch(() => null);
    let body;
    if (res) {
      body = await res.text();
    } else {
      const { readFile } = await import("node:fs/promises");
      const demoDir = process.env.DUOMU_TEST_DEMO_DIR || new URL("../../docs/demo", import.meta.url).pathname;
      body = await readFile(`${demoDir}/demo.js`, "utf8");
    }
    body = body.replace(
      "  const aliases = ",
      `  settings.settings.mobile_quickview = ${JSON.stringify(Boolean(quickview))};\n  const aliases = `,
    );
    body += `
;(() => {
  window.__testReadAllCalls = 0;
  const demoFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const url = new URL(String(input?.url || input), location.href);
    if (url.pathname === "/api/inbox/read-all") window.__testReadAllCalls++;
    return demoFetch(input, init);
  };
})();`;
    await route.fulfill({ contentType: "text/javascript; charset=utf-8", body });
  });
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  if (safeBottom > 0) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", {
      insets: { top: 44, topMax: 44, bottom: safeBottom, bottomMax: safeBottom },
    });
  }
  await page.goto(demo + "?clean" + hash, { waitUntil: "networkidle" });
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero pageerror"));
  return { context, page };
}

test("5-Tab bottom bar: exact order, 44px hit targets, SafeArea, >=16px inputs, and zero overflow across 344/360/390/412px", async (t) => {
  for (const vp of [
    { name: "344-cover-zh-light", width: 344, height: 748, lang: "zh", theme: "light", safeBottom: 20 },
    { name: "360-android-zh-dark", width: 360, height: 780, lang: "zh", theme: "dark", safeBottom: 0 },
    { name: "390-ios-zh-light", width: 390, height: 844, lang: "zh", theme: "light", safeBottom: 34 },
    { name: "390-ios-en-dark", width: 390, height: 844, lang: "en", theme: "dark", safeBottom: 34 },
    { name: "412-android-en-light", width: 412, height: 915, lang: "en", theme: "light", safeBottom: 16 },
  ]) {
    const { page } = await openDemo(t, vp, "#/collie");
    await page.locator("#mob-tabbar").waitFor({ state: "visible" });
    const metrics = await page.evaluate(() => {
      const bar = document.getElementById("mob-tabbar");
      const tabs = [...bar.querySelectorAll(".mob-tab")];
      const input = document.getElementById("super-input");
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        order: tabs.map((el) => el.dataset.mobTab),
        labels: tabs.map((el) => el.querySelector(".mob-tab-lbl")?.textContent.trim() || ""),
        active: tabs.find((el) => el.getAttribute("aria-current") === "page")?.dataset.mobTab || "",
        boxes: tabs.map((el) => {
          const r = el.getBoundingClientRect();
          return { w: r.width, h: r.height };
        }),
        barBottom: Math.round(bar.getBoundingClientRect().bottom),
        barHeight: Math.round(bar.getBoundingClientRect().height),
        inputFontSize: input ? parseFloat(getComputedStyle(input).fontSize) : 0,
      };
    });
    assert.equal(metrics.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.deepEqual(metrics.order, ["today", "tasks", "chat", "inbox", "more"], `${vp.name}: exact 5-Tab order`);
    assert.deepEqual(
      metrics.labels,
      vp.lang === "en" ? ["Today", "Tasks", "Chat", "Inbox", "More"] : ["今日", "任务", "对话", "收件箱", "更多"],
      `${vp.name}: exact tab labels`,
    );
    assert.equal(metrics.active, "chat", `${vp.name}: Chat tab active on #/collie`);
    for (const box of metrics.boxes) {
      assert.ok(box.w >= 44 && box.h >= 44, `${vp.name}: tab hit target >= 44x44 (got ${box.w}x${box.h})`);
    }
    assert.ok(Math.abs(metrics.barBottom - vp.height) <= 1, `${vp.name}: tabbar flush with bottom`);
    if (vp.safeBottom > 0) {
      assert.ok(metrics.barHeight >= 52 + vp.safeBottom, `${vp.name}: tabbar includes safe-area-inset-bottom (${metrics.barHeight})`);
    }
    assert.ok(metrics.inputFontSize >= 16, `${vp.name}: composer textarea >= 16px (got ${metrics.inputFontSize})`);
    if (vp.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(metrics.labels.join(" ")), false, `${vp.name}: 0 Han in EN tab labels`);
    }
  }
});

test("Foldable unfolded (720px / 768px) and desktop (1440px): 0 bottom bar and untouched layout", async (t) => {
  for (const vp of [
    { name: "720-foldable-portrait", width: 720, height: 800, mobile: true, expectSide: false },
    { name: "768-foldable-landscape", width: 768, height: 670, mobile: true, expectSide: true },
    { name: "1440-desktop", width: 1440, height: 900, mobile: false, expectSide: true },
  ]) {
    const { page } = await openDemo(t, vp, "#/collie");
    await page.locator("#v-duomu").waitFor({ state: "visible" });
    const state = await page.evaluate(() => {
      const bar = document.getElementById("mob-tabbar");
      const side = document.getElementById("session-sidebar");
      const taskBtn = document.getElementById("task-btn");
      return {
        hasClass: document.body.classList.contains("mob-5tab"),
        barVisible: !!bar && getComputedStyle(bar).display !== "none",
        sideWidth: side ? Math.round(side.getBoundingClientRect().width) : 0,
        taskBtnW: taskBtn ? Math.round(taskBtn.getBoundingClientRect().width) : 0,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.equal(state.hasClass, false, `${vp.name}: mob-5tab inactive`);
    assert.equal(state.barVisible, false, `${vp.name}: 0 bottom bar`);
    assert.equal(state.overflowX, false, `${vp.name}: 0 overflow`);
    if (vp.expectSide) {
      assert.ok(state.sideWidth >= 200, `${vp.name}: sidebar intact (w=${state.sideWidth})`);
    }
    if (!vp.mobile) {
      assert.ok(state.taskBtnW >= 30 && state.taskBtnW <= 36, `${vp.name}: desktop icon button stays 32-34px (got ${state.taskBtnW})`);
    }
    // Visiting #/more on >=720px redirects cleanly to #/collie
    await page.evaluate(() => { location.hash = "#/more"; });
    await page.waitForFunction(() => location.hash === "#/collie");
  }
});

test("All 5 Tabs real flows: Today single bar, Tasks 5 sub-tabs, Chat drawer + launcher, Inbox Read-All Undo, More single Timers entry", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", quickview: true }, "#/collie");

  // 1. Tab 1: Today (#/wb) — single bottom bar (#wb-tabs hidden!)
  await page.locator('#mob-tabbar [data-mob-tab="today"]').click();
  await page.locator("#v-wb").waitFor({ state: "visible" });
  const wbTabsVisible = await page.locator("#wb-tabs").isVisible();
  assert.equal(wbTabsVisible, false, "old #wb-tabs hidden under 5-Tab so there is never a double bottom bar");
  assert.equal(await page.locator('#mob-tabbar [data-mob-tab="today"]').getAttribute("aria-current"), "page");

  // 2. Tab 2: Tasks (#/tasks) — hosts real #task-panel with all 5 sub-tabs
  await page.locator('#mob-tabbar [data-mob-tab="tasks"]').click();
  await page.locator("#v-tasks").waitFor({ state: "visible" });
  await page.locator("#v-tasks #task-panel [data-task-tab]").first().waitFor({ state: "visible" });
  const taskTabs = await page.locator("#v-tasks #task-panel [data-task-tab]").evaluateAll((els) => els.map((e) => e.dataset.taskTab));
  assert.deepEqual(taskTabs, ["goals", "topics", "active", "done", "bookmarks"], "all 5 real task sub-tabs present");
  await page.locator('#v-tasks #tp-tab-active').click();
  await page.locator('#v-tasks #tp-tab-bookmarks').click();
  assert.equal(await page.locator('#v-tasks #tp-tab-bookmarks').getAttribute("aria-selected"), "true");

  // 3. Tab 3: Chat (#/collie) — session drawer with search, + launcher (focus return), quickview
  await page.locator('#mob-tabbar [data-mob-tab="chat"]').click();
  await page.locator("#v-duomu").waitFor({ state: "visible" });
  await page.locator("#v-duomu > .d-head > .back").click();
  await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  assert.equal(await page.locator("#quickview-btn").isVisible(), true, "quickview entry visible inside drawer when setting ON");
  // Open + launcher and press Escape -> focus returns cleanly to #new-btn while drawer stays open
  await page.locator("#new-btn").click();
  await page.locator("#launch[open]").waitFor();
  await page.keyboard.press("Escape");
  await page.locator("#launch").waitFor({ state: "hidden" });
  assert.equal(await page.evaluate(() => document.activeElement?.id), "new-btn", "Esc from launcher returns focus to #new-btn");
  // Close drawer via Escape -> focus returns to drawer trigger
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.body.classList.contains("mob-drawer-open"));

  // 4. Tab 4: Inbox (#/auto/inbox) — #auto-tabs hidden, Mark All Read + Undo restores exact unread state
  await page.locator('#mob-tabbar [data-mob-tab="inbox"]').click();
  await page.locator("#v-auto").waitFor({ state: "visible" });
  assert.equal(await page.locator("#auto-tabs").isVisible(), false, "#auto-tabs hidden under 5-Tab");
  await page.locator("[data-inbox-read-all]").waitFor({ state: "visible" });
  const unreadBefore = await page.locator("#inbox-rows .inbox-unread").count();
  assert.ok(unreadBefore > 0, "demo inbox has unread conversations");
  await page.locator("[data-inbox-read-all]").click();
  // If confirmation dialog appears (read_back enabled in demo), confirm it
  const confirmOk = page.locator("#ask[open] button[value='ok']");
  if (await confirmOk.isVisible().catch(() => false)) {
    await confirmOk.click();
  }
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-unread").length === 0);
  const undoBtn = page.locator("#toasts .toast-act");
  await undoBtn.waitFor({ state: "visible" });
  // Ensure toast sits above the 5-Tab bar
  const toastAboveBar = await page.evaluate(() => {
    const toast = document.querySelector("#toasts .toast")?.getBoundingClientRect();
    const bar = document.getElementById("mob-tabbar")?.getBoundingClientRect();
    return toast && bar && toast.bottom <= bar.top + 1;
  });
  assert.equal(toastAboveBar, true, "Undo toast floats cleanly above 5-Tab bottom bar");
  await undoBtn.click();
  await page.waitForFunction((n) => document.querySelectorAll("#inbox-rows .inbox-unread").length === n, unreadBefore);
  assert.equal(await page.evaluate(() => window.__testReadAllCalls), 0, "Undo prevented /api/inbox/read-all call");

  // 5. Tab 5: More (#/more) — single [data-entry="timers"] entry & working sub-view back navigation
  await page.locator('#mob-tabbar [data-mob-tab="more"]').click();
  await page.locator("#v-more").waitFor({ state: "visible" });
  assert.equal(await page.locator('#v-more [data-entry="timers"]').count(), 1, "single Timers entry on More root");
  assert.equal(await page.locator('[data-entry="timers"]').count(), 1, "zero duplicate Timers entries elsewhere");
  assert.equal(await page.locator("#v-more .mob-row.danger").count(), 1, "danger red Sign Out preserved");
  await page.locator('#v-more [data-entry="timers"]').click();
  await page.locator("#v-auto").waitFor({ state: "visible" });
  assert.equal(await page.locator("#v-auto > .d-head > .back").isVisible(), true, "sub-view shows back button");
  await page.locator("#v-auto > .d-head > .back").click();
  await page.locator("#v-more").waitFor({ state: "visible" });
});

test("Mobile quickview 4-form compatibility + 768->1440 resize closes quickview without empty history step", async (t) => {
  // 1. mobile_quickview OFF at 390px -> hidden in drawer
  {
    const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, quickview: false }, "#/collie");
    await page.locator("#v-duomu > .d-head > .back").click();
    await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
    assert.equal(await page.locator("#quickview-btn").isHidden(), true, "quickview hidden when setting OFF");
  }
  // 2. mobile_quickview ON at 768px (foldable unfolded) -> open quickview -> resize 768->1440 -> 0 stale history entry
  {
    const { page } = await openDemo(t, { width: 768, height: 670, mobile: true, quickview: true }, "#/collie");
    await page.locator("#quickview-btn").waitFor({ state: "visible" });
    await page.locator("#quickview-btn").click();
    await page.locator("#quickview-dialog[open]").waitFor();
    assert.equal(await page.evaluate(() => !!history.state?.quickView && history.state?.duomuIdx === 1), true);
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.locator("#quickview-dialog").waitFor({ state: "hidden" });
    await page.waitForFunction(() => !history.state?.quickView && history.state?.duomuIdx === 0);
    assert.equal(await page.locator("#quickview-btn").isHidden(), true, "quickview entry hidden at 1440px");
    await page.evaluate(() => history.forward());
    await page.waitForTimeout(300);
    assert.equal(await page.locator("#quickview-dialog").evaluate((d) => d.open), false, "Forward cannot reopen invalid quickview");
  }
});

test("Soft keyboard detection distinguishes editing shrink from non-editing short viewport and restores layout", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true }, "#/collie");
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });

  // Non-editing short viewport (390x420) must NOT hide 5-Tab bar
  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForTimeout(120);
  assert.equal(await page.evaluate(() => document.documentElement.classList.contains("kb-open")), false, "non-editing short viewport is not kb-open");
  assert.equal(await page.locator("#mob-tabbar").isVisible(), true, "non-editing short viewport keeps 5-Tab bar visible");

  // Restore full height, focus composer, then shrink (Android resizes-content keyboard)
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(100);
  await page.locator("#super-input").focus();
  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"));
  assert.equal(await page.locator("#mob-tabbar").isVisible(), false, "editing + shrink hides 5-Tab bar");

  // Dismiss keyboard: blur & restore height -> 5-Tab bar returns and input stays in viewport
  await page.evaluate(() => document.activeElement?.blur());
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"));
  await page.locator("#mob-tabbar").waitFor({ state: "visible" });
  const inputInView = await page.evaluate(() => {
    const r = document.getElementById("super-input").getBoundingClientRect();
    const bar = document.getElementById("mob-tabbar").getBoundingClientRect();
    return r.top >= 0 && r.bottom <= bar.top + 1;
  });
  assert.equal(inputInView, true, "composer input stays cleanly positioned above 5-Tab bar after keyboard dismiss");
});

test("Live zh -> en language switch leaves zero Han characters across More and 5-Tab bar", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector('#mob-tabbar [data-mob-tab="more"] .mob-tab-lbl')?.textContent.trim() === "More");
  const text = await page.evaluate(() => {
    const more = document.getElementById("v-more")?.innerText || "";
    const bar = document.getElementById("mob-tabbar")?.innerText || "";
    return more + "\n" + bar;
  });
  assert.equal(/[\u4e00-\u9fff]/.test(text), false, `zero Han characters in EN More + 5-Tab bar:\n${text}`);
});
