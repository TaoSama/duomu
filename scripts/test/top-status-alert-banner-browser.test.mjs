// Standalone Headless Chromium E2E regressions for the unified top status & alert bar:
// 4-tier severity order (fatal > error > warn > info) without 4-level text pills,
// per-row mute, inline quick-snooze capsule (15m/1h/today/change + cancel),
// localStorage reload persistence, escalation auto-restore, 29px top recall strip
// with single/all restore, English localization, light/dark themes, and 3-viewport layout.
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

async function open(t, { width, height, mobile = false, lang = "zh", theme = "light", keepStorage = false }, path) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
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
  await context.addInitScript(({ th, lg, keep }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (!keep) localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  }, { th: theme, lg: lang, keep: keepStorage });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

test("4-tier ordering, visuals without text pills, light/dark themes, and 3 viewports zero overflow", async (t) => {
  for (const vp of [
    { name: "desktop-1440-light", width: 1440, height: 900, mobile: false, theme: "light" },
    { name: "desktop-1440-dark", width: 1440, height: 900, mobile: false, theme: "dark" },
    { name: "half-960-light", width: 960, height: 900, mobile: false, theme: "light" },
    { name: "mobile-390-light", width: 390, height: 844, mobile: true, theme: "light" },
  ]) {
    const page = await open(t, vp, "?failover=active&resource-alert=all#/collie");
    await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#resource-alert-bar .ta-row")];
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        sevs: rows.map((r) => r.dataset.sev),
        sources: rows.map((r) => r.dataset.alertSource),
        bgs: rows.map((r) => getComputedStyle(r).backgroundColor),
        leftBorders: rows.map((r) => parseFloat(getComputedStyle(r).borderLeftWidth) || 0),
        hasSevTag: !!document.querySelector("#resource-alert-bar .ta-sev-tag"),
        btnHeights: [...document.querySelectorAll("#resource-alert-bar .ta-acts .btn")].map((b) => Math.round(b.getBoundingClientRect().height)),
        mobileAfterHeights: [...document.querySelectorAll("#resource-alert-bar .ta-acts .btn, #resource-alert-bar .ta-acts .icon-btn")].map((b) => parseFloat(getComputedStyle(b, "::after").height) || 0),
      };
    });
    assert.equal(info.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.deepEqual(info.sevs, ["fatal", "error", "warn", "info"], `${vp.name}: sorted fatal > error > warn > info`);
    assert.equal(info.sources[3], "failover", `${vp.name}: backup channel sits at bottom as info`);
    assert.equal(info.hasSevTag, false, `${vp.name}: no 4-level text severity pill`);
    assert.equal(info.leftBorders[0], 3, `${vp.name}: fatal keeps 3px left accent bar`);
    assert.equal(info.leftBorders[1], 0, `${vp.name}: error has no 3px left accent bar`);
    assert.equal(new Set(info.bgs).size, 4, `${vp.name}: 4 tiers have distinct background tints (${info.bgs})`);
    if (!vp.mobile) {
      assert.ok(info.btnHeights.every((h) => h === 32), `${vp.name}: desktop small buttons are 32px (${info.btnHeights})`);
    } else {
      assert.ok(info.btnHeights.every((h) => h === 30), `${vp.name}: mobile small buttons are compact 30px (${info.btnHeights})`);
      assert.ok(info.mobileAfterHeights.every((h) => h >= 43.9), `${vp.name}: mobile ::after hit height >=44px (${info.mobileAfterHeights})`);
    }
  }
});

