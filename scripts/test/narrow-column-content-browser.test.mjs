// What a phone list or an unfolded phone's narrow columns used to hide:
// - the phone session list slides its filters in one row, as the phone drawer does
// - beside an open sidebar, the open session's branch uses the whole line and its actions stay clear of it
// - on a phone held sideways, the usage panel and the map's project sheet stay clear of the navigation rail
// - beside an open sidebar, the pending bar shows its counts in full with no stray separator
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const FOLDABLE = { width: 710, height: 790, mobile: true };
let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function withPage(options, run) {
  const { context, page } = await openDemoPage(browser, options);
  page.setDefaultTimeout(8000);
  try { await run(page); } finally { await context.close(); }
}
async function expandSidebar(page) {
  const toggle = page.locator(".sidebar-toggle").filter({ visible: true }).first();
  await toggle.click();
  await page.waitForFunction(() => !document.querySelector(".app").classList.contains("sidebar-collapsed"));
}

test("the phone session list slides its filters in one row", () => withPage({ width: 390, height: 844, mobile: true, hash: "#/share" }, async (page) => {
  const strip = page.locator("#side-view");
  await strip.locator("button").first().waitFor({ state: "visible" });
  const look = await strip.evaluate((el) => {
    // More computers than fit, as on a busy account.
    const last = el.querySelector("button:last-of-type");
    for (let i = 0; i < 8; i++) last.after(last.cloneNode(true));
    const boxes = [...el.querySelectorAll("button")].map((button) => button.getBoundingClientRect());
    el.scrollLeft = el.scrollWidth;
    const end = [...el.querySelectorAll("button")].at(-1).getBoundingClientRect(), box = el.getBoundingClientRect();
    return { tops: new Set(boxes.map((b) => Math.round(b.top))).size, tallest: Math.max(...boxes.map((b) => b.height)), slides: el.scrollLeft > 0, reachesEnd: end.right <= box.right + 1, hidden: el.scrollHeight > el.clientHeight };
  });
  assert.deepEqual({ ...look, tallest: look.tallest <= 32 }, { tops: 1, tallest: true, slides: true, reachesEnd: true, hidden: false });
}));

test("the branch of the open session uses the whole line beside its sidebar", () => withPage({ ...FOLDABLE, hash: "#/p/w3%3Ap1" }, async (page) => {
  await expandSidebar(page);
  const row = page.locator(".side .srow-with-git:has(> .item.active)");
  await row.waitFor({ state: "visible" });
  const { branch, overlap } = await row.evaluate((el) => {
    const line = el.querySelector(".session-git").getBoundingClientRect();
    return {
      branch: el.querySelector(".git-branch > span").getBoundingClientRect().width,
      overlap: [...el.querySelectorAll(".row-act")].some((act) => act.getBoundingClientRect().bottom > line.top),
    };
  });
  assert.ok(branch >= 60, `the branch is ${branch}px wide`);
  assert.equal(overlap, false);
  for (const act of await row.locator(".row-act").all()) {
    assert.equal(await act.evaluate((el) => {
      const { left, top, width, height } = el.getBoundingClientRect();
      return [1, height / 2, height - 1].every((y) => el.contains(document.elementFromPoint(left + width / 2, top + y)));
    }), true, "the action takes taps over its whole button");
  }
}));

test("the pending bar shows its counts in full beside the sidebar", () => withPage({ ...FOLDABLE, hash: "#/collie" }, async (page) => {
  await page.locator("#pending-wrap .pending-sum").waitFor({ state: "visible" });
  await expandSidebar(page);
  const look = await page.locator("#pending-wrap").evaluate((el) => {
    const label = el.querySelector(".pending-label"), sum = el.querySelector(".pending-sum"), sep = el.querySelector(".pending-sep");
    return { full: label.scrollWidth <= label.clientWidth, stray: sep.checkVisibility() && sum.clientWidth < 20 };
  });
  assert.deepEqual(look, { full: true, stray: false });
}));

test("the pending bar drops its summary by the room it has, not by the screen", () => withPage({ width: 800, height: 900, mobile: true, hash: "#/collie" }, async (page) => {
  await page.locator("#pending-wrap .pending-sum").waitFor({ state: "visible" });
  await expandSidebar(page);
  const look = (side) => page.evaluate((side) => {
    document.querySelector("#app").style.setProperty("--compact-side-w", side);
    const label = document.querySelector("#pending-bar .pending-label");
    return { full: label.scrollWidth <= label.clientWidth, summary: document.querySelector("#pending-bar .pending-sum").checkVisibility() };
  }, side);
  assert.deepEqual(await look("268px"), { full: true, summary: true });
  assert.deepEqual(await look("330px"), { full: true, summary: false });
  assert.deepEqual(await look("360px"), { full: true, summary: false });
}));

