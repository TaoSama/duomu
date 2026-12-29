// Headless Chromium E2E test for mobile More Timers count badge styling,
// zh/en screen-reader name, and live updates across pause/resume/add/delete.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const openDemo = (t, opts, hash) => openMobile5TabDemo(browser, t, opts, hash);

test("More Timers badge matches Extensions green style across themes/skins, exposes zh/en aria-label, and updates on pause/resume/add/delete to 0", async (t) => {
  const { page } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "#/more");
  await page.locator("#v-more").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === "3");
  await page.waitForFunction(() => !!document.querySelector('#v-more [data-entry="hooks"] .mob-row-pill'));

  // 1. Style parity with Extensions row across all 4 skins x light/dark + zh/en accessible name.
  const styleChecks = await page.evaluate(() => {
    const tRow = document.querySelector('#v-more [data-entry="timers"]');
    const tPill = tRow.querySelector(".mob-row-pill");
    const hPill = document.querySelector('#v-more [data-entry="hooks"] .mob-row-pill');
    const props = ["color", "backgroundColor", "fontSize", "lineHeight", "padding", "borderRadius", "fontWeight"];
    const out = [];
    for (const skin of ["", "codex", "linear", "kami"]) {
      if (skin) document.documentElement.dataset.skin = skin;
      else delete document.documentElement.dataset.skin;
      for (const theme of ["light", "dark"]) {
        document.documentElement.dataset.theme = theme;
        const tCS = getComputedStyle(tPill), hCS = getComputedStyle(hPill);
        out.push({
          id: `${skin || "default"}/${theme}`,
          sameClass: tPill.className === hPill.className && tPill.classList.contains("is-ok"),
          diffs: props.filter((p) => tCS[p] !== hCS[p]),
        });
      }
    }
    delete document.documentElement.dataset.skin;
    document.documentElement.dataset.theme = "light";
    return { ariaZh: tRow.getAttribute("aria-label"), checks: out };
  });
  assert.equal(styleChecks.ariaZh, "定时，3 个已开启");
  for (const row of styleChecks.checks) {
    assert.equal(row.sameClass, true, `${row.id}: timers pill shares .mob-row-pill.is-ok with hooks`);
    assert.deepEqual(row.diffs, [], `${row.id}: computed styles match hooks pill`);
  }
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"]')?.getAttribute("aria-label") === "Timers, 3 enabled");
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => document.querySelector('#v-more [data-entry="timers"]')?.getAttribute("aria-label") === "定时，3 个已开启");

  // 2. Pause -> 2, Resume -> 3, Add -> 4, Delete active down to 0 (paused/closed remain) -> pill & aria-label hidden.
  const goTimers = async () => {
    await page.locator('#v-more [data-entry="timers"]').click();
    await page.locator("#tm-list-region").waitFor({ state: "visible" });
  };
  const backMore = async (expected) => {
    await page.locator("#v-auto > .d-head > .back").click();
    await page.locator("#v-more").waitFor({ state: "visible" });
    if (expected === 0) {
      await page.waitForFunction(() => !document.querySelector('#v-more [data-entry="timers"] .mob-row-pill'));
      assert.equal(await page.locator('#v-more [data-entry="timers"]').getAttribute("aria-label"), null);
    } else {
      await page.waitForFunction((n) => document.querySelector('#v-more [data-entry="timers"] .mob-row-pill')?.textContent.trim() === String(n), expected);
      assert.equal(await page.locator('#v-more [data-entry="timers"]').getAttribute("aria-label"), `定时，${expected} 个已开启`);
    }
  };
  await goTimers();
  await page.locator('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').first().click();
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 2);
  await backMore(2);

  await goTimers();
  await page.locator('#tm-list-region button[data-toggle-timer-pause][aria-checked="false"]').first().click();
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 3);
  await backMore(3);

  await goTimers();
  await page.fill('#timer-form textarea[name="text"]', "晚间巡检");
  await page.click('#timer-form button[type="submit"]');
  await page.waitForFunction(() => document.querySelectorAll('#tm-list-region button[data-toggle-timer-pause][aria-checked="true"]').length === 4);
  await backMore(4);

  await goTimers();
  for (let remain = 3; remain >= 0; remain--) {
    await page.locator('#tm-list-region li.tm-card.is-active button[data-del-timer]').first().click();
    await page.locator('#ask[open] button[value="ok"]').click();
    await page.waitForFunction((n) => document.querySelectorAll('#tm-list-region li.tm-card.is-active').length === n, remain);
  }
  assert.ok(await page.locator('#tm-list-region li.tm-card.is-paused').count() >= 1, "paused timer still present");
  await backMore(0);
});
