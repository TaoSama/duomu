// Browser/CDP regressions for the activity-log tab. Skipped unless
// COLLIE_TEST_CDP is set; COLLIE_TEST_PLAYWRIGHT locates the Playwright install.
// COLLIE_TEST_CDP=http://127.0.0.1:10006 \
// COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   node --test scripts/test/activity-logs-browser.test.mjs
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import {
  cdpEndpoint, connectBrowser, openLogs,
} from "./activity-log-browser-harness.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) browser = await connectBrowser();
});
after(async () => {
  await browser?.close().catch(() => {});
});

async function logsPage(options = {}) {
  return openLogs(browser, { width: 390, height: 844, mobile: true, ...options });
}

test("cold start opens the alert deep link with filtered rows and category counts", { skip }, async () => {
  const { context, page } = await logsPage({ hash: "#/auto/events/logs?cat=alert" });
  try {
    await page.waitForFunction(() => document.querySelectorAll(".log-row").length === 3, null, { timeout: 15000 });
    const info = await page.evaluate(() => ({
      hash: location.hash,
      cat: document.querySelector(".log-chip.on")?.dataset.logCat,
      ids: [...document.querySelectorAll(".log-row")].map((row) => row.dataset.logId).sort(),
      counts: [...document.querySelectorAll(".log-chip .chip-n")].map((n) => n.textContent),
      ariaPressed: document.querySelector('[data-log-cat="alert"]')?.getAttribute("aria-pressed"),
    }));
    assert.equal(info.hash, "#/auto/events/logs?cat=alert");
    assert.equal(info.cat, "alert");
    assert.equal(info.ariaPressed, "true");
    assert.deepEqual(info.ids, ["al-demo-1", "al-demo-3", "al-demo-4"]);
    assert.deepEqual(info.counts, ["12", "3", "6", "3"]);
  } finally {
    await context.close();
  }
});

test("same-view hash changes and back/forward re-apply category filters", { skip }, async () => {
  const { context, page } = await logsPage({ width: 1280, height: 900, mobile: false });
  const catState = () => page.evaluate(() => ({
    cat: document.querySelector(".log-chip.on")?.dataset.logCat,
    rows: document.querySelectorAll(".log-row").length,
    hash: location.hash,
  }));
  try {
    await page.waitForFunction(() => document.querySelectorAll(".log-row").length === 12);
    assert.deepEqual(await catState(), { cat: "all", rows: 12, hash: "#/auto/events/logs" });

    const waitCat = (cat, rows) => page.waitForFunction(
      ({ cat, rows }) => document.querySelector(".log-chip.on")?.dataset.logCat === cat
        && document.querySelectorAll(".log-row").length === rows,
      { cat, rows },
      { timeout: 15000 },
    );

    await page.evaluate(() => { location.hash = "#/auto/events/logs?cat=alert"; });
    await waitCat("alert", 3);
    assert.equal((await catState()).rows, 3);

    await page.evaluate(() => { location.hash = "#/auto/events/logs?cat=saved"; });
    await waitCat("saved", 6);
    assert.equal((await catState()).rows, 6);

    await page.goBack();
    await waitCat("alert", 3);
    assert.equal((await catState()).rows, 3);

    await page.goBack();
    await waitCat("all", 12);
    assert.equal((await catState()).rows, 12);

    await page.goForward();
    await waitCat("alert", 3);
    assert.equal((await catState()).rows, 3);
  } finally {
    await context.close();
  }
});

test("native Enter and Space expand/collapse a row while focus stays on the same toggle", { skip }, async () => {
  const { context, page } = await logsPage();
  try {
    await page.waitForSelector("[data-log-toggle]");
    const id = await page.getAttribute("[data-log-toggle]", "data-log-toggle");
    await page.focus("[data-log-toggle]");
    assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("data-log-toggle")), id);

    await page.keyboard.press("Enter");
    await page.waitForSelector('.log-row.open .log-detail', { timeout: 5000 });
    let state = await page.evaluate((wantId) => ({
      expanded: document.querySelector(`[data-log-toggle="${wantId}"]`)?.getAttribute("aria-expanded"),
      focused: document.activeElement?.getAttribute("data-log-toggle"),
      detail: !!document.querySelector(".log-detail"),
    }), id);
    assert.equal(state.expanded, "true");
    assert.equal(state.focused, id, "Enter re-render restores focus to the same toggle");
    assert.equal(state.detail, true);

    await page.keyboard.press("Space");
    await page.waitForFunction((wantId) => document.querySelector(`[data-log-toggle="${wantId}"]`)?.getAttribute("aria-expanded") === "false", id);
    state = await page.evaluate((wantId) => ({
      expanded: document.querySelector(`[data-log-toggle="${wantId}"]`)?.getAttribute("aria-expanded"),
      focused: document.activeElement?.getAttribute("data-log-toggle"),
      detail: !!document.querySelector(".log-detail"),
    }), id);
    assert.equal(state.expanded, "false");
    assert.equal(state.focused, id, "Space re-render restores focus to the same toggle");
    assert.equal(state.detail, false);
  } finally {
    await context.close();
  }
});

test("clear search returns focus to the input after a real click", { skip }, async () => {
  const { context, page } = await logsPage();
  try {
    await page.fill("[data-log-search]", "hub");
    await page.waitForSelector("[data-log-clear]");
    await page.waitForTimeout(350);
    await page.click("[data-log-clear]");
    await page.waitForTimeout(200);
    const state = await page.evaluate(() => ({
      value: document.querySelector("[data-log-search]")?.value,
      focused: document.activeElement?.matches?.("[data-log-search]"),
      clearGone: !document.querySelector("[data-log-clear]"),
      hash: location.hash,
    }));
    assert.equal(state.value, "");
    assert.equal(state.focused, true);
    assert.equal(state.clearGone, true);
    assert.doesNotMatch(state.hash, /q=/);
  } finally {
    await context.close();
  }
});