test("the floating task panel stays clear of a widened foldable sidebar", () => withPage({ ...FOLDABLE, hash: "#/collie" }, async (page) => {
  await page.evaluate(() => {
    localStorage.setItem("duomu.sidebarCollapsed", "false");
    localStorage.setItem("duomu.compactSideW", "330");
  });
  await page.reload();
  await page.locator("#task-btn").click();
  await page.locator("#task-panel:not([hidden])").waitFor({ state: "visible" });
  const box = await page.evaluate(() => ({
    sideRight: Math.round(document.querySelector(".side").getBoundingClientRect().right),
    panelLeft: Math.round(document.querySelector("#task-panel").getBoundingClientRect().left),
  }));
  assert.equal(box.sideRight, 330);
  assert.ok(box.panelLeft >= box.sideRight, `task panel (${box.panelLeft}) overlaps widened sidebar (${box.sideRight})`);
}));

test("the floating task panel stays clear of a widened narrow desktop sidebar", async () => {
  for (const { width, sideW } of [
    { width: 720, sideW: 300 },
    { width: 740, sideW: 320 },
    { width: 760, sideW: 340 },
  ]) {
    await withPage({ width, height: 800, mobile: false, hash: "#/collie" }, async (page) => {
      await page.evaluate((sw) => {
        localStorage.setItem("duomu.sidebarCollapsed", "false");
        localStorage.setItem("duomu.sideW", String(sw));
      }, sideW);
      await page.reload();
      await page.locator("#task-btn").click();
      await page.locator("#task-panel:not([hidden])").waitFor({ state: "visible" });
      const box = await page.evaluate(() => {
        const side = document.querySelector(".side");
        const panel = document.querySelector("#task-panel");
        const sr = side.getBoundingClientRect();
        const pr = panel.getBoundingClientRect();
        const hit = document.elementFromPoint(sr.right - 10, pr.top + 20);
        return {
          sideRight: Math.round(sr.right),
          panelLeft: Math.round(pr.left),
          panelWidth: Math.round(pr.width),
          sideClickable: !!hit && side.contains(hit),
        };
      });
      assert.equal(box.sideRight, sideW, `${width}px mouse: sidebar width should be ${sideW}`);
      assert.ok(box.panelLeft >= box.sideRight, `${width}/${sideW}px mouse: task panel (${box.panelLeft}) overlaps widened sidebar (${box.sideRight})`);
      assert.equal(box.sideClickable, true, `${width}/${sideW}px mouse: task panel blocks clicks on widened sidebar`);
      // Double-clicking the sidebar grip clears --side-set from both #app and #task-panel.
      await page.locator("#side-grip").dblclick();
      const cleared = await page.evaluate(() => ({
        app: document.querySelector("#app").style.getPropertyValue("--side-set"),
        panel: document.querySelector("#task-panel").style.getPropertyValue("--side-set"),
      }));
      assert.deepEqual(cleared, { app: "", panel: "" }, `${width}px mouse: reset clears --side-set on both #app and #task-panel`);
    });
  }
});

test("sheets on a phone held sideways stay clear of the navigation rail", async () => {
  const clear = (page, selector) => page.locator(selector).evaluate((el) =>
    el.getBoundingClientRect().left >= document.querySelector("#mob-tabbar").getBoundingClientRect().right);
  await withPage({ width: 800, height: 360, mobile: true, hash: "#/collie" }, async (page) => {
    await page.locator("#duomu-hdr-slots .hs-trigger").click();
    await page.locator("#duomu-hdr-slots .hs-panel").waitFor({ state: "visible" });
    await page.waitForTimeout(250);
    assert.ok(await clear(page, "#duomu-hdr-slots .hs-panel"), "usage panel");
  });
  await withPage({ width: 800, height: 360, mobile: true, hash: "#/auto/kb/map" }, async (page) => {
    await page.getByText("项目树", { exact: true }).first().click();
    await page.locator('#kb-map-inner [data-kb-map-select="proj-atlas"]').dispatchEvent("click");
    await page.locator("#kb-map-inspector.mobile-open").waitFor({ state: "visible" });
    await page.waitForTimeout(250);
    assert.ok(await clear(page, "#kb-map-inspector"), "project sheet");
  });
});