test("per-row mute, inline snooze capsule 4 presets, reload persistence, escalation auto-restore, and 0px full-snooze header recall", async (t) => {
  const page = await open(t, { width: 1440, height: 900, keepStorage: true }, "?failover=active&resource-alert=all#/collie");
  await page.evaluate(() => localStorage.removeItem("duomu.topAlerts.snoozed.v1"));
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);

  // 1. Per-row mute on error alert
  const errMute = page.locator('.ta-row[data-sev="error"] [data-resource-mute]');
  await errMute.click();
  await page.locator('.ta-row[data-sev="error"] [data-resource-mute][disabled]').waitFor({ state: "visible" });
  await page.locator('.ta-row[data-sev="error"] .ta-muted-badge').waitFor({ state: "visible" });

  // 2. Inline snooze capsule opens in-place (zero modal), supports cancel, and lists 4 presets
  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  const capsule = page.locator('.ta-row[data-sev="info"] .ta-inline-snooze');
  await capsule.waitFor({ state: "visible" });
  const presets = await capsule.locator("[data-ta-pick]").evaluateAll((els) => els.map((e) => e.dataset.taPick));
  assert.deepEqual(presets, ["15m", "1h", "today", "change"]);
  await capsule.locator("[data-ta-snooze-cancel]").click();
  await capsule.waitFor({ state: "hidden" });

  // 3. Snooze backup (info) with "change" and warn with "1h", verify header bell-off badge = 2 (no 29px strip)
  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="info"] [data-ta-pick="change"]').click();
  await page.locator('.ta-row[data-sev="warn"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="warn"] [data-ta-pick="1h"]').click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2);
  assert.equal(await page.locator("#resource-alert-bar .ta-snoozed-strip").count(), 0);
  await page.locator("#top-alert-recall-btn").waitFor({ state: "visible" });
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // 4. Reload persistence: both snoozed rows stay hidden across page reload
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#top-alert-recall-btn").waitFor({ state: "visible" });
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2);
  const sevsAfterReload = await page.locator("#resource-alert-bar .ta-row").evaluateAll((els) => els.map((e) => e.dataset.sev));
  assert.deepEqual(sevsAfterReload, ["fatal", "error"]);

  // 5. Severity escalation auto-restores snoozed backup immediately (active info -> exhausted fatal)
  await page.evaluate(() => window.demoFailoverPhase("exhausted"));
  await page.locator('.ta-row[data-alert-source="failover"][data-sev="fatal"]').waitFor({ state: "visible" });
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 3);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "1");

  // 6. Snooze every remaining row -> top bar collapses completely to 0px (hidden) and header bell-off shows 4
  for (const dur of ["15m", "today", "1h"]) {
    const opener = page.locator("#resource-alert-bar [data-ta-snooze-open]").first();
    if (!(await opener.isVisible())) break;
    await opener.click();
    await page.locator(`#resource-alert-bar [data-ta-pick="${dur}"]`).first().click();
  }
  const barState = await page.evaluate(() => {
    const bar = document.querySelector("#resource-alert-bar");
    return { hidden: bar.hidden, h: bar.getBoundingClientRect().height };
  });
  assert.equal(barState.hidden, true, "all-snoozed top alert bar is hidden");
  assert.equal(barState.h, 0, "all-snoozed top alert bar takes 0px height");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "4");

  // 7. Header recall popover restores one item, then "全部恢复" restores the rest and hides header button
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop:not([hidden]) .ta-recall-row").first().waitFor({ state: "visible" });
  await page.locator('.ta-pop [data-ta-act="restore"]').first().click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 1);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "3");
  await page.locator("#top-alert-recall-btn").click();
  await page.locator('.ta-pop [data-ta-act="restore-all"]').click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 4);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);
});

test("English mode shows zero Chinese leakage in rows, inline snooze pills, and recall sheet", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true, lang: "en" }, "?failover=active&resource-alert=all#/collie");
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
  const barText = await page.locator("#resource-alert-bar").innerText();
  assert.doesNotMatch(barText, /[\u4e00-\u9fff]/, `English top bar leaked Chinese: ${barText}`);

  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  const pillText = await page.locator(".ta-inline-snooze").innerText();
  assert.doesNotMatch(pillText, /[\u4e00-\u9fff]/, `English inline snooze leaked Chinese: ${pillText}`);
  assert.match(pillText, /15m[\s\S]*1h[\s\S]*Today[\s\S]*Change/);

  await page.locator('[data-ta-pick="today"]').click();
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop.sheet:not([hidden])").waitFor({ state: "visible" });
  const recallText = await page.locator(".ta-pop.sheet").innerText();
  assert.doesNotMatch(recallText, /[\u4e00-\u9fff]/, `English recall sheet leaked Chinese: ${recallText}`);
  const overflowX = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
  assert.equal(overflowX, false, "mobile English mode zero horizontal overflow");
});