test("390x844 clear button has a centered 44px hit area reachable on both left and right", { skip }, async () => {
  const { context, page } = await logsPage();
  try {
    await page.fill("[data-log-search]", "hub");
    await page.waitForSelector("[data-log-clear]");
    await page.waitForTimeout(350);
    const hit = await page.evaluate(() => {
      const clear = document.querySelector("[data-log-clear]");
      const r = clear.getBoundingClientRect();
      const after = getComputedStyle(clear, "::after");
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      const resolvesClear = (x, y) => {
        const el = document.elementFromPoint(x, y);
        return !!el?.closest?.("[data-log-clear]");
      };
      return {
        pseudo: { width: after.width, height: after.height },
        button: { width: r.width, height: r.height },
        left: resolvesClear(cx - 20, cy),
        right: resolvesClear(cx + 20, cy),
        leftTop: resolvesClear(cx - 20, cy - 18),
        rightBottom: resolvesClear(cx + 20, cy + 18),
      };
    });
    assert.equal(hit.pseudo.width, "44px");
    assert.equal(hit.pseudo.height, "44px");
    assert.ok(hit.left && hit.right, "both left and right sides of the 44px target hit clear");
    assert.ok(hit.leftTop && hit.rightBottom, "diagonal portions of the target also hit clear");
  } finally {
    await context.close();
  }
});

test("real taps on the left and right edges of the 44px target both clear the query", { skip }, async () => {
  for (const offset of [-20, 20]) {
    const { context, page } = await logsPage();
    try {
      await page.fill("[data-log-search]", "hub");
      await page.waitForSelector("[data-log-clear]");
      await page.waitForTimeout(350);
      const point = await page.evaluate((dx) => {
        const r = document.querySelector("[data-log-clear]").getBoundingClientRect();
        return { x: r.left + r.width / 2 + dx, y: r.top + r.height / 2 };
      }, offset);
      await page.mouse.click(point.x, point.y);
      await page.waitForTimeout(250);
      const value = await page.inputValue("[data-log-search]");
      assert.equal(value, "", `tap at offset ${offset} clears the search`);
      assert.equal(await page.evaluate(() => document.activeElement?.matches?.("[data-log-search]")), true);
    } finally {
      await context.close();
    }
  }
});

test("390x844 has no horizontal overflow and mobile controls meet the 44px contract", { skip }, async () => {
  const { context, page } = await logsPage();
  try {
    const measure = () => page.evaluate(() => {
      const rect = (sel) => {
        const el = document.querySelector(sel);
        const r = el.getBoundingClientRect();
        return { w: r.width, h: r.height };
      };
      return {
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth,
        chip: rect(".log-chip"),
        search: rect(".log-search-wrap"),
        input: rect("[data-log-search]"),
        machinePick: rect(".log-machine-wrap .pick"),
        barRight: document.querySelector(".log-bar").getBoundingClientRect().right,
      };
    });
    let m = await measure();
    assert.ok(m.scrollWidth <= m.innerWidth, `empty state overflow ${m.scrollWidth} > ${m.innerWidth}`);
    assert.ok(m.barRight <= m.innerWidth + 1);
    assert.ok(m.chip.h >= 44, `mobile chip ${m.chip.h}px`);
    // The bordered wrapper is the control; the input fills everything inside its 1px borders.
    assert.ok(m.search.h >= 44, `mobile search field ${m.search.h}px`);
    assert.equal(m.input.h, m.search.h - 2, `mobile search input ${m.input.h}px in ${m.search.h}px field`);
    assert.equal(m.machinePick.h, 44, `enhanced mobile machine picker ${m.machinePick.h}px`);

    await page.fill("[data-log-search]", "hub");
    await page.waitForSelector("[data-log-clear]");
    await page.waitForTimeout(350);
    m = await measure();
    assert.ok(m.scrollWidth <= m.innerWidth, `filtered state overflow ${m.scrollWidth} > ${m.innerWidth}`);
  } finally {
    await context.close();
  }
});

test("desktop log controls stay at or below 34px tall", { skip }, async () => {
  const { context, page } = await logsPage({ width: 1280, height: 900, mobile: false });
  try {
    await page.waitForTimeout(300);
    const heights = await page.evaluate(() => {
      const visible = (el) => {
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { h: r.height, w: r.width };
      };
      return {
        chips: [...document.querySelectorAll(".log-chip")].map((el) => visible(el)?.h),
        machinePick: visible(document.querySelector(".log-machine-wrap .pick"))?.h,
        search: visible(document.querySelector("[data-log-search]"))?.h,
        seg: visible(document.querySelector('[data-events-sub="logs"]'))?.h,
      };
    });
    for (const h of heights.chips) {
      assert.ok(h > 0 && h <= 34, `chip height ${h}px must be within (0,34]`);
    }
    assert.ok(heights.machinePick > 0 && heights.machinePick <= 34, `machine pick ${heights.machinePick}px`);
    assert.ok(heights.search > 0 && heights.search <= 34, `search input ${heights.search}px`);
    assert.ok(heights.seg > 0 && heights.seg <= 34, `seg button ${heights.seg}px`);

    await page.fill("[data-log-search]", "x");
    await page.waitForSelector("[data-log-clear]");
    const clearH = await page.evaluate(() => document.querySelector("[data-log-clear]").getBoundingClientRect().height);
    assert.ok(clearH <= 34, `desktop clear button ${clearH}px`);
  } finally {
    await context.close();
  }
});
